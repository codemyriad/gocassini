package transcribe

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed lid.176.ftz
var embeddedLid176FTZ []byte

const (
	// CohereLanguageModelSHA256 pins the unmodified fastText lid.176.ftz model.
	CohereLanguageModelSHA256 = "8f3472cfe8738a7b6099e8e999c3cbfae0dcd15696aac7d7738a8039db603e83"
	cohereLanguageBlockSize   = 32
	cohereLanguageMinTokens   = 4
	cohereLanguageThreshold   = 0.8
	cohereLanguageBuckets     = 2000000
	cohereLanguageMaxRunes    = 128
)

// fastTextFNV1a matches cohere_language.py's signed-byte FNV-1a hash.
func fastTextFNV1a(data []byte) uint32 {
	value := uint32(2166136261)
	for _, b := range data {
		// Python: value ^ (b if b < 128 else b - 256), masked to 32-bit unsigned.
		signed := uint32(int32(int8(b)))
		value = (value ^ signed) * 16777619
	}
	return value
}

type cohereLanguageClassifier struct {
	vocab      map[string]int32
	labels     []string
	buckets    map[int32]int32
	embeddings []float32 // rows * dim
	dim        int
	output     []float32 // nlabels * dim
	tree       [][2]int
}

func newCohereLanguageClassifierFromBytes(blob []byte) (*cohereLanguageClassifier, error) {
	sum := sha256.Sum256(blob)
	if hex.EncodeToString(sum[:]) != CohereLanguageModelSHA256 {
		return nil, fmt.Errorf("unexpected fastText language model digest %s", hex.EncodeToString(sum[:]))
	}
	if len(blob) < 92 {
		return nil, fmt.Errorf("truncated fastText language model")
	}

	// v12 header + training args = 64 bytes, all little-endian.
	size := int(int32(binary.LittleEndian.Uint32(blob[64:68])))
	nwords := int(int32(binary.LittleEndian.Uint32(blob[68:72])))
	nlabels := int(int32(binary.LittleEndian.Uint32(blob[72:76])))
	// skip 8 bytes (ntokens int64) at [76:84]
	prune := int(int64(binary.LittleEndian.Uint64(blob[84:92])))

	off := 92
	vocab := make(map[string]int32, nwords)
	labels := make([]string, 0, nlabels)
	counts := make([]int64, 0, 2*nlabels)

	for i := 0; i < size; i++ {
		relEnd := bytes.IndexByte(blob[off:], 0)
		if relEnd < 0 || off+relEnd+10 > len(blob) {
			return nil, fmt.Errorf("corrupt fastText dictionary at entry %d", i)
		}
		end := off + relEnd
		token := string(blob[off:end])
		count := int64(binary.LittleEndian.Uint64(blob[end+1 : end+9]))
		off = end + 10
		if i < nwords {
			vocab[token] = int32(i)
		} else {
			labels = append(labels, strings.TrimPrefix(token, "__label__"))
			counts = append(counts, count)
		}
	}

	if off+8*prune+22 > len(blob) {
		return nil, fmt.Errorf("truncated fastText prune table")
	}
	buckets := make(map[int32]int32, prune)
	for i := 0; i < prune; i++ {
		a := int32(binary.LittleEndian.Uint32(blob[off : off+4]))
		b := int32(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
		buckets[a] = int32(nwords) + b
		off += 8
	}

	// Quant input, qnorm, rows of 8 PQ codes, each centroid a pair of floats.
	// <BBqqi = 1 + 1 + 8 + 8 + 4 = 22 bytes.
	rows := int(int64(binary.LittleEndian.Uint64(blob[off+2 : off+10])))
	dim := int(int64(binary.LittleEndian.Uint64(blob[off+10 : off+18])))
	nbytes := int(int32(binary.LittleEndian.Uint32(blob[off+18 : off+22])))
	off += 22

	if rows <= 0 || dim != 16 || nbytes != rows*8 {
		return nil, fmt.Errorf("unexpected fastText quant matrix shape rows=%d dim=%d nbytes=%d", rows, dim, nbytes)
	}
	codesOff := off
	off += nbytes + 16
	centroidsOff := off
	off += dim * 256 * 4
	normsOff := off
	off += rows + 16
	scaleOff := off
	off += 256*4 + 1 + 16
	outputOff := off
	if outputOff+nlabels*dim*4 > len(blob) {
		return nil, fmt.Errorf("truncated fastText output matrix")
	}

	var centroids [8][256][2]float32
	for sub := 0; sub < 8; sub++ {
		for k := 0; k < 256; k++ {
			base := centroidsOff + ((sub*256+k)*2)*4
			centroids[sub][k][0] = math.Float32frombits(binary.LittleEndian.Uint32(blob[base : base+4]))
			centroids[sub][k][1] = math.Float32frombits(binary.LittleEndian.Uint32(blob[base+4 : base+8]))
		}
	}

	var normScales [256]float32
	for k := 0; k < 256; k++ {
		base := scaleOff + k*4
		normScales[k] = math.Float32frombits(binary.LittleEndian.Uint32(blob[base : base+4]))
	}

	embeddings := make([]float32, rows*dim)
	for r := 0; r < rows; r++ {
		scale := normScales[blob[normsOff+r]]
		rowOut := embeddings[r*dim : (r+1)*dim]
		codeBase := codesOff + r*8
		for sub := 0; sub < 8; sub++ {
			c := centroids[sub][blob[codeBase+sub]]
			rowOut[sub*2] = c[0] * scale
			rowOut[sub*2+1] = c[1] * scale
		}
	}

	output := make([]float32, nlabels*dim)
	for i := 0; i < nlabels*dim; i++ {
		base := outputOff + i*4
		output[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[base : base+4]))
	}

	tree := make([][2]int, nlabels-1)
	leaf, node := nlabels-1, nlabels
	for i := 0; i < nlabels-1; i++ {
		var pair [2]int
		for j := 0; j < 2; j++ {
			if leaf >= 0 && (node >= len(counts) || counts[leaf] < counts[node]) {
				pair[j] = leaf
				leaf--
			} else {
				pair[j] = node
				node++
			}
		}
		tree[i] = pair
		counts = append(counts, counts[pair[0]]+counts[pair[1]])
	}

	return &cohereLanguageClassifier{
		vocab:      vocab,
		labels:     labels,
		buckets:    buckets,
		embeddings: embeddings,
		dim:        dim,
		output:     output,
		tree:       tree,
	}, nil
}

