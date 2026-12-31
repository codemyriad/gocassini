package zirmeto

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"zirmeto-nc/internal/insight"
	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/transcribe"
)

// `zirmeto-nc speakers` separates the voices of people who shared one device.
// diarize measures who spoke when on one participant's own track and stores
// the turns; apply rewrites a built .meeting bundle from its original
// transcript, an edits document and those stored turns. apply never runs a
// model and never touches the audio, so a meeting republished from it keeps
// its audio identity and every mark stays resolved.
//
// The operator runs this binary rather than importing it, so the exit codes,
// the stderr prefixes and the --json report are a contract with
// zirmeto-operator. Change both sides together.

const (
	speakersExitRuntime      = 1
	speakersExitUsage        = 2
	speakersExitUnavailable  = 3 // no diarization model, or a runtime without Nemotron
	speakersExitNotFound     = 4 // the recording has no stream for that participant
	speakersExitTurnsMissing = 5 // a split has no stored turns file
)

// What --summary does with a summary the edits leave out of date: keep it
// (the default, no model call) or rewrite it.
const (
	speakersSummaryKeep    = "keep"
	speakersSummaryRewrite = "rewrite"
)

const (
	speakersRawASRTranscript   = "transcript.raw-asr.words.v1.json"
	speakersEditsFile          = "speaker-edits.json"
	speakersDefaultTranscript  = "transcript.words.v1.json"
	speakersSeparatedID        = "separated-voices"
	speakersRawASRID           = portable.DefaultWordsTranscriptID
	speakersDiarizationKey     = "x-speakerDiarization"
	speakersEditsKey           = "x-speakerEdits"
	speakersCaptionsFile       = "captions.vtt"
	speakersSummaryFile        = "summary.md"
	speakersBaseSummary        = "summary.raw-asr.md"
	speakersDisplayTranscript  = "transcript.display.v1.json"
	speakersReadableTranscript = "transcript.readable.v1.json"
)

// speakersBuildSummaryKey keeps the build's "summary" block (the
// template that wrote the build's summary, or null for none) while a
// rewritten summary.md is recorded in its place, so putting the build's
// summary back puts its template back too. Only on the bundle's own
// manifest; never packed. "summary" names a rewrite's template only in a
// manifest that has this key.
const speakersBuildSummaryKey = "x-buildSummary"

// speakerFileIDRE is the shape of a participant id (speakerIDFromLabel), and
// so of a turns file name. Anything else is refused before it reaches a path.
var speakerFileIDRE = regexp.MustCompile(`^[a-z0-9_]{1,128}$`)

// Seams so the command can be tested without a model or a recording.
var (
	diarizeSpeakerFn          = transcribe.DiarizeSpeaker
	resolveDiarizationModelFn = transcribe.ResolveDiarizationModel
	loadDiarizationModelFn    = transcribe.LoadDiarizationModel
	lockModelRuntimeFn        = transcribe.LockModelRuntime
	diarizationThreadsFn      = transcribe.DiarizationThreads
	// speakersBeforeAudioCheck runs between apply's writes and its audio
	// check; tests use it to change the audio underneath.
	speakersBeforeAudioCheck = func(string) {}
)

type speakersFailure struct {
	code int
	err  error
}

func (f *speakersFailure) Error() string { return f.err.Error() }
func (f *speakersFailure) Unwrap() error { return f.err }

func speakersFail(code int, format string, args ...any) error {
	return &speakersFailure{code: code, err: fmt.Errorf(format, args...)}
}

func speakersExitCodeFor(err error) int {
	var failure *speakersFailure
	if errors.As(err, &failure) {
		return failure.code
	}
	return speakersExitRuntime
}

func runSpeakers(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printSpeakersUsage(stderr)
		return speakersExitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		printSpeakersUsage(stdout)
		return 0
	case "diarize":
		return runSpeakersDiarize(ctx, args[1:], stdout, stderr)
	case "apply":
		return runSpeakersApply(args[1:], stdout, stderr)
	case "show":
		return runSpeakersShow(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown speakers subcommand %q\n\n", args[0])
		printSpeakersUsage(stderr)
		return speakersExitUsage
	}
}

func printSpeakersUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  zirmeto-nc speakers diarize <x.run|x.mkv> --speaker <speakerId> --out <turns.json> [--model <path>]
  zirmeto-nc speakers apply   <dir.meeting> --edits <edits.json> --turns-dir <dir> [--recording <x.run|x.mkv>] [--json]
  zirmeto-nc speakers show    <x.meeting|x.opus> [--json]

Separate the voices of people who shared one device.

diarize finds who spoke when on one participant's own audio and writes the
turns (times and voice numbers only, no voice data). The model is --model,
else $CASSINI_DIARIZATION_MODEL, else the speaker separation model installed
in the model store (Settings, or zirmeto-nc models install
nemotron-3-diarization-int8). It runs on the CPU with
$CASSINI_DIARIZATION_THREADS threads (default 2, at most 16).

apply rewrites a .meeting bundle in place from its original transcript, the
edits document (cassini.speaker-edits.v1) and <turns-dir>/<speakerId>.json for
each split. It runs no model and never touches the audio. An edits document
that changes nothing restores the bundle as it was built. With --recording,
turns measured on any other recording are refused.

show prints the speakers a meeting has, the default transcript and the edits
revision applied.

Exit codes: 0 ok, 1 runtime, 2 usage, 3 diarization unavailable, 4 speaker not
found, 5 a split has no turns file.
`)
}

// ---------------------------------------------------------------- diarize

func runSpeakersDiarize(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zirmeto-nc speakers diarize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	speaker := fs.String("speaker", "", "participant id whose audio to diarize")
	out := fs.String("out", "", "where to write the speaker turns (JSON)")
	modelPath := fs.String("model", "", "Nemotron diarization ONNX model (default: $CASSINI_DIARIZATION_MODEL or the installed model)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  zirmeto-nc speakers diarize ./runs/meeting.run --speaker spk_... --out ./turns/spk_....json [--model ./model.int8.onnx]

`)
		fs.PrintDefaults()
	}
	files, code := parseAnnotateArgs(fs, args, 1)
	if code >= 0 {
		return code
	}
	if strings.TrimSpace(*speaker) == "" || strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "zirmeto-nc speakers diarize: --speaker and --out are required")
		return speakersExitUsage
	}
	input, err := resolveBuildInput(files[0])
	if err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: %v\n", err)
		return speakersExitRuntime
	}
	var model transcribe.DiarizationModel
	if *modelPath != "" {
		model, err = loadDiarizationModelFn(*modelPath)
	} else {
		model, err = resolveDiarizationModelFn(transcribe.DefaultCacheDir())
	}
	if err != nil {
		if errors.Is(err, transcribe.ErrDiarizationUnavailable) {
			fmt.Fprintf(stderr, "diarization-unavailable: %v\n", err)
			return speakersExitUnavailable
		}
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: %v\n", err)
		return speakersExitRuntime
	}
	// Diarizing is inference: it waits for a build or a model check using the
	// same store to finish, and they wait for it, as they do for each other.
	unlock, err := lockModelRuntimeFn(ctx, transcribe.DefaultCacheDir())
	if err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: model runtime lock: %v\n", err)
		return speakersExitRuntime
	}
	defer unlock()
	// The operator sets the threads from its own budget; only the speed
	// depends on them, and the turn set records how many ran.
	threads, err := diarizationThreadsFn()
	if err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: %v\n", err)
	}
	set, err := diarizeSpeakerFn(ctx, input.RecordingPath, *speaker, model, threads)
	switch {
	case errors.Is(err, transcribe.ErrSpeakerNotFound):
		fmt.Fprintf(stderr, "speaker-not-found: %s\n", *speaker)
		return speakersExitNotFound
	case errors.Is(err, transcribe.ErrDiarizationUnavailable):
		fmt.Fprintf(stderr, "diarization-unavailable: %v\n", err)
		return speakersExitUnavailable
	case err != nil:
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: %v\n", err)
		return speakersExitRuntime
	}
	if err := transcribe.WriteSpeakerTurnSet(*out, set); err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers diarize: write turns: %v\n", err)
		return speakersExitRuntime
	}
	voices := map[int]bool{}
	for _, t := range set.Turns {
		voices[t.Speaker] = true
	}
	fmt.Fprintf(stdout, "speaker-turns -> %s (%d turns, %d voices, %d ms)\n", *out, len(set.Turns), len(voices), set.ElapsedMS)
	return 0
}

