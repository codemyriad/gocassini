package transcribe

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/v2/sherpa_onnx"

	"zirmeto-nc/internal/modelstore"
)

// InstalledModel and InstalledVAD never acquire files. Runtime processing uses
// only this store; the old archive helper remains for explicit benchmark tools.
// They also resolve a retired model this binary keeps as a stand-in, from the
// files an install still has.
func InstalledModel(root string, id ModelID, revision string, _ io.Writer) (ModelPaths, error) {
	s := modelstore.New(root)
	m, err := installedCatalogueModel(s, id, revision)
	if err != nil {
		return ModelPaths{}, err
	}
	if err := s.Installed(m); err != nil {
		return ModelPaths{}, fmt.Errorf("model is not installed/verified; use Settings or zirmeto-nc models import: %w", err)
	}
	spec, ok := knownModels[id]
	if !ok {
		return ModelPaths{}, fmt.Errorf("unknown model %s", id)
	}
	// Optional vocabulary is absent in the published int8 revision.
	hasVocab := false
	for _, f := range m.Files {
		if f.Path == spec.BpeVocabFile {
			hasVocab = true
		}
	}
	if !hasVocab {
		spec.BpeVocabFile = ""
	}
	return resolveModelPaths(s.Dir(m), spec, id), nil
}

// ModelReady reports whether shipped model id is installed and has passed its
// runtime check on device under this runtime (`zirmeto-nc models probe`).
func ModelReady(root string, id ModelID, device string) bool {
	s := modelstore.New(root)
	m, err := s.Catalogue.Model(string(id), "")
	return err == nil && s.Ready(m, device, ModelRuntimeFingerprint(m, device))
}
func InstalledVAD(root string, id ModelID, revision string, _ io.Writer) (string, error) {
	s := modelstore.New(root)
	m, err := installedCatalogueModel(s, id, revision)
	if err != nil {
		return "", err
	}
	v, err := s.VAD(m)
	if err != nil {
		return "", err
	}
	if err := s.Installed(v); err != nil {
		return "", fmt.Errorf("Silero VAD is not installed: %w", err)
	}
	return filepath.Join(s.Dir(v), v.Files[0].Path), nil
}

// installedCatalogueModel is the catalogue entry of a model to load: a
// shipped one, or a retired one this binary keeps as a stand-in.
func installedCatalogueModel(s *modelstore.Store, id ModelID, revision string) (modelstore.Model, error) {
	m, retired, err := s.Catalogue.Lookup(string(id), revision)
	if err != nil {
		return modelstore.Model{}, err
	}
	if retired && !knownModels[id].Retired {
		return modelstore.Model{}, fmt.Errorf("model %s is retired; this version does not run it", id)
	}
	return m, nil
}

