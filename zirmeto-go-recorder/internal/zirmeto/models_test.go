package zirmeto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"zirmeto-nc/internal/modelstore"
	"zirmeto-nc/internal/topics"
	"zirmeto-nc/internal/transcribe"
)

// fakeInstallShipped publishes a shipped model's receipt over sparse files of
// the catalogue sizes, which is all Installed() checks.
func fakeInstallShipped(t *testing.T, root, id string) modelstore.Model {
	t.Helper()
	m, err := modelstore.Shipped().Model(id, "")
	if err != nil {
		t.Fatal(err)
	}
	return fakeInstall(t, root, m)
}

// fakeInstallRetired does the same for a retired model, as an install upgraded
// from a version that shipped it still has it.
func fakeInstallRetired(t *testing.T, root, id string) modelstore.Model {
	t.Helper()
	m, err := modelstore.Shipped().RetiredModel(id, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.VADRevision != "" {
		v, err := modelstore.Shipped().Model(modelstore.VADModelID, m.VADRevision)
		if err != nil {
			t.Fatal(err)
		}
		fakeInstall(t, root, v)
	}
	return fakeInstall(t, root, m)
}

func fakeInstall(t *testing.T, root string, m modelstore.Model) modelstore.Model {
	t.Helper()
	s := modelstore.New(root)
	dir := s.Dir(m)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]map[string]int64{}
	for _, f := range m.Files {
		a, _ := s.Catalogue.Artifact(f.Artifact)
		path := filepath.Join(dir, f.Path)
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, a.UncompressedSize); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(path)
		files[f.Path] = map[string]int64{"size": st.Size(), "mtime_ns": st.ModTime().UnixNano()}
	}
	receipt, _ := json.Marshal(map[string]any{"model": m.ID, "revision": m.Revision, "files": files})
	if err := os.WriteFile(filepath.Join(dir, ".zirmeto-model.json"), receipt, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Installed(m); err != nil {
		t.Fatal(err)
	}
	return m
}

func stubModelRuntime(t *testing.T, diarization bool) (asrProbes, diarizerProbes *int) {
	t.Helper()
	asr, diar := 0, 0
	prevRuntime, prevASR, prevDiar := diarizationRuntimeFn, probeInstalledModelFn, probeInstalledDiarizer
	diarizationRuntimeFn = func() bool { return diarization }
	probeInstalledModelFn = func(context.Context, *modelstore.Store, modelstore.Model, string) error { asr++; return nil }
	probeInstalledDiarizer = func(context.Context, *modelstore.Store, modelstore.Model) error { diar++; return nil }
	t.Cleanup(func() {
		diarizationRuntimeFn, probeInstalledModelFn, probeInstalledDiarizer = prevRuntime, prevASR, prevDiar
	})
	stubEmbeddingRuntime(t, true)
	return &asr, &diar
}

// stubEmbeddingRuntime replaces the ONNX Runtime check and the embedder probe.
func stubEmbeddingRuntime(t *testing.T, supported bool) (probes *int) {
	t.Helper()
	n := 0
	prevRuntime, prevProbe := embeddingRuntimeFn, probeInstalledEmbedder
	embeddingRuntimeFn = func() bool { return supported }
	probeInstalledEmbedder = func(_ context.Context, _ *modelstore.Store, _ modelstore.Model, _ int, record func(error) error) error {
		n++
		return record(nil)
	}
	t.Cleanup(func() { embeddingRuntimeFn, probeInstalledEmbedder = prevRuntime, prevProbe })
	return &n
}

