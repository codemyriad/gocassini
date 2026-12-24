package zirmeto

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"zirmeto-nc/internal/app"
	"zirmeto-nc/internal/config"
	inspectpkg "zirmeto-nc/internal/inspect"
	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/talk"
)

const defaultRecorderName = "ZirmetoRecorder"

// exitUnjoinable is returned by `zirmeto-nc record` when the Talk server
// definitively rejected the join (HTTP 4xx — e.g. a non-public room the
// guest recorder cannot see, or a refused call join). It lets callers such
// as the operator distinguish doomed jobs from generic recorder failures.
const exitUnjoinable = 3

// exitNoAudioCaptured is returned by `zirmeto-nc record` when the run failed
// because it captured no audio (talk.ErrNoAudio). The operator reads it to
// report stop reason no_audio_captured.
const exitNoAudioCaptured = 4

var runRecorderApp = app.RunContext

// recordFailureExitCode maps recorder failures to the record exit code,
// reserving exitUnjoinable for definitive Talk join rejections.
func recordFailureExitCode(err error) int {
	if errors.Is(err, talk.ErrUnjoinable) {
		return exitUnjoinable
	}
	return 1
}

// salvageableRecording reports whether a failed record run still produced
// a finalizable recording: the recorder tagged the failure as an abnormal
// stop whose cleanup finalized cleanly (capture closed without media loss
// and the final MKV composed), and the composed recording is present in
// the bundle. Such runs are finalized as ready — with the stop reason
// recorded in the manifest — instead of stranding a valid recording over
// a late mid-call failure (D-357).
func salvageableRecording(err error, bundle RunBundle) bool {
	return errors.Is(err, talk.ErrAbnormalStop) && runBundleRecordingExists(bundle)
}

type recordOptions struct {
	retainVideo       bool
	callURL           string
	talkBaseURL       string
	talkRoomToken     string
	talkAuthMode      string
	connectURL        string
	outDir            string
	name              string
	durationSeconds   int
	stopWhenRoomEmpty bool
	roomEmptyGraceSec float64
	insecure          bool
	turnMode          string
	keepIntermediate  bool
	simulate          bool
	simTracks         int
	simPackets        int
}

// Requestoffer retry defaults, matching the legacy zirmeto-nc-recorder binary's
// flag defaults (internal/config: -request-offer-interval=2,
// -max-request-offer-attempts=8). Leaving the interval zero disables
// requestOfferLoop entirely, so a single dropped initial requestoffer —
// the race the recorder documents around spreed's call-state propagation
// — would silently lose that participant's media for the whole run.
const (
	defaultRequestOfferInterval    = 2 * time.Second
	defaultMaxRequestOfferAttempts = 8
)

// recordConfig builds the recorder configuration shared by the .run and
// portable record paths, including the retry defaults the product CLI
// must not lose vs the legacy binary (D-366).
func recordConfig(opts recordOptions, recordingPath string) config.Config {
	return config.Config{
		Mode:                    "talk",
		OutputPath:              recordingPath,
		CleanupIntermediate:     !opts.keepIntermediate,
		RetainVideo:             opts.retainVideo,
		Duration:                time.Duration(opts.durationSeconds) * time.Second,
		StopWhenRoomEmpty:       opts.stopWhenRoomEmpty,
		RoomEmptyGrace:          time.Duration(opts.roomEmptyGraceSec * float64(time.Second)),
		CallURL:                 opts.callURL,
		TalkBaseURL:             opts.talkBaseURL,
		TalkRoomToken:           opts.talkRoomToken,
		TalkAuthMode:            opts.talkAuthMode,
		ConnectBaseURL:          opts.connectURL,
		GuestName:               opts.name,
		JoinFlags:               1,
		Insecure:                opts.insecure,
		RequestOfferInterval:    defaultRequestOfferInterval,
		MaxRequestOfferAttempts: defaultMaxRequestOfferAttempts,
		TurnMode:                opts.turnMode,
		SimTracks:               opts.simTracks,
		SimPackets:              opts.simPackets,
	}
}

