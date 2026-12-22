package transcribe

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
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
	WordSHA256   string     `json:"word_sha256"`
	Boundaries   [][2]int64 `json:"boundaries_ms"`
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

// Separate timing drift from content changes without printing any text.
// Zero a private copy so the reference remains intact for the timed passes.
func (c *cohereClip) summarize(t *testing.T, ref RawCohereResult) {
	t.Helper()
	c.Words = len(ref.Words)
	c.ResultSHA256 = cohereResultDigest(t, ref)
	ref.Words = slices.Clone(ref.Words)
	c.Boundaries = make([][2]int64, len(ref.Words))
	for i, w := range ref.Words {
		if w.StartMS < 0 || w.EndMS < w.StartMS || float64(w.EndMS) > c.AudioMS {
			t.Fatalf("%s: invalid timing at word %d", c.Name, i)
		}
		c.Boundaries[i] = [2]int64{w.StartMS, w.EndMS}
		ref.Words[i].StartMS, ref.Words[i].EndMS = 0, 0
	}
	c.WordSHA256 = cohereResultDigest(t, ref)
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
	var first, second = cohereClip{AudioMS: 1000}, cohereClip{AudioMS: 1000}
	first.summarize(t, ref)
	second.summarize(t, RawCohereResult{Text: "one", Words: []RawCohereWord{{Text: "one", EndMS: 101}}})
	if first.WordSHA256 != second.WordSHA256 || first.ResultSHA256 == second.ResultSHA256 ||
		first.Boundaries[0] != [2]int64{0, 100} || ref.Words[0].EndMS != 100 {
		t.Fatal("failed to isolate timing drift")
	}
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
	pass := passConfig{
		Backend: CohereBackend, Device: device,
		NumThreads: DefaultNumThreadsForDevice(device), automaticThreads: true,
	}
	if override := os.Getenv("CASSINI_BENCH_THREADS"); override != "" {
		n, err := strconv.Atoi(override)
		if err != nil || n < 1 || n > 16 {
			t.Fatal("benchmark threads must be between 1 and 16")
		}
		pass.NumThreads, pass.automaticThreads = n, false
	}
	threads := pass.recognizerThreads()
	cachePopulated := false
	if device == "cuda" {
		entries, err := os.ReadDir(os.Getenv("CUDA_CACHE_PATH"))
		if err != nil {
			t.Fatal(err)
		}
		cachePopulated = len(entries) != 0
	}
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
	// Pin the complete public words and language, allowing device-specific
	// alignment. A stable truncated or repeated answer is still wrong.
	expected := map[string]string{
		"fleurs-en.wav": "e57567c8d77a984479147d4c00d243f2af8b104f1110c0be88453522ee1977fe",
		"jfk.wav":       "d38c1202d79911b16be6d49e33246a8819e8b32f4ca6a33071e8ab1b6a045ef5",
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
		c.summarize(t, ref)
		if c.WordSHA256 != expected[c.Name] {
			t.Fatalf("%s: unrecognized reference words or language", c.Name)
		}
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
	if device == "cuda" {
		report["cuda_cache_populated_before"] = cachePopulated
		// Keep the engine alive for the host PID check even when a cached
		// run finishes between observations. This wait is outside all timers.
		deadline := time.Now().Add(15 * time.Second)
		for {
			_, err := os.Stat("/bench/gpu-observed")
			if err == nil {
				break
			}
			if !os.IsNotExist(err) || time.Now().After(deadline) {
				t.Fatal("host did not confirm the recorder GPU process")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("MEASUREMENT %s\n", data)
}
