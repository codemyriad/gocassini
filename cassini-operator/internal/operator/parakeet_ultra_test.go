package operator

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	// sherpa-onnx-go-*/v2 v2.0.1-cassini.1.
	cassiniRuntime = "2.0.1+cassini.parakeet-tdt-joiner-v1.nemotron-diarization-v2"
	// cassini.7/.8: reference frontend and Ultra url selection on the 1.13.7
	// C API the recorder no longer links.
	cassini8Runtime = "1.13.7+cassini-parakeet-v3-reference-v1.nemotron-diarization-v2.parakeet-ultra-v1"
	// Stock 2.0.1 (Linux arm32): no joiner-size TDT detection.
	stock201Runtime = "2.0.1"
)

// Parakeet Ultra replaced v3 on every tier: fp32 on every CUDA tier and the
// CPU best tier. Fluid Speech Pro int8, a fine-tune of Ultra, is the CPU
// balanced tier (D-1092). The 110M model stays fast.
func TestModelForQualityUsesUltraEverywhere(t *testing.T) {
	for _, q := range []string{sttQualityFast, sttQualityBalanced, sttQualityBest} {
		if got := modelForQuality(q, deviceCUDA); got != modelParakeetUltraFp32 {
			t.Errorf("%s on cuda = %q, want %q", q, got, modelParakeetUltraFp32)
		}
	}
	for q, want := range map[string]string{sttQualityFast: modelParakeet110M, sttQualityBalanced: modelFluidSpeechProInt8, sttQualityBest: modelParakeetUltraFp32} {
		if got := modelForQuality(q, deviceCPU); got != want {
			t.Errorf("%s on cpu = %q, want %q", q, got, want)
		}
	}
}

// Ultra fp32 and both retired Ultra int8 quantizations need the TDT joiner
// marker; Fluid Speech Pro, whose encoder url names parakeet-tdt, needs only a
// Cassini build, so stock arm32 refuses it. Only fp32 runs on CUDA. The int8 builds are sized from Ultra
// int8 v1's measured 1,893 MiB peak.
func TestParakeetUltraTreatment(t *testing.T) {
	for _, m := range []string{modelFluidSpeechProInt8, modelParakeetUltraInt8, modelParakeetUltraInt8V1} {
		if got := modelBuildPeakMB(m); got < 1893 || got%512 != 0 {
			t.Fatalf("%s peak %d MiB, below the measured 1,893 or off the table's 512 MiB grain", m, got)
		}
	}
	if modelBuildPeakMB(modelParakeetUltraFp32) != 3584 {
		t.Fatalf("Ultra fp32 peak %d", modelBuildPeakMB(modelParakeetUltraFp32))
	}
	for _, m := range []string{modelParakeetUltraFp32, modelFluidSpeechProInt8} {
		if modelDownloadMB(m) <= 0 {
			t.Fatalf("%s has no download size; the panel would not say how long the wait is", m)
		}
	}
	if !modelNeedsRuntimeMarkers(modelParakeetUltraFp32) {
		t.Fatalf("%s does not check the runtime", modelParakeetUltraFp32)
	}
	if !modelNeedsRuntimeMarkers(modelFluidSpeechProInt8) {
		t.Fatal("Fluid Speech Pro runs on the stock arm32 runtime")
	}
	if !modelSupportsCUDA(modelParakeetUltraFp32) || modelSupportsCUDA(modelFluidSpeechProInt8) || modelSupportsCUDA(modelParakeetUltraInt8) || modelSupportsCUDA(modelParakeetUltraInt8V1) || modelSupportsCUDA(modelParakeet110M) || modelSupportsCUDA(modelParakeetV3Int8) {
		t.Fatal("only fp32 runs on CUDA")
	}
	for _, m := range []string{modelParakeetUltraInt8, modelParakeetUltraInt8V1} {
		if !modelNeedsRuntimeMarkers(m) || modelDownloadMB(m) != 0 {
			t.Fatalf("retired %s must require the TDT joiner marker and have no download", m)
		}
	}
	if modelNeedsRuntimeMarkers(modelParakeet110M) {
		t.Fatal("the 110M model needs runtime markers")
	}
	cases := []struct {
		model, version string
		want           bool
	}{
		{modelFluidSpeechProInt8, cassiniRuntime, true},
		{modelFluidSpeechProInt8, stock201Runtime, false},
		{modelFluidSpeechProInt8, cassini8Runtime, false},
		{modelFluidSpeechProInt8, "sherpa=1.13.7", false},
		{modelParakeetUltraInt8, cassiniRuntime, true},
		{modelParakeetUltraInt8, cassini8Runtime, false},
		{modelParakeetUltraInt8, stock201Runtime, false},
		{modelParakeetUltraInt8V1, cassiniRuntime, true},
		{modelParakeetUltraInt8V1, cassini8Runtime, false},
		{modelParakeetUltraInt8V1, stock201Runtime, false},
		{modelParakeetUltraFp32, cassiniRuntime, true},
		{modelParakeetUltraFp32, cassini8Runtime, false},
		{modelParakeetUltraFp32, "sherpa=1.13.7", false},
		{modelParakeetUltraFp32, "sherpa=2.0.1\nfrontend=nemo-log-guard\ntdt_joiner=parakeet-tdt-joiner-v1\n", false},
		{modelParakeetUltraFp32, "sherpa=" + cassiniRuntime + "\nfrontend=nemo-log-guard\nbackend=cuda\n", true},
		{modelParakeetUltraFp32, "sherpa_version=" + cassiniRuntime + "\n", true},
		// Every model needs the 2.0.1 C API; one without markers needs no more.
		{modelParakeet110M, cassiniRuntime, true},
		{modelParakeet110M, stock201Runtime, true},
		{modelParakeet110M, cassini8Runtime, false},
		{modelParakeet110M, "sherpa=1.13.7", false},
		{modelParakeetV3Int8, stock201Runtime, true},
		{modelParakeetV3Fp32, cassini8Runtime, false},
		{"not-a-model", cassiniRuntime, false},
	}
	for _, c := range cases {
		if got := runtimeRunsModel(c.model, c.version); got != c.want {
			t.Errorf("%s on %q: %v, want %v", c.model, c.version, got, c.want)
		}
	}
}