func (c *cohereLanguageClassifier) appendFeatures(ids []int32, token string) []int32 {
	if idx, ok := c.vocab[token]; ok {
		ids = append(ids, idx)
	}
	if token == "</s>" {
		return ids
	}
	marked := []rune("<" + token + ">")
	var buf [16]byte
	for i := 0; i < len(marked); i++ {
		maxN := len(marked) - i
		if maxN > 4 {
			maxN = 4
		}
		for n := 2; n <= maxN; n++ {
			out := buf[:0]
			for j := i; j < i+n; j++ {
				out = utf8.AppendRune(out, marked[j])
			}
			h := int32(fastTextFNV1a(out) % cohereLanguageBuckets)
			if idx, ok := c.buckets[h]; ok {
				ids = append(ids, idx)
			}
		}
	}
	return ids
}

func (c *cohereLanguageClassifier) label(words []string) string {
	var ids []int32
	for _, w := range words {
		ids = c.appendFeatures(ids, w)
	}
	ids = c.appendFeatures(ids, "</s>")
	if len(ids) == 0 {
		return ""
	}
	var hidden [16]float64
	for _, id := range ids {
		base := int(id) * c.dim
		for d := 0; d < c.dim; d++ {
			hidden[d] += float64(c.embeddings[base+d])
		}
	}
	inv := float64(len(ids))
	for d := 0; d < c.dim; d++ {
		hidden[d] /= inv
	}

	n := len(c.labels)
	node := 2*n - 2
	probability := 1.0
	for node >= n {
		rowBase := (node - n) * c.dim
		var logit float64
		for d := 0; d < c.dim; d++ {
			logit += float64(c.output[rowBase+d]) * hidden[d]
		}
		probability /= 1.0 + math.Exp(-math.Abs(logit))
		if probability < cohereLanguageThreshold {
			return ""
		}
		branch := 0
		if logit >= 0 {
			branch = 1
		}
		node = c.tree[node-n][branch]
	}
	return c.labels[node]
}

