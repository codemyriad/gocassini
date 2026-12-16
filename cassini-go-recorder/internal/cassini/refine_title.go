package cassini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gocassini/internal/localtitle"
	"gocassini/internal/modelstore"
	"gocassini/internal/transcribe"
)

// Allow room for the 508 MiB weights, context, compute buffers and host.
const titleRAMMiB = 2048

var titleMemory = transcribe.AvailableModelMemoryMB
var verifiedTitleModel = modelstore.VerifiedTitleModel

func titleCapacity() error {
	if free := titleMemory(); free < titleRAMMiB {
		return fmt.Errorf("need %d MiB available RAM for local titles, have %d", titleRAMMiB, free)
	}
	return nil
}

func runInstallTitle(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	dl, size := modelstore.TitleModelSizes()
	if len(args) != 0 {
		fmt.Fprintf(stderr, "Usage: cassini models install-title\nDownload %s (%d bytes, %d installed). Requires llama-cli, %d MiB free RAM and %d bytes free disk including staging and reserve.\n", modelstore.TitleModelID, dl, size, titleRAMMiB, dl+size+(256<<20))
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
			return 0
		}
		return 2
	}
	if _, err := localtitle.Probe(ctx); err != nil {
		return titleFailure(ctx, stderr, err)
	}
	if err := titleCapacity(); err != nil {
		return titleFailure(ctx, stderr, err)
	}
	fmt.Fprintf(stdout, "Checking %s (download %d bytes if missing, %d installed)\n", modelstore.TitleModelID, dl, size)
	store := commandModelStore(transcribe.DefaultCacheDir(), json.NewEncoder(stdout), stderr, false)
	if err := store.InstallTitleModel(ctx); err != nil {
		return titleFailure(ctx, stderr, err)
	}
	fmt.Fprintln(stdout, "Title model verified")
	return 0
}

func titleFailure(ctx context.Context, w io.Writer, err error) int {
	if errors.Is(ctx.Err(), context.Canceled) {
		fmt.Fprintln(w, "Local title operation cancelled")
		return 130
	}
	fmt.Fprintln(w, "Local title:", err)
	return 1
}

func runRefineTitle(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "Usage: cassini meetings refine-title <bundle.meeting>\nRequires cassini models install-title. No download or summary is performed.")
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
			return 0
		}
		return 2
	}
	title, err := refineBundleTitle(ctx, args[0])
	if err != nil {
		return titleFailure(ctx, stderr, err)
	}
	fmt.Fprintln(stdout, title)
	return 0
}

func eligibleTitle(raw []byte) bool {
	var m struct {
		Kind, State, Title, TitleSource, TitleGeneration, AutomaticTitle string
	}
	if json.Unmarshal(raw, &m) != nil || m.Kind != "meeting" || !bundleIsReady(m.State) || m.AutomaticTitle != "" {
		return false
	}
	switch m.TitleSource {
	case "automatic":
		return true // recorder bundle draft (including titleDate)
	case "meeting-window":
		return m.Title == "" || m.TitleGeneration == "instant" || m.TitleGeneration == "refined"
	case "":
		return m.Title == ""
	}
	return false
}

func refineBundleTitle(ctx context.Context, root string) (string, error) {
	path := filepath.Join(root, "cassini.json")
	original, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !eligibleTitle(raw) {
		return "", errors.New("bundle is not ready or its title is protected")
	}
	transcriptPath := filepath.Join(root, speakersDefaultTranscript)
	t, err := transcribe.ReadTranscriptSpeakers(transcriptPath)
	if err != nil {
		return "", err
	}
	digest, err := t.SHA256()
	if err != nil {
		return "", err
	}
	segments, _ := transcribe.WithoutLowConfidenceWords(t.Segments())
	var text strings.Builder
	for _, seg := range segments {
		text.WriteString(seg.Text)
		text.WriteByte('\n')
	}
	input := strings.TrimSpace(text.String())
	if input == "" {
		return "", errors.New("no transcript evidence")
	}
	title, err := inferLocalTitle(ctx, input)
	if err != nil {
		return "", err
	}

	// Lock only the commit, never hold the bundle while loading or inferring.
	dir, err := os.Open(root)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", err
	}
	current, err := transcribe.ReadTranscriptSpeakers(transcriptPath)
	if err != nil {
		return "", err
	}
	latest, err := current.SHA256()
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	now, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if digest != latest || !os.SameFile(original, info) || !original.ModTime().Equal(info.ModTime()) || !bytes.Equal(raw, now) || !eligibleTitle(now) {
		return "", errors.New("meeting changed during title generation")
	}
	m, err := parseOrderedJSONObject(now)
	if err != nil {
		return "", err
	}
	m.set("title", mustJSON(title))
	m.set("titleSource", mustJSON("automatic"))
	m.set("titleGeneration", mustJSON("refined"))
	m.delete("titleDate")
	if err = ctx.Err(); err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err = writeFileAtomic(path, append(body, '\n'), info.Mode().Perm()); err != nil {
		return "", err
	}
	return title, nil
}

func inferLocalTitle(ctx context.Context, input string) (string, error) {
	root := transcribe.DefaultCacheDir()
	if err := titleCapacity(); err != nil {
		return "", err
	}
	model, err := verifiedTitleModel(ctx, root)
	if err != nil {
		return "", fmt.Errorf("check title model (cassini models install-title): %w", err)
	}
	bin, err := localtitle.Probe(ctx)
	if err != nil {
		return "", err
	}
	release, err := transcribe.TryLockModelRuntime(ctx, root)
	if err != nil {
		return "", err
	}
	if release == nil {
		return "", errors.New("model runtime busy")
	}
	defer release()
	if err := titleCapacity(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	done := make(chan struct{})
	defer func() { stop(nil); <-done }()
	go func() {
		defer close(done)
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if titleMemory() < 512 || transcribe.ModelRuntimePending(ctx, root) {
					stop(errors.New("yielding title runtime to memory pressure or transcription"))
					return
				}
			}
		}
	}()
	title, err := localtitle.Generate(ctx, bin, model, input)
	if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	return title, err
}