// With v3 gone there is one model per tier and device again: the allowance
// that let any fp32 model serve a CUDA tier existed only for a v3 rollback.
func TestModelServesOnlyItsTier(t *testing.T) {
	for _, q := range []string{sttQualityFast, sttQualityBalanced, sttQualityBest} {
		for _, device := range []string{deviceCPU, deviceCUDA} {
			for _, m := range []string{modelParakeetUltraFp32, modelFluidSpeechProInt8, modelParakeet110M, "parakeet-tdt-0.6b-v3"} {
				if got, want := modelServesQuality(q, device, m), m == modelForQuality(q, device); got != want {
					t.Errorf("%s on %s serves %s = %v, want %v", q, device, m, got, want)
				}
			}
		}
	}
}

func TestPutSettingsRefusesAnotherTiersModelOnCUDA(t *testing.T) {
	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	t.Setenv(envSTTCUDACapable, "1")
	stubNVIDIADevice(t, true)
	rt.cfg.CassiniBin = fakeModelCassini(t, `[{"id":"fluid-speech-pro-0.6b-int8","revision":"r1","installed":true,"ready":true,"device":"cuda"}]`)
	rt.cfg.ModelCacheRoot = t.TempDir()
	rec := httptest.NewRecorder()
	rt.settingsHandler(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(`{"quality":"best","transcription_enabled":true,"active_model":"fluid-speech-pro-0.6b-int8","active_revision":"r1","device_override":"cuda"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("int8 on cuda = %d %s, want 409", rec.Code, rec.Body.String())
	}
}

// retiredInventory is a `cassini models list` answer of this version: Fluid
// Speech Pro int8 replaces Ultra int8 v2 and v1 and v3 int8, Ultra fp32
// replaces v3 fp32, and no retired id is listed.
func retiredInventory(t *testing.T, rt *Runtime, ultraInstalled bool) {
	t.Helper()
	models := []modelInfo{
		{ID: modelParakeet110M, Revision: strings.Repeat("a", 64), Device: deviceCPU, Kind: "speech"},
		{ID: modelFluidSpeechProInt8, Revision: strings.Repeat("b", 64), Device: deviceCPU, Kind: "speech", Installed: ultraInstalled, Replaces: []string{modelParakeetUltraInt8, modelParakeetUltraInt8V1, "parakeet-tdt-0.6b-v3-int8"}},
		{ID: modelParakeetUltraFp32, Revision: strings.Repeat("c", 64), Device: deviceCPU, Kind: "speech", Installed: ultraInstalled, Replaces: []string{"parakeet-tdt-0.6b-v3"}},
	}
	b, _ := json.Marshal(models)
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// An install upgraded from a version that shipped Ultra int8 v2 or v1 or
// Parakeet v3 moves to the model its tier now uses on its device, persists
// that, and queues the download through the ordinary install job (download,
// then runtime check).
func TestRetiredPinMovesToReplacementAndDownloads(t *testing.T) {
	cases := []struct {
		name            string
		pinned, quality string
		cuda            bool
		want            string
		revision        string
	}{
		{"Ultra int8 v2 on the CPU", modelParakeetUltraInt8, sttQualityBalanced, false, modelFluidSpeechProInt8, strings.Repeat("b", 64)},
		{"Ultra int8 v1 on the CPU", modelParakeetUltraInt8V1, sttQualityBalanced, false, modelFluidSpeechProInt8, strings.Repeat("b", 64)},
		{"v3 int8 on the CPU", "parakeet-tdt-0.6b-v3-int8", sttQualityBalanced, false, modelFluidSpeechProInt8, strings.Repeat("b", 64)},
		{"v3 fp32 on CUDA", "parakeet-tdt-0.6b-v3", sttQualityBalanced, true, modelParakeetUltraFp32, strings.Repeat("c", 64)},
		{"v3 fp32 on the CPU best tier", "parakeet-tdt-0.6b-v3", sttQualityBest, false, modelParakeetUltraFp32, strings.Repeat("c", 64)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rt := modelTestRuntime(t)
			if c.cuda {
				t.Setenv(envSTTCUDACapable, "1")
			} else {
				t.Setenv(envSTTCUDACapable, "0")
			}
			stubNVIDIADevice(t, c.cuda)
			retiredInventory(t, rt, false)
			before := STTSettings{TranscriptionEnabled: true, ActiveModel: c.pinned, ActiveRevision: strings.Repeat("9", 64), Quality: c.quality, Source: sttSourceUser, TranscriptionTerms: []string{"Cassini"}}
			if err := Save(rt.settingsPath, before); err != nil {
				t.Fatal(err)
			}
			rt.setSettings(before)

			migrated, err := rt.migrateRetiredSpeechModel(rt.ctx)
			if err != nil || !migrated {
				t.Fatalf("migrated=%v err=%v", migrated, err)
			}
			got := rt.currentSettings()
			if got.ActiveModel != c.want || got.ActiveRevision != c.revision || !got.TranscriptionEnabled || got.Quality != c.quality || len(got.TranscriptionTerms) != 1 {
				t.Fatalf("settings after migration: %+v", got)
			}
			onDisk, err := LoadOrInitSettings(rt.settingsPath)
			if err != nil || onDisk.ActiveModel != c.want || onDisk.ActiveRevision != c.revision {
				t.Fatalf("persisted %+v %v", onDisk, err)
			}
			jobs, err := rt.modelJobs(rt.ctx)
			if err != nil || len(jobs) != 1 || jobs[0].Model != c.want || jobs[0].Revision != c.revision || jobs[0].State != "queued" {
				t.Fatalf("install jobs %+v %v", jobs, err)
			}
			wantDevice := deviceCPU
			if c.cuda {
				wantDevice = deviceCUDA
			}
			if jobs[0].Device != wantDevice {
				t.Fatalf("job device %s, want %s", jobs[0].Device, wantDevice)
			}

			// Once moved, a restart finds nothing to do.
			if again, err := rt.migrateRetiredSpeechModel(rt.ctx); again || err != nil {
				t.Fatalf("second pass migrated=%v err=%v", again, err)
			}
		})
	}
}

// The model worker runs the migration on start and then the download, with the
// job's progress showing in Settings like any install.
func TestModelWorkerInstallsTheReplacementOnStart(t *testing.T) {
	rt := modelTestRuntime(t)
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	retiredInventory(t, rt, false)
	pinned := STTSettings{TranscriptionEnabled: true, ActiveModel: "parakeet-tdt-0.6b-v3-int8", ActiveRevision: "old", Quality: sttQualityBalanced, Source: sttSourceUser}
	if err := Save(rt.settingsPath, pinned); err != nil {
		t.Fatal(err)
	}
	rt.setSettings(pinned)
	rt.startModelWorker()
	// The job's own progress is the event: the fake install reports
	// downloading before anything else, so any later state proves the
	// worker picked the migrated job up.
	deadline := time.Now().Add(60 * time.Second)
	for {
		jobs, err := rt.modelJobs(rt.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 1 && jobs[0].State != "queued" {
			if jobs[0].Model != modelFluidSpeechProInt8 || jobs[0].Progress.Completed == 0 && jobs[0].Progress.Phase == "" {
				t.Fatalf("job %+v", jobs[0])
			}
			break
		}
		if len(jobs) > 1 || time.Now().After(deadline) {
			t.Fatalf("jobs %+v", jobs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := rt.currentSettings().ActiveModel; got != modelFluidSpeechProInt8 {
		t.Fatalf("active model %s", got)
	}
}

// Transcription that is off moves its pin but downloads nothing; an id no
// catalogue ever shipped is not "migrated" to whatever the tier says, and
// readiness names it instead.
func TestRetiredPinWithTranscriptionOffAndUnknownPin(t *testing.T) {
	rt := modelTestRuntime(t)
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	retiredInventory(t, rt, false)

	off := STTSettings{ActiveModel: "parakeet-tdt-0.6b-v3-int8", ActiveRevision: "old", Quality: sttQualityBalanced, Source: sttSourceUser}
	rt.setSettings(off)
	if migrated, err := rt.migrateRetiredSpeechModel(rt.ctx); !migrated || err != nil {
		t.Fatalf("migrated=%v err=%v", migrated, err)
	}
	if got := rt.currentSettings().ActiveModel; got != modelFluidSpeechProInt8 {
		t.Fatalf("active model %s", got)
	}
	if jobs, _ := rt.modelJobs(rt.ctx); len(jobs) != 0 {
		t.Fatalf("downloaded with transcription off: %+v", jobs)
	}

	unknown := STTSettings{TranscriptionEnabled: true, ActiveModel: "someone-elses-model", ActiveRevision: "r", Quality: sttQualityBalanced, Source: sttSourceUser}
	rt.setSettings(unknown)
	if migrated, err := rt.migrateRetiredSpeechModel(rt.ctx); migrated || err != nil {
		t.Fatalf("migrated=%v err=%v", migrated, err)
	}
	if got := rt.currentSettings(); got.ActiveModel != "someone-elses-model" {
		t.Fatalf("unknown pin replaced by %s", got.ActiveModel)
	}
	if jobs, _ := rt.modelJobs(rt.ctx); len(jobs) != 0 {
		t.Fatalf("queued a model for an unknown pin: %+v", jobs)
	}
	_, err := rt.admitModelForDevice(unknown, deviceCPU)
	if err == nil || !strings.Contains(err.Error(), "someone-elses-model") {
		t.Fatalf("readiness for an unknown pin: %v", err)
	}
}

// While the replacement downloads, a build waits for it (a transient resource
// condition) instead of publishing audio without a transcript, and readiness
// says the model is being installed rather than missing.
func TestBuildWaitsForAModelBeingInstalled(t *testing.T) {
	rt := modelTestRuntime(t)
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	retiredInventory(t, rt, false)
	settings := STTSettings{TranscriptionEnabled: true, ActiveModel: modelFluidSpeechProInt8, ActiveRevision: strings.Repeat("b", 64), Quality: sttQualityBalanced, DeviceOverride: deviceCPU, Source: sttSourceUser}
	rt.setSettings(settings)

	_, _, err := rt.admitTranscription(rt.ctx, settings, resourceLimitsFromEnv(), false)
	if err == nil || transientResourceError(err) {
		t.Fatalf("missing model with no install running: %v (transient=%v)", err, transientResourceError(err))
	}

	job, err := rt.enqueueModel(rt.ctx, modelInfo{ID: modelFluidSpeechProInt8, Revision: strings.Repeat("b", 64)}, deviceCPU)
	if err != nil {
		t.Fatal(err)
	}
	job.State, job.Progress = "downloading", modelProgress{Version: 1, Phase: "downloading", Completed: 1, Total: 4}
	if err := rt.updateModelJob(job); err != nil {
		t.Fatal(err)
	}
	_, _, err = rt.admitTranscription(rt.ctx, settings, resourceLimitsFromEnv(), false)
	if !transientResourceError(err) || !strings.Contains(err.Error(), "downloading, 25%") {
		t.Fatalf("admission while downloading: %v", err)
	}
	if _, err := rt.admitModelForDevice(settings, deviceCPU); err == nil || !strings.Contains(err.Error(), "being installed (downloading, 25%)") {
		t.Fatalf("readiness while downloading: %v", err)
	}
}

// /status names the Ultra-specific problem when the runtime cannot load Ultra:
// a 1.13.7 Cassini runtime keeps its old markers but not the C API, and stock
// 2.0.1 lacks the joiner-size TDT detection.
func TestStatusReportsUltraRuntimeFromBuildInfo(t *testing.T) {
	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	rt.cancel()
	rt.workerWG.Wait()
	rt.cfg.ModelCacheRoot = t.TempDir()
	rt.cfg.CassiniBin = ""
	rt.speechRuntimeProbe = nil
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	rt.setSettings(STTSettings{TranscriptionEnabled: true, ActiveModel: modelParakeetUltraFp32, Quality: sttQualityBalanced, Source: sttSourceUser})
	for _, c := range []struct {
		version string
		want    bool
	}{{cassini8Runtime, false}, {stock201Runtime, false}, {cassiniRuntime, true}} {
		info := filepath.Join(t.TempDir(), "buildinfo.txt")
		if err := os.WriteFile(info, []byte("sherpa_version="+c.version+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(envNativeBuildInfo, info)
		rt.speechRuntimeChecked = rt.speechRuntimeChecked.AddDate(-1, 0, 0)
		rec := httptest.NewRecorder()
		rt.statusHandler(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
		var resp statusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.STT.RuntimeSupportsModel == nil || *resp.STT.RuntimeSupportsModel != c.want {
			t.Fatalf("%q: runtime_supports_model = %v, want %v", c.version, resp.STT.RuntimeSupportsModel, c.want)
		}
		if !c.want && !strings.Contains(resp.STT.Warning, "Parakeet Ultra") {
			t.Fatalf("%q: warning %q does not name Parakeet Ultra", c.version, resp.STT.Warning)
		}
	}
}

// Every speech model needs the 2.0.1 C API: the recorder refuses the 110M
// model and the retired v3 stand-ins on a 1.13.7 runtime as it does Ultra, so
// /status reports the runtime for them too, and its warning names the model
// and the base it needs, not Parakeet Ultra or the Cassini markers.
func TestStatusReportsRuntimeForModelsWithoutMarkers(t *testing.T) {
	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	rt.cancel()
	rt.workerWG.Wait()
	rt.cfg.ModelCacheRoot = t.TempDir()
	rt.cfg.CassiniBin = ""
	rt.speechRuntimeProbe = nil
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	for _, model := range []string{modelParakeet110M, modelParakeetV3Int8} {
		rt.setSettings(STTSettings{TranscriptionEnabled: true, ActiveModel: model, Quality: sttQualityBalanced, Source: sttSourceUser})
		for _, c := range []struct {
			version string
			want    bool
		}{{"1.13.7", false}, {cassini8Runtime, false}, {stock201Runtime, true}, {cassiniRuntime, true}} {
			info := filepath.Join(t.TempDir(), "buildinfo.txt")
			if err := os.WriteFile(info, []byte("sherpa="+c.version+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv(envNativeBuildInfo, info)
			rt.speechRuntimeChecked = rt.speechRuntimeChecked.AddDate(-1, 0, 0)
			rec := httptest.NewRecorder()
			rt.statusHandler(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
			var resp statusResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.STT.ModelID != model {
				t.Fatalf("%s: /status reports model %q", model, resp.STT.ModelID)
			}
			if resp.STT.RuntimeSupportsModel == nil || *resp.STT.RuntimeSupportsModel != c.want {
				t.Errorf("%s on %q: runtime_supports_model = %v, want %v", model, c.version, resp.STT.RuntimeSupportsModel, c.want)
				continue
			}
			if c.want {
				if resp.STT.Warning != "" {
					t.Errorf("%s on %q: warning %q on a runtime that runs it", model, c.version, resp.STT.Warning)
				}
				continue
			}
			if !strings.Contains(resp.STT.Warning, model) || !strings.Contains(resp.STT.Warning, "2.0.1") ||
				strings.Contains(resp.STT.Warning, "Parakeet Ultra") || strings.Contains(resp.STT.Warning, "Cassini sherpa runtime") {
				t.Errorf("%s on %q: warning %q, want one naming the model and the 2.0.1 base only", model, c.version, resp.STT.Warning)
			}
		}
	}
}

// Fluid Speech Pro needs no joiner marker but a Cassini build: on the stock
// arm32 runtime /status says it cannot run, and names the Cassini runtime.
func TestStatusRefusesFluidSpeechProOnStockRuntime(t *testing.T) {
	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	rt.cancel()
	rt.workerWG.Wait()
	rt.cfg.ModelCacheRoot = t.TempDir()
	rt.cfg.CassiniBin = ""
	rt.speechRuntimeProbe = nil
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	rt.setSettings(STTSettings{TranscriptionEnabled: true, ActiveModel: modelFluidSpeechProInt8, Quality: sttQualityBalanced, Source: sttSourceUser})
	for _, c := range []struct {
		version string
		want    bool
	}{{stock201Runtime, false}, {cassini8Runtime, false}, {cassiniRuntime, true}} {
		info := filepath.Join(t.TempDir(), "buildinfo.txt")
		if err := os.WriteFile(info, []byte("sherpa="+c.version+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv(envNativeBuildInfo, info)
		rt.speechRuntimeChecked = rt.speechRuntimeChecked.AddDate(-1, 0, 0)
		rec := httptest.NewRecorder()
		rt.statusHandler(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
		var resp statusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.STT.RuntimeSupportsModel == nil || *resp.STT.RuntimeSupportsModel != c.want {
			t.Errorf("on %q: runtime_supports_model = %v, want %v", c.version, resp.STT.RuntimeSupportsModel, c.want)
			continue
		}
		if c.want != (resp.STT.Warning == "") || (!c.want && !strings.Contains(resp.STT.Warning, "Fluid Speech Pro needs the Cassini sherpa runtime")) {
			t.Errorf("on %q: warning %q", c.version, resp.STT.Warning)
		}
	}
}

// The CUDA image's runtime comes from deployment/sherpa/build.sh. When doctor
// cannot answer, /status reads that build's build-info file, and must find the
// 2.0.1 base and the joiner marker in it. The file is rebuilt here from
// build.sh's own version lines and printf, so a change to that format is
// caught here.
func TestStatusReadsUltraRuntimeFromNativeBuildScriptInfo(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "deployment", "sherpa", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var version, runtimeVersion, format string
	for _, line := range strings.Split(string(script), "\n") {
		if v, ok := strings.CutPrefix(line, "version="); ok {
			version = v
		}
		if v, ok := strings.CutPrefix(line, "runtime_version="); ok {
			runtimeVersion = v
		}
		if rest, ok := strings.CutPrefix(line, "printf 'sherpa=%s"); ok {
			format = "sherpa=%s" + rest[:strings.Index(rest, "'")]
		}
	}
	if version == "" || runtimeVersion == "" || format == "" {
		t.Fatal("build.sh no longer has version=, runtime_version= and printf 'sherpa=...' build-info lines")
	}
	runtimeVersion = strings.ReplaceAll(runtimeVersion, "${version}", version)
	values := []string{runtimeVersion, "cuda", "0c2ee3f3", "b6998671"}
	info := format
	for _, v := range values {
		info = strings.Replace(info, "%s", v, 1)
	}
	if strings.Contains(info, "%s") {
		t.Fatalf("build.sh's build-info printf takes more values than this test supplies: %q", format)
	}
	info = strings.ReplaceAll(info, `\n`, "\n") + "onnxruntime_identity=pinned-upstream-archive\n"

	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	rt.cancel()
	rt.workerWG.Wait()
	rt.cfg.ModelCacheRoot = t.TempDir()
	rt.cfg.CassiniBin = ""
	rt.speechRuntimeProbe = nil
	t.Setenv(envSTTCUDACapable, "0")
	stubNVIDIADevice(t, false)
	path := filepath.Join(t.TempDir(), "cassini-native-buildinfo.txt")
	if err := os.WriteFile(path, []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envNativeBuildInfo, path)
	for _, model := range []string{modelParakeetUltraFp32, modelParakeetV3Fp32} {
		rt.setSettings(STTSettings{TranscriptionEnabled: true, ActiveModel: model, Quality: sttQualityBalanced, Source: sttSourceUser})
		rt.speechRuntimeChecked = rt.speechRuntimeChecked.AddDate(-1, 0, 0)
		rec := httptest.NewRecorder()
		rt.statusHandler(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
		var resp statusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.STT.RuntimeSupportsModel == nil || !*resp.STT.RuntimeSupportsModel {
			t.Errorf("%s: runtime_supports_model = %v, want true from build.sh's build-info (warning %q)", model, resp.STT.RuntimeSupportsModel, resp.STT.Warning)
		}
	}
}
