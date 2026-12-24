package transcribe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"zirmeto-nc/internal/modelstore"
	"zirmeto-nc/internal/portable"
)

const (
	pinnedCoherePolicySHA256       = "ea6f312089f3058438aa37012f0e553335096efa476d788dfb693c38188968c5"
	pinnedCohereItalianWAVSHA256   = "6575c10f6d9525512c1baee698ccd34e025deb22467b62067dfe754e69870b2e"
	pinnedCohereItalianFinalSHA256 = "d1f3dece0dfe95bd746cbea175da1572d2a5159954f7e60b85a0618a1d257c91"
)

type policyFixture struct {
	Profile string `json:"profile"`
	Groups  []struct {
		Name             string        `json:"name"`
		Spans            [][2]int64    `json:"spans"`
		Presence         [][2]int64    `json:"presence"`
		OffsetMS         float64       `json:"offsetMs"`
		OwnershipWindows [][2]*float64 `json:"ownershipWindows"`
		MultiFile        bool          `json:"multiFile"`
		Lengths          []int         `json:"lengths"`
	} `json:"groups"`
	Candidate struct {
		Spans    [][2]int64 `json:"spans"`
		OffsetMS float64    `json:"offsetMs"`
		Cases    []struct {
			Name   string  `json:"name"`
			Words  [][]any `json:"words"`
			Accept bool    `json:"accept"`
		} `json:"cases"`
	} `json:"candidate"`
	Language []struct {
		Tracks []string `json:"tracks"`
		Label  string   `json:"label"`
	} `json:"language"`
}

