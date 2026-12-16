package cassini

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"gocassini/internal/modelstore"
	"gocassini/internal/topics"
	"gocassini/internal/transcribe"
)

type modelView struct {
	modelstore.Model
	Revision       string `json:"revision"`
	DownloadBytes  int64  `json:"download_bytes"`
	InstalledBytes int64  `json:"installed_bytes"`
	Installed      bool   `json:"installed"`
	Ready          bool   `json:"ready"`
	Device         string `json:"device"`
	// RuntimeSupported is set for diarization and embedding models only:
	// whether this binary's native runtime can run them at all.
	RuntimeSupported *bool `json:"runtime_supported,omitempty"`
	// ReplacedBy is set on a retired model an install still has: the shipped
	// model that replaced it, which it can stand in for until that one is
	// ready. Such a row is never offered for install or selection.
	ReplacedBy string `json:"replaced_by,omitempty"`
}

// listModelView is one `models list` row. A speech model counts its VAD in
// the sizes and is ready once it passed the runtime check on the device. A
// diarizer always runs on the CPU, has nothing to pair with, and is ready when
// it is installed and the runtime supports Nemotron: that is cheap to check
// on every listing and, unlike a receipt, survives an upgrade. An embedding
// model is CPU only too, and ready when installed, the ONNX Runtime library
// loads with the API version the binding needs, and its probe passed: a
// receipt bound to topics.ReadyFingerprint, never to the boot or the image,
// whose probe compares vectors with a reference and so is a quality gate. A
// receipt bound to the runtime fingerprint would turn topic suggestions off
// after every reboot and every image upgrade.
func listModelView(s *modelstore.Store, m modelstore.Model, device string) modelView {
	var dl, installed int64
	for _, c := range s.Components(m) {
		d, n := s.Catalogue.Sizes(c)
		dl += d
		installed += n
	}
	view := modelView{Model: m, Revision: m.Revision, DownloadBytes: dl, InstalledBytes: installed, Installed: s.Complete(m) == nil, Device: device}
	if m.Kind == modelstore.KindDiarization {
		supported := diarizationRuntimeFn()
		view.RuntimeSupported = &supported
		view.Device = "cpu"
		view.Ready = view.Installed && supported
		return view
	}
	if m.Kind == modelstore.KindEmbedding {
		supported := embeddingRuntimeFn()
		view.RuntimeSupported = &supported
		view.Device = "cpu"
		view.Ready = view.Installed && supported && s.Ready(m, "cpu", topics.ReadyFingerprint)
		return view
	}
	view.Ready = s.Ready(m, device, transcribe.ModelRuntimeFingerprint(m, device))
	return view
}

// Seams so the command can be tested without the native runtime.
var (
	diarizationRuntimeFn   = transcribe.HasDiarizationRuntime
	probeInstalledModelFn  = transcribe.ProbeInstalledModel
	probeInstalledDiarizer = transcribe.ProbeInstalledDiarizer
	embeddingRuntimeFn     = func() bool { return topics.RuntimeCheck() == nil }
	probeInstalledEmbedder = topics.ProbeInstalled
)

func commandModelStore(root string, enc *json.Encoder, stderr io.Writer, progressJSON bool) *modelstore.Store {
	s := modelstore.New(root)
	switch strings.ToLower(os.Getenv("CASSINI_DISALLOW_MODEL_DOWNLOAD")) {
	case "1", "true", "yes":
		s.NoDownload = true
	}
	s.Progress = func(p modelstore.Progress) {
		if progressJSON {
			_ = enc.Encode(p)
		} else {
			fmt.Fprintf(stderr, "%s %s: %d / %d bytes\n", p.Phase, p.File, p.Completed, p.Total)
		}
	}
	return s
}