// ---------------------------------------------------------------- apply

// speakersApplyReport is what apply prints with --json. Lists are never null.
type speakersApplyReport struct {
	Revision     int                   `json:"revision"`
	Splits       []speakersSplitReport `json:"splits"`
	Missing      []string              `json:"missing"`
	Inconclusive []string              `json:"inconclusive"`
	Merged       int                   `json:"merged"`
	SpeakerCount int                   `json:"speakerCount"`
	// Summary says what happened to summary.md: "none" (the meeting has no
	// summary), "unchanged" (nothing to do, or already written for these
	// exact edits), "regenerated" (rewritten for the new speakers),
	// "restored" (an undo with rewrite put the build's own summary back), or
	// "stale" (not asked to rewrite, no summary model, or it failed: the
	// summary still credits the speakers it was written for; a failure's
	// reason is on stderr, and applying the same edits again tries again).
	Summary string `json:"summary"`
	// SummarySHA256 says which summary the meeting now has: the SHA-256 of
	// the summary.md apply wrote, as x-speakerEdits.summary records it on the
	// default transcript, or "" for the build's own (or none). A
	// reader compares it with the recording it shows: the last apply's
	// Summary alone does not say whether an earlier one rewrote it.
	SummarySHA256 string `json:"summarySha256"`
	// SummaryStartedAt and SummaryFinishedAt bracket the model call when this
	// apply rewrote the summary ("regenerated"), so the run can time the
	// rewrite apart from the rest of the replay (D-899). Absent otherwise.
	SummaryStartedAt  string `json:"summaryStartedAt,omitempty"`
	SummaryFinishedAt string `json:"summaryFinishedAt,omitempty"`
	// SummaryReason is "template_fallback" when this apply's rewrite was
	// written by the built-in template because the configured one could not
	// run, so the Operator can say so on the attempt (D-819). Absent otherwise.
	SummaryReason string `json:"summaryReason,omitempty"`
}

type speakersSplitReport struct {
	SpeakerID    string   `json:"speakerId"`
	Voices       []string `json:"voices"`
	Inconclusive bool     `json:"inconclusive"`
}

// speakerEditsRecord is x-speakerEdits on the speech-to-text step of the
// default transcript: which revision of people's speaker edits the transcript
// reflects, whether they renamed a speaker or separated voices. Readers
// compare its revision with the operator's, and its summary with the one they
// show.
type speakerEditsRecord struct {
	EditsRevision int    `json:"editsRevision"`
	EditsSHA256   string `json:"editsSha256"`
	// Summary is present once apply has rewritten summary.md, and says for
	// which edits and with which model; provenance.meetingSummary still
	// describes the build's summary, now kept as summary.raw-asr.md.
	Summary *speakerSummaryRecord `json:"summary,omitempty"`
}

// speakerDiarizationRecord is manifest.json's x-speakerDiarization, and (less
// Base) the separated-voices transcript's provenance: how voices were
// separated. Only a meeting with a split that found voices has one; a rename
// separates nothing. Counts and ids only: nothing in it is voice data.
type speakerDiarizationRecord struct {
	Backend          string                    `json:"backend,omitempty"`
	Model            string                    `json:"model,omitempty"`
	ModelSHA256      string                    `json:"modelSha256,omitempty"`
	MinDurationOn    float64                   `json:"minDurationOn,omitempty"`
	MinDurationOff   float64                   `json:"minDurationOff,omitempty"`
	Assignment       string                    `json:"assignment,omitempty"`
	SourceSeparation bool                      `json:"sourceSeparation"`
	Splits           []speakerDiarizationSplit `json:"splits"`
	// Base holds the manifest members the build wrote and a split rewrites,
	// so undoing it restores them exactly. Only on the bundle's own manifest;
	// never packed.
	Base *speakerDiarizationBase `json:"base,omitempty"`
}

type speakerDiarizationSplit struct {
	// A meeting can contain both previously saved turns and new splits.
	MinReplyDurationOn float64  `json:"minReplyDurationOn,omitempty"`
	SpeakerID          string   `json:"speakerId"`
	Voices             []string `json:"voices"`
	TurnCount          int      `json:"turnCount"`
	SpeakerCount       int      `json:"speakerCount"`
	Inconclusive       bool     `json:"inconclusive"`
}

// speakerSummaryRecord is the summary member of x-speakerEdits: the
// summary.md apply wrote (by SHA-256), the model that wrote it, the edits it
// was written for and the edited transcript it was written from (both by
// SHA-256). Apply skips the summary model while summary.md and the edited
// transcript are still those, so a retried or replayed apply, or a new
// revision that changes nobody's words or name, is not billed again.
type speakerSummaryRecord struct {
	Rewritten        bool   `json:"rewritten"`
	Model            string `json:"model,omitempty"`
	SHA256           string `json:"sha256"`
	EditsSHA256      string `json:"editsSha256"`
	TranscriptSHA256 string `json:"transcriptSha256,omitempty"`
}

type speakerDiarizationBase struct {
	SpeakerCount     json.RawMessage `json:"speakerCount,omitempty"`
	SegmentCount     json.RawMessage `json:"segmentCount,omitempty"`
	Transcripts      json.RawMessage `json:"transcripts,omitempty"`
	TranscriptStyles json.RawMessage `json:"transcriptStyles,omitempty"`
}