func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printRootUsage(stdout)
		return 0
	}

	switch args[0] {
	case "help", "-h", "--help":
		printRootUsage(stdout)
		return 0
	case "talk-check":
		return runTalkCheck(ctx, args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
	case "build":
		return runBuild(ctx, args[1:], stdout, stderr)
	case "dev":
		return runDev(ctx, args[1:], stdout, stderr)
	case "insight":
		return runInsight(ctx, args[1:], stdout, stderr)
	case "inspect":
		return runInspect(args[1:], stdout, stderr)
	case "models":
		return runModels(ctx, args[1:], stdout, stderr)
	case "meetings":
		return runMeetings(ctx, args[1:], stdout, stderr)
	case "operator":
		return runOperator(args[1:], stdout, stderr)
	case "pack":
		return runPack(ctx, args[1:], stdout, stderr)
	case "publish":
		return runPublish(ctx, args[1:], stdout, stderr)
	case "record":
		return runRecord(ctx, args[1:], stdout, stderr)
	case "retag":
		return runRetag(ctx, args[1:], stdout, stderr)
	case "annotate":
		return runAnnotate(ctx, args[1:], os.Stdin, stdout, stderr)
	case "serve":
		return runServe(ctx, args[1:], stdout, stderr)
	case "speakers":
		return runSpeakers(ctx, args[1:], stdout, stderr)
	case "search_passages":
		return runSearchPassages(ctx, args[1:], os.Stdin, stdout, stderr)
	case "topics":
		// Unlisted while topic suggestions are an unannounced preview.
		return runTopics(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printRootUsage(stderr)
		return 2
	}
}

func runRecord(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts := recordOptions{
		name:              defaultRecorderName,
		talkAuthMode:      config.TalkAuthModeHPBInternal,
		stopWhenRoomEmpty: true,
		roomEmptyGraceSec: 30,
		turnMode:          "all",
		simTracks:         3,
		simPackets:        150,
	}

	fs := flag.NewFlagSet("zirmeto-nc record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.callURL, "call", "", "Nextcloud Talk call URL")
	fs.StringVar(&opts.talkBaseURL, "talk-base-url", "", "Nextcloud base URL for the Talk room target")
	fs.StringVar(&opts.talkRoomToken, "talk-room-token", "", "Nextcloud Talk room token for the Talk room target")
	fs.StringVar(&opts.talkAuthMode, "talk-auth-mode", config.TalkAuthModeHPBInternal, "Talk bootstrap/auth mode: guest-participant or hpb-internal")
	fs.StringVar(&opts.connectURL, "connect-url", "", "Nextcloud base URL for HTTP/OCS requests when different from the Talk room target")
	fs.StringVar(&opts.outDir, "out", "", "output portable .opus file or debug .run bundle directory")
	fs.StringVar(&opts.name, "name", defaultRecorderName, "display name for the recorder guest")
	fs.IntVar(&opts.durationSeconds, "duration", 0, "hard runtime limit in seconds (0 disables fixed timeout)")
	fs.BoolVar(&opts.stopWhenRoomEmpty, "stop-when-room-empty", true, "stop after all remote participants leave")
	fs.Float64Var(&opts.roomEmptyGraceSec, "room-empty-grace", 30, "seconds to wait before stopping after room becomes empty")
	fs.BoolVar(&opts.insecure, "insecure", false, "disable TLS certificate verification (testing only)")
	fs.StringVar(&opts.turnMode, "turn-mode", "all", "TURN usage mode: off, udp-only, all")
	fs.BoolVar(&opts.retainVideo, "retain-video", false, "also capture camera video (default: audio only)")
	fs.BoolVar(&opts.keepIntermediate, "keep-intermediate", false, "keep recorder intermediate work files inside the run bundle")
	fs.BoolVar(&opts.simulate, "simulate", false, "write a local synthetic capture bundle for testing")
	fs.IntVar(&opts.simTracks, "sim-tracks", 3, "number of synthetic tracks in simulate mode")
	fs.IntVar(&opts.simPackets, "sim-packets", 150, "packets per synthetic track in simulate mode")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  zirmeto-nc record --call <CALL_URL> --out "./2026-03-11 Weekly Sync.opus"
  zirmeto-nc record --talk-base-url <BASE_URL> --talk-room-token <ROOM_TOKEN> --out ./runs/meeting.run
  zirmeto-nc record --simulate --out ./runs/demo.run

`+"\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "record does not accept positional arguments: %v\n", fs.Args())
		return 2
	}
	if err := validateRecordOptions(opts); err != nil {
		fmt.Fprintf(stderr, "record configuration error: %v\n", err)
		return 2
	}
	if isPortableMeetingOutput(opts.outDir) {
		return runRecordPortable(ctx, opts, stdout, stderr)
	}

	fmt.Fprintln(stdout, "[1/3] Preparing run bundle")
	bundle, err := PrepareRunBundle(opts.outDir, opts.simulate)
	if err != nil {
		fmt.Fprintf(stderr, "prepare run bundle: %v\n", err)
		return 1
	}

	cfg := recordConfig(opts, bundle.RecordingPath)
	if opts.simulate {
		cfg.Mode = "simulate"
	}
	if err := StartRunBundleCapture(bundle, cfg.Mode, cfg.CaptureMode()); err != nil {
		fmt.Fprintf(stderr, "persist capture policy: %v\n", err)
		return 1
	}

	fmt.Fprintln(stdout, "[2/3] Recording")
	recordErr := runRecorderApp(ctx, cfg)
	if recordErr != nil && errors.Is(recordErr, talk.ErrNoAudio) {
		// Nothing was captured: the call was muted or silent for its whole
		// length. This is still a failure — somebody pressed Record and got
		// no recording — but it has a dedicated exit code so the operator
		// can show the real reason instead of "Process exited with error".
		_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "record", recordErr.Error())
		fmt.Fprintf(stderr, "record failed: %v\n", recordErr)
		fmt.Fprintf(stderr, "partial_run -> %s\n", bundle.RootDir)
		return exitNoAudioCaptured
	}
	if recordErr != nil && !salvageableRecording(recordErr, bundle) {
		_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "record", recordErr.Error())
		fmt.Fprintf(stderr, "record failed: %v\n", recordErr)
		fmt.Fprintf(stderr, "partial_run -> %s\n", bundle.RootDir)
		return recordFailureExitCode(recordErr)
	}

	manifest := RunManifest{
		SourceMode:   cfg.Mode,
		CaptureMode:  cfg.CaptureMode(),
		RecorderName: opts.name,
	}
	if recordErr != nil {
		manifest.StopReason = recordErr.Error()
		fmt.Fprintf(stderr, "record stopped early but composed a usable recording: %v\n", recordErr)
	}

	fmt.Fprintln(stdout, "[3/3] Finalizing run bundle")
	if err := FinalizeRunBundle(bundle, manifest); err != nil {
		_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "finalize", err.Error())
		fmt.Fprintf(stderr, "finalize run bundle: %v\n", err)
		fmt.Fprintf(stderr, "partial_run -> %s\n", bundle.RootDir)
		return 1
	}

	fmt.Fprintf(stdout, "run -> %s\n", bundle.RootDir)
	return 0
}

func runRecordPortable(ctx context.Context, opts recordOptions, stdout, stderr io.Writer) int {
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

	fmt.Fprintln(stdout, "[1/5] Validating environment")
	if err := runDoctorChecks("build", stdout); err != nil {
		fmt.Fprintf(stderr, "record blocked by doctor failures\n")
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	fmt.Fprintln(stdout, "[2/5] Preparing capture workspace")
	bundle, reusedRun, err := reusableRunBundle(workspace.RunDir, opts.name, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "prepare run bundle: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	cfg := recordConfig(opts, bundle.RecordingPath)

	if !reusedRun {
		if err := StartRunBundleCapture(bundle, cfg.Mode, cfg.CaptureMode()); err != nil {
			fmt.Fprintf(stderr, "persist capture policy: %v\n", err)
			return 1
		}

		fmt.Fprintln(stdout, "[3/5] Recording meeting")
		recordErr := runRecorderApp(ctx, cfg)
		if recordErr != nil && errors.Is(recordErr, talk.ErrNoAudio) {
			_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "record", recordErr.Error())
			fmt.Fprintf(stderr, "record failed: %v\n", recordErr)
			printPortableResumeHint(stderr, workspace.RootDir, outPath)
			return exitNoAudioCaptured
		}
		if recordErr != nil && !salvageableRecording(recordErr, bundle) {
			_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "record", recordErr.Error())
			fmt.Fprintf(stderr, "record failed: %v\n", recordErr)
			printPortableResumeHint(stderr, workspace.RootDir, outPath)
			return recordFailureExitCode(recordErr)
		}
		manifest := RunManifest{
			SourceMode:   cfg.Mode,
			CaptureMode:  cfg.CaptureMode(),
			RecorderName: opts.name,
		}
		if recordErr != nil {
			manifest.StopReason = recordErr.Error()
			fmt.Fprintf(stderr, "record stopped early but composed a usable recording: %v\n", recordErr)
		}
		if err := FinalizeRunBundle(bundle, manifest); err != nil {
			_ = UpdateRunBundleStatus(bundle, bundleStateFailed, "finalize", err.Error())
			fmt.Fprintf(stderr, "finalize run bundle: %v\n", err)
			printPortableResumeHint(stderr, workspace.RootDir, outPath)
			return 1
		}
	} else {
		fmt.Fprintln(stdout, "[3/5] Reusing recorded meeting")
	}

	fmt.Fprintln(stdout, "[4/5] Transcribing and preparing meeting artifact")
	input, err := resolveBuildInput(bundle.RootDir)
	if err != nil {
		fmt.Fprintf(stderr, "resolve build input: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}
	meetingBundle, reusedMeeting, err := reusableMeetingBundle(workspace.MeetingDir, input, stdout, buildOptions{device: "auto"})
	if err != nil {
		fmt.Fprintf(stderr, "prepare meeting bundle: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}
	if !reusedMeeting {
		if err := executeBuildIntoBundle(ctx, input, meetingBundle, buildOptions{device: "auto"}, stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			printPortableResumeHint(stderr, workspace.RootDir, outPath)
			return 1
		}
	}

	fmt.Fprintln(stdout, "[5/5] Writing portable meeting file")
	if err := packMeetingBundle(ctx, meetingBundle.RootDir, outPath, portablePackOptions{
		Title:        titleFromOutputPath(outPath),
		CreatedAtUTC: buildInputCreatedAtUTC(input),
	}); err != nil {
		fmt.Fprintf(stderr, "write portable meeting file: %v\n", err)
		printPortableResumeHint(stderr, workspace.RootDir, outPath)
		return 1
	}

	_ = os.RemoveAll(workspace.RootDir)
	fmt.Fprintf(stdout, "portable_meeting -> %s\n", outPath)
	return 0
}

func validateRecordOptions(opts recordOptions) error {
	if opts.outDir == "" {
		return errors.New("--out is required")
	}
	if isPortableMeetingOutput(opts.outDir) && opts.simulate {
		return errors.New("--simulate currently only supports .run output")
	}
	if opts.simulate && (opts.callURL != "" || opts.talkBaseURL != "" || opts.talkRoomToken != "") {
		return errors.New("--call/--talk-base-url/--talk-room-token and --simulate cannot be used together")
	}
	if !opts.simulate && opts.callURL == "" && (strings.TrimSpace(opts.talkBaseURL) == "" || strings.TrimSpace(opts.talkRoomToken) == "") {
		return errors.New("either --call, --talk-base-url + --talk-room-token, or --simulate is required")
	}
	if (strings.TrimSpace(opts.talkBaseURL) == "") != (strings.TrimSpace(opts.talkRoomToken) == "") {
		return errors.New("--talk-base-url and --talk-room-token must be provided together")
	}
	if opts.talkAuthMode != "" && !config.ValidTalkAuthMode(opts.talkAuthMode) {
		return fmt.Errorf("invalid --talk-auth-mode %q", opts.talkAuthMode)
	}
	if opts.durationSeconds < 0 {
		return errors.New("--duration must be >= 0")
	}
	if opts.roomEmptyGraceSec < 0 {
		return errors.New("--room-empty-grace must be >= 0")
	}
	if opts.simTracks < 1 {
		return errors.New("--sim-tracks must be >= 1")
	}
	if opts.simPackets < 1 {
		return errors.New("--sim-packets must be >= 1")
	}
	switch opts.turnMode {
	case "off", "udp-only", "all":
	default:
		return fmt.Errorf("invalid --turn-mode %q", opts.turnMode)
	}
	return nil
}

func printRootUsage(w io.Writer) {
	fmt.Fprint(w, `Zirmeto is the product-oriented CLI for meeting capture.

Usage:
  zirmeto-nc doctor
  zirmeto-nc build <run-or-mkv> --out "./Meeting.opus"
  zirmeto-nc dev ...
  zirmeto-nc insight run --context ./ctx.json --out ./Insight.md
  zirmeto-nc inspect <path>
  zirmeto-nc meetings list
  zirmeto-nc meetings rooms
  zirmeto-nc meetings fetch <meeting-id> --out "./Meeting.opus"
  zirmeto-nc meetings context <meeting-id>
  zirmeto-nc meetings summarize ./Meeting.opus
  zirmeto-nc models list|install|probe|pack|import [model] [options]
  zirmeto-nc operator start [args...]
  zirmeto-nc pack ./meetings/demo.meeting --out "./Meeting.opus"
  zirmeto-nc publish ./meetings --out ./site
  zirmeto-nc record --call <CALL_URL> --out "./Meeting.opus"
  zirmeto-nc record --simulate --out ./runs/demo.run
  zirmeto-nc retag ./Meeting.opus --out ./Retagged.opus --room-id rm_9f2a1c3d4e5b6a70
  zirmeto-nc annotate show ./Meeting.opus
  zirmeto-nc annotate apply ./Meeting.opus --ops ./ops.json --actor-id alice
  zirmeto-nc serve ./site
  zirmeto-nc speakers diarize ./runs/meeting.run --speaker spk_... --out ./turns/spk_....json
  zirmeto-nc speakers apply ./meetings/meeting.meeting --edits ./edits.json --turns-dir ./turns

Commands:
  annotate Read and write the tags and marks a packed .opus file carries
  build    Build a browser-ready meeting artifact from a recording
  dev      Access the local harness namespace
  models   Install, check, pack and import optional models
  doctor   Validate the local environment before expensive work starts
  insight  Ask one question of several meetings and keep the answer
  inspect  Inspect a run, meeting, site, or lower-level Zirmeto artifact
  meetings Read the meeting recordings your Nextcloud account may access
  operator Launch the separate zirmeto-operator binary
  pack     Pack a built .meeting bundle into a portable .opus file
  publish  Publish one or more meeting bundles as a static site
  record   Record a meeting into one portable artifact
  retag    Rewrite a packed .opus file's room, job and recording-start fields without re-encoding it
  serve    Serve a static Zirmeto site locally
  speakers Separate the voices of people who shared one device

Paths:
  Output paths are resolved from the current working directory.
  Portable .opus output is the normal user path; .run and .meeting outputs remain available for debugging.
  Failed portable builds keep resumable state under a hidden .zirmeto-work directory next to the final output.
`+"\n")
}

func runInspect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zirmeto-nc inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dumpMeetingTimes := fs.Bool("meeting-times", false, "dump portable meeting retention timestamps as JSON")
	dumpMeetingIdentity := fs.Bool("meeting-identity", false, "dump portable meeting room and job identity as JSON")
	dumpTranscript := fs.Bool("transcript", false, "dump the default words transcript from a portable .opus as transcript.words.v1.json to stdout (instead of the inspect summary)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  zirmeto-nc inspect ./runs/meeting.run
  zirmeto-nc inspect ./meetings/meeting.meeting
  zirmeto-nc inspect ./site
  zirmeto-nc inspect ./archive/meeting.opus
  zirmeto-nc inspect /path/to/meeting.mkv
  zirmeto-nc inspect /path/to/session.json
  zirmeto-nc inspect /path/to/archive.csr
  zirmeto-nc inspect --transcript ./archive/meeting.opus
  zirmeto-nc inspect --meeting-times ./archive/meeting.opus
  zirmeto-nc inspect --meeting-identity ./archive/meeting.opus

`+"\n")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}

	if (*dumpMeetingTimes && *dumpTranscript) || (*dumpMeetingIdentity && (*dumpMeetingTimes || *dumpTranscript)) {
		return 2
	}
	path := fs.Arg(0)
	if *dumpMeetingIdentity {
		meeting, err := inspectpkg.ExtractMeeting(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(struct {
			RoomID        string `json:"roomId"`
			JobID         string `json:"jobId"`
			AttemptNumber int    `json:"attemptNumber"`
		}{meeting.Manifest.Meeting.RoomID, meeting.Manifest.Meeting.JobID, meeting.Manifest.Meeting.AttemptNumber}); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if *dumpMeetingTimes {
		meeting, err := inspectpkg.ExtractMeeting(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		// recordedAtUtc is when the recording started (the instant at audio
		// position 0); createdAtUtc is when the file was built. Readers that
		// want "when" prefer recordedAtUtc and fall back to the label.
		// meetingStart is that choice made by the format's rule, which can
		// also take it from the DATE tag; absent when the file does not say.
		var start *portable.MeetingStart
		if picked := meeting.MeetingStart(); picked.Known() {
			start = &picked
		}
		if err := json.NewEncoder(stdout).Encode(struct {
			CreatedAtUTC    string                 `json:"createdAtUtc"`
			RecordedAtUTC   string                 `json:"recordedAtUtc"`
			RecordedAtLocal string                 `json:"recordedAtLocal"`
			MeetingStart    *portable.MeetingStart `json:"meetingStart,omitempty"`
		}{meeting.Manifest.Meeting.CreatedAtUTC, meeting.Manifest.Meeting.RecordedAtUTC, meeting.Manifest.Meeting.RecordedAtLocal, start}); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}

	// --transcript reads the default words transcript back out of a published
	// portable .opus and writes it as transcript.words.v1.json to stdout. This
	// is the inverse of the transcript packer: it proves the published .opus
	// actually embeds the expected transcript, not just that it is non-empty.
	if *dumpTranscript {
		extracted, err := inspectpkg.ExtractTranscriptWords(path)
		if err != nil {
			fmt.Fprintf(stderr, "inspect --transcript failed: %v\n", err)
			return 1
		}
		if err := inspectpkg.WriteTranscriptWordsV1JSON(stdout, extracted); err != nil {
			fmt.Fprintf(stderr, "inspect --transcript failed: %v\n", err)
			return 1
		}
		return 0
	}
	if bundle, ok, err := LoadRunBundle(path); err != nil {
		fmt.Fprintf(stderr, "inspect failed: %v\n", err)
		return 1
	} else if ok {
		line := fmt.Sprintf("run=%s source_mode=%s recording=%s", bundle.RootDir, bundle.Manifest.SourceMode, bundle.Manifest.Recording.Path)
		if bundle.Manifest.Recording.Format != "" {
			line += " recording_format=" + bundle.Manifest.Recording.Format
		}
		if status := bundleStateSummary(bundle.Manifest.State, bundle.Manifest.Stage); status != "" {
			line += " status=" + status
		}
		fmt.Fprintln(stdout, line)
		if strings.TrimSpace(bundle.Manifest.Error) != "" {
			fmt.Fprintf(stdout, "error=%s\n", bundle.Manifest.Error)
		}
		target, err := runBundleInspectTarget(bundle)
		if err != nil {
			if !bundleIsReady(bundle.Manifest.State) {
				fmt.Fprintf(stdout, "note=%v\n", err)
				return 0
			}
			fmt.Fprintf(stderr, "inspect failed: %v\n", err)
			return 1
		}
		if err := inspectpkg.InspectPath(stdout, target); err != nil {
			fmt.Fprintf(stderr, "inspect failed: %v\n", err)
			return 1
		}
		return 0
	}
	if bundle, ok, err := LoadMeetingBundle(path); err != nil {
		fmt.Fprintf(stderr, "inspect failed: %v\n", err)
		return 1
	} else if ok {
		inspectMeetingBundle(stdout, bundle)
		return 0
	}
	if bundle, ok, err := LoadSiteBundle(path); err != nil {
		fmt.Fprintf(stderr, "inspect failed: %v\n", err)
		return 1
	} else if ok {
		inspectSiteBundle(stdout, bundle)
		return 0
	}
	if handled, err := inspectLooseBundleDir(stdout, path); handled {
		if err != nil {
			fmt.Fprintf(stderr, "inspect failed: %v\n", err)
			return 1
		}
		return 0
	}

	if err := inspectpkg.InspectPath(stdout, path); err != nil {
		fmt.Fprintf(stderr, "inspect failed: %v\n", err)
		return 1
	}
	return 0
}

func runBundleInspectTarget(bundle LoadedRunBundle) (string, error) {
	if bundle.Manifest.Session != nil && strings.TrimSpace(bundle.Manifest.Session.Path) != "" {
		target := filepath.Join(bundle.RootDir, bundle.Manifest.Session.Path)
		if _, err := os.Stat(target); err == nil {
			return target, nil
		}
		return "", fmt.Errorf("run bundle session path missing: %s", target)
	}
	recordingPath := filepath.Join(bundle.RootDir, bundle.Manifest.Recording.Path)
	if _, err := os.Stat(recordingPath); err != nil {
		return "", fmt.Errorf("run bundle recording missing: %s", recordingPath)
	}
	return recordingPath, nil
}

func inspectMeetingBundle(out io.Writer, bundle LoadedMeetingBundle) {
	sourceKind := bundle.Manifest.SourceKind
	if strings.TrimSpace(sourceKind) == "" {
		sourceKind = "-"
	}
	sourcePath := bundle.Manifest.SourcePath
	if strings.TrimSpace(sourcePath) == "" {
		sourcePath = "-"
	}
	line := fmt.Sprintf("meeting=%s source_kind=%s source_path=%s", bundle.RootDir, sourceKind, sourcePath)
	if status := bundleStateSummary(bundle.Manifest.State, bundle.Manifest.Stage); status != "" {
		line += " status=" + status
	}
	fmt.Fprintln(out, line)
	if strings.TrimSpace(bundle.Manifest.Error) != "" {
		fmt.Fprintf(out, "error=%s\n", bundle.Manifest.Error)
	}
	keys := make([]string, 0, len(bundle.Manifest.Files))
	for key := range bundle.Manifest.Files {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(out, "file=%s path=%s\n", key, bundle.Manifest.Files[key])
	}
}

func inspectSiteBundle(out io.Writer, bundle LoadedSiteBundle) {
	sourcePath := bundle.Manifest.SourcePath
	if strings.TrimSpace(sourcePath) == "" {
		sourcePath = "-"
	}
	catalogPath := bundle.Manifest.CatalogPath
	if strings.TrimSpace(catalogPath) == "" {
		catalogPath = "-"
	}
	line := fmt.Sprintf("site=%s source_path=%s catalog=%s meetings=%d", bundle.RootDir, sourcePath, catalogPath, bundle.Manifest.MeetingCount)
	if status := bundleStateSummary(bundle.Manifest.State, bundle.Manifest.Stage); status != "" {
		line += " status=" + status
	}
	fmt.Fprintln(out, line)
	if strings.TrimSpace(bundle.Manifest.Error) != "" {
		fmt.Fprintf(out, "error=%s\n", bundle.Manifest.Error)
	}
	if strings.TrimSpace(bundle.Manifest.PublishedByJobID) != "" {
		publishedAt := strings.TrimSpace(bundle.Manifest.PublishedAtUTC)
		if publishedAt == "" {
			publishedAt = "-"
		}
		fmt.Fprintf(out, "published_by_job_id=%s attempt=%d published_at_utc=%s\n", bundle.Manifest.PublishedByJobID, bundle.Manifest.PublishedByAttemptNumber, publishedAt)
	}
}

func inspectLooseBundleDir(out io.Writer, path string) (bool, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return false, fmt.Errorf("resolve inspect path: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, nil
	}

	if hasFile(root, "catalog.json") || hasFile(root, "index.html") {
		fmt.Fprintf(out, "site=%s source_path=- catalog=%s meetings=%d status=legacy\n", root, looseCatalogPath(root), looseSiteMeetingCount(root))
		return true, nil
	}
	if strings.EqualFold(filepath.Ext(root), ".meeting") || hasFile(root, "meeting.webm") || hasFile(root, "transcript.words.v1.json") || hasFile(root, "manifest.json") {
		fmt.Fprintf(out, "meeting=%s source_kind=artifact source_path=- status=partial:manifest-missing\n", root)
		files := meetingBundleFiles(root)
		keys := make([]string, 0, len(files))
		for key := range files {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(out, "file=%s path=%s\n", key, files[key])
		}
		return true, nil
	}
	return false, nil
}

func hasFile(root string, name string) bool {
	info, err := os.Stat(filepath.Join(root, name))
	return err == nil && !info.IsDir()
}

func looseCatalogPath(root string) string {
	if hasFile(root, "catalog.json") {
		return "catalog.json"
	}
	return "-"
}

func looseSiteMeetingCount(root string) int {
	catalogPath := filepath.Join(root, "catalog.json")
	if hasFile(root, "catalog.json") {
		return readCatalogMeetingCount(catalogPath)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := filepath.Join(root, entry.Name())
		if hasFile(child, "manifest.json") || hasFile(child, "meeting.webm") || hasFile(child, "transcript.words.v1.json") {
			count++
		}
	}
	return count
}