func runModels(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "install-title" {
		return runInstallTitle(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: cassini models list|install|install-title|probe|pack|import|prune-retired [model] [options]")
		// Topic suggestions are an unannounced preview: their model is not
		// named here (docs/proposals/automatic-tagging/release-notes-draft.md).
		fmt.Fprintln(stderr, "Models are speech models (installed with their VAD) and the speaker separation model "+transcribe.DefaultDiarizationModelID+".")
		return 2
	}
	command := args[0]
	fs := flag.NewFlagSet("cassini models "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("cache-root", transcribe.DefaultCacheDir(), "persistent operator model cache root")
	revision := fs.String("revision", "", "pinned model revision (models list --json)")
	modelID := fs.String("model", "", "model ID, required for raw-file import")
	device := fs.String("device", "cpu", "target device: cpu or cuda")
	from := fs.String("from", "", "local pack, original tar.bz2, extracted directory, or a single-file model's file (.zst or decompressed)")
	vad := fs.String("vad", "", "local Silero VAD file (or .zst), for raw import")
	out := fs.String("out", "", "output model pack path")
	jsonOutput := fs.Bool("json", false, "machine-readable inventory/result")
	progressJSON := fs.Bool("progress-json", false, "versioned JSON progress events")
	noProbe := fs.Bool("no-probe", false, "install bytes only; readiness requires a later models probe")
	parse := args[1:]
	if len(parse) > 0 && !strings.HasPrefix(parse[0], "-") {
		parse = append(append([]string{}, parse[1:]...), parse[0])
	}
	if err := fs.Parse(parse); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "expected at most one model ID")
		return 2
	}
	if fs.NArg() == 1 {
		if *modelID != "" {
			fmt.Fprintln(stderr, "specify the model only once")
			return 2
		}
		*modelID = fs.Arg(0)
	}
	enc := json.NewEncoder(stdout)
	s := commandModelStore(*root, enc, stderr, *progressJSON)
	fail := func(err error) int { fmt.Fprintln(stderr, "models:", err); return 1 }
	if err := s.Catalogue.Validate(); err != nil {
		return fail(err)
	}
	if *device != "cpu" && *device != "cuda" {
		return fail(fmt.Errorf("device must be cpu or cuda"))
	}
	if command == "list" {
		views := []modelView{}
		for _, m := range s.Catalogue.Models {
			if m.Kind == modelstore.KindVAD {
				continue
			}
			views = append(views, listModelView(s, m, *device))
		}
		// A retired model is listed only while its files are installed, so a
		// build can stand in with it; nothing else ever lists one.
		for _, m := range s.Catalogue.Retired {
			if s.Complete(m) != nil || (*device == "cuda" && !transcribe.SupportsCUDA(transcribe.ModelID(m.ID))) {
				continue
			}
			view := listModelView(s, m, *device)
			if r, ok := s.Catalogue.Replacement(m.ID); ok {
				view.ReplacedBy = r.ID
			}
			views = append(views, view)
		}
		if *jsonOutput {
			if err := enc.Encode(views); err != nil {
				return fail(err)
			}
		} else {
			for _, v := range views {
				line := fmt.Sprintf("%s  %s  %s  installed=%t ready=%t download=%d bytes", v.ID, v.Kind, v.Revision, v.Installed, v.Ready, v.DownloadBytes)
				if v.RuntimeSupported != nil && !*v.RuntimeSupported {
					line += "  (this runtime cannot run it)"
				}
				if v.ReplacedBy != "" {
					line += fmt.Sprintf("  (retired; stands in for %s until it is ready)", v.ReplacedBy)
				}
				fmt.Fprintln(stdout, line)
			}
		}
		return 0
	}
	isPack := false
	if command == "import" {
		if *from == "" {
			return fail(fmt.Errorf("--from is required"))
		}
		if p, err := modelstore.PackIdentity(*from); err == nil {
			if (*modelID != "" && *modelID != p.Model) || (*revision != "" && *revision != p.Revision) {
				return fail(fmt.Errorf("explicit model/revision does not match package"))
			}
			*modelID = p.Model
			*revision = p.Revision
			isPack = true
		} else if *modelID == "" || *revision == "" {
			return fail(fmt.Errorf("raw-file import requires --model and --revision; package: %w", err))
		}
	}
	// Only a runtime check reaches a retired model, for the stand-in an
	// install with its files may run: install, import and pack refuse it, so
	// nothing ever downloads one.
	m, err := s.Catalogue.Model(*modelID, *revision)
	if command == "probe" {
		m, _, err = s.Catalogue.Lookup(*modelID, *revision)
	}
	if err != nil {
		if r, ok := s.Catalogue.Replacement(*modelID); ok {
			return fail(fmt.Errorf("%s is retired and is never installed; %s replaced it", *modelID, r.ID))
		}
		return fail(err)
	}
	if m.Kind == modelstore.KindVAD {
		return fail(fmt.Errorf("select a speech, diarization or embedding model; VAD is included with speech models automatically"))
	}
	diarizer := m.Kind == modelstore.KindDiarization
	embedder := m.Kind == modelstore.KindEmbedding
	if command == "prune-retired" {
		// Retired models are removed by their replacement's runtime check. An
		// install whose settings moved to another tier or device never runs
		// that check, so the model it uses now reclaims them once it is ready:
		// none of them can stand in for it.
		if m.Kind != modelstore.KindSpeech {
			return fail(fmt.Errorf("%s is not a speech model", m.ID))
		}
		if !listModelView(s, m, *device).Ready {
			return fail(fmt.Errorf("%s has not passed its runtime check on %s; retired models are kept until it has", m.ID, *device))
		}
		removed, err := transcribe.RemoveStaleRetiredModels(ctx, s, m)
		for _, id := range removed {
			fmt.Fprintf(stderr, "models: removed retired %s, which cannot stand in for %s\n", id, m.ID)
		}
		if err != nil {
			return fail(err)
		}
		return 0
	}
	if (diarizer || embedder) && *device != "cpu" && command != "pack" {
		return fail(fmt.Errorf("%s runs on the CPU only; omit --device", m.ID))
	}
	switch command {
	case "pack":
		if *out == "" {
			return fail(fmt.Errorf("--out is required"))
		}
		if err := s.Pack(ctx, m, *out); err != nil {
			return fail(err)
		}
		return 0
	case "import":
		err = s.Import(ctx, m, modelstore.ImportOptions{From: *from, VAD: *vad, Pack: isPack})
	case "install":
		err = s.Acquire(ctx, m)
	case "probe":
		err = s.Complete(m)
	default:
		return fail(fmt.Errorf("unknown models command %q", command))
	}
	if err != nil {
		return fail(err)
	}
	if !*noProbe {
		s.Progress(modelstore.Progress{Version: 1, Phase: "checking"})
		switch {
		case diarizer:
			err = probeInstalledDiarizer(ctx, s, m)
		case embedder:
			threads, warn := topics.Threads(transcribe.DefaultNumThreads())
			if warn != nil {
				fmt.Fprintln(stderr, "models:", warn)
			}
			// The probe is the model's quality gate: only a pass makes it
			// ready, and a failure takes readiness away. Waiting (memory, a
			// cancelled wait for the lock) says nothing about the model. The
			// receipt changes under the inference lock, so probes record in
			// the order they ran.
			err = probeInstalledEmbedder(ctx, s, m, threads, func(err error) error {
				switch {
				case err == nil:
					return s.MarkReady(m, "cpu", topics.ReadyFingerprint)
				case !errors.Is(err, transcribe.ErrRuntimeCheckDeferred) && ctx.Err() == nil:
					return s.ClearReady(m, "cpu")
				}
				return nil
			})
		default:
			err = probeInstalledModelFn(ctx, s, m, *device)
		}
		if err != nil {
			if errors.Is(err, transcribe.ErrRuntimeCheckDeferred) {
				fmt.Fprintln(stderr, "models:", err)
				return exitTempFail
			}
			return fail(fmt.Errorf("files installed, but runtime check failed: %w", err))
		}
		// The model it replaces is loaded only as its stand-in, while it is
		// not ready; reclaim those files now that it is known to run. This
		// waits for a build that is still standing in with them.
		removed, err := transcribe.RemoveReplacedModels(ctx, s, m)
		if err != nil {
			fmt.Fprintln(stderr, "models: warning:", err)
		}
		for _, id := range removed {
			fmt.Fprintf(stderr, "models: removed %s, which %s replaces\n", id, m.ID)
		}
		s.Progress(modelstore.Progress{Version: 1, Phase: "ready"})
	}
	if *jsonOutput {
		returnCode := enc.Encode(map[string]any{"model": m.ID, "revision": m.Revision, "ready": listModelView(s, m, *device).Ready})
		if returnCode != nil {
			return fail(returnCode)
		}
	}
	return 0
}

// exitTempFail (EX_TEMPFAIL) tells the operator a runtime check was refused for
// lack of memory and can be retried later.
const exitTempFail = 75