func runSpeakersApply(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zirmeto-nc speakers apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	editsPath := fs.String("edits", "", "speaker edits document (cassini.speaker-edits.v1)")
	turnsDir := fs.String("turns-dir", "", "directory holding <speakerId>.json turns for each split")
	emitJSON := fs.Bool("json", false, "print the report as JSON")
	recording := fs.String("recording", "", "the capture (x.run or x.mkv) the turns were measured on; turns measured on any other recording are refused")
	summaryMode := fs.String("summary", speakersSummaryKeep, "an existing summary: keep it, marked as written before these edits, or rewrite it for them (one summary-model call)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  zirmeto-nc speakers apply ./meetings/meeting.meeting --edits ./edits.json --turns-dir ./turns [--recording ./runs/meeting.run] [--summary keep|rewrite] [--json]

A meeting's summary names its speakers. By default an apply never changes the
summary, not even when it undoes every edit, and reports it "stale" when it was
written for other speakers; --summary rewrite asks the summary model for a new
one, which costs a model call, and when every edit is undone puts the build's
own summary back for free.

`)
		fs.PrintDefaults()
	}
	files, code := parseAnnotateArgs(fs, args, 1)
	if code >= 0 {
		return code
	}
	if *editsPath == "" || *turnsDir == "" {
		fmt.Fprintln(stderr, "zirmeto-nc speakers apply: --edits and --turns-dir are required")
		return speakersExitUsage
	}
	if *summaryMode != speakersSummaryKeep && *summaryMode != speakersSummaryRewrite {
		fmt.Fprintf(stderr, "zirmeto-nc speakers apply: --summary must be %s or %s, got %q\n", speakersSummaryKeep, speakersSummaryRewrite, *summaryMode)
		return speakersExitUsage
	}
	editsRaw, err := os.ReadFile(*editsPath)
	if err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers apply: %v\n", err)
		return speakersExitRuntime
	}
	recordingSHA256 := ""
	if *recording != "" {
		input, err := resolveBuildInput(*recording)
		if err != nil {
			fmt.Fprintf(stderr, "zirmeto-nc speakers apply: %v\n", err)
			return speakersExitRuntime
		}
		if recordingSHA256, err = annotateFileSHA256(input.RecordingPath); err != nil {
			fmt.Fprintf(stderr, "zirmeto-nc speakers apply: hash recording: %v\n", err)
			return speakersExitRuntime
		}
	}
	report, err := applySpeakerEditsToBundle(files[0], editsRaw, *turnsDir, recordingSHA256, *summaryMode == speakersSummaryRewrite, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return speakersExitCodeFor(err)
	}
	if *emitJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintf(stderr, "zirmeto-nc speakers apply: write report: %v\n", err)
			return speakersExitRuntime
		}
		return 0
	}
	fmt.Fprintf(stdout, "revision %d: %d speakers", report.Revision, report.SpeakerCount)
	for _, split := range report.Splits {
		if split.Inconclusive {
			fmt.Fprintf(stdout, "; %s: only one voice found", split.SpeakerID)
			continue
		}
		fmt.Fprintf(stdout, "; %s: %d voices", split.SpeakerID, len(split.Voices))
	}
	if report.Merged > 0 {
		fmt.Fprintf(stdout, "; %d segments merged", report.Merged)
	}
	fmt.Fprintln(stdout)
	return 0
}

// applySpeakerEditsToBundle applies an edits document to a .meeting bundle in
// place. The original transcript is kept byte for byte beside it
// (transcript.raw-asr.words.v1.json) and is the base of every apply, so
// applying is idempotent and an edits document that changes nothing leaves no
// trace. A split that found voices lists that copy as the raw-asr transcript
// next to the separated one; a rename only relabels the one transcript, and
// the copy is kept for undo, unlisted. Warnings (a summary that could not be
// rewritten) go to stderr. With recordingSHA256, every turn set must have been
// measured on that recording.
func applySpeakerEditsToBundle(meetingDir string, editsRaw []byte, turnsDir, recordingSHA256 string, rewriteSummary bool, stderr io.Writer) (speakersApplyReport, error) {
	doc, err := transcribe.ParseSpeakerEdits(editsRaw)
	if err != nil {
		return speakersApplyReport{}, speakersFail(speakersExitRuntime, "invalid: %v", err)
	}
	turnSets := map[string]transcribe.SpeakerTurnSet{}
	for _, split := range doc.Splits {
		if !speakerFileIDRE.MatchString(split.SpeakerID) {
			return speakersApplyReport{}, speakersFail(speakersExitRuntime, "invalid: cannot split %q", split.SpeakerID)
		}
		path := filepath.Join(turnsDir, split.SpeakerID+".json")
		set, err := transcribe.ReadSpeakerTurnSet(path)
		if errors.Is(err, os.ErrNotExist) {
			return speakersApplyReport{}, speakersFail(speakersExitTurnsMissing, "turns-missing: %s", split.SpeakerID)
		}
		if err != nil {
			return speakersApplyReport{}, speakersFail(speakersExitRuntime, "read turns: %v", err)
		}
		if err := set.Check(); err != nil {
			return speakersApplyReport{}, speakersFail(speakersExitRuntime, "read turns: %v", err)
		}
		// Turns name times in one recording; on another they would credit
		// words to voices that never said them.
		if recordingSHA256 != "" && set.Source.SHA256 != recordingSHA256 {
			return speakersApplyReport{}, speakersFail(speakersExitRuntime, "turns-source-mismatch: %s was measured on recording %s, not on %s", split.SpeakerID, set.Source.SHA256, recordingSHA256)
		}
		turnSets[split.SpeakerID] = set
	}

	root, err := filepath.Abs(meetingDir)
	if err != nil {
		return speakersApplyReport{}, err
	}
	manifestPath := filepath.Join(root, "manifest.json")
	manifestRaw, err := os.ReadFile(manifestPath)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("read meeting artifact manifest: %w", err)
	}
	manifest, err := parseOrderedJSONObject(manifestRaw)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("parse meeting artifact manifest: %w", err)
	}
	files, err := manifest.object("files")
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("meeting artifact manifest files: %w", err)
	}
	if files == nil {
		files = &orderedJSONObject{}
	}
	audioPath := filepath.Join(root, orderedString(files, "audio", "meeting.webm"))
	primaryName := orderedString(files, "transcript", speakersDefaultTranscript)
	primaryPath := filepath.Join(root, primaryName)
	rawASRPath := filepath.Join(root, speakersRawASRTranscript)

	audioBefore, err := annotateFileSHA256(audioPath)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("hash meeting audio: %w", err)
	}

	applied := fileExists(rawASRPath)
	basePath := primaryPath
	if applied {
		basePath = rawASRPath
	}
	baseRaw, err := os.ReadFile(basePath)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("read base transcript: %w", err)
	}
	base, err := transcribe.ReadTranscriptSpeakers(basePath)
	if err != nil {
		return speakersApplyReport{}, err
	}
	segments, roster, result, err := transcribe.ApplySpeakerEdits(base.Segments(), base.Roster(), doc, turnSets)
	if err != nil {
		return speakersApplyReport{}, speakersFail(speakersExitRuntime, "invalid: %v", err)
	}
	if len(result.Missing) > 0 {
		return speakersApplyReport{}, speakersFail(speakersExitTurnsMissing, "turns-missing: %s", result.Missing[0])
	}

	// The record of what the build wrote: the stash, while the manifest holds
	// one (a split); otherwise the manifest's members still are the build's.
	// That is so before the first apply, after a rename (which changes none
	// of them), and also after a crash part way through an apply (the raw-asr
	// copy is written before the manifest) or through an undo (the manifest
	// is restored before the raw-asr copy is removed).
	var stash speakerDiarizationBase
	var previous speakerDiarizationRecord
	if raw, ok := manifest.get(speakersDiarizationKey); ok {
		if err := json.Unmarshal(raw, &previous); err != nil {
			return speakersApplyReport{}, fmt.Errorf("parse %s: %w", speakersDiarizationKey, err)
		}
	}
	previousEdits, err := readBundleSpeakerEdits(manifest, files)
	if err != nil {
		return speakersApplyReport{}, err
	}
	if previous.Base != nil {
		stash = *previous.Base
	} else {
		stash.SpeakerCount, _ = manifest.get("speakerCount")
		stash.SegmentCount, _ = manifest.get("segmentCount")
		stash.TranscriptStyles, _ = manifest.get("transcriptStyles")
		// A rename records its edits on the default entry; the build's
		// entries are the same without them.
		if raw, ok := files.get("transcripts"); ok {
			if stash.Transcripts, err = withoutSpeakerEdits(raw); err != nil {
				return speakersApplyReport{}, err
			}
		}
	}

	report := speakersApplyReport{
		Revision:     doc.Revision,
		Splits:       []speakersSplitReport{},
		Missing:      []string{},
		Inconclusive: append([]string{}, result.Inconclusive...),
		Merged:       result.Merged,
	}
	appliedSplits := 0
	for _, split := range result.Splits {
		inconclusive := len(split.SubSpeakerIDs) < 2
		voices := []string{}
		if !inconclusive {
			voices = append(voices, split.SubSpeakerIDs...)
			appliedSplits++
		}
		report.Splits = append(report.Splits, speakersSplitReport{SpeakerID: split.ParentID, Voices: voices, Inconclusive: inconclusive})
	}
	// Separated means a split found voices or a merge moved words (merges are
	// between voices, so they need a split). Effective adds a speaker who is
	// in both rosters getting a new name. Not "the roster changed": the
	// result roster lists only speakers with words, so a bundle built without
	// a transcript (every participant listed, no words) would otherwise lose
	// its participants and its untranscribed marker to any edits document. It
	// stays as built; a rerun that transcribes it replays the edits then.
	separated := appliedSplits > 0 || result.Merged > 0
	effective := separated || renamesSpeaker(base.Roster(), roster)
	// A rename changes speakers[].label and nothing else: the words, their
	// segments and the transcript's place in the manifest stay as built.
	edited := base.WithLabels(roster)
	if separated {
		if edited, err = base.WithSpeakers(segments, roster); err != nil {
			return speakersApplyReport{}, err
		}
	}

	baseCount, err := rawInt(stash.SpeakerCount)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("manifest speakerCount: %w", err)
	}
	report.SpeakerCount = baseCount
	report.Summary = "unchanged"
	if !fileExists(filepath.Join(root, speakersSummaryFile)) && !fileExists(filepath.Join(root, speakersBaseSummary)) {
		report.Summary = "none"
	}

	if !effective {
		// Undoing every edit puts the build's summary back only when asked
		// to rewrite: without rewrite the summary people last read stays,
		// and so does the kept copy, so a later rewrite can still restore it.
		// The kept copy goes last in a rewriting undo, so while it is there
		// the summary still has to be put back, even when an interrupted
		// undo already removed the raw-asr copy.
		if fileExists(filepath.Join(root, speakersBaseSummary)) {
			if rewriteSummary {
				report.Summary = "restored"
			} else {
				// SummarySHA256 stays "": the undone recording carries no
				// record, and the summary on screen has not changed.
				rewritten, err := speakerSummaryRewritten(root)
				if err != nil {
					return speakersApplyReport{}, err
				}
				if rewritten {
					report.Summary = "stale"
				}
			}
		}
		if applied {
			if err := restoreSpeakerBase(root, manifest, files, stash, primaryPath, baseRaw, base, rewriteSummary); err != nil {
				return speakersApplyReport{}, err
			}
		} else if rewriteSummary {
			if err := restoreSpeakerSummary(root, manifest, manifestPath); err != nil {
				return speakersApplyReport{}, err
			}
		}
	} else {
		if separated {
			report.SpeakerCount = baseCount + edited.LogicalSpeakerCount() - base.LogicalSpeakerCount()
		}
		editsRecord := speakerEditsRecord{EditsRevision: doc.Revision, EditsSHA256: sha256Hex(editsRaw)}
		record := speakerDiarizationRecord{
			SourceSeparation: false,
			Splits:           []speakerDiarizationSplit{},
		}
		for i, split := range result.Splits {
			set := turnSets[split.ParentID]
			if record.Model == "" {
				record.Backend = fmt.Sprintf("sherpa-onnx %s Nemotron diarization, %s, %d threads", set.Model.Runtime, strings.ToUpper(set.Params.Provider), set.Params.Threads)
				record.Model = set.Model.Name
				record.ModelSHA256 = set.Model.SHA256
				record.MinDurationOn = set.Params.MinDurationOn
				record.MinDurationOff = set.Params.MinDurationOff
				record.Assignment = set.Assignment
			}
			record.Splits = append(record.Splits, speakerDiarizationSplit{
				MinReplyDurationOn: set.Params.MinReplyDurationOn,
				SpeakerID:          split.ParentID,
				Voices:             report.Splits[i].Voices,
				TurnCount:          split.TurnCount,
				SpeakerCount:       split.SpeakerCount,
				Inconclusive:       report.Splits[i].Inconclusive,
			})
		}
		// The summary model runs before the first write: it is the slow,
		// fallible step, and the bundle stays as it was while it runs.
		summary, err := planSpeakerSummary(root, previousEdits.Summary, edited, editsRecord.EditsSHA256, rewriteSummary, stderr)
		if err != nil {
			return speakersApplyReport{}, err
		}
		report.Summary = summary.status
		report.SummaryStartedAt, report.SummaryFinishedAt = summary.startedAt, summary.finishedAt
		report.SummaryReason = summary.reason
		editsRecord.Summary = summary.record
		if summary.record != nil {
			report.SummarySHA256 = summary.record.SHA256
		}
		if !applied {
			// Kept byte for byte: this is the base of every later apply, and
			// the only copy of it once the primary transcript is replaced, so
			// it is on disk before that happens.
			if err := writeFileDurable(rawASRPath, baseRaw, 0o644); err != nil {
				return speakersApplyReport{}, fmt.Errorf("keep original transcript: %w", err)
			}
		}
		if err := edited.Write(primaryPath); err != nil {
			return speakersApplyReport{}, fmt.Errorf("write transcript: %w", err)
		}
		if err := writeFileAtomic(filepath.Join(root, speakersEditsFile), editsRaw, 0o644); err != nil {
			return speakersApplyReport{}, fmt.Errorf("write speaker edits: %w", err)
		}
		if err := regenerateSpeakerCaptions(root, edited); err != nil {
			return speakersApplyReport{}, err
		}
		if err := writeSpeakerSummary(root, summary); err != nil {
			return speakersApplyReport{}, err
		}
		// Display and readable documents carry their own copies of speaker
		// labels; the viewer derives both from the words when they are absent.
		for key, name := range map[string]string{"displayTranscript": speakersDisplayTranscript, "readableTranscript": speakersReadableTranscript} {
			if err := removeIfExists(filepath.Join(root, orderedString(files, key, name))); err != nil {
				return speakersApplyReport{}, err
			}
			files.delete(key)
		}
		if summary.body != nil {
			recordRewrittenSummaryBlock(manifest, summary.template)
		}
		if separated {
			err = writeSeparatedVoicesManifest(manifest, files, stash, record, editsRecord, primaryName, report.SpeakerCount, len(segments))
		} else {
			err = writeRenamedSpeakersManifest(manifest, files, stash, editsRecord)
		}
		if err != nil {
			return speakersApplyReport{}, err
		}
		if err := writeOrderedJSON(manifestPath, manifest); err != nil {
			return speakersApplyReport{}, fmt.Errorf("write meeting artifact manifest: %w", err)
		}
	}

	speakersBeforeAudioCheck(root)
	audioAfter, err := annotateFileSHA256(audioPath)
	if err != nil {
		return speakersApplyReport{}, fmt.Errorf("hash meeting audio: %w", err)
	}
	if audioAfter != audioBefore {
		return speakersApplyReport{}, fmt.Errorf("meeting audio changed during apply (sha256 %s -> %s); a speaker edit must never re-encode the audio", audioBefore, audioAfter)
	}
	return report, nil
}

// writeSeparatedVoicesManifest points the manifest at the separated transcript
// as the default and the original as raw-asr, and records the split and the
// edits on the separated one.
func writeSeparatedVoicesManifest(manifest, files *orderedJSONObject, stash speakerDiarizationBase, record speakerDiarizationRecord, edits speakerEditsRecord, primaryName string, speakerCount, segmentCount int) error {
	// A rename before this split recorded its edits on the build's step; they
	// now belong to the separated transcript alone.
	if err := setSpeechToTextMember(manifest, speakersEditsKey, nil); err != nil {
		return err
	}
	var speechToText *orderedJSONObject
	if prov, err := manifest.object("provenance"); err == nil && prov != nil {
		if step, err := prov.object("speechToText"); err == nil && step != nil {
			speechToText = step
		}
	}
	recordRaw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	editsRaw, err := json.Marshal(edits)
	if err != nil {
		return err
	}
	separatedProv := speechToText.clone()
	separatedProv.set(speakersDiarizationKey, recordRaw)
	separatedProv.set(speakersEditsKey, editsRaw)
	transcripts := []json.RawMessage{}
	add := func(entry *orderedJSONObject) error {
		raw, err := entry.MarshalJSON()
		if err != nil {
			return err
		}
		transcripts = append(transcripts, raw)
		return nil
	}
	separated := &orderedJSONObject{}
	separated.set("id", mustJSON(speakersSeparatedID))
	separated.set("path", mustJSON(primaryName))
	separated.set("default", mustJSON(true))
	if err := separated.setObject("provenance", separatedProv); err != nil {
		return err
	}
	if err := add(separated); err != nil {
		return err
	}
	rawASR := &orderedJSONObject{}
	rawASR.set("id", mustJSON(speakersRawASRID))
	rawASR.set("path", mustJSON(speakersRawASRTranscript))
	if speechToText != nil {
		if err := rawASR.setObject("provenance", speechToText.clone()); err != nil {
			return err
		}
	}
	if err := add(rawASR); err != nil {
		return err
	}
	// Further transcripts (additional models) follow. The build's entry for
	// the primary file is the one raw-asr now stands for.
	if len(stash.Transcripts) > 0 {
		var existing []json.RawMessage
		if err := json.Unmarshal(stash.Transcripts, &existing); err != nil {
			return fmt.Errorf("manifest files.transcripts: %w", err)
		}
		for _, raw := range existing {
			var ref struct {
				ID   string `json:"id"`
				Path string `json:"path"`
			}
			if err := json.Unmarshal(raw, &ref); err != nil {
				return fmt.Errorf("manifest files.transcripts: %w", err)
			}
			if ref.Path == primaryName || ref.ID == speakersSeparatedID || ref.ID == speakersRawASRID {
				continue
			}
			transcripts = append(transcripts, raw)
		}
	}
	transcriptsRaw, err := json.Marshal(transcripts)
	if err != nil {
		return err
	}
	files.set("transcripts", transcriptsRaw)
	// Splitting changes speaker attribution only. The original, now raw-asr,
	// and the new default came from the same recognition pass. Rebuild from
	// the stash on every apply so undo and retries cannot accumulate aliases.
	var details portable.RecordingDetails
	if raw, ok := manifest.get("recordingDetails"); ok {
		if err := json.Unmarshal(raw, &details); err != nil {
			return fmt.Errorf("manifest recordingDetails: %w", err)
		}
	}
	var styles map[string]json.RawMessage
	if len(stash.TranscriptStyles) != 0 {
		if err := json.Unmarshal(stash.TranscriptStyles, &styles); err != nil {
			return fmt.Errorf("manifest transcriptStyles: %w", err)
		}
	}
	delete(styles, speakersRawASRID)
	delete(styles, speakersSeparatedID)
	if writing := details.WritingDown; writing != nil && (writing.TranscriptStyle == "clean" || writing.TranscriptStyle == "verbatim") {
		if styles == nil {
			styles = make(map[string]json.RawMessage)
		}
		styles[speakersRawASRID] = mustJSON(writing.TranscriptStyle)
	}
	if len(styles) > 0 {
		manifest.set("transcriptStyles", mustJSON(styles))
	} else {
		manifest.delete("transcriptStyles")
	}
	if err := manifest.setObject("files", files); err != nil {
		return err
	}
	manifest.set("speakerCount", mustJSON(speakerCount))
	if len(stash.SegmentCount) > 0 {
		manifest.set("segmentCount", mustJSON(segmentCount))
	}
	stashed := record
	stashed.Base = &stash
	stashedRaw, err := json.Marshal(stashed)
	if err != nil {
		return err
	}
	manifest.set(speakersDiarizationKey, stashedRaw)
	return nil
}

// writeRenamedSpeakersManifest records a rename: the manifest is the build's
// (a split before it is undone from the stash), with the edits on the
// default transcript's own speech-to-text step. No transcript is added and
// nothing says voices were separated, because none were.
func writeRenamedSpeakersManifest(manifest, files *orderedJSONObject, stash speakerDiarizationBase, edits speakerEditsRecord) error {
	if err := restoreBuildManifestMembers(manifest, files, stash); err != nil {
		return err
	}
	raw, err := json.Marshal(edits)
	if err != nil {
		return err
	}
	if len(stash.Transcripts) == 0 {
		return setSpeechToTextMember(manifest, speakersEditsKey, raw)
	}
	// A bundle that lists its transcripts packs each entry's own step.
	var entries []json.RawMessage
	if err := json.Unmarshal(stash.Transcripts, &entries); err != nil {
		return fmt.Errorf("manifest files.transcripts: %w", err)
	}
	i, err := defaultTranscriptEntry(entries)
	if err != nil || i < 0 {
		return err
	}
	entry, err := parseOrderedJSONObject(entries[i])
	if err != nil {
		return fmt.Errorf("manifest files.transcripts: %w", err)
	}
	prov, err := entry.object("provenance")
	if err != nil {
		return fmt.Errorf("manifest files.transcripts provenance: %w", err)
	}
	if prov == nil {
		prov = &orderedJSONObject{}
	}
	prov.set(speakersEditsKey, raw)
	if err := entry.setObject("provenance", prov); err != nil {
		return err
	}
	if entries[i], err = entry.MarshalJSON(); err != nil {
		return err
	}
	transcripts, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	files.set("transcripts", transcripts)
	return manifest.setObject("files", files)
}

// defaultTranscriptEntry is the index of the entry pack makes the default
// (the first marked default, else the first), or -1 for none.
func defaultTranscriptEntry(entries []json.RawMessage) (int, error) {
	for i, raw := range entries {
		var ref struct {
			Default bool `json:"default"`
		}
		if err := json.Unmarshal(raw, &ref); err != nil {
			return -1, fmt.Errorf("manifest files.transcripts: %w", err)
		}
		if ref.Default {
			return i, nil
		}
	}
	if len(entries) > 0 {
		return 0, nil
	}
	return -1, nil
}

// withoutSpeakerEdits returns files.transcripts with x-speakerEdits removed
// from every entry's provenance: the entries as the build wrote them.
func withoutSpeakerEdits(transcripts json.RawMessage) (json.RawMessage, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(transcripts, &entries); err != nil {
		return nil, fmt.Errorf("manifest files.transcripts: %w", err)
	}
	changed := false
	for i, raw := range entries {
		entry, err := parseOrderedJSONObject(raw)
		if err != nil {
			return nil, fmt.Errorf("manifest files.transcripts: %w", err)
		}
		prov, err := entry.object("provenance")
		if err != nil {
			return nil, fmt.Errorf("manifest files.transcripts provenance: %w", err)
		}
		if _, ok := prov.get(speakersEditsKey); !ok {
			continue
		}
		prov.delete(speakersEditsKey)
		if err := entry.setObject("provenance", prov); err != nil {
			return nil, err
		}
		if entries[i], err = entry.MarshalJSON(); err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return transcripts, nil
	}
	return json.Marshal(entries)
}

// restoreBuildManifestMembers puts back the members a split rewrites, as the
// build wrote them, and drops every record of people's edits.
func restoreBuildManifestMembers(manifest, files *orderedJSONObject, stash speakerDiarizationBase) error {
	if len(stash.Transcripts) > 0 {
		files.set("transcripts", stash.Transcripts)
	} else {
		files.delete("transcripts")
	}
	if err := manifest.setObject("files", files); err != nil {
		return err
	}
	for key, raw := range map[string]json.RawMessage{
		"speakerCount":     stash.SpeakerCount,
		"segmentCount":     stash.SegmentCount,
		"transcriptStyles": stash.TranscriptStyles,
	} {
		if len(raw) > 0 {
			manifest.set(key, raw)
		} else {
			manifest.delete(key)
		}
	}
	manifest.delete(speakersDiarizationKey)
	return setSpeechToTextMember(manifest, speakersEditsKey, nil)
}

// setSpeechToTextMember sets one member of provenance.speechToText, or with
// nil removes it. Setting creates the step when the build wrote none; a
// removal that empties a step this created removes it again, so the manifest
// is the build's byte for byte.
func setSpeechToTextMember(manifest *orderedJSONObject, key string, value json.RawMessage) error {
	prov, err := manifest.object("provenance")
	if err != nil {
		return fmt.Errorf("manifest provenance: %w", err)
	}
	if prov == nil && value == nil {
		return nil
	}
	if prov == nil {
		prov = &orderedJSONObject{}
	}
	step, err := prov.object("speechToText")
	if err != nil {
		return fmt.Errorf("manifest provenance.speechToText: %w", err)
	}
	if step == nil && value == nil {
		return nil
	}
	if step == nil {
		step = &orderedJSONObject{}
	}
	if value == nil {
		if _, ok := step.get(key); !ok {
			return nil
		}
		step.delete(key)
	} else {
		step.set(key, value)
	}
	if len(step.members) == 0 {
		prov.delete("speechToText")
	} else if err := prov.setObject("speechToText", step); err != nil {
		return err
	}
	if len(prov.members) == 0 {
		manifest.delete("provenance")
		return nil
	}
	return manifest.setObject("provenance", prov)
}

// readBundleSpeakerEdits reads x-speakerEdits from the bundle's default
// transcript: the speech-to-text step of the default files.transcripts entry
// (a split), else provenance.speechToText (a rename). Zero when there is none.
func readBundleSpeakerEdits(manifest, files *orderedJSONObject) (speakerEditsRecord, error) {
	var record speakerEditsRecord
	step, err := manifest.object("provenance")
	if err == nil && step != nil {
		step, err = step.object("speechToText")
	}
	if err != nil {
		return record, fmt.Errorf("manifest provenance.speechToText: %w", err)
	}
	if raw, ok := files.get("transcripts"); ok {
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return record, fmt.Errorf("manifest files.transcripts: %w", err)
		}
		i, err := defaultTranscriptEntry(entries)
		if err != nil {
			return record, err
		}
		if i >= 0 {
			entry, err := parseOrderedJSONObject(entries[i])
			if err != nil {
				return record, fmt.Errorf("manifest files.transcripts: %w", err)
			}
			if step, err = entry.object("provenance"); err != nil {
				return record, fmt.Errorf("manifest files.transcripts provenance: %w", err)
			}
		}
	}
	if raw, ok := step.get(speakersEditsKey); ok {
		if err := json.Unmarshal(raw, &record); err != nil {
			return record, fmt.Errorf("parse %s: %w", speakersEditsKey, err)
		}
	}
	return record, nil
}

// restoreSpeakerBase undoes every edit: the original transcript, captions and
// manifest members come back as the build wrote them.
func restoreSpeakerBase(root string, manifest, files *orderedJSONObject, stash speakerDiarizationBase, primaryPath string, baseRaw []byte, base transcribe.TranscriptSpeakers, restoreSummary bool) error {
	if err := writeFileAtomic(primaryPath, baseRaw, 0o644); err != nil {
		return fmt.Errorf("restore transcript: %w", err)
	}
	if err := regenerateSpeakerCaptions(root, base); err != nil {
		return err
	}
	if restoreSummary {
		if err := putBackSpeakerSummary(root); err != nil {
			return err
		}
	}
	if err := restoreBuildManifestMembers(manifest, files, stash); err != nil {
		return err
	}
	if restoreSummary {
		restoreBuildSummaryBlock(manifest)
	}
	if err := writeOrderedJSON(filepath.Join(root, "manifest.json"), manifest); err != nil {
		return fmt.Errorf("write meeting artifact manifest: %w", err)
	}
	// Last, so a crash before this point leaves the base where the next
	// apply looks for it; the manifest is the build's again, which is where
	// that apply then reads the build's values.
	if err := removeIfExists(filepath.Join(root, speakersEditsFile)); err != nil {
		return err
	}
	if err := removeIfExists(filepath.Join(root, speakersRawASRTranscript)); err != nil {
		return err
	}
	if !restoreSummary {
		return nil
	}
	// After the raw-asr copy: while the build's summary is kept, the next
	// apply knows the summary was rewritten and reports it restored.
	return removeIfExists(filepath.Join(root, speakersBaseSummary))
}

// summarizeSpeakersFn writes a new summary for an edited transcript and names
// the model and the template that wrote it; tests replace it so no LLM is
// called.
var summarizeSpeakersFn = func(t transcribe.TranscriptSpeakers) (written transcribe.WrittenSummary, model string, err error) {
	cfg := transcribe.DefaultBuildConfig().SummaryLLM
	if !cfg.IsConfigured() {
		return transcribe.WrittenSummary{}, "", errSummaryModelUnavailable
	}
	written, err = t.Summarize(cfg)
	return written, cfg.Model, err
}

var errSummaryModelUnavailable = errors.New("no summary model configured")

// speakerSummaryPlan is what an apply does to summary.md, decided before the
// bundle is touched.
type speakerSummaryPlan struct {
	status   string // the report's summary value
	body     []byte // the new summary.md, nil to leave it as it is
	template insight.WorkflowRef
	// reason is the summary outcome's reason for a regenerated summary:
	// template_fallback when the built-in wrote it (D-819), else "".
	reason string
	record *speakerSummaryRecord
	// When the rewrite's model call ran, for a regenerated summary.
	startedAt, finishedAt string
}

// planSpeakerSummary rewrites the summary for the edited speakers, so its
// action items name the people the transcript now names. It calls the
// summary model only when summary.md is not already the one written for
// these exact edits: a retried apply, or a replay onto a bundle this apply
// already wrote, costs nothing, while a rebuilt bundle (whose fresh summary
// has no record) is rewritten. A meeting without a summary gets none.
//
// The rewrite costs a model call, so it happens only when asked for. Without
// rewrite the summary is kept and reported "stale", exactly as when the model
// is unavailable, and a later apply asked to rewrite still can.
func planSpeakerSummary(root string, previous *speakerSummaryRecord, edited transcribe.TranscriptSpeakers, editsSHA256 string, rewrite bool, stderr io.Writer) (speakerSummaryPlan, error) {
	path := filepath.Join(root, speakersSummaryFile)
	if !fileExists(path) && !fileExists(filepath.Join(root, speakersBaseSummary)) {
		return speakerSummaryPlan{status: "none"}, nil
	}
	// The record is kept only while summary.md is still the file it names.
	if previous != nil {
		current, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return speakerSummaryPlan{}, fmt.Errorf("read summary: %w", err)
		}
		if err != nil || sha256Hex(current) != previous.SHA256 {
			previous = nil
		}
	}
	// Keyed on what the model reads, not on the edits document: a new
	// revision with the same effect (a label for a voice that has no words,
	// the same edits saved again) gives the same transcript.
	transcriptSHA256, err := edited.SHA256()
	if err != nil {
		return speakerSummaryPlan{}, fmt.Errorf("hash edited transcript: %w", err)
	}
	if previous != nil && previous.TranscriptSHA256 == transcriptSHA256 {
		kept := *previous
		kept.EditsSHA256 = editsSHA256
		return speakerSummaryPlan{status: "unchanged", record: &kept}, nil
	}
	if !rewrite {
		return speakerSummaryPlan{status: "stale", record: previous}, nil
	}
	started := time.Now()
	written, model, err := summarizeSpeakersFn(edited)
	finished := time.Now()
	if err != nil {
		// The transcript is still right; only the prose lags behind it.
		// No record for these edits, so applying them again retries.
		fmt.Fprintf(stderr, "zirmeto-nc speakers apply: summary not rewritten, it still credits the earlier speakers: %v\n", err)
		return speakerSummaryPlan{status: "stale", record: previous}, nil
	}
	body := written.Body
	return speakerSummaryPlan{
		status:     "regenerated",
		body:       []byte(body),
		template:   written.Template,
		reason:     written.Reason(),
		record:     &speakerSummaryRecord{Rewritten: true, Model: model, SHA256: sha256Hex([]byte(body)), EditsSHA256: editsSHA256, TranscriptSHA256: transcriptSHA256},
		startedAt:  portable.FormatStepTime(started),
		finishedAt: portable.FormatStepTime(finished),
	}, nil
}

// writeSpeakerSummary writes a planned summary. The build's own summary is
// kept byte for byte beside it, the first time, so undoing every edit
// restores it.
func writeSpeakerSummary(root string, plan speakerSummaryPlan) error {
	if plan.body == nil {
		return nil
	}
	path := filepath.Join(root, speakersSummaryFile)
	basePath := filepath.Join(root, speakersBaseSummary)
	if !fileExists(basePath) && fileExists(path) {
		original, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read summary: %w", err)
		}
		if err := writeFileDurable(basePath, original, 0o644); err != nil {
			return fmt.Errorf("keep original summary: %w", err)
		}
	}
	if err := writeFileAtomic(path, plan.body, 0o644); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	return nil
}

// putBackSpeakerSummary writes the build's own summary back over summary.md,
// keeping the copy; restoreSpeakerBase removes the copy last.
func putBackSpeakerSummary(root string) error {
	basePath := filepath.Join(root, speakersBaseSummary)
	if !fileExists(basePath) {
		return nil
	}
	original, err := os.ReadFile(basePath)
	if err != nil {
		return fmt.Errorf("read original summary: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(root, speakersSummaryFile), original, 0o644); err != nil {
		return fmt.Errorf("restore summary: %w", err)
	}
	return nil
}

// speakerSummaryRewritten says whether summary.md is no longer the build's own
// summary kept beside it.
func speakerSummaryRewritten(root string) (bool, error) {
	current, err := os.ReadFile(filepath.Join(root, speakersSummaryFile))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read summary: %w", err)
	}
	original, err := os.ReadFile(filepath.Join(root, speakersBaseSummary))
	if err != nil {
		return false, fmt.Errorf("read original summary: %w", err)
	}
	return !bytes.Equal(current, original), nil
}

// restoreSpeakerSummary puts the build's own summary back, and its template
// in the manifest, and drops the copy.
func restoreSpeakerSummary(root string, manifest *orderedJSONObject, manifestPath string) error {
	if err := putBackSpeakerSummary(root); err != nil {
		return err
	}
	if _, ok := manifest.get(speakersBuildSummaryKey); ok {
		restoreBuildSummaryBlock(manifest)
		if err := writeOrderedJSON(manifestPath, manifest); err != nil {
			return fmt.Errorf("write meeting artifact manifest: %w", err)
		}
	}
	return removeIfExists(filepath.Join(root, speakersBaseSummary))
}

// recordRewrittenSummaryBlock names the template that rewrote summary.md in
// the manifest's "summary" block, which pack carries into the portable file
// (D-819). The build's block is kept aside the first time, so an undo can put
// it back with the build's summary.
func recordRewrittenSummaryBlock(manifest *orderedJSONObject, template insight.WorkflowRef) {
	if _, kept := manifest.get(speakersBuildSummaryKey); !kept {
		build, ok := manifest.get("summary")
		if !ok {
			build = json.RawMessage("null")
		}
		manifest.set(speakersBuildSummaryKey, build)
	}
	if record := transcribe.SummaryTemplateRecordOf(template); record != nil {
		manifest.set("summary", mustJSON(record))
	} else {
		manifest.delete("summary")
	}
}

// restoreBuildSummaryBlock puts the build's "summary" block back, when a
// rewrite kept it aside.
func restoreBuildSummaryBlock(manifest *orderedJSONObject) {
	build, ok := manifest.get(speakersBuildSummaryKey)
	if !ok {
		return
	}
	if string(bytes.TrimSpace(build)) == "null" {
		manifest.delete("summary")
	} else {
		manifest.set("summary", build)
	}
	manifest.delete(speakersBuildSummaryKey)
}

func regenerateSpeakerCaptions(root string, transcript transcribe.TranscriptSpeakers) error {
	path := filepath.Join(root, speakersCaptionsFile)
	if !fileExists(path) {
		return nil
	}
	if err := transcript.WriteCaptionsVTT(path); err != nil {
		return fmt.Errorf("write captions: %w", err)
	}
	return nil
}

// renamesSpeaker reports whether a speaker in both rosters has a new label.
// Speakers that come or go are a split's or a merge's doing, counted apart.
func renamesSpeaker(base, result []transcribe.RosterEntry) bool {
	labels := make(map[string]string, len(base))
	for _, r := range base {
		labels[r.ID] = r.Label
	}
	for _, r := range result {
		if label, ok := labels[r.ID]; ok && label != r.Label {
			return true
		}
	}
	return false
}

func rawInt(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var n int
	err := json.Unmarshal(raw, &n)
	return n, err
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

// ---------------------------------------------------------------- show

type speakersShowResult struct {
	Speakers          []speakersShowEntry `json:"speakers"`
	DefaultTranscript string              `json:"defaultTranscript"`
	Transcripts       []string            `json:"transcripts"`
	EditsRevision     *int                `json:"editsRevision"`
}

type speakersShowEntry struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Device string `json:"device,omitempty"`
}

func runSpeakersShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zirmeto-nc speakers show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	emitJSON := fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage:
  zirmeto-nc speakers show ./meetings/meeting.meeting [--json]
  zirmeto-nc speakers show ./Meeting.opus [--json]

`)
		fs.PrintDefaults()
	}
	files, code := parseAnnotateArgs(fs, args, 1)
	if code >= 0 {
		return code
	}
	var result speakersShowResult
	var err error
	if info, statErr := os.Stat(files[0]); statErr == nil && info.IsDir() {
		result, err = showMeetingBundleSpeakers(files[0])
	} else {
		result, err = showPortableSpeakers(files[0])
	}
	if err != nil {
		fmt.Fprintf(stderr, "zirmeto-nc speakers show: %v\n", err)
		return speakersExitRuntime
	}
	if *emitJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			fmt.Fprintf(stderr, "zirmeto-nc speakers show: %v\n", err)
			return speakersExitRuntime
		}
		return 0
	}
	fmt.Fprintf(stdout, "default transcript: %s (of %s)\n", result.DefaultTranscript, strings.Join(result.Transcripts, ", "))
	if result.EditsRevision != nil {
		fmt.Fprintf(stdout, "speaker edits revision: %d\n", *result.EditsRevision)
	}
	for _, s := range result.Speakers {
		if s.Device != "" {
			fmt.Fprintf(stdout, "  %s  %s  (voice on %s)\n", s.ID, s.Label, s.Device)
			continue
		}
		fmt.Fprintf(stdout, "  %s  %s\n", s.ID, s.Label)
	}
	return 0
}

