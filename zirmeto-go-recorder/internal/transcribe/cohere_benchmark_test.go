package transcribe

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	cfg := DefaultBuildConfig()
	if cfg.Device != device {
		t.Fatal("recorder device differs from the requested benchmark")
	}
	budget, automatic := cfg.threadBudget()
	pass := passConfig{Backend: CohereBackend, Device: device, NumThreads: budget, automaticThreads: automatic}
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
		info, err := os.ReadFile("/opt/zirmeto/lib/transcribe-cpp-buildinfo.txt")
		if err != nil || !strings.Contains(string(info), "commit="+TranscribeCppCommit+"\n") {
			t.Fatal("unexpected CPU build")
		}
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
		"thread_budget": budget, "managed_threads": cfg.managedThreads,
		"runtime": engine.RuntimeIdentity(), "version": engine.Version(), "commit": TranscribeCppCommit,
		"language": "auto", "style": "verbatim", "timestamps": "word", "warmups_per_clip": 1,
		"load_ms": float64(load) / float64(time.Millisecond), "throughput_x": cohereThroughput(clips), "clips": clips,
	}
	if device == "cuda" {
		// Check the source pin and the actual GPU module after timing so
		// reading a large library cannot prime the first decode.
		if err := checkCohereCUDA(filepath.Dir(ResolveTranscribeLibraryPath(device)), engine.RuntimeIdentity()); err != nil {
			t.Fatal(err)
		}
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

// Released 0.6.0 images predate build manifests. Keep those exact images
// measurable as a baseline for the first-use compilation cost.
const releasedCohereCUDA = "ebfaa0ad9be7f44c1550dd7a3b1b687e2dacb79e26416baf192ec84665240556/cuda"

func checkCohereCUDA(dir, runtime string) error {
	info, err := os.ReadFile(filepath.Join(dir, "transcribe-cpp-buildinfo.txt"))
	if os.IsNotExist(err) && runtime == releasedCohereCUDA {
		return nil
	}
	if err != nil {
		return fmt.Errorf("CUDA build metadata: %w", err)
	}
	var want strings.Builder
	fmt.Fprintf(&want, "commit=%s\ncuda_architectures=75;80;86;89;90;100-real;120-real\n", TranscribeCppCommit)
	for _, name := range []string{"libtranscribe.so", "libggml.so", "libggml-base.so", "libggml-cpu.so", "libggml-cuda.so"} {
		digest, err := fileSHA256(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if name == "libtranscribe.so" && runtime != digest+"/cuda" {
			return fmt.Errorf("CUDA engine does not match %s", name)
		}
		fmt.Fprintf(&want, "%s  %s\n", digest, name)
	}
	if string(info) != want.String() {
		return fmt.Errorf("unexpected CUDA source, target list or library checksum")
	}
	return nil
}

func TestCohereCUDABuild(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var manifest strings.Builder
	manifest.WriteString("commit=" + TranscribeCppCommit + "\ncuda_architectures=75;80;86;89;90;100-real;120-real\n")
	for _, name := range []string{"libtranscribe.so", "libggml.so", "libggml-base.so", "libggml-cpu.so", "libggml-cuda.so"} {
		write(name, name)
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256([]byte(name)), name)
	}
	identity := fmt.Sprintf("%x/cuda", sha256.Sum256([]byte("libtranscribe.so")))
	check := func(runtime string, valid bool) {
		t.Helper()
		err := checkCohereCUDA(dir, runtime)
		if (err == nil) != valid {
			t.Fatalf("expected valid=%t, got %v", valid, err)
		}
	}
	check(releasedCohereCUDA, true)
	check(identity, false)
	const info = "transcribe-cpp-buildinfo.txt"
	for _, wrong := range []string{strings.ReplaceAll(manifest.String(), TranscribeCppCommit, "other"), strings.ReplaceAll(manifest.String(), ";120-real", "")} {
		write(info, wrong)
		check(identity, false)
	}
	write(info, manifest.String())
	check(identity, true)
	check(releasedCohereCUDA, false)
	write("libggml-cuda.so", "different")
	check(identity, false)
}