var (
	defaultLangOnce  sync.Once
	defaultLangModel *cohereLanguageClassifier
)

func defaultCohereLanguageClassifier() *cohereLanguageClassifier {
	// Optional override path for tests verifying missing/corrupt degradation.
	if override := os.Getenv("CASSINI_COHERE_LID_PATH"); override != "" {
		raw, err := os.ReadFile(override)
		if err != nil {
			return nil
		}
		model, err := newCohereLanguageClassifierFromBytes(raw)
		if err != nil {
			return nil
		}
		return model
	}
	defaultLangOnce.Do(func() {
		model, err := newCohereLanguageClassifierFromBytes(embeddedLid176FTZ)
		if err == nil {
			defaultLangModel = model
		}
	})
	return defaultLangModel
}

// cohereLanguageScorer scores one 32-token (or >= 4 remainder) block and
// returns the confident language code or "" on abstention.
type cohereLanguageScorer interface {
	label(words []string) string
}

// CohereLanguageEvidence scores disjoint 32-token blocks per track (plus a
// final remainder of >= 4 tokens) and emits the sole confident label or "und".
type CohereLanguageEvidence struct {
	model   cohereLanguageScorer
	pending map[int][]string
	labels  map[string]struct{}
}

// NewCohereLanguageEvidence creates a language evidence accumulator using the
// bundled hash-pinned lid.176.ftz classifier. If the asset is missing or
// corrupt, Finish degrades gracefully to "und".
func NewCohereLanguageEvidence() *CohereLanguageEvidence {
	var scorer cohereLanguageScorer
	if m := defaultCohereLanguageClassifier(); m != nil {
		scorer = m
	}
	return newCohereLanguageEvidenceWithScorer(scorer)
}

func newCohereLanguageEvidenceWithScorer(scorer cohereLanguageScorer) *CohereLanguageEvidence {
	return &CohereLanguageEvidence{
		model:   scorer,
		pending: make(map[int][]string),
		labels:  make(map[string]struct{}),
	}
}

func (e *CohereLanguageEvidence) vote(block []string) {
	if len(block) < cohereLanguageMinTokens || len(e.labels) >= 2 || e.model == nil {
		return
	}
	if code := e.model.label(block); code != "" {
		e.labels[code] = struct{}{}
	}
}

// Add appends emitted words for a track and votes on complete 32-token blocks.
func (e *CohereLanguageEvidence) Add(track int, words []Word) {
	if len(e.labels) >= 2 {
		return
	}
	block := e.pending[track]
	for _, w := range words {
		for _, tok := range strings.Fields(w.Text) {
			if utf8.RuneCountInString(tok) > cohereLanguageMaxRunes || strings.HasPrefix(tok, "__label__") || tok == "</s>" {
				continue
			}
			block = append(block, tok)
			if len(block) == cohereLanguageBlockSize {
				e.vote(block)
				block = block[:0]
			}
		}
	}
	e.pending[track] = block
}

// AddTexts is a convenience helper for policy tests passing raw track strings.
func (e *CohereLanguageEvidence) AddTexts(track int, text string) {
	e.Add(track, []Word{{Text: text}})
}

// Finish flushes per-track remainders (>= 4 tokens) and returns the sole
// confident label, or "und" on disagreement, abstention, or unavailable model.
func (e *CohereLanguageEvidence) Finish() string {
	for _, block := range e.pending {
		e.vote(block)
	}
	if len(e.labels) == 1 {
		for code := range e.labels {
			return code
		}
	}
	return "und"
}
