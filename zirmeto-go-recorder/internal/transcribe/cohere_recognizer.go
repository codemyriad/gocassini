package transcribe

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
)

// CohereBackend is the SpeechRecognizer backend id for Cohere Transcribe 2 Nano.
const CohereBackend = "cohere"

func cohereStyle(style string) string {
	if style == "verbatim" {
		return style
	}
	return "clean"
}

// CohereRawCacheKey binds a raw decode to its model, runtime, PCM and style.
type CohereRawCacheKey struct {
	TranscriptStyle string
	ModelIdentity   string
	RuntimeIdentity string
	PCMSHA256       string
	SampleCount     int
}

// Runtime identity namespaces the D127 segment key separately.
func (key CohereRawCacheKey) segmentKey() string {
	preimage := fmt.Sprintf("zirmeto.recognition-cache.v2\n%s\n%s\n%d\n%s", key.ModelIdentity, key.PCMSHA256, key.SampleCount, key.TranscriptStyle)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(preimage)))
}

// CohereRawCache optionally caches pure raw ASR hypotheses (never placed or
// accepted words). A hit replaces only TranscribeRaw; placement, presence
// filtering, acceptance, and fallback always run fresh.
type CohereRawCache interface {
	Get(key CohereRawCacheKey) (RawCohereResult, bool)
	Put(key CohereRawCacheKey, res RawCohereResult)
}

// MemoryCohereRawCache is a concurrency-safe in-memory CohereRawCache.
type MemoryCohereRawCache struct {
	mu      sync.RWMutex
	entries map[[2]string]RawCohereResult
}

// NewMemoryCohereRawCache creates an empty in-memory raw cache.
func NewMemoryCohereRawCache() *MemoryCohereRawCache {
	return &MemoryCohereRawCache{entries: make(map[[2]string]RawCohereResult)}
}

