package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func modelTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	originalMemory := probeAvailableMem
	probeAvailableMem = func() int { return 1 << 20 }
	t.Cleanup(func() { probeAvailableMem = originalMemory })
	root := t.TempDir()
	store, err := openTestStore(t, filepath.Join(root, "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rt := &Runtime{ctx: ctx, cancel: cancel, store: store, logger: log.New(io.Discard, "", 0), settingsPath: filepath.Join(root, "settings.json"), cfg: Config{ModelCacheRoot: root, CassiniBin: filepath.Join(root, "cassini"), DBPath: filepath.Join(root, "jobs.sqlite3")}}
	rt.setSettings(STTSettings{Quality: sttQualityFast, DeviceOverride: "cpu"})
	script := `#!/bin/sh
set -eu
case "$2" in
 list) cat "$CASSINI_CACHE_ROOT/inventory.json" ;;
 install)
  printf '%s\n' '{"version":1,"phase":"downloading","completed_bytes":5,"total_bytes":10}'
  if [ -e "$CASSINI_CACHE_ROOT/wait" ]; then sleep 30; fi
  printf '%s\n' '{"version":1,"phase":"installed","completed_bytes":10,"total_bytes":10}' ;;
 probe)
  printf '%s\n' '{"version":1,"phase":"checking"}'
  if [ -e "$CASSINI_CACHE_ROOT/fail-probe" ]; then echo 'probe refused' >&2; exit 1; fi
  printf '%s\n' '{"version":1,"phase":"ready"}' ;;
 prune-retired) shift 2; echo "$*" >> "$CASSINI_CACHE_ROOT/pruned" ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(rt.cfg.CassiniBin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	writeModelInventory(t, rt, false, false)
	t.Cleanup(func() { cancel(); rt.workerWG.Wait(); store.Close() })
	return rt
}
func writeModelInventory(t *testing.T, rt *Runtime, installed, ready bool) modelInfo {
	t.Helper()
	m := modelInfo{ID: modelParakeet110M, Revision: strings.Repeat("a", 64), Installed: installed, Ready: ready, Device: "cpu"}
	b, _ := json.Marshal([]modelInfo{m})
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), b, 0644); err != nil {
		t.Fatal(err)
	}
	return m
}
func modelRequest(rt *Runtime, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	rt.modelsHandler(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}
func awaitModelState(t *testing.T, rt *Runtime, want string) modelJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := rt.modelJobs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 1 && jobs[0].State == want {
			return jobs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	jobs, _ := rt.modelJobs(context.Background())
	t.Fatalf("want %s; jobs=%+v", want, jobs)
	return modelJob{}
}
func TestModelRoutesUnderBothMountsAndDuplicateInstall(t *testing.T) {
	for _, base := range []string{"/", "/operator"} {
		t.Run(base, func(t *testing.T) {
			rt := modelTestRuntime(t)
			rt.cfg.BasePath = base
			api := http.NewServeMux()
			api.HandleFunc("/settings/models", rt.modelsHandler)
			api.HandleFunc("/settings/models/", rt.modelsHandler)
			root := http.NewServeMux()
			mountBasePathOnto(root, base, api, []string{"/settings/models", "/settings/models/"})
			rec := httptest.NewRecorder()
			root.ServeHTTP(rec, httptest.NewRequest("GET", strings.TrimRight(base, "/")+"/settings/models?device=cpu", nil))
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "downloads_allowed") {
				t.Fatalf("inventory: %d %s", rec.Code, rec.Body.String())
			}
			for i := 0; i < 2; i++ {
				rec = httptest.NewRecorder()
				root.ServeHTTP(rec, httptest.NewRequest("POST", strings.TrimRight(base, "/")+"/settings/models/install", strings.NewReader(fmt.Sprintf(`{"model":%q,"device":"cpu"}`, modelParakeet110M))))
				if rec.Code != 202 {
					t.Fatalf("install: %d %s", rec.Code, rec.Body.String())
				}
				// Through the AppAPI proxy a Location on a 202 becomes a 302
				// the browser follows outside the proxy, to a 404.
				if got := rec.Header().Get("Location"); got != "" {
					t.Fatalf("install answered Location %q; the browser would follow it", got)
				}
			}
			jobs, err := rt.modelJobs(rt.ctx)
			if err != nil || len(jobs) != 1 {
				t.Fatalf("duplicates: %v %v", jobs, err)
			}
			if rt.currentSettings().TranscriptionEnabled {
				t.Fatal("installation enabled transcription")
			}
		})
	}
}
func TestModelPolicyAndActivation(t *testing.T) {
	rt := modelTestRuntime(t)
	rt.cfg.DisallowModelDownload = true
	rec := modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cpu"}`, modelParakeet110M))
	if rec.Code != 403 {
		t.Fatalf("airgap download accepted: %d", rec.Code)
	}
	m := writeModelInventory(t, rt, true, false)
	update := fmt.Sprintf(`{"quality":"fast","transcription_enabled":true,"active_model":%q,"active_revision":%q,"device_override":"cpu"}`, m.ID, m.Revision)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(update)))
	if rec.Code != 409 || rt.currentSettings().TranscriptionEnabled {
		t.Fatalf("unready activation: %d %s", rec.Code, rec.Body.String())
	}
	writeModelInventory(t, rt, true, true)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(update)))
	if rec.Code != 200 || !rt.currentSettings().TranscriptionEnabled {
		t.Fatalf("offline activation: %d %s", rec.Code, rec.Body.String())
	}
	writeModelInventory(t, rt, false, false)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(`{"quality":"fast","transcription_enabled":false}`)))
	if rec.Code != 200 || rt.currentSettings().TranscriptionEnabled {
		t.Fatal("cannot disable with unavailable model")
	}
}
func TestCohereCUDAInstallAndActivation(t *testing.T) {
	rt := modelTestRuntime(t)
	t.Setenv(envSTTCUDACapable, "1")
	stubNVIDIADevice(t, true)
	m := modelInfo{ID: modelCohereNanoQ4KM, Kind: "speech", Revision: "r1", Device: "cuda", Installed: true, Ready: true}
	inventory, err := json.Marshal([]modelInfo{m, {ID: modelParakeet110M, Kind: "speech", Revision: "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), inventory, 0644); err != nil {
		t.Fatal(err)
	}
	rec := modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cuda"}`, m.ID))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("CUDA install: %d %s", rec.Code, rec.Body.String())
	}
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cuda"}`, modelParakeet110M))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("CPU-only model accepted on CUDA: %d %s", rec.Code, rec.Body.String())
	}
	update := fmt.Sprintf(`{"quality":"balanced","transcription_enabled":true,"active_model":%q,"active_revision":%q,"device_override":"cuda"}`, m.ID, m.Revision)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(update)))
	if rec.Code != http.StatusOK || rt.currentSettings().ActiveModel != m.ID {
		t.Fatalf("CUDA activation: %d %s", rec.Code, rec.Body.String())
	}
}