func TestCohereFinalPolicyVectors(t *testing.T) {
	fixtureDir := filepath.Join("testdata", "transcription-parity", "cohere-final-v1")
	policyPath := filepath.Join(fixtureDir, "policy.json")
	raw, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatalf("read policy.json: %v", err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != pinnedCoherePolicySHA256 {
		t.Fatalf("policy.json SHA-256 = %s, want %s", got, pinnedCoherePolicySHA256)
	}

	var fx policyFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal policy.json: %v", err)
	}
	if fx.Profile != CohereProfileContextFinal {
		t.Fatalf("fixture profile = %q, want %q", fx.Profile, CohereProfileContextFinal)
	}

	// 1. Grouping policy vectors.
	for _, tc := range fx.Groups {
		t.Run("group/"+tc.Name, func(t *testing.T) {
			spans := make([]SpeechSpan, len(tc.Spans))
			for i, s := range tc.Spans {
				spans[i] = SpeechSpan{StartSample: s[0], EndSample: s[1]}
			}
			meta := CohereTrackMeta{
				MultiFile: tc.MultiFile,
				OffsetMS:  tc.OffsetMS,
			}
			if tc.Presence != nil {
				meta.Presence = make([]SampleRange, len(tc.Presence))
				for i, p := range tc.Presence {
					meta.Presence[i] = SampleRange{Start: p[0], End: p[1]}
				}
			}
			if tc.OwnershipWindows != nil {
				meta.OwnershipWindows = make([]OwnershipWindow, len(tc.OwnershipWindows))
				for i, w := range tc.OwnershipWindows {
					if w[0] == nil {
						t.Fatalf("nil ownership window start")
					}
					meta.OwnershipWindows[i] = OwnershipWindow{StartMS: *w[0], EndMS: w[1]}
				}
			}
			groups, err := GroupCohereSpans(spans, meta)
			if err != nil {
				t.Fatalf("GroupCohereSpans: %v", err)
			}
			gotLengths := make([]int, len(groups))
			for i, g := range groups {
				gotLengths[i] = len(g)
			}
			if !reflect.DeepEqual(gotLengths, tc.Lengths) {
				t.Fatalf("lengths = %v, want %v", gotLengths, tc.Lengths)
			}
		})
	}

	// 2. Candidate acceptance policy vectors.
	candSpans := make([]SpeechSpan, len(fx.Candidate.Spans))
	for i, s := range fx.Candidate.Spans {
		candSpans[i] = SpeechSpan{StartSample: s[0], EndSample: s[1]}
	}
	for _, tc := range fx.Candidate.Cases {
		t.Run("candidate/"+tc.Name, func(t *testing.T) {
			words := make([]Word, len(tc.Words))
			for i, w := range tc.Words {
				words[i] = Word{
					StartMS: int64(w[0].(float64)),
					EndMS:   int64(w[1].(float64)),
					Text:    w[2].(string),
				}
			}
			got, err := AcceptCohereCandidate(words, candSpans, fx.Candidate.OffsetMS)
			if err != nil {
				t.Fatalf("AcceptCohereCandidate: %v", err)
			}
			if got != tc.Accept {
				t.Fatalf("accept = %v, want %v", got, tc.Accept)
			}
		})
	}

	// 2b. Additional density and periodic-run checks (periods 1..4).
	t.Run("candidate/density-and-periodic-runs", func(t *testing.T) {
		parts := []SpeechSpan{{StartSample: 0, EndSample: 32000}, {StartSample: 32000, EndSample: 64000}} // 4s total, max 32 words
		// 33 words in 4s -> > 8 words/s -> reject.
		dense := make([]Word, 33)
		for i := range dense {
			dense[i] = Word{StartMS: int64(i * 100), EndMS: int64(i*100 + 50), Text: fmt.Sprintf("w%d", i)}
		}
		if ok, _ := AcceptCohereCandidate(dense, parts, 0); ok {
			t.Fatal("expected density > 8 words/s to be rejected")
		}
		if ok, _ := AcceptCohereCandidate(dense[:32], parts, 0); !ok {
			t.Fatal("expected density == 8 words/s to be accepted")
		}

		// Period p in 1..4: max(8, 4*p) rejected, max(8, 4*p)-1 accepted.
		longParts := []SpeechSpan{{StartSample: 0, EndSample: 160000}, {StartSample: 160000, EndSample: 320000}}
		for p := 1; p <= 4; p++ {
			limit := 4 * p
			if limit < 8 {
				limit = 8
			}
			buildPeriodic := func(n int) []Word {
				out := make([]Word, n)
				for i := 0; i < n; i++ {
					out[i] = Word{StartMS: int64(i * 200), EndMS: int64(i*200 + 100), Text: fmt.Sprintf("tok%d", i%p)}
				}
				return out
			}
			if ok, _ := AcceptCohereCandidate(buildPeriodic(limit), longParts, 0); ok {
				t.Fatalf("period %d run of %d should be rejected", p, limit)
			}
			if ok, _ := AcceptCohereCandidate(buildPeriodic(limit-1), longParts, 0); !ok {
				t.Fatalf("period %d run of %d should be accepted", p, limit-1)
			}
		}

		// Case/punctuation sensitivity: "no" vs "No" breaks period-1 run.
		mixedCase := make([]Word, 8)
		for i := range mixedCase {
			txt := "no"
			if i == 4 {
				txt = "No"
			}
			mixedCase[i] = Word{StartMS: int64(i * 200), EndMS: int64(i*200 + 100), Text: txt}
		}
		if ok, _ := AcceptCohereCandidate(mixedCase, longParts, 0); !ok {
			t.Fatal("case difference should break exact periodic run")
		}
	})

	// 3. Offline text language policy vectors.
	for i, tc := range fx.Language {
		t.Run(fmt.Sprintf("language/%d_%s", i, tc.Label), func(t *testing.T) {
			ev := NewCohereLanguageEvidence()
			for trackIdx, txt := range tc.Tracks {
				ev.AddTexts(trackIdx, txt)
			}
			if got := ev.Finish(); got != tc.Label {
				t.Fatalf("language = %q, want %q", got, tc.Label)
			}
		})
	}

	// 3b. Missing/corrupt language asset degrades to "und" without discarding words.
	t.Run("language/corrupt-asset-degrades-to-und", func(t *testing.T) {
		corrupt := filepath.Join(t.TempDir(), "corrupt.ftz")
		if err := os.WriteFile(corrupt, []byte("not a fasttext model"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CASSINI_COHERE_LID_PATH", corrupt)
		ev := NewCohereLanguageEvidence()
		ev.AddTexts(0, "Buongiorno a tutti oggi parliamo della nostra prossima riunione")
		if got := ev.Finish(); got != "und" {
			t.Fatalf("corrupt lid.176.ftz language = %q, want und", got)
		}
	})
}

type fakeVADDetector struct {
	probs []float32
	idx   int
}

func (f *fakeVADDetector) Probability(_ []float32) (float32, error) {
	if f.idx >= len(f.probs) {
		return 0, nil
	}
	p := f.probs[f.idx]
	f.idx++
	return p, nil
}
func (f *fakeVADDetector) Reset() { f.idx = 0 }
func (f *fakeVADDetector) Close() {}

type fakeCohereEngine struct {
	fn    func(samples []float32) RawCohereResult
	calls int
}

func (f *fakeCohereEngine) TranscribeRaw(samples []float32, style string) (RawCohereResult, error) {
	f.calls++
	return f.fn(samples), nil
}
func (f *fakeCohereEngine) ModelIdentity() string   { return "cohere-test@sha" }
func (f *fakeCohereEngine) RuntimeIdentity() string { return "transcribe-test@sha" }
func (f *fakeCohereEngine) Close()                  {}

func TestCohereFinalCacheIndependenceAndRejection(t *testing.T) {
	// Build a 4-second track with two speech bursts separated by a 0.8s gap (<= 1.5s):
	// frames 0..19 voiced (0..10240), frames 20..44 silent (25 frames = 12800 >= 9600 -> silence cut),
	// frames 45..64 voiced, frames 65..90 silent -> second span.
	probs := make([]float32, 100)
	for i := 2; i < 20; i++ {
		probs[i] = 0.9
	}
	for i := 50; i < 70; i++ {
		probs[i] = 0.9
	}
	samples := make([]float32, len(probs)*cohereVADFrameSize)
	for i := range samples {
		samples[i] = float32(i%97) * 0.001
	}

	// Verify we get 2 original spans that are eligible to join.
	origSpans, err := DetectCohereSpans(&fakeVADDetector{probs: probs}, samples)
	if err != nil {
		t.Fatalf("DetectCohereSpans: %v", err)
	}
	if len(origSpans) != 2 {
		t.Fatalf("expected 2 VAD spans, got %d: %+v", len(origSpans), origSpans)
	}
	joinedLen := int(origSpans[1].EndSample - origSpans[0].StartSample)
	span0Len := int(origSpans[0].EndSample - origSpans[0].StartSample)

	// Case A: Forced rejection on joined candidate (word midpoint in newly covered gap).
	// Must fall back to original component spans and NEVER publish both hypotheses.
	gapMidMS := ((origSpans[0].EndSample+origSpans[1].StartSample)/2 - origSpans[0].StartSample) * 1000 / CohereSampleRate
	makeEngine := func() *fakeCohereEngine {
		return &fakeCohereEngine{
			fn: func(s []float32) RawCohereResult {
				switch len(s) {
				case joinedLen:
					return RawCohereResult{
						Text: "BAD_GAP_HALLUCINATION",
						Words: []RawCohereWord{
							{StartMS: gapMidMS - 20, EndMS: gapMidMS + 20, Text: "BAD_GAP_HALLUCINATION"},
						},
					}
				case span0Len:
					return RawCohereResult{
						Text: "Buongiorno a tutti",
						Words: []RawCohereWord{
							{StartMS: 50, EndMS: 200, Text: "Buongiorno"},
							{StartMS: 200, EndMS: 260, Text: "a"},
							{StartMS: 260, EndMS: 450, Text: "tutti."},
						},
					}
				default:
					return RawCohereResult{
						Text: "Oggi parliamo della riunione.",
						Words: []RawCohereWord{
							{StartMS: 50, EndMS: 200, Text: "Oggi"},
							{StartMS: 200, EndMS: 350, Text: "parliamo"},
							{StartMS: 350, EndMS: 500, Text: "della"},
							{StartMS: 500, EndMS: 700, Text: "riunione."},
						},
					}
				}
			},
		}
	}

	runWithCache := func(cache CohereRawCache) (CohereTrackResult, string, int) {
		eng := makeEngine()
		rec, err := NewCohereRecognizerWithDeps(&fakeVADDetector{probs: probs}, eng, CohereProfileContextFinal, "verbatim", cache)
		if err != nil {
			t.Fatalf("NewCohereRecognizerWithDeps: %v", err)
		}
		res, err := rec.TranscribeTrack(samples, CohereTrackMeta{}, true)
		if err != nil {
			t.Fatalf("TranscribeTrack: %v", err)
		}
		return res, rec.FinalLanguage(), eng.calls
	}

	coldRes, coldLang, coldCalls := runWithCache(nil)
	if coldRes.RejectedCount != 1 || len(coldRes.SelectedSpans) != 2 {
		t.Fatalf("expected 1 rejection and 2 fallback spans, got rejected=%d spans=%d", coldRes.RejectedCount, len(coldRes.SelectedSpans))
	}
	if coldCalls != 3 {
		t.Fatalf("expected 3 cold decodes (1 rejected joined + 2 fallback), got %d", coldCalls)
	}
	for _, w := range coldRes.Words {
		if w.Text == "BAD_GAP_HALLUCINATION" {
			t.Fatal("rejected candidate leaked into published words")
		}
	}
	if coldLang != "it" {
		t.Fatalf("cold language = %q, want it", coldLang)
	}

	// Empty cache -> populates cache, identical output.
	cachePath := filepath.Join(t.TempDir(), "raw-cache.jsonl")
	emptyCache := OpenFileCohereRawCache(cachePath)
	emptyRes, emptyLang, _ := runWithCache(emptyCache)
	if !reflect.DeepEqual(emptyRes.Words, coldRes.Words) || emptyLang != coldLang {
		t.Fatalf("empty cache diverged from cold: %+v (%s) vs %+v (%s)", emptyRes.Words, emptyLang, coldRes.Words, coldLang)
	}

	// Warm cache -> 0 new engine calls, identical output.
	warmCache := OpenFileCohereRawCache(cachePath)
	warmRes, warmLang, warmCalls := runWithCache(warmCache)
	if warmCalls != 0 {
		t.Fatalf("warm cache should make 0 engine calls, got %d", warmCalls)
	}
	if !reflect.DeepEqual(warmRes.Words, coldRes.Words) || warmLang != coldLang {
		t.Fatalf("warm cache diverged from cold")
	}

	// Partial cache (only span0 cached) -> identical output.
	partialCache := NewMemoryCohereRawCache()
	span0Slice := samples[origSpans[0].StartSample:origSpans[0].EndSample]
	partialCache.Put(CohereRawCacheKey{
		TranscriptStyle: "verbatim",
		ModelIdentity:   "cohere-test@sha",
		RuntimeIdentity: "transcribe-test@sha",
		PCMSHA256:       pcmFloat32SHA256(span0Slice),
		SampleCount:     len(span0Slice),
	}, makeEngine().fn(span0Slice))
	partialRes, partialLang, partialCalls := runWithCache(partialCache)
	if partialCalls != 2 {
		t.Fatalf("partial cache should make 2 engine calls, got %d", partialCalls)
	}
	if !reflect.DeepEqual(partialRes.Words, coldRes.Words) || partialLang != coldLang {
		t.Fatalf("partial cache diverged from cold")
	}

	// Corrupt + stale cache (invalid JSON + wrong model identity) -> identical output.
	corruptPath := filepath.Join(t.TempDir(), "corrupt-cache.jsonl")
	staleContent := strings.Join([]string{
		"{broken json",
		`{"modelIdentity":"wrong-model@sha","runtimeIdentity":"transcribe-test@sha","pcmSha256":"` + pcmFloat32SHA256(span0Slice) + `","sampleCount":` + fmt.Sprintf("%d", len(span0Slice)) + `,"result":{"text":"STALE","words":[{"StartMS":0,"EndMS":100,"Text":"STALE"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(corruptPath, []byte(staleContent), 0o600); err != nil {
		t.Fatal(err)
	}
	staleRes, staleLang, staleCalls := runWithCache(OpenFileCohereRawCache(corruptPath))
	if staleCalls != 3 {
		t.Fatalf("stale/corrupt cache should miss all 3 decodes, got %d", staleCalls)
	}
	if !reflect.DeepEqual(staleRes.Words, coldRes.Words) || staleLang != coldLang {
		t.Fatalf("stale/corrupt cache diverged from cold")
	}
}

func TestCohereFinalWeightAndVADHashVerification(t *testing.T) {
	badFile := filepath.Join(t.TempDir(), "fake.gguf")
	if err := os.WriteFile(badFile, []byte("not real weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTranscribeCppEngine(badFile, "/nonexistent/libtranscribe.so", "cpu", 1); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("expected weight hash mismatch error, got %v", err)
	}
	if _, err := NewSileroSpeechDetector(badFile); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("expected Silero VAD hash mismatch error, got %v", err)
	}
}

func TestCohereFinalProfileValidationAndManifestPersistence(t *testing.T) {
	if p, err := NormalizeCohereProfile(""); err != nil || p != CohereProfileVADFinal {
		t.Fatalf("empty profile = (%q, %v), want (%q, nil)", p, err, CohereProfileVADFinal)
	}
	if p, err := NormalizeCohereProfile(CohereProfileContextFinal); err != nil || p != CohereProfileContextFinal {
		t.Fatalf("context profile = (%q, %v), want (%q, nil)", p, err, CohereProfileContextFinal)
	}
	if p, err := NormalizeCohereProfile("unknown-profile-v9"); err != nil || p != CohereProfileVADFinal {
		t.Fatalf("unknown profile = (%q, %v), want (%q, nil)", p, err, CohereProfileVADFinal)
	}

	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	if err := WriteManifest(manifestPath, ManifestInput{
		SrcBasename: "test.mkv",
		STTBackend:  CohereBackend,
		STTModelID:  ModelCohereNanoQ4KM,
		STTDevice:   "cpu",
		STTLanguage: "it",
		RecordingDetails: &portable.RecordingDetails{
			WritingDown: &portable.WritingDownDetails{
				RecognitionProfile: CohereProfileContextFinal,
			},
		},
	}); err != nil {
		t.Fatalf("WriteManifest: %v", err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	rd, ok := doc["recordingDetails"].(map[string]any)
	if !ok {
		t.Fatalf("missing recordingDetails in manifest: %s", raw)
	}
	wd, ok := rd["writingDown"].(map[string]any)
	if !ok || wd["recognitionProfile"] != CohereProfileContextFinal {
		t.Fatalf("unexpected recordingDetails.writingDown: %+v", rd)
	}
}

func readPCM16WAVAsFloat32(path string) ([]float32, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(raw) < 44 || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, 0, fmt.Errorf("not a WAV file: %s", path)
	}
	var sampleRate int
	var channels int
	var bitsPerSample int
	off := 12
	for off+8 <= len(raw) {
		chunkID := string(raw[off : off+4])
		chunkSize := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		off += 8
		if off+chunkSize > len(raw) {
			return nil, 0, fmt.Errorf("truncated WAV chunk %q", chunkID)
		}
		switch chunkID {
		case "fmt ":
			if chunkSize < 16 {
				return nil, 0, fmt.Errorf("short fmt chunk")
			}
			channels = int(binary.LittleEndian.Uint16(raw[off+2 : off+4]))
			sampleRate = int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
			bitsPerSample = int(binary.LittleEndian.Uint16(raw[off+14 : off+16]))
		case "data":
			if channels != 1 || bitsPerSample != 16 {
				return nil, 0, fmt.Errorf("expected mono 16-bit PCM WAV, got channels=%d bits=%d", channels, bitsPerSample)
			}
			n := chunkSize / 2
			out := make([]float32, n)
			for i := 0; i < n; i++ {
				s := int16(binary.LittleEndian.Uint16(raw[off+i*2 : off+i*2+2]))
				out[i] = float32(s) / 32768.0
			}
			return out, sampleRate, nil
		}
		off += chunkSize
		if chunkSize%2 == 1 {
			off++
		}
	}
	return nil, 0, fmt.Errorf("WAV data chunk not found")
}

type italianFinalFixture struct {
	Profile    string  `json:"profile"`
	Model      string  `json:"model"`
	VADSHA256  string  `json:"vadSha256"`
	WAVSHA256  string  `json:"wavSha256"`
	Segments   [][]any `json:"segments"`
	Transcript struct {
		Format   string `json:"format"`
		Language string `json:"language"`
		Items    []struct {
			StartMS int64  `json:"startMs"`
			EndMS   int64  `json:"endMs"`
			Text    string `json:"text"`
			Speaker string `json:"speaker"`
		} `json:"items"`
	} `json:"transcript"`
}

func TestCohereRuntimeFingerprintTracksSelectedBundle(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CASSINI_LIB_DIR", root)
	t.Setenv("CASSINI_TRANSCRIBE_LIB", "")
	t.Setenv("CASSINI_TRANSCRIBE_BUNDLE", "")
	for _, device := range []string{"cpu", "cuda"} {
		dir := filepath.Join(root, "cohere", device)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "libtranscribe.so"), []byte(device), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cohere := modelstore.Model{ID: string(ModelCohereNanoQ4KM)}
	parakeet := modelstore.Model{ID: string(ModelParakeetUltra)}
	cpu := ModelRuntimeFingerprint(cohere, "cpu")
	gpu := ModelRuntimeFingerprint(cohere, "cuda")
	other := ModelRuntimeFingerprint(parakeet, "cuda")
	if err := os.WriteFile(filepath.Join(root, "cohere", "cuda", "libggml-cuda.so"), []byte("module"), 0644); err != nil {
		t.Fatal(err)
	}
	if gpu == ModelRuntimeFingerprint(cohere, "cuda") || cpu != ModelRuntimeFingerprint(cohere, "cpu") || other != ModelRuntimeFingerprint(parakeet, "cuda") {
		t.Fatal("changing the CUDA module should invalidate only the Cohere CUDA check")
	}
}

func TestCohereFinalItalianWAVParity(t *testing.T) {
	modelPath := strings.TrimSpace(os.Getenv("CASSINI_TEST_COHERE_MODEL"))
	vadPath := strings.TrimSpace(os.Getenv("CASSINI_TEST_COHERE_VAD"))
	if modelPath == "" || vadPath == "" {
		t.Skip("set CASSINI_TEST_COHERE_MODEL and CASSINI_TEST_COHERE_VAD to run shipping-backend parity test")
	}

	fixtureDir := filepath.Join("testdata", "transcription-parity", "cohere-final-v1")
	wavPath := filepath.Join(fixtureDir, "italian.wav")
	expectedPath := filepath.Join(fixtureDir, "italian-final.json")

	wavDigest, err := fileSHA256(wavPath)
	if err != nil {
		t.Fatalf("hash italian.wav: %v", err)
	}
	if wavDigest != pinnedCohereItalianWAVSHA256 {
		t.Fatalf("italian.wav SHA-256 = %s, want %s", wavDigest, pinnedCohereItalianWAVSHA256)
	}
	expectedRaw, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("read italian-final.json: %v", err)
	}
	expectedSum := sha256.Sum256(expectedRaw)
	if got := hex.EncodeToString(expectedSum[:]); got != pinnedCohereItalianFinalSHA256 {
		t.Fatalf("italian-final.json SHA-256 = %s, want %s", got, pinnedCohereItalianFinalSHA256)
	}

	var expected italianFinalFixture
	if err := json.Unmarshal(expectedRaw, &expected); err != nil {
		t.Fatalf("unmarshal italian-final.json: %v", err)
	}

	samples, sr, err := readPCM16WAVAsFloat32(wavPath)
	if err != nil {
		t.Fatalf("read italian.wav: %v", err)
	}
	if sr != CohereSampleRate {
		t.Fatalf("italian.wav sample rate = %d, want %d", sr, CohereSampleRate)
	}

	detector, err := NewSileroSpeechDetector(vadPath)
	if err != nil {
		t.Fatalf("NewSileroSpeechDetector: %v", err)
	}
	defer detector.Close()

	device := os.Getenv("CASSINI_TEST_COHERE_DEVICE")
	if device == "" {
		device = "cpu"
	}
	engine, err := NewTranscribeCppEngine(modelPath, "", device, 3)
	if err != nil {
		t.Fatalf("NewTranscribeCppEngine: %v", err)
	}
	defer engine.Close()

	if engine.ModelIdentity() != expected.Model {
		t.Fatalf("model identity = %q, want %q", engine.ModelIdentity(), expected.Model)
	}

	// Send the D127 slice through both native modes. Filler counts are not
	// stable across devices, but every placed word must be timed and bounded.
	pcm, err := os.ReadFile(filepath.Join(parityVectorDir(), "d127", "pipeline-resampled-16k.f32"))
	if err != nil {
		t.Fatal(err)
	}
	slice := make([]float32, 10*CohereSampleRate)
	if err := binary.Read(bytes.NewReader(pcm), binary.LittleEndian, slice); err != nil {
		t.Fatal(err)
	}
	styleCache := NewMemoryCohereRawCache()
	for _, style := range []string{"clean", "verbatim"} {
		r, err := NewCohereRecognizerWithDeps(detector, engine, "", style, styleCache)
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.TranscribeTrack(slice, CohereTrackMeta{}, false)
		if err != nil || res.RawDecodes != 1 || len(res.Words) == 0 {
			t.Fatalf("%s decode: %+v %v", style, res, err)
		}
		// D127 deliberately uses fluent speech. Equal text in both modes
		// is valid. Check the actual parameter block after the native call.
		want := map[string]int{"clean": 2, "verbatim": 1}[style]
		if got := int(engine.api.last_run_style); got != want {
			t.Fatalf("%s: sent native style %d, want %d", style, got, want)
		}
		for _, w := range res.Words {
			if w.StartMS < 0 || w.EndMS < w.StartMS || w.EndMS > 10000 {
				t.Fatalf("%s: %+v", style, w)
			}
		}
	}

	// 1. Run cohere-final-v1 (context profile) and verify exact golden parity.
	t0 := time.Now()
	contextRec, err := NewCohereRecognizerWithDeps(detector, engine, CohereProfileContextFinal, "verbatim", nil)
	if err != nil {
		t.Fatalf("NewCohereRecognizerWithDeps(context): %v", err)
	}
	contextRes, err := contextRec.TranscribeTrack(samples, CohereTrackMeta{}, true)
	if err != nil {
		t.Fatalf("TranscribeTrack(cohere-final-v1): %v", err)
	}
	contextElapsed := time.Since(contextResStart(t0))
	contextLang := contextRec.FinalLanguage()

	if len(contextRes.SelectedSpans) != len(expected.Segments) {
		t.Fatalf("selected spans = %+v, want %+v", contextRes.SelectedSpans, expected.Segments)
	}
	for i, expSeg := range expected.Segments {
		got := contextRes.SelectedSpans[i]
		wantStart := int64(expSeg[0].(float64))
		wantEnd := int64(expSeg[1].(float64))
		wantReason := expSeg[2].(string)
		if got.StartSample != wantStart || got.EndSample != wantEnd || got.Reason != wantReason {
			t.Fatalf("segment[%d] = [%d, %d, %q], want [%d, %d, %q]",
				i, got.StartSample, got.EndSample, got.Reason, wantStart, wantEnd, wantReason)
		}
	}

	if contextLang != expected.Transcript.Language {
		t.Fatalf("cohere-final-v1 language = %q, want %q", contextLang, expected.Transcript.Language)
	}
	if len(contextRes.Words) != len(expected.Transcript.Items) {
		t.Fatalf("cohere-final-v1 word count = %d, want %d\ngot: %+v", len(contextRes.Words), len(expected.Transcript.Items), contextRes.Words)
	}
	for i, want := range expected.Transcript.Items {
		got := contextRes.Words[i]
		if got.Text != want.Text || got.StartMS != want.StartMS || got.EndMS != want.EndMS || want.Speaker != "source" {
			t.Fatalf("word[%d] = (%q, %d, %d, source), want (%q, %d, %d, %q)",
				i, got.Text, got.StartMS, got.EndMS, want.Text, want.StartMS, want.EndMS, want.Speaker)
		}
	}

	// 2. Verify cache independence on the real shipping backend (cold == warm).
	cache := OpenFileCohereRawCache(filepath.Join(t.TempDir(), "italian-cache.jsonl"))
	recPop, _ := NewCohereRecognizerWithDeps(detector, engine, CohereProfileContextFinal, "verbatim", cache)
	popRes, err := recPop.TranscribeTrack(samples, CohereTrackMeta{}, true)
	if err != nil {
		t.Fatalf("TranscribeTrack(populate cache): %v", err)
	}
	recWarm, _ := NewCohereRecognizerWithDeps(detector, engine, CohereProfileContextFinal, "verbatim", cache)
	warmRes, err := recWarm.TranscribeTrack(samples, CohereTrackMeta{}, true)
	if err != nil {
		t.Fatalf("TranscribeTrack(warm cache): %v", err)
	}
	if warmRes.RawDecodes != 0 || warmRes.CacheHits == 0 {
		t.Fatalf("expected warm cache hit with 0 decodes, got decodes=%d hits=%d", warmRes.RawDecodes, warmRes.CacheHits)
	}
	if !reflect.DeepEqual(popRes.Words, contextRes.Words) || !reflect.DeepEqual(warmRes.Words, contextRes.Words) || recWarm.FinalLanguage() != contextLang {
		t.Fatalf("warm cache output diverged from cold shipping output")
	}

	// 3. Run cohere-vad-final-v1 (default profile) and measure timing + RSS.
	t1 := time.Now()
	vadRec, err := NewCohereRecognizerWithDeps(detector, engine, CohereProfileVADFinal, "clean", nil)
	if err != nil {
		t.Fatalf("NewCohereRecognizerWithDeps(vad): %v", err)
	}
	vadRes, err := vadRec.TranscribeTrack(samples, CohereTrackMeta{}, true)
	if err != nil {
		t.Fatalf("TranscribeTrack(cohere-vad-final-v1): %v", err)
	}
	vadElapsed := time.Since(t1)
	vadLang := vadRec.FinalLanguage()
	if vadLang != "it" {
		t.Fatalf("cohere-vad-final-v1 language = %q, want it", vadLang)
	}
	if len(vadRes.SelectedSpans) < 2 || len(vadRes.Words) == 0 {
		t.Fatalf("cohere-vad-final-v1 expected unjoined spans and non-empty words, got spans=%+v words=%d", vadRes.SelectedSpans, len(vadRes.Words))
	}

	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	t.Logf("backend=transcribe.cpp/%s arch=%s/%s cohere-final-v1=%s (%d words, lang=%s, spans=%d) cohere-vad-final-v1=%s (%d words, lang=%s, spans=%d) peak_rss_kb=%d",
		engine.Version(), runtime.GOOS, runtime.GOARCH,
		contextElapsed.Round(time.Millisecond), len(contextRes.Words), contextLang, len(contextRes.SelectedSpans),
		vadElapsed.Round(time.Millisecond), len(vadRes.Words), vadLang, len(vadRes.SelectedSpans),
		ru.Maxrss)
}

func contextResStart(t time.Time) time.Time { return t }

type stubSpeechRecognizer struct {
	words []Word
	calls int
}

func (s *stubSpeechRecognizer) Transcribe(_ []float32, _ int, _ bool) ([]Word, error) {
	s.calls++
	return append([]Word(nil), s.words...), nil
}
func (s *stubSpeechRecognizer) Close() {}

func TestDefaultBuildConfigRoutesCohereModelToCohereBackend(t *testing.T) {
	// 1. Env resolution: CASSINI_STT_MODEL=cohere-... without CASSINI_STT_BACKEND
	// must route to CohereBackend, not sherpa-onnx.
	t.Setenv("CASSINI_STT_MODEL", string(ModelCohereNanoQ4KM))
	t.Setenv("CASSINI_STT_BACKEND", "")
	t.Setenv("CASSINI_TRANSCRIPTION", "on")
	t.Setenv("CASSINI_COHERE_FINAL_PROFILE", CohereProfileContextFinal)

	cfg := DefaultBuildConfig()
	if cfg.ModelID != ModelCohereNanoQ4KM {
		t.Fatalf("DefaultBuildConfig().ModelID = %q, want %q", cfg.ModelID, ModelCohereNanoQ4KM)
	}
	if cfg.Backend != "" {
		t.Fatalf("DefaultBuildConfig().Backend = %q, want empty (unoverridden)", cfg.Backend)
	}
	if got := ResolveRecognizerBackendForModel(cfg.Backend, cfg.ModelID); got != CohereBackend {
		t.Fatalf("ResolveRecognizerBackendForModel = %q, want %q", got, CohereBackend)
	}

	// Explicit CASSINI_STT_BACKEND must still win even for Cohere.
	t.Setenv("CASSINI_STT_BACKEND", "custom-override")
	if got := ResolveRecognizerBackendForModel(DefaultBuildConfig().Backend, ModelCohereNanoQ4KM); got != "custom-override" {
		t.Fatalf("explicit override lost: got %q, want custom-override", got)
	}

	// Non-Cohere model without override must still resolve to sherpa-onnx.
	t.Setenv("CASSINI_STT_BACKEND", "")
	if got := ResolveRecognizerBackendForModel("", ModelParakeetUltraInt8); got != SherpaOnnxBackend {
		t.Fatalf("non-Cohere default = %q, want %q", got, SherpaOnnxBackend)
	}

	// 2. Full env-to-build test: DefaultBuildConfig() with only CASSINI_STT_MODEL
	// set runs through the registered "cohere" backend (never sherpa-onnx),
	// labels language before D47 quote normalization, and persists
	// recordingDetails.writingDown.recognitionProfile.
	backendMu.Lock()
	origCohere := backendRegistry[CohereBackend]
	var gotProfile string
	t.Setenv("CASSINI_TRANSCRIPT_STYLE", "verbatim")
	stub := &stubSpeechRecognizer{
		words: []Word{
			{Text: `"Please`, StartMS: 100, EndMS: 300},
			{Text: "send", StartMS: 300, EndMS: 450},
			{Text: "it", StartMS: 450, EndMS: 550},
			{Text: `tomorrow"`, StartMS: 550, EndMS: 800},
		},
	}
	backendRegistry[CohereBackend] = func(paths ModelPaths, vadModelPath, provider string, numThreads int, decoder *DecoderConfig) (SpeechRecognizer, error) {
		if decoder != nil {
			gotProfile = decoder.RecognitionProfile
			if decoder.TranscriptStyle != "verbatim" {
				t.Errorf("style %q", decoder.TranscriptStyle)
			}
		}
		return stub, nil
	}
	backendMu.Unlock()
	t.Cleanup(func() {
		backendMu.Lock()
		backendRegistry[CohereBackend] = origCohere
		backendMu.Unlock()
	})

	origEnsureModel := ensureModelFn
	origEnsureVAD := ensureVADFn
	ensureModelFn = func(_ string, id ModelID, _ string, _ io.Writer) (ModelPaths, error) {
		return ModelPaths{ModelID: id, ModelFile: "cohere.gguf", SampleRate: CohereSampleRate}, nil
	}
	ensureVADFn = func(_ string, _ ModelID, _ string, _ io.Writer) (string, error) {
		return "silero_vad.onnx", nil
	}
	t.Cleanup(func() {
		ensureModelFn = origEnsureModel
		ensureVADFn = origEnsureVAD
	})

	mkvPath := filepath.Join(t.TempDir(), "test.mkv")
	wavPath := filepath.Join("testdata", "transcription-parity", "cohere-final-v1", "italian.wav")
	if out, err := exec.Command("ffmpeg", "-y", "-i", wavPath, "-c:a", "libopus", "-metadata:s:a:0", "title=source", mkvPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg make test MKV: %v\n%s", err, out)
	}
	outDir := t.TempDir()
	buildCfg := DefaultBuildConfig()
	buildCfg.CacheDir = t.TempDir()
	buildCfg.Device = "cpu"
	buildCfg.NumThreads = 1
	buildCfg.SkipAttribution = true
	var logBuf bytes.Buffer
	if err := BuildMeetingArtifact(context.Background(), mkvPath, outDir, buildCfg, &logBuf); err != nil {
		t.Fatalf("BuildMeetingArtifact: %v\nlog:\n%s", err, logBuf.String())
	}
	if stub.calls == 0 {
		t.Fatalf("expected cohere backend to be invoked, got 0 calls\nlog:\n%s", logBuf.String())
	}
	if gotProfile != CohereProfileContextFinal {
		t.Fatalf("decoder RecognitionProfile = %q, want %q", gotProfile, CohereProfileContextFinal)
	}

	// Verify manifest.json records backend=cohere, language=en, and recognitionProfile.
	var manifest artifactManifest
	rawManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	if manifest.Provenance == nil || manifest.Provenance.SpeechToText == nil || manifest.Provenance.SpeechToText.Backend != CohereBackend {
		t.Fatalf("manifest backend = %+v, want %q", manifest.Provenance, CohereBackend)
	}
	if manifest.RecordingDetails == nil || manifest.RecordingDetails.WritingDown == nil ||
		manifest.RecordingDetails.WritingDown.TranscriptStyle != "verbatim" || manifest.RecordingDetails.WritingDown.RecognitionProfile != CohereProfileContextFinal {
		t.Fatalf("manifest recordingDetails = %+v, want %q", manifest.RecordingDetails, CohereProfileContextFinal)
	}

	// Verify transcript.words.v1.json classified "en" BEFORE quote normalization,
	// while still emitting D47 curly quotes in the saved words.
	var tx transcriptFile
	rawTx, err := os.ReadFile(filepath.Join(outDir, "transcript.words.v1.json"))
	if err != nil {
		t.Fatalf("read transcript.words.v1.json: %v", err)
	}
	if err := json.Unmarshal(rawTx, &tx); err != nil {
		t.Fatalf("unmarshal transcript.words.v1.json: %v", err)
	}
	if tx.Language != "en" {
		t.Fatalf("transcript.Language = %q, want en (must classify before quote normalization)", tx.Language)
	}
	if len(tx.Segments) == 0 || tx.Segments[0].Words[0].Text != "“Please" || tx.Segments[0].Words[3].Text != "tomorrow”" {
		t.Fatalf("expected D47 curly quotes in saved transcript, got %+v", tx.Segments)
	}
}

func TestCohereFinalLabelsLanguageBeforeQuoteNormalization(t *testing.T) {
	segs := []Segment{{
		SpeakerID: "source",
		Words: []Word{
			{Text: `"Please`, StartMS: 0, EndMS: 200},
			{Text: "send", StartMS: 200, EndMS: 350},
			{Text: "it", StartMS: 350, EndMS: 450},
			{Text: `tomorrow"`, StartMS: 450, EndMS: 700},
		},
	}}
	before := labelSegmentsLanguage(segs)
	if before != "en" {
		t.Fatalf("language before NormalizeSegmentQuotes = %q, want en", before)
	}
	segs = NormalizeSegmentQuotes(segs)
	if segs[0].Words[0].Text != "“Please" || segs[0].Words[3].Text != "tomorrow”" {
		t.Fatalf("unexpected normalized words: %+v", segs[0].Words)
	}
	if after := labelSegmentsLanguage(segs); after == "en" {
		t.Logf("note: post-normalization language is %q", after)
	}
}

func TestCohereProbeInstalledModel(t *testing.T) {
	root := t.TempDir()
	cat := modelstore.Shipped()
	s := modelstore.New(root)
	m, err := cat.Model(string(ModelCohereNanoQ4KM), "")
	if err != nil {
		t.Fatalf("lookup Cohere model in catalogue: %v", err)
	}
	v, err := s.VAD(m)
	if err != nil {
		t.Fatalf("lookup VAD for Cohere: %v", err)
	}

	// Populate fake installed files + valid .zirmeto-model.json receipts in the temp store.
	writeInstalled := func(mod modelstore.Model) {
		dir := s.Dir(mod)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]map[string]int64{}
		for _, f := range mod.Files {
			a, _ := s.Catalogue.Artifact(f.Artifact)
			p := filepath.Join(dir, f.Path)
			if err := os.WriteFile(p, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, a.UncompressedSize); err != nil {
				t.Fatal(err)
			}
			st, _ := os.Stat(p)
			files[f.Path] = map[string]int64{"size": st.Size(), "mtime_ns": st.ModTime().UnixNano()}
		}
		receipt, _ := json.Marshal(map[string]any{"model": mod.ID, "revision": mod.Revision, "files": files})
		if err := os.WriteFile(filepath.Join(dir, ".zirmeto-model.json"), receipt, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeInstalled(m)
	writeInstalled(v)

	backendMu.Lock()
	origCohere := backendRegistry[CohereBackend]
	probed := false
	backendRegistry[CohereBackend] = func(paths ModelPaths, vadModelPath, provider string, numThreads int, decoder *DecoderConfig) (SpeechRecognizer, error) {
		probed = true
		if paths.ModelID != ModelCohereNanoQ4KM {
			t.Errorf("probe model id = %q, want %q", paths.ModelID, ModelCohereNanoQ4KM)
		}
		return &stubSpeechRecognizer{}, nil
	}
	backendMu.Unlock()
	t.Cleanup(func() {
		backendMu.Lock()
		backendRegistry[CohereBackend] = origCohere
		backendMu.Unlock()
	})

	if err := ProbeInstalledModel(context.Background(), s, m, "cpu"); err != nil {
		t.Fatalf("ProbeInstalledModel(Cohere): %v", err)
	}
	if !probed {
		t.Fatal("ProbeInstalledModel did not invoke the cohere backend")
	}
	if !s.Ready(m, "cpu", ModelRuntimeFingerprint(m, "cpu")) {
		t.Fatalf("Cohere model not marked ready after probe")
	}
}

func TestAdditionalTranscriptsResolveIndependentBackends(t *testing.T) {
	t.Setenv("CASSINI_STT_BACKEND", "")

	cases := []struct {
		name               string
		primaryModel       ModelID
		additionalModel    ModelID
		wantPrimaryBackend string
		wantExtraBackend   string
	}{
		{
			name:               "parakeet primary + cohere additional",
			primaryModel:       ModelParakeetUltraInt8,
			additionalModel:    ModelCohereNanoQ4KM,
			wantPrimaryBackend: SherpaOnnxBackend,
			wantExtraBackend:   CohereBackend,
		},
		{
			name:               "cohere primary + parakeet additional",
			primaryModel:       ModelCohereNanoQ4KM,
			additionalModel:    ModelParakeetUltraInt8,
			wantPrimaryBackend: CohereBackend,
			wantExtraBackend:   SherpaOnnxBackend,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sherpaModels, cohereModels []ModelID
			var cohereProfileSeen string

			backendMu.Lock()
			origSherpa := backendRegistry[SherpaOnnxBackend]
			origCohere := backendRegistry[CohereBackend]
			backendRegistry[SherpaOnnxBackend] = func(paths ModelPaths, vadModelPath, provider string, numThreads int, decoder *DecoderConfig) (SpeechRecognizer, error) {
				sherpaModels = append(sherpaModels, paths.ModelID)
				return &stubSpeechRecognizer{
					words: []Word{
						{Text: `"Parakeet`, StartMS: 100, EndMS: 300},
						{Text: `word"`, StartMS: 300, EndMS: 500},
					},
				}, nil
			}
			backendRegistry[CohereBackend] = func(paths ModelPaths, vadModelPath, provider string, numThreads int, decoder *DecoderConfig) (SpeechRecognizer, error) {
				cohereModels = append(cohereModels, paths.ModelID)
				if decoder != nil {
					cohereProfileSeen = decoder.RecognitionProfile
				}
				return &stubSpeechRecognizer{
					words: []Word{
						{Text: `"Please`, StartMS: 100, EndMS: 300},
						{Text: "send", StartMS: 300, EndMS: 450},
						{Text: "it", StartMS: 450, EndMS: 550},
						{Text: `tomorrow"`, StartMS: 550, EndMS: 800},
					},
				}, nil
			}
			backendMu.Unlock()
			t.Cleanup(func() {
				backendMu.Lock()
				backendRegistry[SherpaOnnxBackend] = origSherpa
				backendRegistry[CohereBackend] = origCohere
				backendMu.Unlock()
			})

			origEnsureModel := ensureModelFn
			origEnsureVAD := ensureVADFn
			ensureModelFn = func(_ string, id ModelID, _ string, _ io.Writer) (ModelPaths, error) {
				return ModelPaths{ModelID: id, ModelFile: string(id) + ".bin", SampleRate: CohereSampleRate}, nil
			}
			ensureVADFn = func(_ string, _ ModelID, _ string, _ io.Writer) (string, error) {
				return "silero_vad.onnx", nil
			}
			t.Cleanup(func() {
				ensureModelFn = origEnsureModel
				ensureVADFn = origEnsureVAD
			})

			mkvPath := filepath.Join(t.TempDir(), "test.mkv")
			wavPath := filepath.Join("testdata", "transcription-parity", "cohere-final-v1", "italian.wav")
			if out, err := exec.Command("ffmpeg", "-y", "-i", wavPath, "-c:a", "libopus", "-metadata:s:a:0", "title=source", mkvPath).CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg make test MKV: %v\n%s", err, out)
			}

			outDir := t.TempDir()
			cfg := BuildConfig{
				TranscriptionMode:  "on",
				ModelID:            tc.primaryModel,
				AdditionalModels:   []ModelID{tc.additionalModel},
				RecognitionProfile: CohereProfileContextFinal,
				Device:             "cpu",
				NumThreads:         1,
				CacheDir:           t.TempDir(),
				SkipAttribution:    true,
			}
			var logBuf bytes.Buffer
			if err := BuildMeetingArtifact(context.Background(), mkvPath, outDir, cfg, &logBuf); err != nil {
				t.Fatalf("BuildMeetingArtifact: %v\nlog:\n%s", err, logBuf.String())
			}

			if len(sherpaModels) == 0 || sherpaModels[0] != ModelParakeetUltraInt8 {
				t.Fatalf("sherpa backend received models %v, want [%s]", sherpaModels, ModelParakeetUltraInt8)
			}
			if len(cohereModels) == 0 || cohereModels[0] != ModelCohereNanoQ4KM {
				t.Fatalf("cohere backend received models %v, want [%s]", cohereModels, ModelCohereNanoQ4KM)
			}
			if cohereProfileSeen != CohereProfileContextFinal {
				t.Fatalf("cohere backend saw profile %q, want %q", cohereProfileSeen, CohereProfileContextFinal)
			}

			var manifest artifactManifest
			rawManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
			if err != nil {
				t.Fatalf("read manifest.json: %v", err)
			}
			if err := json.Unmarshal(rawManifest, &manifest); err != nil {
				t.Fatalf("unmarshal manifest.json: %v", err)
			}
			if len(manifest.Files.Transcripts) != 2 {
				t.Fatalf("expected 2 manifest transcripts, got %d: %+v", len(manifest.Files.Transcripts), manifest.Files.Transcripts)
			}
			primaryRef := manifest.Files.Transcripts[0]
			extraRef := manifest.Files.Transcripts[1]
			if primaryRef.Provenance == nil || primaryRef.Provenance.Backend != tc.wantPrimaryBackend {
				t.Fatalf("primary transcript backend = %+v, want %q", primaryRef.Provenance, tc.wantPrimaryBackend)
			}
			if extraRef.Provenance == nil || extraRef.Provenance.Backend != tc.wantExtraBackend {
				t.Fatalf("additional transcript backend = %+v, want %q", extraRef.Provenance, tc.wantExtraBackend)
			}

			// Verify the Cohere transcript (whether primary or additional) has
			// language "en" (classified before quote normalization) and D47 curly quotes.
			cohereRef := primaryRef
			if tc.additionalModel == ModelCohereNanoQ4KM {
				cohereRef = extraRef
				if manifest.TranscriptStyles[extraRef.ID] != "clean" || manifest.TranscriptStyles[primaryRef.ID] != "" {
					t.Fatalf("additional styles: %v", manifest.TranscriptStyles)
				}
			} else if manifest.RecordingDetails == nil || manifest.RecordingDetails.WritingDown == nil ||
				manifest.RecordingDetails.WritingDown.TranscriptStyle != "clean" || manifest.TranscriptStyles[extraRef.ID] != "" {
				t.Fatal("expected Clean on the primary transcript only")
			}
			if cohereRef.Language != "en" {
				t.Fatalf("cohere manifest transcript language = %q, want en", cohereRef.Language)
			}
			var cohereTx transcriptFile
			rawCohereTx, err := os.ReadFile(filepath.Join(outDir, cohereRef.Path))
			if err != nil {
				t.Fatalf("read cohere transcript %s: %v", cohereRef.Path, err)
			}
			if err := json.Unmarshal(rawCohereTx, &cohereTx); err != nil {
				t.Fatalf("unmarshal cohere transcript: %v", err)
			}
			if cohereTx.Language != "en" {
				t.Fatalf("cohere transcript file language = %q, want en", cohereTx.Language)
			}
			if len(cohereTx.Segments) == 0 || cohereTx.Segments[0].Words[0].Text != "“Please" || cohereTx.Segments[0].Words[3].Text != "tomorrow”" {
				t.Fatalf("cohere transcript missing D47 curly quotes: %+v", cohereTx.Segments)
			}
		})
	}
}

func TestCohereFinalStyleVectors(t *testing.T) {
	dir := filepath.Join(parityVectorDir(), "d127")
	raw, err := os.ReadFile(filepath.Join(dir, "cohere-policy-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Model string
		Audio struct {
			SampleCount  int
			PCMF32SHA256 string
		}
		StyleCases []struct {
			ID, Preference string
			Expected       struct {
				DecoderStyle, CacheKey string
				WordTimestamps         bool `json:"word_timestamps"`
				WritingDown            portable.WritingDownDetails
			}
		}
	}
	if err = json.Unmarshal(raw, &vectors); err != nil || len(vectors.StyleCases) != 5 {
		t.Fatal(err)
	}
	pcm, err := os.ReadFile(filepath.Join(dir, "pipeline-resampled-16k.f32"))
	if err != nil {
		t.Fatal(err)
	}
	samples := make([]float32, vectors.Audio.SampleCount)
	if err = binary.Read(bytes.NewReader(pcm), binary.LittleEndian, samples); err != nil {
		t.Fatal(err)
	}
	for _, tc := range vectors.StyleCases {
		t.Run(tc.ID, func(t *testing.T) {
			t.Setenv("CASSINI_TRANSCRIPT_STYLE", tc.Preference)
			cfg := DefaultBuildConfig()
			style := cfg.TranscriptStyle
			want := tc.Expected
			if style != want.WritingDown.TranscriptStyle {
				t.Fatal(style)
			}
			params := nativeRunParams(style)
			flags := map[string]int{"TRANSCRIBE_TRANSCRIPT_STYLE_CLEAN": 2, "TRANSCRIBE_TRANSCRIPT_STYLE_VERBATIM": 1}
			if int(params.transcript_style) != flags[want.DecoderStyle] || (params.timestamps == 3) != want.WordTimestamps || params.language != nil {
				t.Fatal(params)
			}
			key := CohereRawCacheKey{ModelIdentity: vectors.Model, RuntimeIdentity: "runtime", PCMSHA256: pcmFloat32SHA256(samples), SampleCount: len(samples), TranscriptStyle: style}
			if key.segmentKey() != want.CacheKey {
				t.Fatal(key)
			}
			path := filepath.Join(t.TempDir(), "cache")
			cache := OpenFileCohereRawCache(path)
			for _, other := range []string{"", "clean", "verbatim"} {
				if other == style {
					continue
				}
				stale := key
				stale.TranscriptStyle = other
				cache.Put(stale, RawCohereResult{})
			}
			if _, ok := OpenFileCohereRawCache(path).Get(key); ok {
				t.Fatal("stale hit")
			}
			cache.Put(key, RawCohereResult{})
			if _, ok := OpenFileCohereRawCache(path).Get(key); !ok {
				t.Fatal("warm miss")
			}
		})
	}
}