func (c *MemoryCohereRawCache) Get(key CohereRawCacheKey) (RawCohereResult, bool) {
	if key.TranscriptStyle != cohereStyle(key.TranscriptStyle) {
		return RawCohereResult{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.entries[[2]string{key.RuntimeIdentity, key.segmentKey()}]
	return v, ok
}

func (c *MemoryCohereRawCache) Put(key CohereRawCacheKey, res RawCohereResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[[2]string{key.RuntimeIdentity, key.segmentKey()}] = res
}

// FileCohereRawCache persists raw cache entries as JSON lines on disk.
// Corrupt or stale lines are ignored so cold output stays authoritative.
type FileCohereRawCache struct {
	path string
	mem  *MemoryCohereRawCache
}

type fileRawCacheRecord struct {
	TranscriptStyle string          `json:"transcriptStyle"`
	ModelIdentity   string          `json:"modelIdentity"`
	RuntimeIdentity string          `json:"runtimeIdentity"`
	PCMSHA256       string          `json:"pcmSha256"`
	SampleCount     int             `json:"sampleCount"`
	Result          RawCohereResult `json:"result"`
}

// OpenFileCohereRawCache loads valid entries from path; missing or corrupt
// files degrade to an empty cache rather than failing transcription.
func OpenFileCohereRawCache(path string) *FileCohereRawCache {
	c := &FileCohereRawCache{path: path, mem: NewMemoryCohereRawCache()}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec fileRawCacheRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.TranscriptStyle != cohereStyle(rec.TranscriptStyle) || rec.ModelIdentity == "" || rec.RuntimeIdentity == "" || rec.PCMSHA256 == "" || rec.SampleCount <= 0 {
			continue
		}
		c.mem.Put(CohereRawCacheKey{
			TranscriptStyle: rec.TranscriptStyle,
			ModelIdentity:   rec.ModelIdentity,
			RuntimeIdentity: rec.RuntimeIdentity,
			PCMSHA256:       rec.PCMSHA256,
			SampleCount:     rec.SampleCount,
		}, rec.Result)
	}
	return c
}

func (c *FileCohereRawCache) Get(key CohereRawCacheKey) (RawCohereResult, bool) {
	return c.mem.Get(key)
}

func (c *FileCohereRawCache) Put(key CohereRawCacheKey, res RawCohereResult) {
	c.mem.Put(key, res)
	if c.path == "" {
		return
	}
	b, err := json.Marshal(fileRawCacheRecord{
		TranscriptStyle: key.TranscriptStyle,
		ModelIdentity:   key.ModelIdentity,
		RuntimeIdentity: key.RuntimeIdentity,
		PCMSHA256:       key.PCMSHA256,
		SampleCount:     key.SampleCount,
		Result:          res,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(c.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// pcmFloat32SHA256 hashes canonical little-endian float32 PCM samples.
func pcmFloat32SHA256(samples []float32) string {
	h := sha256.New()
	var buf [4]byte
	for _, s := range samples {
		binary.LittleEndian.PutUint32(buf[:], math.Float32bits(s))
		_, _ = h.Write(buf[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CohereTrackResult holds the selected spans, placed words, and diagnostics
// for one track transcribed under a Cohere final profile.
type CohereTrackResult struct {
	Profile       string
	SelectedSpans []SpeechSpan
	Words         []Word
	JoinedCount   int
	RejectedCount int
	CacheHits     int
	RawDecodes    int
}

// CohereRecognizer implements the approved Cohere final transcription profiles
// (cohere-vad-final-v1 default, cohere-final-v1 selectable) and satisfies
// SpeechRecognizer for the server transcription pipeline.
type CohereRecognizer struct {
	engine   CohereEngine
	detector cohereVADDetector
	profile  string
	style    string
	cache    CohereRawCache

	mu       sync.Mutex
	evidence *CohereLanguageEvidence
	trackSeq int
}

// NewCohereRecognizer constructs a CohereRecognizer backed by the pinned
// Silero VAD v6.3 detector and transcribe.cpp 0.6.0 engine.
func NewCohereRecognizer(paths ModelPaths, vadModelPath, device string, numThreads int, profile, style string) (*CohereRecognizer, error) {
	resolvedProfile, err := NormalizeCohereProfile(profile)
	if err != nil {
		return nil, err
	}
	detector, err := NewSileroSpeechDetector(vadModelPath)
	if err != nil {
		return nil, err
	}
	engine, err := NewTranscribeCppEngine(paths.ModelFile, "", device, numThreads)
	if err != nil {
		detector.Close()
		return nil, err
	}
	return &CohereRecognizer{
		engine:   engine,
		detector: detector,
		profile:  resolvedProfile,
		style:    cohereStyle(style),
		evidence: NewCohereLanguageEvidence(),
	}, nil
}

// NewCohereRecognizerWithDeps constructs a CohereRecognizer with injected
// detector, engine, and optional raw cache (used by parity and policy tests).
func NewCohereRecognizerWithDeps(detector cohereVADDetector, engine CohereEngine, profile, style string, cache CohereRawCache) (*CohereRecognizer, error) {
	resolvedProfile, err := NormalizeCohereProfile(profile)
	if err != nil {
		return nil, err
	}
	return &CohereRecognizer{
		engine:   engine,
		detector: detector,
		profile:  resolvedProfile,
		style:    cohereStyle(style),
		cache:    cache,
		evidence: NewCohereLanguageEvidence(),
	}, nil
}

// Profile returns the resolved Cohere final profile identifier.
func (r *CohereRecognizer) Profile() string {
	return r.profile
}

// SetRawCache attaches an optional raw cache.
func (r *CohereRecognizer) SetRawCache(cache CohereRawCache) {
	r.cache = cache
}

// FinalLanguage returns the offline text language label computed over all
// emitted words across tracks, or "und" on abstention/disagreement.
func (r *CohereRecognizer) FinalLanguage() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.evidence == nil {
		return "und"
	}
	return r.evidence.Finish()
}

// Close releases native VAD and transcribe.cpp resources.
func (r *CohereRecognizer) Close() {
	if r.detector != nil {
		r.detector.Close()
	}
	if r.engine != nil {
		r.engine.Close()
	}
}

func (r *CohereRecognizer) decodeRaw(slice []float32, res *CohereTrackResult) (RawCohereResult, error) {
	if r.cache != nil {
		key := CohereRawCacheKey{
			TranscriptStyle: r.style,
			ModelIdentity:   r.engine.ModelIdentity(),
			RuntimeIdentity: r.engine.RuntimeIdentity(),
			PCMSHA256:       pcmFloat32SHA256(slice),
			SampleCount:     len(slice),
		}
		if hit, ok := r.cache.Get(key); ok {
			res.CacheHits++
			return hit, nil
		}
		raw, err := r.engine.TranscribeRaw(slice, r.style)
		if err != nil {
			return RawCohereResult{}, err
		}
		res.RawDecodes++
		r.cache.Put(key, raw)
		return raw, nil
	}
	raw, err := r.engine.TranscribeRaw(slice, r.style)
	if err != nil {
		return RawCohereResult{}, err
	}
	res.RawDecodes++
	return raw, nil
}

// TranscribeTrack transcribes one track's canonical 16 kHz mono float32 PCM.
func (r *CohereRecognizer) TranscribeTrack(samples []float32, meta CohereTrackMeta, useVAD bool) (CohereTrackResult, error) {
	out := CohereTrackResult{Profile: r.profile}
	if len(samples) == 0 {
		return out, nil
	}

	var spans []SpeechSpan
	var err error
	if useVAD {
		spans, err = DetectCohereSpans(r.detector, samples)
		if err != nil {
			return out, err
		}
	} else {
		spans = []SpeechSpan{{StartSample: 0, EndSample: int64(len(samples)), Reason: "flush"}}
	}
	if len(spans) == 0 {
		return out, nil
	}

	var groups [][]SpeechSpan
	if r.profile == CohereProfileContextFinal && useVAD {
		groups, err = GroupCohereSpans(spans, meta)
		if err != nil {
			return out, err
		}
	} else {
		groups = make([][]SpeechSpan, len(spans))
		for i, sp := range spans {
			groups[i] = []SpeechSpan{sp}
		}
	}

	origin, err := PlacedFrame(meta.OffsetMS, CohereSampleRate)
	if err != nil {
		return out, err
	}
	mask, err := NewOwnershipFrameMask(meta.OwnershipWindows, CohereSampleRate, float64(origin)/16.0)
	if err != nil {
		return out, err
	}

	placeSpan := func(sp SpeechSpan) ([]Word, error) {
		start := sp.StartSample
		end := sp.EndSample
		if start < 0 {
			start = 0
		}
		if end > int64(len(samples)) {
			end = int64(len(samples))
		}
		if end <= start {
			return nil, nil
		}
		slice := samples[start:end]
		raw, err := r.decodeRaw(slice, &out)
		if err != nil {
			return nil, err
		}
		placed, err := PlaceCohereWords(raw.Words, sp, int64(len(slice)), meta.OffsetMS, meta.AudioEndMS)
		if err != nil {
			return nil, err
		}
		return FilterPresentAndOwnedWords(placed, meta.Presence, mask, meta.OffsetMS)
	}

	for _, parts := range groups {
		if len(parts) == 1 {
			words, err := placeSpan(parts[0])
			if err != nil {
				return out, err
			}
			out.SelectedSpans = append(out.SelectedSpans, parts[0])
			out.Words = append(out.Words, words...)
			continue
		}

		// Joined candidate: decode once, then place, filter, and check acceptance.
		joinedSpan := SpeechSpan{
			StartSample: parts[0].StartSample,
			EndSample:   parts[len(parts)-1].EndSample,
			Reason:      CohereContextReason,
		}
		candidateWords, err := placeSpan(joinedSpan)
		if err != nil {
			return out, err
		}
		accepted, err := AcceptCohereCandidate(candidateWords, parts, meta.OffsetMS)
		if err != nil {
			return out, err
		}
		if accepted {
			out.JoinedCount++
			out.SelectedSpans = append(out.SelectedSpans, joinedSpan)
			out.Words = append(out.Words, candidateWords...)
			continue
		}

		// Rejected: decode only the original component spans; never publish both.
		out.RejectedCount++
		for _, orig := range parts {
			words, err := placeSpan(orig)
			if err != nil {
				return out, err
			}
			out.SelectedSpans = append(out.SelectedSpans, orig)
			out.Words = append(out.Words, words...)
		}
	}

	// Accumulate emitted words into offline text language evidence.
	r.mu.Lock()
	trackID := r.trackSeq
	r.trackSeq++
	if r.evidence != nil {
		r.evidence.Add(trackID, out.Words)
	}
	r.mu.Unlock()

	return out, nil
}

// Transcribe implements SpeechRecognizer for canonical 16 kHz mono float32 PCM.
func (r *CohereRecognizer) Transcribe(samples []float32, sampleRate int, useVAD bool) ([]Word, error) {
	if sampleRate != CohereSampleRate {
		return nil, fmt.Errorf("Cohere requires %d Hz PCM, got %d Hz", CohereSampleRate, sampleRate)
	}
	res, err := r.TranscribeTrack(samples, CohereTrackMeta{}, useVAD)
	if err != nil {
		return nil, err
	}
	return res.Words, nil
}

var _ SpeechRecognizer = (*CohereRecognizer)(nil)

// cohereProfileFromEnv returns the configured Cohere final profile from
// CASSINI_COHERE_FINAL_PROFILE (defaulting to cohere-vad-final-v1).
func cohereProfileFromEnv() (string, error) {
	return NormalizeCohereProfile(strings.TrimSpace(os.Getenv("CASSINI_COHERE_FINAL_PROFILE")))
}

func init() {
	RegisterRecognizerBackend(CohereBackend, func(paths ModelPaths, vadModelPath, provider string, numThreads int, decoder *DecoderConfig) (SpeechRecognizer, error) {
		profile := ""
		if decoder != nil && decoder.RecognitionProfile != "" {
			profile = decoder.RecognitionProfile
		} else {
			var err error
			profile, err = cohereProfileFromEnv()
			if err != nil {
				return nil, err
			}
		}
		style := ""
		if decoder != nil {
			style = decoder.TranscriptStyle
		}
		return NewCohereRecognizer(paths, vadModelPath, provider, numThreads, profile, style)
	})
}
