package cassini

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gocassini/internal/meetingtime"
	"gocassini/internal/portable"
	"gocassini/internal/transcribe"
)

// buildArtifactFn is the function used to transcribe an MKV into a bundle
// directory. Overridable in tests.
var buildArtifactFn = func(ctx context.Context, mkvPath, outputDir string, cfg transcribe.BuildConfig, stdout io.Writer) error {
	return transcribe.BuildMeetingArtifact(ctx, mkvPath, outputDir, cfg, stdout)
}

type buildOptions struct {
	transcription string
	inputPath     string
	outDir        string
	device        string
	keepWork      bool
	rebuild       bool
	// audioEncode is the mix's Opus encode policy ("" = the current default).
	// A rebuild of a meeting that was already published passes the policy it
	// was built with, so its audio, and the marks bound to it, stay the same.
	audioEncode string
	// title and recordedAt describe a meeting the input cannot: an uploaded
	// audio file has no Cassini report, so the operator passes what the
	// person entered. Empty keeps the defaults (the --out name; no time).
	title      string
	recordedAt string
}

func runBuild(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts := buildOptions{device: "auto", transcription: transcribe.DefaultBuildConfig().TranscriptionMode}

	fs := flag.NewFlagSet("cassini build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.transcription, "transcription", opts.transcription, "transcription: off or on (installed model required)")
	fs.StringVar(&opts.outDir, "out", "", "output .meeting bundle directory or portable .opus file")
	fs.StringVar(&opts.device, "device", "auto", "transcriber device: auto, cpu, cuda")
	fs.BoolVar(&opts.keepWork, "keep-work", false, "keep transcriber work files inside the meeting bundle")
	fs.BoolVar(&opts.rebuild, "rebuild-image", false, "ignored (kept for compatibility)")
	fs.StringVar(&opts.title, "title", "", "portable meeting title (default: recurring topics, recording date or file name)")
	fs.StringVar(&opts.recordedAt, "recorded-at", "", "when the meeting started, RFC 3339 UTC such as 2026-03-11T09:30:00Z (default: from the recording, when it says)")
	fs.StringVar(&opts.audioEncode, "audio-encode", "", "meeting audio encode policy: "+transcribe.AudioEncodeMatchSource+" (default, sized from the sources) or "+transcribe.AudioEncodeFixed64k+" (to rebuild a meeting first built with it, before D-850)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  cassini build ./runs/meeting.run --out "./2026-03-11 Weekly Sync.opus"
  cassini build /path/to/meeting.mkv --out "./2026-03-11 Weekly Sync.opus"
  cassini build ./runs/meeting.run --out ./meetings/meeting.meeting
  cassini build /path/to/meeting.mkv --out ./meetings/meeting.meeting

`+"\n")
		fs.PrintDefaults()
	}

	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		parseArgs = append(append([]string{}, args[1:]...), args[0])
	}

	if err := fs.Parse(parseArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}

	opts.inputPath = fs.Arg(0)
	if err := validateBuildOptions(opts); err != nil {
		fmt.Fprintf(stderr, "build configuration error: %v\n", err)
		return 2
	}
	if isPortableMeetingOutput(opts.outDir) {
		return runBuildPortable(ctx, opts, stdout, stderr)
	}

	fmt.Fprintln(stdout, "[1/4] Preparing meeting bundle")
	bundle, err := PrepareMeetingBundle(opts.outDir)
	if err != nil {
		fmt.Fprintf(stderr, "prepare meeting bundle: %v\n", err)
		return 1
	}

	fmt.Fprintln(stdout, "[2/4] Validating environment")
	_ = UpdateMeetingBundleStatus(bundle, bundleStatePreparing, "doctor", "")
	if err := runDoctorChecks("media", stdout); err != nil {
		_ = UpdateMeetingBundleStatus(bundle, bundleStateFailed, "doctor", "build blocked by doctor failures")
		fmt.Fprintf(stderr, "build blocked by doctor failures\n")
		fmt.Fprintf(stderr, "partial_meeting -> %s\n", bundle.RootDir)
		return 1
	}

	input, err := resolveBuildInput(opts.inputPath)
	if err != nil {
		_ = UpdateMeetingBundleStatus(bundle, bundleStateFailed, "resolve-input", err.Error())
		fmt.Fprintf(stderr, "resolve build input: %v\n", err)
		fmt.Fprintf(stderr, "partial_meeting -> %s\n", bundle.RootDir)
		return 1
	}

	fmt.Fprintln(stdout, "[3/4] Transcribing and building meeting artifact")
	fmt.Fprintln(stdout, "[4/4] Finalizing meeting bundle")
	if err := executeBuildIntoBundle(ctx, input, bundle, opts, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		fmt.Fprintf(stderr, "partial_meeting -> %s\n", bundle.RootDir)
		return 1
	}

	fmt.Fprintf(stdout, "meeting -> %s\n", bundle.RootDir)
	return 0
}

func runBuildPortable(ctx context.Context, opts buildOptions, stdout, stderr io.Writer) int {
	outPath, err := preparePortableMeetingOutput(opts.outDir)
	if err != nil {
		fmt.Fprintf(stderr, "prepare portable meeting output: %v\n", err)
		return 1
	}
	if ready, err := portableMeetingAlreadyReady(outPath); err != nil {
		fmt.Fprintf(stderr, "inspect portable meeting output: %v\n", err)
		return 1
	} else if ready {
		fmt.Fprintf(stdout, "portable_meeting -> %s (already ready)\n", outPath)
		return 0
	}

	workspace, err := ensurePortableWorkspace(outPath)
	if err != nil {
		fmt.Fprintf(stderr, "prepare work directory: %v\n", err)
		return 1
	}

	fmt.Fprintln(stdout, "[1/4] Validating environment")
	if err := runDoctorChecks("media", stdout); err != nil {
		fmt.Fprintf(stderr, "build blocked by doctor failures\n")
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	input, err := resolveBuildInput(opts.inputPath)
	if err != nil {
		fmt.Fprintf(stderr, "resolve build input: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	fmt.Fprintln(stdout, "[2/4] Preparing or resuming meeting workspace")
	bundle, reusedMeeting, err := reusableMeetingBundle(workspace.MeetingDir, input, stdout, opts)
	if err != nil {
		fmt.Fprintf(stderr, "prepare meeting bundle: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}
	if !reusedMeeting {
		fmt.Fprintln(stdout, "[3/4] Transcribing and building meeting artifact")
		if err := executeBuildIntoBundle(ctx, input, bundle, opts, stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			printPortableResumeHint(stderr, workspace.RootDir, outPath)
			return 1
		}
	}

	fmt.Fprintln(stdout, "[4/4] Writing portable meeting file")
	if err := packMeetingBundle(ctx, bundle.RootDir, outPath, portablePackOptions{
		Title:         opts.title,
		CreatedAtUTC:  buildInputCreatedAtUTC(input),
		RecordedAtUTC: opts.recordedAt,
	}); err != nil {
		fmt.Fprintf(stderr, "write portable meeting file: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	_ = os.RemoveAll(workspace.RootDir)
	fmt.Fprintf(stdout, "portable_meeting -> %s\n", outPath)
	return 0
}

func validateBuildOptions(opts buildOptions) error {
	if opts.transcription != "" && opts.transcription != "off" && opts.transcription != "on" {
		return fmt.Errorf("invalid --transcription %q", opts.transcription)
	}
	if opts.outDir == "" {
		return errors.New("--out is required")
	}
	switch opts.device {
	case "auto", "cpu", "cuda":
	default:
		return fmt.Errorf("invalid --device %q", opts.device)
	}
	if (opts.title != "" || opts.recordedAt != "") && !isPortableMeetingOutput(opts.outDir) {
		return errors.New("--title and --recorded-at need a portable .opus --out")
	}
	if strings.TrimSpace(opts.title) != opts.title || strings.ContainsAny(opts.title, "\x00\n\r") {
		return fmt.Errorf("invalid --title %q", opts.title)
	}
	if opts.recordedAt != "" && !portable.ValidRecordedAtUTC(opts.recordedAt) {
		return fmt.Errorf("invalid --recorded-at %q: want RFC 3339 UTC, such as 2026-03-11T09:30:00Z", opts.recordedAt)
	}
	if !transcribe.ValidAudioEncodePolicy(opts.audioEncode) {
		return fmt.Errorf("invalid --audio-encode %q (known: %s, %s)", opts.audioEncode, transcribe.AudioEncodeMatchSource, transcribe.AudioEncodeFixed64k)
	}
	return nil
}

type buildInput struct {
	SourceKind    string
	SourcePath    string
	RecordingPath string
}

func resolveBuildInput(inputPath string) (buildInput, error) {
	if bundle, ok, err := LoadRunBundle(inputPath); err != nil {
		return buildInput{}, err
	} else if ok {
		if !bundleIsReady(bundle.Manifest.State) {
			return buildInput{}, fmt.Errorf("run bundle is not ready: %s", bundleStateSummary(bundle.Manifest.State, bundle.Manifest.Stage))
		}
		recordingPath := filepath.Join(bundle.RootDir, bundle.Manifest.Recording.Path)
		switch strings.ToLower(bundle.Manifest.Recording.Format) {
		case "mkv":
			if _, err := os.Stat(recordingPath); err != nil {
				return buildInput{}, fmt.Errorf("run bundle recording missing: %s", recordingPath)
			}
			return buildInput{
				SourceKind:    "run",
				SourcePath:    bundle.RootDir,
				RecordingPath: recordingPath,
			}, nil
		case "csr":
			return buildInput{}, fmt.Errorf("run bundle contains %s, but cassini build currently requires an MKV recording", bundle.Manifest.Recording.Format)
		default:
			return buildInput{}, fmt.Errorf("unsupported run bundle recording format %q", bundle.Manifest.Recording.Format)
		}
	}

	resolved, err := filepath.Abs(inputPath)
	if err != nil {
		return buildInput{}, fmt.Errorf("resolve input path: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return buildInput{}, fmt.Errorf("stat input path: %w", err)
	}
	if info.IsDir() {
		return buildInput{}, fmt.Errorf("unsupported build input directory: %s", resolved)
	}
	if !strings.EqualFold(filepath.Ext(resolved), ".mkv") {
		return buildInput{}, fmt.Errorf("build input must be a .run bundle or .mkv file: %s", resolved)
	}
	return buildInput{
		SourceKind:    "mkv",
		SourcePath:    resolved,
		RecordingPath: resolved,
	}, nil
}

func runDoctorChecks(target string, stdout io.Writer) error {
	checks := collectDoctorChecks(target)
	hasFail := false
	for _, check := range checks {
		fmt.Fprintf(stdout, "%s %s\n", check.Status, check.Summary)
		if check.Advice != "" {
			fmt.Fprintf(stdout, "fix %s\n", check.Advice)
		}
		if check.Status == doctorFail {
			hasFail = true
		}
	}
	if hasFail {
		return errors.New("doctor failures")
	}
	return nil
}

func executeBuildIntoBundle(ctx context.Context, input buildInput, bundle MeetingBundle, opts buildOptions, stdout, stderr io.Writer) error {
	if err := os.WriteFile(filepath.Join(bundle.RootDir, ".processing-request"), []byte(buildPolicyFingerprint(opts)), 0600); err != nil {
		return err
	}
	_ = UpdateMeetingBundleSource(bundle, input.SourceKind, input.SourcePath, "build")

	cfg := transcribe.DefaultBuildConfig()
	if opts.transcription != "" {
		cfg.TranscriptionMode = opts.transcription
	}
	// An explicit --device wins; the default "auto" leaves the env/auto-detect
	// resolution (CASSINI_STT_DEVICE or GPU detection) in place.
	if d := strings.ToLower(strings.TrimSpace(opts.device)); d == "cpu" || d == "cuda" {
		cfg.Device = opts.device
	}
	cfg.AudioEncodePolicy = strings.TrimSpace(opts.audioEncode)
	if opts.title == "" {
		cfg.SaveTitle = bundleTitleWriter(bundle, firstNonEmpty(opts.recordedAt, meetingtime.InferRecordedAtLocal(input.RecordingPath)), buildInputCreatedAtUTC(input), stdout)
	}
	if err := buildArtifactFn(ctx, input.RecordingPath, bundle.RootDir, cfg, stdout); err != nil {
		_ = UpdateMeetingBundleStatus(bundle, bundleStateFailed, "build", err.Error())
		return fmt.Errorf("build failed: %w", err)
	}

	meta, err := readMeetingManifest(bundle.ManifestPath)
	if err != nil {
		return err
	}
	meta.SourceKind, meta.SourcePath = input.SourceKind, input.SourcePath
	if err := FinalizeMeetingBundle(bundle, meta); err != nil {
		_ = UpdateMeetingBundleStatus(bundle, bundleStateFailed, "finalize", err.Error())
		return fmt.Errorf("finalize meeting bundle: %w", err)
	}
	return nil
}

// Re-read ownership for each write: a rename during local inference wins.
// Failure to save a suggestion must never turn a transcript into a failed build.
func bundleTitleWriter(bundle MeetingBundle, local, created string, log io.Writer) func(string, string) bool {
	var previous string
	return func(topic, recorded string) bool {
		meta, err := readMeetingManifest(bundle.ManifestPath)
		if err != nil {
			fmt.Fprintf(log, "  read title: %v\n", err)
			return false
		}
		if meta.Title != previous || (meta.TitleSource != "automatic" && (previous != "" || meta.TitleSource != "")) {
			return false
		}
		meta.TitleDate = ""
		if topic == "" {
			stamp := firstNonEmpty(local, recorded, created)
			if len(stamp) >= 10 {
				if _, err := time.Parse(time.DateOnly, stamp[:10]); err == nil {
					meta.TitleDate = stamp[:10]
				}
			}
			if meta.TitleDate == "" {
				// Leave room and filename fallbacks unowned, but allow refinement.
				return true
			}
			topic = meta.TitleDate
		}
		meta.Title, meta.TitleSource = topic, "automatic"
		if err := writeMeetingManifest(bundle, meta); err != nil {
			fmt.Fprintf(log, "  save title: %v\n", err)
			return false
		}
		previous = topic
		return true
	}
}

func buildInputCreatedAtUTC(input buildInput) string {
	switch input.SourceKind {
	case "run":
		if bundle, ok, err := LoadRunBundle(input.SourcePath); err == nil && ok {
			return strings.TrimSpace(bundle.Manifest.CreatedAtUTC)
		}
	case "mkv":
		if info, err := os.Stat(input.SourcePath); err == nil {
			return info.ModTime().UTC().Format(time.RFC3339)
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
