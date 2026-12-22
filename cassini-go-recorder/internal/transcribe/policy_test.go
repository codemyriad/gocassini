package transcribe

import "testing"

func TestNormalizeQuality(t *testing.T) {
	cases := map[string]STTQuality{
		"":         QualityBalanced,
		"balanced": QualityBalanced,
		"FAST":     QualityFast,
		"  best  ": QualityBest,
		"nonsense": QualityBalanced,
	}
	for in, want := range cases {
		if got := NormalizeQuality(in); got != want {
			t.Errorf("NormalizeQuality(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestModelForQuality(t *testing.T) {
	cases := []struct {
		q      STTQuality
		device string
		want   ModelID
	}{
		// GPU always uses fp32 (int8 fragments under the CUDA EP): Parakeet
		// Ultra since 2026-10.
		{QualityBest, "cuda", ModelParakeetUltra},
		{QualityBalanced, "cuda", ModelParakeetUltra},
		{QualityFast, "cuda", ModelParakeetUltra},
		// CPU trades accuracy for speed across tiers; v3 is gone from all of them.
		{QualityBest, "cpu", ModelParakeetUltra},
		{QualityBalanced, "cpu", ModelParakeetUltraInt8},
		{QualityFast, "cpu", ModelParakeet110M},
		// Unset quality behaves as balanced.
		{"", "cpu", ModelParakeetUltraInt8},
	}
	for _, c := range cases {
		if got := ModelForQuality(c.q, c.device); got != c.want {
			t.Errorf("ModelForQuality(%q,%q) = %q, want %q", c.q, c.device, got, c.want)
		}
	}
}

func TestResolveDevice(t *testing.T) {
	if got := ResolveDevice("cpu"); got != "cpu" {
		t.Errorf("ResolveDevice(cpu) = %q", got)
	}
	if got := ResolveDevice("CUDA"); got != "cuda" {
		t.Errorf("ResolveDevice(CUDA) = %q", got)
	}
	// "" / "auto" auto-detect; on any host the result must be a concrete device.
	for _, in := range []string{"", "auto", "weird"} {
		if got := ResolveDevice(in); got != "cpu" && got != "cuda" {
			t.Errorf("ResolveDevice(%q) = %q, want cpu|cuda", in, got)
		}
	}
}

func TestResolveModelID(t *testing.T) {
	// Explicit model always wins, even against the device default.
	if got := ResolveModelID("my-custom-model", "best", "cuda"); got != ModelID("my-custom-model") {
		t.Errorf("explicit model not honoured: got %q", got)
	}
	// Derived from quality+device when unset.
	if got := ResolveModelID("", "fast", "cpu"); got != ModelParakeet110M {
		t.Errorf("ResolveModelID(fast,cpu) = %q", got)
	}
	if got := ResolveModelID("", "fast", "cuda"); got != ModelParakeetUltra {
		t.Errorf("ResolveModelID(fast,cuda) = %q, want Ultra fp32 (cuda overrides tier)", got)
	}
	// A pin to retired v3 fp32 moves to Ultra fp32, whatever the tier says.
	if got := ResolveModelID("parakeet-tdt-0.6b-v3", "fast", "cpu"); got != ModelParakeetUltra {
		t.Errorf("pinned v3 fp32 resolved to %q", got)
	}
}

func TestDefaultNumThreads(t *testing.T) {
	if n := DefaultNumThreads(); n < 1 || n > 16 {
		t.Errorf("DefaultNumThreads() = %d, want 1..16", n)
	}
}

func TestDefaultNumThreadsForDevice(t *testing.T) {
	if got := DefaultNumThreadsForDevice(" CUDA "); got != 1 {
		t.Errorf("CUDA threads = %d, want 1", got)
	}
	if got := DefaultNumThreadsForDevice("cpu"); got != DefaultNumThreads() {
		t.Errorf("CPU threads = %d, want %d", got, DefaultNumThreads())
	}
}

func TestRecognizerThreads(t *testing.T) {
	for _, tc := range []struct {
		name, backend, device string
		automatic             bool
		budget, want          int
	}{
		{"small server", CohereBackend, "cpu", true, 2, 2},
		{"four cores", CohereBackend, "cpu", true, 4, 4},
		{"shared server", CohereBackend, "cpu", true, 8, 4},
		{"large server", CohereBackend, "cpu", true, 16, 4},
		{"explicit tuning", CohereBackend, "cpu", false, 8, 8},
		{"different recognizer", "sherpa-onnx", "cpu", true, 8, 8},
		{"CUDA", CohereBackend, "cuda", true, 1, 1},
		{"explicit CUDA", CohereBackend, "cuda", false, 6, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pass := passConfig{Device: tc.device, Backend: tc.backend, automaticThreads: tc.automatic, NumThreads: tc.budget}
			if got := pass.recognizerThreadsFor("arm64"); got != tc.budget {
				t.Fatalf("arm64 got %d, want unchanged %d", got, tc.budget)
			}
			if got := pass.recognizerThreadsFor("amd64"); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCohereLimitsEachWorkerWithoutReducingStreamBudget(t *testing.T) {
	pass := passConfig{Device: "cpu", Backend: CohereBackend, automaticThreads: true, NumThreads: 16}
	if got := pass.withThreads(8).recognizerThreadsFor("amd64"); got != 4 {
		t.Fatalf("two busy streams: got %d threads per worker", got)
	}
	if got := pass.withThreads(2).recognizerThreadsFor("amd64"); got != 2 {
		t.Fatalf("eight busy streams: got %d threads per worker", got)
	}
	if pass.NumThreads != 16 {
		t.Fatal("worker limit changed the job budget")
	}
	pass.Backend = "sherpa-onnx"
	if pass.recognizerThreadsFor("amd64") != 16 {
		t.Fatal("additional model inherited the Nano limit")
	}
}