func listModels(t *testing.T, root, device string) map[string]modelView {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"list", "--json", "--cache-root", root, "--device", device}, &stdout, &stderr); code != 0 {
		t.Fatalf("models list = %d: %s", code, stderr.String())
	}
	var rows []modelView
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		t.Fatalf("%v: %s", err, stdout.String())
	}
	out := map[string]modelView{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

func TestModelsListShowsTheDiarizerAsItsOwnKind(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()

	views := listModels(t, root, "cuda")
	if _, ok := views["silero-vad"]; ok {
		t.Fatal("the VAD is listed as a model")
	}
	d, ok := views[transcribe.DefaultDiarizationModelID]
	if !ok {
		t.Fatalf("no diarizer in %v", views)
	}
	// Its own download only (no VAD), on the CPU whatever device was asked.
	if d.Kind != modelstore.KindDiarization || d.DownloadBytes != 64915668 || d.InstalledBytes != 103967426 || d.Device != "cpu" || d.Installed || d.Ready || d.RuntimeSupported == nil || !*d.RuntimeSupported {
		t.Fatalf("diarizer row = %+v", d)
	}
	if p := views["parakeet-tdt-ctc-110m-en-int8"]; p.Kind != modelstore.KindSpeech || p.RuntimeSupported != nil || p.Device != "cuda" {
		t.Fatalf("speech row = %+v", p)
	}

	fakeInstallShipped(t, root, transcribe.DefaultDiarizationModelID)
	if d = listModels(t, root, "cpu")[transcribe.DefaultDiarizationModelID]; !d.Installed || !d.Ready {
		t.Fatalf("installed diarizer = %+v, want ready without a probe receipt", d)
	}

	// A runtime without Nemotron: installed, never ready, and the text says why.
	stubModelRuntime(t, false)
	if d = listModels(t, root, "cpu")[transcribe.DefaultDiarizationModelID]; !d.Installed || d.Ready || *d.RuntimeSupported {
		t.Fatalf("unsupported runtime = %+v", d)
	}
	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"list", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	if !strings.Contains(stdout.String(), transcribe.DefaultDiarizationModelID+"  diarization  ") || !strings.Contains(stdout.String(), "this runtime cannot run it") {
		t.Fatalf("text listing:\n%s", stdout.String())
	}
}

func TestModelsProbeChecksADiarizerWithTheDiarizationRuntime(t *testing.T) {
	asr, diar := stubModelRuntime(t, true)
	root := t.TempDir()
	m := fakeInstallShipped(t, root, transcribe.DefaultDiarizationModelID)

	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"probe", m.ID, "--cache-root", root, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	if *asr != 0 || *diar != 1 {
		t.Fatalf("probes: asr=%d diarizer=%d, want the diarizer's only", *asr, *diar)
	}
	if !strings.Contains(stdout.String(), `"ready":true`) {
		t.Fatalf("result: %s", stdout.String())
	}

	stderr.Reset()
	if code := runModels(context.Background(), []string{"install", m.ID, "--cache-root", root, "--device", "cuda"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "CPU only") {
		t.Fatalf("cuda install = %d: %s", code, stderr.String())
	}
	if code := runModels(context.Background(), []string{"install", "silero-vad", "--cache-root", root}, &stdout, &stderr); code == 0 {
		t.Fatal("the VAD was installable on its own")
	}
}

// Parakeet Ultra int8 v2 replaces Ultra int8 v1 and v3 int8. Their files go
// only after v2 passes its runtime check: an upgrade whose new model fails to
// run must not also lose the old files, and one that succeeds reclaims them.
func TestModelsProbeRemovesTheReplacedModelOnlyAfterItRuns(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	for _, id := range []string{"silero-vad", "parakeet-ultra-0.6b-int8-v2"} {
		fakeInstallShipped(t, root, id)
	}
	retiredV1 := filepath.Join(root, "models", "parakeet-ultra-0.6b-int8")
	if err := os.MkdirAll(filepath.Join(retiredV1, strings.Repeat("b", 64)), 0o755); err != nil {
		t.Fatal(err)
	}
	retired := filepath.Join(root, "models", "parakeet-tdt-0.6b-v3-int8")
	if err := os.MkdirAll(filepath.Join(retired, strings.Repeat("a", 64)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retired, "encoder.int8.onnx"), []byte("old archive layout"), 0o644); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(root, "models", "parakeet-tdt-0.6b-v3")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}

	if row := listModels(t, root, "cpu")["parakeet-ultra-0.6b-int8-v2"]; len(row.Replaces) != 2 || row.Replaces[0] != "parakeet-ultra-0.6b-int8" || row.Replaces[1] != "parakeet-tdt-0.6b-v3-int8" {
		t.Fatalf("listed replaces = %v", row.Replaces)
	}

	failing := probeInstalledModelFn
	probeInstalledModelFn = func(context.Context, *modelstore.Store, modelstore.Model, string) error {
		return os.ErrInvalid
	}
	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"probe", "parakeet-ultra-0.6b-int8-v2", "--cache-root", root}, &stdout, &stderr); code == 0 {
		t.Fatal("failing probe succeeded")
	}
	for _, dir := range []string{retiredV1, retired} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("a failed runtime check removed the replaced model %s: %v", dir, err)
		}
	}

	probeInstalledModelFn = failing
	stderr.Reset()
	if code := runModels(context.Background(), []string{"probe", "parakeet-ultra-0.6b-int8-v2", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	for _, dir := range []string{retiredV1, retired} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("replaced model %s still present: %v", dir, err)
		}
	}
	if !strings.Contains(stderr.String(), "removed parakeet-ultra-0.6b-int8") || !strings.Contains(stderr.String(), "removed parakeet-tdt-0.6b-v3-int8") {
		t.Fatalf("stderr: %s", stderr.String())
	}
	// fp32 v3 is replaced by fp32 Ultra, not by this model.
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("removed a model the probed one does not replace: %v", err)
	}
}

