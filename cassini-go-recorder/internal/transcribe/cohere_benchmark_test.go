package transcribe

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type cohereClip struct {
	Name         string     `json:"name"`
	AudioMS      float64    `json:"audio_ms"`
	PassMS       [3]float64 `json:"passes_ms"`
	MedianMS     float64    `json:"median_ms"`
	Words        int        `json:"stable_timed_words"`
	FirstMS      float64    `json:"first_ms"`
	ResultSHA256 string     `json:"result_sha256"`
}

func cohereThroughput(clips []cohereClip) float64 {
	var audio, decode float64
	for i := range clips {
		c := &clips[i]
		passes := c.PassMS
		slices.Sort(passes[:])
		c.MedianMS = passes[1]
		audio += c.AudioMS
		decode += c.MedianMS
	}
	return audio / decode
}

func stableCoherePass(ref, got RawCohereResult) bool {
	return got.Text != "" && len(got.Words) > 0 && ref.Text == got.Text && ref.Language == got.Language &&
		slices.Equal(ref.Words, got.Words) &&
		slices.ContainsFunc(got.Words, func(w RawCohereWord) bool { return w.EndMS > w.StartMS })
}

// Only used for the pinned public clips. Compare outputs across machines
// without writing the text or the timed words into the benchmark report.
func cohereResultDigest(t *testing.T, result RawCohereResult) string {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func TestCohereBenchmarkReport(t *testing.T) {
	clips := []cohereClip{{AudioMS: 1000, PassMS: [3]float64{250, 999, 100}}, {AudioMS: 3000, PassMS: [3]float64{900, 500, 750}}}
	if x := cohereThroughput(clips); x != 4 || clips[0].MedianMS != 250 || clips[1].MedianMS != 750 || clips[0].PassMS[1] != 999 {
		t.Fatalf("got %v for %+v", x, clips)
	}
	ref := RawCohereResult{Text: "one", Words: []RawCohereWord{{Text: "one", EndMS: 100}}}
	if !stableCoherePass(ref, ref) || stableCoherePass(RawCohereResult{}, RawCohereResult{}) {
		t.Fatal("invalid stability check")
	}
	changed := ref
	changed.Text = "two"
	if stableCoherePass(ref, changed) || cohereResultDigest(t, ref) == cohereResultDigest(t, changed) {
		t.Fatal("missed text drift")
	}
	changed = ref
	changed.Words = []RawCohereWord{{Text: "one", EndMS: 101}}
	if stableCoherePass(ref, changed) || cohereResultDigest(t, ref) == cohereResultDigest(t, changed) {
		t.Fatal("missed timing drift")
	}
	changed = ref
	changed.Language = "it"
	if stableCoherePass(ref, changed) || cohereResultDigest(t, ref) == cohereResultDigest(t, changed) {
		t.Fatal("missed language drift")
	}
}

// Run only through harness/bin/benchmark-cohere.py, which checks device use
// before publishing the measurements.
func TestCohereSharedFixtures(t *testing.T) {
	device := os.Getenv("CASSINI_BENCH_DEVICE")
	if device == "" {
		t.Skip("opt-in Cohere benchmark")
	}
	if device != os.Getenv("CASSINI_STT_DEVICE") {
		t.Fatal("wrong ExApp image for requested device")
	}
	const threads = 4
	start := time.Now()
	engine, err := NewTranscribeCppEngine("/model.gguf", "", device, threads)
	load := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if device == "cpu" {
		info, err := os.ReadFile("/opt/cassini/lib/transcribe-cpp-buildinfo.txt")
		if err != nil || !strings.Contains(string(info), "commit="+TranscribeCppCommit+"\n") {
			t.Fatal("unexpected CPU build")
		}
	} else if engine.RuntimeIdentity() != "ebfaa0ad9be7f44c1550dd7a3b1b687e2dacb79e26416baf192ec84665240556/cuda" {
		// libtranscribe.so from the checksum-pinned v0.6.0 CUDA archive in Dockerfile.exapp.cuda.
		t.Fatal("unexpected CUDA library")
	}
	clips := []cohereClip{{Name: "fleurs-en.wav"}, {Name: "jfk.wav"}}
	for i := range clips {
		c := &clips[i]
		samples, hz, err := readPCM16WAVAsFloat32("/bench/" + c.Name)
		if err != nil || hz != CohereSampleRate {
			t.Fatalf("%s: sample rate %d, error %v", c.Name, hz, err)
		}
		c.AudioMS = float64(len(samples)) * 1000 / float64(hz)
		start := time.Now()
		ref, err := engine.TranscribeRaw(samples, "verbatim")
		c.FirstMS = float64(time.Since(start)) / float64(time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		c.Words = len(ref.Words)
		c.ResultSHA256 = cohereResultDigest(t, ref)
		for j := range c.PassMS {
			start := time.Now()
			got, err := engine.TranscribeRaw(samples, "verbatim")
			c.PassMS[j] = float64(time.Since(start)) / float64(time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			if !stableCoherePass(ref, got) {
				t.Fatalf("%s pass %d: missing or unstable text, language or timed words", c.Name, j+1)
			}
		}
	}
	report := map[string]any{
		"backend": device, "threads": threads, "model": engine.ModelIdentity(),
		"runtime": engine.RuntimeIdentity(), "version": engine.Version(), "commit": TranscribeCppCommit,
		"language": "auto", "style": "verbatim", "timestamps": "word", "warmups_per_clip": 1,
		"load_ms": float64(load) / float64(time.Millisecond), "throughput_x": cohereThroughput(clips), "clips": clips,
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("MEASUREMENT %s\n", data)
}