func TestModelCancelRetryAndRecovery(t *testing.T) {
	rt := modelTestRuntime(t)
	m := writeModelInventory(t, rt, false, false)
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "wait"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	job, err := rt.enqueueModel(rt.ctx, m, "cpu")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an installation interrupted by a previous operator process.
	job.State = "unpacking"
	if err := rt.updateModelJob(job); err != nil {
		t.Fatal(err)
	}
	rt.startModelWorker()
	active := awaitModelState(t, rt, "downloading")
	if active.Progress.Completed != 5 {
		t.Fatalf("progress not persisted: %+v", active)
	}
	rec := modelRequest(rt, "POST", "/settings/models/jobs/"+job.ID+"/cancel", "")
	if rec.Code != 202 {
		t.Fatalf("cancel: %d", rec.Code)
	}
	awaitModelState(t, rt, "cancelled")
	os.Remove(filepath.Join(rt.cfg.ModelCacheRoot, "wait"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = modelRequest(rt, "POST", "/settings/models/jobs/"+job.ID+"/retry", "")
		if rec.Code == 202 {
			break
		}
		if rec.Code != 409 || time.Now().After(deadline) {
			t.Fatalf("retry: %d %s", rec.Code, rec.Body.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	awaitModelState(t, rt, "ready")
	if rt.currentSettings().TranscriptionEnabled {
		t.Fatal("completion activated transcription")
	}
}
func TestModelProbeFailureIsNotReady(t *testing.T) {
	rt := modelTestRuntime(t)
	m := writeModelInventory(t, rt, true, false)
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "fail-probe"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	j, err := rt.enqueueModel(rt.ctx, m, "cpu")
	if err != nil {
		t.Fatal(err)
	}
	rt.runModelJob(j)
	failed := awaitModelState(t, rt, "failed")
	if !strings.Contains(failed.Error, "probe refused") {
		t.Fatalf("lost error: %+v", failed)
	}
}

// An install whose settings moved off a retired model to a tier its replacement
// does not serve keeps that model's files until the model it uses now prunes
// them. The model worker prunes for the active model once it is ready: at
// start, after a settings change, and after an install check passes. A busy
// admission gate postpones the prune to the next tick instead of dropping it,
// and nothing is pruned that the active model can still stand in with.
func TestActiveSpeechModelPrunesRetiredModels(t *testing.T) {
	rt := modelTestRuntime(t)
	pruned := filepath.Join(rt.cfg.ModelCacheRoot, "pruned")
	prunes := func() string {
		t.Helper()
		b, err := os.ReadFile(pruned)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		_ = os.Remove(pruned)
		return string(b)
	}
	fp32 := modelInfo{ID: modelParakeetUltraFp32, Revision: strings.Repeat("b", 64), Device: "cpu", Kind: "speech", Replaces: []string{modelParakeetV3Fp32}}
	inventory := func(ready bool, retired ...string) {
		t.Helper()
		m := fp32
		m.Installed, m.Ready = true, ready
		models := []modelInfo{m}
		for _, id := range retired {
			by := modelParakeetUltraInt8
			if id == modelParakeetV3Fp32 {
				by = modelParakeetUltraFp32
			}
			models = append(models, modelInfo{ID: id, Revision: strings.Repeat("c", 64), Device: "cpu", Kind: "speech", Installed: true, ReplacedBy: by})
		}
		b, _ := json.Marshal(models)
		if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		rt.invalidateModelInventory()
	}
	want := fp32.ID + " --revision " + fp32.Revision + " --cache-root " + rt.cfg.ModelCacheRoot + " --device cpu\n"
	best := STTSettings{TranscriptionEnabled: true, ActiveModel: fp32.ID, ActiveRevision: fp32.Revision, Quality: sttQualityBest, DeviceOverride: deviceCPU, Source: sttSourceUser}

	// Not ready yet: nothing is pruned, and only its passed check asks again.
	inventory(false, modelParakeetUltraInt8V1)
	rt.setSettings(best)
	rt.pruneRetiredSpeechModels(rt.ctx)
	inventory(true, modelParakeetUltraInt8V1)
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != "" {
		t.Fatalf("pruned before the active model was ready: %q", got)
	}
	inventory(false, modelParakeetUltraInt8V1)
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "fail-probe"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	j, err := rt.ensureModelInstall(rt.ctx, fp32, "cpu", true)
	if err != nil {
		t.Fatal(err)
	}
	rt.runModelJob(j)
	awaitModelState(t, rt, "failed")
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != "" {
		t.Fatalf("a failed check pruned: %q", got)
	}
	_ = os.Remove(filepath.Join(rt.cfg.ModelCacheRoot, "fail-probe"))
	if j, err = rt.ensureModelInstall(rt.ctx, fp32, "cpu", true); err != nil {
		t.Fatal(err)
	}
	rt.runModelJob(j)
	awaitModelState(t, rt, "ready")
	inventory(true, modelParakeetUltraInt8V1)
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != want {
		t.Fatalf("after the active model's check pruned %q, want %q", got, want)
	}

	// A settings change to a model that is already ready prunes too, and a
	// build holding the gate postpones it to the next tick.
	inventory(true, modelParakeetV3Int8)
	rt.setSettings(best)
	rt.buildExecutionMu.Lock()
	rt.pruneRetiredSpeechModels(rt.ctx)
	rt.buildExecutionMu.Unlock()
	if got := prunes(); got != "" {
		t.Fatalf("pruned while a build held the gate: %q", got)
	}
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != want {
		t.Fatalf("the tick after the build pruned %q, want %q", got, want)
	}
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != "" {
		t.Fatalf("pruned again without a request: %q", got)
	}

	// Retired files the active model can still stand in with, or none at all,
	// start no prune; nor does disabled transcription.
	for _, retired := range [][]string{{modelParakeetV3Fp32}, nil} {
		inventory(true, retired...)
		rt.setSettings(best)
		rt.pruneRetiredSpeechModels(rt.ctx)
		if got := prunes(); got != "" {
			t.Fatalf("pruned with retired %v: %q", retired, got)
		}
	}
	inventory(true, modelParakeetUltraInt8V1)
	off := best
	off.TranscriptionEnabled = false
	rt.setSettings(off)
	rt.pruneRetiredSpeechModels(rt.ctx)
	if got := prunes(); got != "" {
		t.Fatalf("pruned with transcription off: %q", got)
	}
}

// The speaker separation model is installed like a speech model, on the CPU,
// and can never become the transcription model.
func TestDiarizerInstallsOnTheCPUAndNeverTranscribes(t *testing.T) {
	rt := modelTestRuntime(t)
	supported := true
	diarizer := modelInfo{ID: defaultDiarizationModel, Kind: modelKindDiarization, Revision: strings.Repeat("c", 64), Installed: true, Ready: true, Device: "cpu", RuntimeSupported: &supported}
	speech := modelInfo{ID: modelParakeet110M, Kind: "speech", Revision: strings.Repeat("a", 64), Device: "cpu"}
	b, _ := json.Marshal([]modelInfo{speech, diarizer})
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), b, 0644); err != nil {
		t.Fatal(err)
	}

	rec := modelRequest(rt, "GET", "/settings/models?device=cpu", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kind":"diarization"`) || !strings.Contains(rec.Body.String(), `"runtime_supported":true`) {
		t.Fatalf("inventory lost the kind: %d %s", rec.Code, rec.Body.String())
	}
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cuda"}`, diarizer.ID))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "CPU") {
		t.Fatalf("cuda install: %d %s", rec.Code, rec.Body.String())
	}
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cpu"}`, diarizer.ID))
	if rec.Code != 202 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body.String())
	}
	rt.startModelWorker()
	if j := awaitModelState(t, rt, "ready"); j.Model != diarizer.ID || j.Device != "cpu" {
		t.Fatalf("job = %+v", j)
	}

	// Ready, but not a speech model: transcription cannot be switched to it.
	update := fmt.Sprintf(`{"quality":"fast","transcription_enabled":true,"active_model":%q,"active_revision":%q,"device_override":"cpu"}`, diarizer.ID, diarizer.Revision)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(update)))
	if rec.Code != 409 || rt.currentSettings().TranscriptionEnabled {
		t.Fatalf("diarizer activated as the transcription model: %d %s", rec.Code, rec.Body.String())
	}

	// Its runtime check waits for the memory a diarizer needs, not a speech model's.
	limits := resourceLimitsFromEnv()
	if got, int8 := limits.minFreeMemForBuild("cpu", diarizer.ID), limits.minFreeMemForBuild("cpu", modelParakeetUltraInt8); got >= int8 {
		t.Fatalf("diarizer probe floor = %d MB, not below an Ultra int8 build's %d MB", got, int8)
	}
}