// An install whose settings moved off a retired model to a tier its
// replacement does not serve (Best, or CUDA: Ultra fp32) never checks that
// replacement, so the model it uses now reclaims the retired files once it is
// ready. It keeps the retired models it can stand in with, and removes
// nothing before it has passed its own check.
func TestModelsPruneRetiredRemovesOnlyThoseThatCannotStandIn(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	for _, id := range []string{"silero-vad", "parakeet-ultra-0.6b"} {
		fakeInstallShipped(t, root, id)
	}
	for _, id := range []string{"parakeet-ultra-0.6b-int8", "parakeet-tdt-0.6b-v3-int8", "parakeet-tdt-0.6b-v3"} {
		fakeInstallRetired(t, root, id)
	}
	dir := func(id string) string { return filepath.Join(root, "models", id) }

	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"prune-retired", "parakeet-ultra-0.6b", "--cache-root", root}, &stdout, &stderr); code == 0 ||
		!strings.Contains(stderr.String(), "has not passed its runtime check") {
		t.Fatalf("prune before the check = %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(dir("parakeet-ultra-0.6b-int8")); err != nil {
		t.Fatalf("pruned before the model was ready: %v", err)
	}

	if code := runModels(context.Background(), []string{"probe", "parakeet-ultra-0.6b", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	// The probe removed v3 fp32, which Ultra fp32 replaces; the int8 models
	// Ultra int8 v2 replaces are still there.
	for _, id := range []string{"parakeet-ultra-0.6b-int8", "parakeet-tdt-0.6b-v3-int8"} {
		if _, err := os.Stat(dir(id)); err != nil {
			t.Fatalf("the probe removed %s: %v", id, err)
		}
	}
	fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3")
	// The stubbed check writes no readiness receipt; the real one does.
	s := modelstore.New(root)
	ultra, err := s.Catalogue.Model("parakeet-ultra-0.6b", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(ultra, "cpu", transcribe.ModelRuntimeFingerprint(ultra, "cpu")); err != nil {
		t.Fatal(err)
	}

	stderr.Reset()
	if code := runModels(context.Background(), []string{"prune-retired", "parakeet-ultra-0.6b", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("prune = %d: %s", code, stderr.String())
	}
	for _, id := range []string{"parakeet-ultra-0.6b-int8", "parakeet-tdt-0.6b-v3-int8"} {
		if _, err := os.Stat(dir(id)); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", id, err)
		}
		if !strings.Contains(stderr.String(), "removed retired "+id+", which cannot stand in for parakeet-ultra-0.6b") {
			t.Fatalf("stderr: %s", stderr.String())
		}
	}
	if _, err := os.Stat(dir("parakeet-tdt-0.6b-v3")); err != nil {
		t.Fatalf("pruned v3 fp32, which stands in for Ultra fp32: %v", err)
	}
	if code := runModels(context.Background(), []string{"prune-retired", transcribe.DefaultDiarizationModelID, "--cache-root", root}, &stdout, &stderr); code == 0 {
		t.Fatal("pruned for a diarizer")
	}
}

// An install upgraded from a version that shipped Parakeet Ultra int8 v1 or v3
// still has its files until the replacement Ultra model passes its runtime
// check. The inventory lists such a model as its own row, marked with the model
// that replaced it, so the operator can stand in with it; an install without
// those files lists exactly what it did before.
func TestModelsListShowsAnInstalledRetiredModel(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	fakeInstallShipped(t, root, "silero-vad")
	fresh := listModels(t, root, "cpu")
	for id := range fresh {
		if strings.HasPrefix(id, "parakeet-tdt-0.6b-v3") || id == "parakeet-ultra-0.6b-int8" {
			t.Fatalf("an install without retired files lists %s", id)
		}
	}

	fakeInstallRetired(t, root, "parakeet-ultra-0.6b-int8")
	fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3-int8")
	fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3")
	views := listModels(t, root, "cpu")
	if len(views) != len(fresh)+3 {
		t.Fatalf("rows %d, want %d", len(views), len(fresh)+3)
	}
	v1 := views["parakeet-ultra-0.6b-int8"]
	if v1.ReplacedBy != "parakeet-ultra-0.6b-int8-v2" || !v1.Installed || v1.Ready || v1.Revision != "18cb623004dd6c15999b93cb70b14d8a1f6e8f3a2a97ff733f104bfc3494f6a9" || v1.Kind != modelstore.KindSpeech {
		t.Fatalf("retired v1 row = %+v", v1)
	}
	v3 := views["parakeet-tdt-0.6b-v3-int8"]
	if v3.ReplacedBy != "parakeet-ultra-0.6b-int8-v2" || !v3.Installed || v3.Ready || v3.Revision != "5793d0fd397c5778d2cf2126994d58e9d56b1be7c04d13c7a15bb1b4eafb16bf" || v3.Kind != modelstore.KindSpeech {
		t.Fatalf("retired row = %+v", v3)
	}
	if views["parakeet-ultra-0.6b-int8-v2"].ReplacedBy != "" {
		t.Fatal("a shipped model is marked as replaced")
	}

	// `models list --json` emits retired models in catalogue order: Ultra int8
	// v1 ahead of v3 int8.
	var listOut, listErr bytes.Buffer
	if code := runModels(context.Background(), []string{"list", "--json", "--cache-root", root, "--device", "cpu"}, &listOut, &listErr); code != 0 {
		t.Fatalf("models list --json = %d: %s", code, listErr.String())
	}
	var ordered []modelView
	if err := json.Unmarshal(listOut.Bytes(), &ordered); err != nil {
		t.Fatal(err)
	}
	v1Idx, v3Idx := -1, -1
	for i, r := range ordered {
		switch r.ID {
		case "parakeet-ultra-0.6b-int8":
			v1Idx = i
		case "parakeet-tdt-0.6b-v3-int8":
			v3Idx = i
		}
	}
	if v1Idx < 0 || v3Idx < 0 || v1Idx >= v3Idx {
		t.Fatalf("retired order: v1=%d v3=%d in %+v", v1Idx, v3Idx, ordered)
	}

	// Ready once it has passed its runtime check here.
	probeInstalledModelFn = func(_ context.Context, s *modelstore.Store, m modelstore.Model, device string) error {
		return s.MarkReady(m, device, transcribe.ModelRuntimeFingerprint(m, device))
	}
	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"probe", "parakeet-tdt-0.6b-v3-int8", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	if v3 = listModels(t, root, "cpu")["parakeet-tdt-0.6b-v3-int8"]; !v3.Ready {
		t.Fatalf("checked retired row = %+v", v3)
	}

	// CUDA runs only fp32, so only fp32 v3 can stand in there.
	cuda := listModels(t, root, "cuda")
	for _, id := range []string{"parakeet-ultra-0.6b-int8", "parakeet-tdt-0.6b-v3-int8"} {
		if _, ok := cuda[id]; ok {
			t.Fatalf("%s is listed for CUDA", id)
		}
	}
	if cuda["parakeet-tdt-0.6b-v3"].ReplacedBy != "parakeet-ultra-0.6b" {
		t.Fatalf("v3 fp32 on CUDA = %+v", cuda["parakeet-tdt-0.6b-v3"])
	}

	stdout.Reset()
	if code := runModels(context.Background(), []string{"list", "--cache-root", root}, &stdout, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	if !strings.Contains(stdout.String(), "(retired; stands in for parakeet-ultra-0.6b-int8-v2 until it is ready)") {
		t.Fatalf("text listing:\n%s", stdout.String())
	}
}

// A retired model's files can be checked, so a stand-in runs only where it
// works, but nothing installs, imports or packs one: no v3 download ever
// starts.
func TestModelsProbeChecksARetiredModelButNeverInstallsIt(t *testing.T) {
	asr, _ := stubModelRuntime(t, true)
	root := t.TempDir()
	fakeInstallShipped(t, root, "silero-vad")
	fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3-int8")

	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"probe", "parakeet-tdt-0.6b-v3-int8", "--cache-root", root}, &stdout, &stderr); code != 0 || *asr != 1 {
		t.Fatalf("probe = %d (%d checks): %s", code, *asr, stderr.String())
	}
	for _, args := range [][]string{
		{"install", "parakeet-tdt-0.6b-v3-int8"},
		{"install", "parakeet-tdt-0.6b-v3", "--device", "cuda"},
		{"import", "parakeet-tdt-0.6b-v3-int8", "--from", root, "--revision", "5793d0fd397c5778d2cf2126994d58e9d56b1be7c04d13c7a15bb1b4eafb16bf"},
		{"pack", "parakeet-tdt-0.6b-v3-int8", "--out", filepath.Join(t.TempDir(), "v3.pack")},
	} {
		stderr.Reset()
		if code := runModels(context.Background(), append(args, "--cache-root", root), &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "is retired and is never installed") {
			t.Fatalf("%v = %d: %s", args, code, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(root, "downloads")); !os.IsNotExist(err) {
		t.Fatalf("a download started: %v", err)
	}
}

// The operator checks v3 before it stands in while Ultra downloads, and the
// download holds the store lock until it is done. v3 replaces nothing, so its
// check returns at once instead of waiting for that lock.
func TestRetiredModelProbeDoesNotWaitForADownload(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	fakeInstallShipped(t, root, "silero-vad")
	fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3-int8")

	lock, err := os.OpenFile(filepath.Join(root, ".models.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	var stdout, stderr bytes.Buffer
	if code := runModels(ctx, []string{"probe", "parakeet-tdt-0.6b-v3-int8", "--cache-root", root}, &stdout, &stderr); code != 0 || strings.Contains(stderr.String(), "warning") {
		t.Fatalf("probe while a download held the store lock = %d: %s", code, stderr.String())
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("probe waited %s for the store lock", took)
	}
}

// A build holds the inference lock from resolving its model until its last
// recognizer is closed, and it may be standing in with the model Ultra
// replaces. The probe that checks Ultra removes that model's files only once
// it holds the lock itself, so it never pulls them from under such a build.
func TestReplacedModelIsRemovedOnlyUnderTheInferenceLock(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	fakeInstallShipped(t, root, "parakeet-ultra-0.6b-int8-v2")
	fakeInstallShipped(t, root, "silero-vad")
	v1 := fakeInstallRetired(t, root, "parakeet-ultra-0.6b-int8")
	v3 := fakeInstallRetired(t, root, "parakeet-tdt-0.6b-v3-int8")

	unlock, err := transcribe.LockModelRuntime(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	refused := make(chan struct{})
	var once sync.Once
	ctx := transcribe.WithInferenceLockBusy(context.Background(), func() { once.Do(func() { close(refused) }) })
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		var stdout bytes.Buffer
		done <- runModels(ctx, []string{"probe", "parakeet-ultra-0.6b-int8-v2", "--cache-root", root}, &stdout, &stderr)
	}()
	// Wait until the probe has passed and been refused the inference lock:
	// from then on, until unlock, it must not remove anything.
	select {
	case <-refused:
	case code := <-done:
		t.Fatalf("probe finished (%d) without waiting for the inference lock a build held: %s", code, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the probe never reached the inference lock")
	}
	for _, m := range []modelstore.Model{v1, v3} {
		if _, err := os.Stat(modelstore.New(root).Dir(m)); err != nil {
			t.Fatalf("%s removed while a build held the inference lock: %v", m.ID, err)
		}
	}
	unlock()
	if code := <-done; code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	for _, m := range []modelstore.Model{v1, v3} {
		if _, err := os.Stat(filepath.Join(root, "models", m.ID)); !os.IsNotExist(err) {
			t.Fatalf("%s still installed: %v", m.ID, err)
		}
	}
}

// The topic suggestions model is listed as its own kind, on the CPU, and is
// ready once its files are installed, the runtime check passes and its probe
// passed. The probe's receipt names neither the boot nor the image, so a
// reboot or an image upgrade (a new runtime fingerprint) leaves it ready while
// a speech model needs a new probe.
func TestModelsListEmbeddingModelReadyAcrossARuntimeChange(t *testing.T) {
	stubModelRuntime(t, true)
	root := t.TempDir()
	views := listModels(t, root, "cuda")
	e, ok := views[DefaultEmbeddingModelID]
	if !ok {
		t.Fatalf("no embedding model in %v", views)
	}
	if e.Kind != modelstore.KindEmbedding || e.DownloadBytes != 288733465 || e.InstalledBytes != 318909106 || e.Device != "cpu" || e.Installed || e.Ready || e.RuntimeSupported == nil || !*e.RuntimeSupported {
		t.Fatalf("embedding row = %+v", e)
	}

	m := fakeInstallShipped(t, root, DefaultEmbeddingModelID)
	speech := fakeInstallShipped(t, root, "parakeet-tdt-ctc-110m-en-int8")
	fakeInstallShipped(t, root, "silero-vad")
	s := modelstore.New(root)
	if e = listModels(t, root, "cpu")[m.ID]; !e.Installed || e.Ready {
		t.Fatalf("installed but never probed = %+v, want not ready", e)
	}
	if err := s.MarkReady(speech, "cpu", transcribe.ModelRuntimeFingerprint(speech, "cpu")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(m, "cpu", topics.ReadyFingerprint); err != nil {
		t.Fatal(err)
	}
	views = listModels(t, root, "cpu")
	if e = views[m.ID]; !e.Installed || !e.Ready {
		t.Fatalf("probed embedding model = %+v, want ready", e)
	}
	if !views[speech.ID].Ready {
		t.Fatal("the speech model's receipt did not count")
	}

	// A new native library changes the runtime fingerprint, as a reboot (a
	// new boot_id) or an image upgrade does.
	lib := t.TempDir()
	if err := os.WriteFile(filepath.Join(lib, "libonnxruntime.so"), []byte("new runtime"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CASSINI_LIB_DIR", lib)
	views = listModels(t, root, "cpu")
	if views[speech.ID].Ready {
		t.Fatal("the fingerprint did not change; the test proves nothing")
	}
	if e = views[m.ID]; !e.Ready {
		t.Fatalf("after a runtime change the embedding model = %+v, want still ready", e)
	}

	// A runtime the binding cannot load: installed, never ready.
	stubEmbeddingRuntime(t, false)
	if e = listModels(t, root, "cpu")[m.ID]; !e.Installed || e.Ready || *e.RuntimeSupported {
		t.Fatalf("unsupported runtime = %+v", e)
	}
}

// The probe is the embedding model's quality gate: a failing probe makes a
// ready model not ready, and a probe that only had to wait changes nothing.
func TestModelsProbeFailureTakesTheEmbeddingModelOutOfReady(t *testing.T) {
	stubModelRuntime(t, true)
	stubEmbeddingRuntime(t, true)
	root := t.TempDir()
	m := fakeInstallShipped(t, root, DefaultEmbeddingModelID)
	probe := func(err error) int {
		probeInstalledEmbedder = func(_ context.Context, _ *modelstore.Store, _ modelstore.Model, _ int, record func(error) error) error {
			return errors.Join(err, record(err))
		}
		var stdout, stderr bytes.Buffer
		return runModels(context.Background(), []string{"probe", m.ID, "--cache-root", root}, &stdout, &stderr)
	}
	ready := func() bool { return listModels(t, root, "cpu")[m.ID].Ready }
	if code := probe(nil); code != 0 || !ready() {
		t.Fatalf("passing probe: exit %d, ready %v", code, ready())
	}
	if code := probe(transcribe.ErrRuntimeCheckDeferred); code != exitTempFail || !ready() {
		t.Fatalf("deferred probe: exit %d, ready %v; waiting must not change readiness", code, ready())
	}
	if code := probe(fmt.Errorf("%w: probe text 0 has cosine 0.9", topics.ErrModelFault)); code == 0 || ready() {
		t.Fatalf("failing probe: exit %d, ready %v; want a failure and not ready", code, ready())
	}
	if code := probe(nil); code != 0 || !ready() {
		t.Fatalf("passing again: exit %d, ready %v", code, ready())
	}
}

func TestModelsProbeChecksTheEmbeddingModelWithTheEmbedderProbe(t *testing.T) {
	asr, diar := stubModelRuntime(t, true)
	embed := stubEmbeddingRuntime(t, true)
	root := t.TempDir()
	m := fakeInstallShipped(t, root, DefaultEmbeddingModelID)

	var stdout, stderr bytes.Buffer
	if code := runModels(context.Background(), []string{"probe", m.ID, "--cache-root", root, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("probe = %d: %s", code, stderr.String())
	}
	if *asr != 0 || *diar != 0 || *embed != 1 {
		t.Fatalf("probes: asr=%d diarizer=%d embedder=%d, want the embedder's only", *asr, *diar, *embed)
	}
	if !strings.Contains(stdout.String(), `"ready":true`) {
		t.Fatalf("result: %s", stdout.String())
	}
	for _, command := range []string{"install", "probe"} {
		stderr.Reset()
		if code := runModels(context.Background(), []string{command, m.ID, "--cache-root", root, "--device", "cuda"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "CPU only") {
			t.Fatalf("cuda %s = %d: %s", command, code, stderr.String())
		}
	}
	if *embed != 1 {
		t.Fatalf("a refused cuda request ran the probe (%d)", *embed)
	}
}