func showMeetingBundleSpeakers(dir string) (speakersShowResult, error) {
	var manifest struct {
		Files struct {
			Transcript  string `json:"transcript"`
			Transcripts []struct {
				ID      string `json:"id"`
				Default bool   `json:"default"`
			} `json:"transcripts"`
		} `json:"files"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return speakersShowResult{}, err
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return speakersShowResult{}, fmt.Errorf("parse manifest.json: %w", err)
	}
	ordered, err := parseOrderedJSONObject(raw)
	if err != nil {
		return speakersShowResult{}, fmt.Errorf("parse manifest.json: %w", err)
	}
	files, err := ordered.object("files")
	if err != nil {
		return speakersShowResult{}, fmt.Errorf("parse manifest.json files: %w", err)
	}
	edits, err := readBundleSpeakerEdits(ordered, files)
	if err != nil {
		return speakersShowResult{}, err
	}
	primary := manifest.Files.Transcript
	if primary == "" {
		primary = speakersDefaultTranscript
	}
	transcript, err := transcribe.ReadTranscriptSpeakers(filepath.Join(dir, primary))
	if err != nil {
		return speakersShowResult{}, err
	}
	// Devices are named as the build named them.
	deviceLabels := map[string]string{}
	if original, err := transcribe.ReadTranscriptSpeakers(filepath.Join(dir, speakersRawASRTranscript)); err == nil {
		for _, s := range original.Roster() {
			deviceLabels[s.ID] = s.Label
		}
	}
	result := speakersShowResult{Speakers: []speakersShowEntry{}, Transcripts: []string{}}
	for _, s := range transcript.Roster() {
		result.Speakers = append(result.Speakers, showEntry(s.ID, s.Label, deviceLabels))
	}
	for _, t := range manifest.Files.Transcripts {
		result.Transcripts = append(result.Transcripts, t.ID)
		if t.Default && result.DefaultTranscript == "" {
			result.DefaultTranscript = t.ID
		}
	}
	if len(result.Transcripts) == 0 {
		// What pack calls a bundle's only transcript.
		result.Transcripts = []string{portable.DefaultWordsTranscriptID}
	}
	if result.DefaultTranscript == "" {
		result.DefaultTranscript = result.Transcripts[0]
	}
	if edits.EditsRevision > 0 {
		result.EditsRevision = &edits.EditsRevision
	}
	return result, nil
}

func showPortableSpeakers(path string) (speakersShowResult, error) {
	manifest, _, err := readPortableMeetingManifest(path)
	if err != nil {
		return speakersShowResult{}, err
	}
	result := speakersShowResult{Speakers: []speakersShowEntry{}, Transcripts: []string{}}
	// A participant separated into voices is listed as its voices, each
	// naming it by the label the file keeps for it.
	deviceLabels := map[string]string{}
	for _, s := range manifest.Speakers {
		if len(s.SeparatedInto) > 0 {
			deviceLabels[s.ID] = s.Label
		}
	}
	for _, s := range portable.People(manifest.Speakers) {
		result.Speakers = append(result.Speakers, showEntry(s.ID, s.Label, deviceLabels))
	}
	for _, t := range manifest.Transcripts {
		if t.Role != "" {
			continue
		}
		result.Transcripts = append(result.Transcripts, t.ID)
		if t.Default && result.DefaultTranscript == "" {
			result.DefaultTranscript = t.ID
		}
	}
	if result.DefaultTranscript == "" && len(result.Transcripts) > 0 {
		result.DefaultTranscript = result.Transcripts[0]
	}
	if manifest.Provenance != nil && manifest.Provenance.SpeechToText != nil && len(manifest.Provenance.SpeechToText.SpeakerEdits) > 0 {
		var record speakerEditsRecord
		if err := json.Unmarshal(manifest.Provenance.SpeechToText.SpeakerEdits, &record); err == nil && record.EditsRevision > 0 {
			result.EditsRevision = &record.EditsRevision
		}
	}
	return result, nil
}

func showEntry(id, label string, deviceLabels map[string]string) speakersShowEntry {
	entry := speakersShowEntry{ID: id, Label: label}
	if parent := transcribe.VoiceParent(id); parent != "" {
		entry.Device = parent
		if l := deviceLabels[parent]; l != "" {
			entry.Device = l
		}
	}
	return entry
}

// ---------------------------------------------------------------- ordered JSON

// orderedJSONObject is a JSON object whose members keep their order and their
// exact values, so a rewrite changes only what it sets and an unchanged
// document re-serialises byte for byte (the build writes two-space indented
// JSON, which writeOrderedJSON reproduces).
type orderedJSONObject struct {
	members []orderedJSONMember
}

type orderedJSONMember struct {
	key   string
	value json.RawMessage
}

func parseOrderedJSONObject(raw []byte) (*orderedJSONObject, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("not a JSON object")
	}
	obj := &orderedJSONObject{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("unexpected token %v", tok)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		obj.set(key, value)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return obj, nil
}

func (o *orderedJSONObject) get(key string) (json.RawMessage, bool) {
	if o == nil {
		return nil, false
	}
	for _, m := range o.members {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

// object returns the member as an object, nil when absent or null.
func (o *orderedJSONObject) object(key string) (*orderedJSONObject, error) {
	raw, ok := o.get(key)
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	return parseOrderedJSONObject(raw)
}

func (o *orderedJSONObject) set(key string, value json.RawMessage) {
	for i := range o.members {
		if o.members[i].key == key {
			o.members[i].value = value
			return
		}
	}
	o.members = append(o.members, orderedJSONMember{key: key, value: value})
}

func (o *orderedJSONObject) setObject(key string, value *orderedJSONObject) error {
	raw, err := value.MarshalJSON()
	if err != nil {
		return err
	}
	o.set(key, raw)
	return nil
}

func (o *orderedJSONObject) delete(key string) {
	if o == nil {
		return
	}
	for i := range o.members {
		if o.members[i].key == key {
			o.members = append(o.members[:i], o.members[i+1:]...)
			return
		}
	}
}

func (o *orderedJSONObject) clone() *orderedJSONObject {
	out := &orderedJSONObject{}
	if o != nil {
		out.members = append(out.members, o.members...)
	}
	return out
}

func (o *orderedJSONObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	if o != nil {
		for i, m := range o.members {
			if i > 0 {
				buf.WriteByte(',')
			}
			key, err := json.Marshal(m.key)
			if err != nil {
				return nil, err
			}
			buf.Write(key)
			buf.WriteByte(':')
			if err := json.Compact(&buf, m.value); err != nil {
				return nil, err
			}
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func orderedString(o *orderedJSONObject, key, fallback string) string {
	raw, ok := o.get(key)
	if !ok {
		return fallback
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || strings.TrimSpace(s) == "" {
		return fallback
	}
	return strings.TrimSpace(s)
}

func writeOrderedJSON(path string, o *orderedJSONObject) error {
	compact, err := o.MarshalJSON()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return err
	}
	out.WriteByte('\n')
	return writeFileAtomic(path, out.Bytes(), 0o644)
}