// The topic suggestions model is an optional download like the diarizer: CPU
// only, never the transcription model, and its probe is admitted at its own
// 1536 MiB rather than the 3584 MiB an unknown model is charged.
func TestEmbeddingModelInstallsOnTheCPUAndNeverTranscribes(t *testing.T) {
	rt := modelTestRuntime(t)
	supported := true
	embedder := modelInfo{ID: defaultEmbeddingModel, Kind: modelKindEmbedding, Revision: strings.Repeat("e", 64), Installed: true, Ready: true, Device: "cpu", RuntimeSupported: &supported}
	speech := modelInfo{ID: modelParakeet110M, Kind: "speech", Revision: strings.Repeat("a", 64), Device: "cpu"}
	b, _ := json.Marshal([]modelInfo{speech, embedder})
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), b, 0644); err != nil {
		t.Fatal(err)
	}

	// Settings is offered the model only once the preview is unlocked.
	rec := modelRequest(rt, "GET", "/settings/models?device=cpu", "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), embedder.ID) || !strings.Contains(rec.Body.String(), speech.ID) {
		t.Fatalf("the locked inventory offers the model: %d %s", rec.Code, rec.Body.String())
	}
	preview := topicsPreviewStore(t, rt)
	// Nor can it be installed through the API.
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cpu"}`, embedder.ID))
	if jobs, _ := rt.modelJobs(context.Background()); rec.Code != 400 || len(jobs) != 0 {
		t.Fatalf("locked install: %d %s, jobs %+v", rec.Code, rec.Body.String(), jobs)
	}
	if err := preview.setTopicsPreviewUnlocked(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	rec = modelRequest(rt, "GET", "/settings/models?device=cpu", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kind":"embedding"`) || !strings.Contains(rec.Body.String(), `"runtime_supported":true`) {
		t.Fatalf("inventory lost the kind: %d %s", rec.Code, rec.Body.String())
	}
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cuda"}`, embedder.ID))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "CPU") {
		t.Fatalf("cuda install: %d %s", rec.Code, rec.Body.String())
	}
	rec = modelRequest(rt, "POST", "/settings/models/install", fmt.Sprintf(`{"model":%q,"device":"cpu"}`, embedder.ID))
	if rec.Code != 202 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body.String())
	}
	rt.startModelWorker()
	if j := awaitModelState(t, rt, "ready"); j.Model != embedder.ID || j.Device != "cpu" {
		t.Fatalf("job = %+v", j)
	}
	// Locked again, the installed model and its job are kept but not listed.
	if err := preview.setTopicsPreviewUnlocked(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	rec = modelRequest(rt, "GET", "/settings/models?device=cpu", "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), embedder.ID) {
		t.Fatalf("the locked inventory lists the model or its job: %d %s", rec.Code, rec.Body.String())
	}
	jobs, err := rt.modelJobs(context.Background())
	if err != nil || len(jobs) != 1 || jobs[0].State != "ready" {
		t.Fatalf("locking dropped the install: %+v %v", jobs, err)
	}
	// Its job cannot be read or retried; it can still be cancelled.
	if rec = modelRequest(rt, "GET", "/settings/models/jobs/"+jobs[0].ID, ""); rec.Code != 404 {
		t.Fatalf("locked job read: %d %s", rec.Code, rec.Body.String())
	}
	if rec = modelRequest(rt, "POST", "/settings/models/jobs/"+jobs[0].ID+"/retry", ""); rec.Code != 404 {
		t.Fatalf("locked job retry: %d %s", rec.Code, rec.Body.String())
	}
	if rec = modelRequest(rt, "POST", "/settings/models/jobs/"+jobs[0].ID+"/cancel", ""); rec.Code != 200 {
		t.Fatalf("locked job cancel: %d %s", rec.Code, rec.Body.String())
	}

	update := fmt.Sprintf(`{"quality":"fast","transcription_enabled":true,"active_model":%q,"active_revision":%q,"device_override":"cpu"}`, embedder.ID, embedder.Revision)
	rec = httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest("PUT", "/settings", strings.NewReader(update)))
	if rec.Code != 409 || rt.currentSettings().TranscriptionEnabled {
		t.Fatalf("embedding model activated as the transcription model: %d %s", rec.Code, rec.Body.String())
	}

	if got := modelBuildPeakMB(embedder.ID); got != 1536 {
		t.Fatalf("modelBuildPeakMB(%s) = %d, want 1536", embedder.ID, got)
	}
	limits := resourceLimitsFromEnv()
	if got, unknown := limits.minFreeMemForBuild("cpu", embedder.ID), limits.minFreeMemForBuild("cpu", "some-unknown-model"); got >= unknown {
		t.Fatalf("embedding probe floor = %d MB, not below an unknown model's %d MB", got, unknown)
	}
}