// RemoveReplacedModels deletes the files of the retired models m replaces
// (modelstore.Store.RemoveReplaced) while holding the inference lock. A build
// holds that lock from resolving its model until its last recognizer is
// closed, and it may be standing in with one of those models, which sherpa
// opens lazily: removing the files without the lock could pull them from
// under it. With nothing to remove it takes neither lock: checking a retired
// model, which replaces nothing, must not wait for the download of the model
// it stands in for, which holds the store lock throughout.
func RemoveReplacedModels(ctx context.Context, s *modelstore.Store, m modelstore.Model) ([]string, error) {
	if !s.HasReplaced(m) {
		return nil, nil
	}
	unlock, err := lockModelRuntime(ctx, s.Root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.RemoveReplaced(ctx, m)
}

// RemoveStaleRetiredModels deletes the retired models that can never stand in
// for m (store.StaleRetired) under the inference lock, as RemoveReplacedModels
// does for the ones m replaces.
func RemoveStaleRetiredModels(ctx context.Context, s *modelstore.Store, m modelstore.Model) ([]string, error) {
	if len(s.StaleRetired(m)) == 0 {
		return nil, nil
	}
	unlock, err := lockModelRuntime(ctx, s.Root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.RemoveStaleRetired(ctx, m)
}

// InstalledDiarizer describes an installed catalogue diarization model. Like
// InstalledVAD it never acquires files, and it trusts the store's receipt: the
// SHA-256 is the catalogue's, which the bytes were verified against when they
// were installed, so nothing rehashes 100 MB per diarization.
func InstalledDiarizer(root, id, revision string) (DiarizationModel, error) {
	s := modelstore.New(root)
	m, err := s.Catalogue.Model(id, revision)
	if err != nil {
		return DiarizationModel{}, err
	}
	if m.Kind != modelstore.KindDiarization {
		return DiarizationModel{}, fmt.Errorf("%s is a %s model, not a diarizer", m.ID, m.Kind)
	}
	if err := s.Installed(m); err != nil {
		state := "is not installed"
		if !errors.Is(err, fs.ErrNotExist) {
			state = fmt.Sprintf("is not installed intact (%v)", err)
		}
		return DiarizationModel{}, fmt.Errorf("%w: the speaker separation model %s %s; %s", ErrDiarizationUnavailable, m.ID, state, DiarizationInstallHint)
	}
	a, err := s.Catalogue.Artifact(m.Files[0].Artifact)
	if err != nil {
		return DiarizationModel{}, err
	}
	path := filepath.Join(s.Dir(m), m.Files[0].Path)
	return DiarizationModel{Path: path, Name: diarizationModelName(path), SHA256: a.UncompressedSHA256}, nil
}

// ProbeInstalledDiarizer is the runtime check of a diarization model: the
// native runtime has Nemotron support, and it loads the installed file and
// runs it over a second of silence. Diarization always runs on the CPU, and
// it writes no readiness receipt: `models list` reports a diarizer ready when
// its bytes are installed and the runtime supports it, which is cheap enough
// to check every time.
func ProbeInstalledDiarizer(ctx context.Context, s *modelstore.Store, m modelstore.Model) error {
	if m.Kind != modelstore.KindDiarization {
		return fmt.Errorf("%s is not a diarization model", m.ID)
	}
	if !HasDiarizationRuntime() {
		return fmt.Errorf("%w: native runtime %q has no Nemotron support", ErrDiarizationUnavailable, sherpa.GetVersion())
	}
	unlock, err := lockModelRuntime(ctx, s.Root)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.Complete(m); err != nil {
		return err
	}
	if err := admitModelProbe(ctx, ModelID(m.ID), "cpu"); err != nil {
		return err
	}
	model, err := InstalledDiarizer(s.Root, m.ID, m.Revision)
	if err != nil {
		return err
	}
	if _, err := diarizeWithSherpa(model, make([]float32, 16000), 16000, DefaultDiarizationThreads); err != nil {
		return err
	}
	return ctx.Err()
}

func ModelRuntimeFingerprint(m modelstore.Model, device string) string {
	// Every new executable or native runtime gets a local readiness recheck;
	// neither affects the identity/path of the weights.
	exe, _ := os.Executable()
	st, _ := os.Stat(exe)
	identity := fmt.Sprintf("%s/%s/%s/%s", runtime.GOOS, runtime.GOARCH, RuntimeVersion(), NativeFrontend(RuntimeVersion()))
	if st != nil {
		identity += fmt.Sprintf("/%d/%d/%s", st.Size(), st.ModTime().UnixNano(), os.Getenv("CUDA_VISIBLE_DEVICES"))
	}
	// A GPU driver or native library replacement rechecks locally too; a
	// reboot alone does not. None of these changes the weight identity.
	if b, e := os.ReadFile("/proc/driver/nvidia/version"); e == nil {
		identity += "/" + string(b)
	}
	var patterns []string
	if dir := os.Getenv("CASSINI_LIB_DIR"); dir != "" {
		patterns = append(patterns, filepath.Join(dir, "libsherpa*"), filepath.Join(dir, "libonnxruntime*"))
	}
	if IsCohereModel(ModelID(m.ID)) {
		lib := ResolveTranscribeLibraryPath(device)
		patterns = append(patterns, lib, filepath.Join(filepath.Dir(lib), "libggml*.so*"))
	}
	for _, pattern := range patterns {
		paths, _ := filepath.Glob(pattern)
		for _, p := range paths {
			if st, e := os.Stat(p); e == nil {
				identity += fmt.Sprintf("/%s/%d/%d", filepath.Base(p), st.Size(), st.ModTime().UnixNano())
			}
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}
func ProbeInstalledModel(ctx context.Context, s *modelstore.Store, m modelstore.Model, device string) error {
	unlock, err := lockModelRuntime(ctx, s.Root)
	if err != nil {
		return err
	}
	defer unlock()
	if device != "cpu" && device != "cuda" {
		return fmt.Errorf("device must be cpu or cuda")
	}
	if device == "cuda" && !SupportsCUDA(ModelID(m.ID)) {
		return fmt.Errorf("model %s does not support CUDA", m.ID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Complete(m); err != nil {
		return err
	}
	if err := admitModelProbe(ctx, ModelID(m.ID), device); err != nil {
		return err
	}
	spec, ok := knownModels[ModelID(m.ID)]
	if !ok {
		return fmt.Errorf("unknown model %s", m.ID)
	}
	hasVocab := false
	for _, f := range m.Files {
		if f.Path == spec.BpeVocabFile {
			hasVocab = true
		}
	}
	if !hasVocab {
		spec.BpeVocabFile = ""
	}
	paths := resolveModelPaths(s.Dir(m), spec, ModelID(m.ID))
	v, _ := s.VAD(m)
	vadPath := filepath.Join(s.Dir(v), v.Files[0].Path)
	var rec SpeechRecognizer
	if IsCohereModel(ModelID(m.ID)) {
		rec, err = NewRecognizerForBackend(CohereBackend, paths, vadPath, device, 1, nil)
	} else {
		rec, err = NewRecognizer(paths, vadPath, device, 1, nil)
	}
	if err != nil {
		return err
	}
	defer rec.Close()
	// Feed silence too: loading the graph alone misses runtime execution errors.
	if _, err = rec.Transcribe(make([]float32, 16000), 16000, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MarkReady(m, device, ModelRuntimeFingerprint(m, device))
}
