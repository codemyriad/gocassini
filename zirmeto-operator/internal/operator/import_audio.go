package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Audio upload (#505, #466): a recording made anywhere — a phone, a room
// system, an in-person meeting — becomes a normal Zirmeto meeting. The file is
// staged and fetched as the person exactly like a portable meeting; here it is
// turned into the one-track Matroska the build reads, built by the same
// `zirmeto-nc build` a Talk recording goes through (transcript and summary with
// this server's settings), and the resulting meeting is delivered by the
// import engine: catalog, shares, retention and search.
//
// The build is the expensive part, so it is scheduled like a recording's:
// one at a time behind the operator's build gate, after any recording builds
// already waiting, never while a recording runs, and it yields to a recording
// that starts while it builds and starts again afterwards.
//
// Some of this was first written by Tarek Loubani in #504.

const (
	// maxAudioTitleBytes bounds the title the person enters. Bytes, not
	// runes: the title becomes a file name on the way through the build.
	maxAudioTitleBytes = 160

	// audioTranscriptionRetry is how long an upload waits before asking
	// again when transcription cannot run yet (the model is installing, or
	// the memory it needs is in use). The build slot is free meanwhile.
	audioTranscriptionRetry = time.Minute

	// maxAudioBuildInputBytes caps the converted copy, whatever the upload
	// claims about its length: 16-bit mono FLAC of the longest recording
	// allowed is about 2 GB even for noise-like audio.
	maxAudioBuildInputBytes = int64(3) << 30
)

// maxAudioDuration is the longest recording an upload may be. The build holds
// the operator's one build slot for about as long as transcription takes, and
// a day-long file is far more likely a mistake than a meeting. A variable so
// tests can shorten it.
var maxAudioDuration = 12 * time.Hour

// Phases an audio import reports while it is in importStateValidating,
// before the import engine's own: the panel words them (#505).
const (
	importPhasePreparing    = "preparing"
	importPhaseWaitingBuild = "waiting_for_recording"
	importPhaseTranscribing = "transcribing"
	// Transcription cannot run yet (the model installing, memory in use).
	importPhaseWaitingTranscription = "waiting_for_transcription"
)

// audioInputGuards are on every ffprobe and ffmpeg run over an uploaded file.
// Any logged-in person chooses these bytes, so the demuxer must not be one
// that opens other files or URLs on the file's say-so: a playlist (HLS) or a
// reference container can name a path on this host or an address on its
// network, and the build would then transcribe that into the uploader's
// meeting. The list is the containers the Import panel offers (mov covers
// .m4a/.m4b/.3gp, asf covers .wma, matroska covers .webm).
var audioInputGuards = []string{
	"-protocol_whitelist", "file",
	"-format_whitelist", "mov,mp4,m4a,3gp,3g2,mj2,mp3,wav,w64,aac,flac,ogg,matroska,webm,aiff,asf,amr,caf",
}

// audioProbe is what ffprobe says about an upload's first audio stream.
type audioProbe struct {
	Duration time.Duration
	Codec    string
}

// probeAudioSource checks that the upload has a readable first audio stream
// of a length the server will build. A precise refusal here is something the
// person can act on; the build failing an hour later is not.
func probeAudioSource(ctx context.Context, path string) (audioProbe, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := append([]string{"-v", "error"}, audioInputGuards...)
	args = append(args,
		"-select_streams", "a:0",
		"-show_entries", "stream=codec_name,duration:format=duration",
		"-of", "json",
		path,
	)
	cmd := exec.CommandContext(ctx, "ffprobe", args...)
	cmd.Env = contextChildEnv(os.Environ())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return audioProbe{}, ctx.Err()
		}
		return audioProbe{}, fmt.Errorf("%s: the file is not audio this server can read: %s", importInvalidPrefix, tailOfOutput(stderr.String()))
	}
	var probe struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			Duration  string `json:"duration"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return audioProbe{}, fmt.Errorf("read the audio's details: %w", err)
	}
	if len(probe.Streams) == 0 {
		return audioProbe{}, fmt.Errorf("%s: the file has no audio in it", importInvalidPrefix)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(probe.Format.Duration), 64)
	if err != nil || seconds <= 0 {
		// Some containers leave the format's duration blank but carry one on
		// the stream.
		seconds, err = strconv.ParseFloat(strings.TrimSpace(probe.Streams[0].Duration), 64)
	}
	if err != nil || seconds <= 0 {
		return audioProbe{}, fmt.Errorf("%s: the file does not say how long it is", importInvalidPrefix)
	}
	duration := time.Duration(seconds * float64(time.Second))
	if duration > maxAudioDuration {
		return audioProbe{}, fmt.Errorf("%s: the recording is %s long; the most this server builds is %s", importInvalidPrefix, duration.Round(time.Minute), maxAudioDuration)
	}
	return audioProbe{Duration: duration, Codec: probe.Streams[0].CodecName}, nil
}

// audioToBuildInput turns the upload into the Matroska file the build reads:
// its first audio stream, as lossless 16-bit mono FLAC at 48 kHz. Re-encoding
// rather than copying means a codec Matroska cannot hold never fails halfway,
// and 16-bit mono at the meeting's own rate keeps the copy small (about 2 GB
// at most for the longest upload) without losing anything the meeting's Opus
// would keep.
//
// The length the file claims is not trusted: a header can say one second for
// an hour of audio. The output is cut at the longest length allowed and at a
// size cap, and its real length is measured afterwards. Tags are dropped, as
// the build reads some stream tags as speaker names and timing.
func audioToBuildInput(ctx context.Context, src, dir string) (string, time.Duration, error) {
	out := filepath.Join(dir, "audio.mkv")
	ctx, cancel := context.WithTimeout(ctx, mediaTimeoutFor(maxAudioDuration, 10*time.Minute, 2*time.Hour))
	defer cancel()
	args := append([]string{"-nostdin", "-v", "error", "-y"}, audioInputGuards...)
	args = append(args,
		"-i", src,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "-1", "-map_metadata:s:a", "-1", "-map_chapters", "-1",
		"-ac", "1", "-ar", "48000", "-sample_fmt", "s16",
		"-c:a", "flac", "-compression_level", "0",
		"-t", strconv.FormatInt(int64((maxAudioDuration+time.Second)/time.Second), 10),
		"-fs", strconv.FormatInt(maxAudioBuildInputBytes, 10),
		"-f", "matroska", out,
	)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Env = contextChildEnv(os.Environ())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		return "", 0, fmt.Errorf("%s: the audio could not be decoded: %s", importInvalidPrefix, tailOfOutput(stderr.String()))
	}
	info, err := os.Stat(out)
	if err != nil || info.Size() <= 0 {
		return "", 0, fmt.Errorf("prepare the audio: ffmpeg wrote nothing")
	}
	// What was actually decoded, not what the upload said.
	probe, err := probeAudioSource(ctx, out)
	if err != nil {
		return "", 0, err
	}
	if info.Size() >= maxAudioBuildInputBytes {
		return "", 0, fmt.Errorf("%s: the recording is longer than the most this server builds (%s)", importInvalidPrefix, maxAudioDuration)
	}
	return out, probe.Duration, nil
}

// mediaTimeoutFor bounds a media step by the recording's length, with a floor
// for setup and a ceiling so a wedged child cannot run forever.
func mediaTimeoutFor(duration, floor, ceiling time.Duration) time.Duration {
	if timeout := 2*duration + floor; timeout < ceiling {
		return timeout
	}
	return ceiling
}

// lockForUploadBuild takes the build lock for an uploaded recording's build
// once nothing of a recording's comes before it: no recording running (as
// the processing policy has it), no recording build queued or waiting for
// the lock. It waits without the lock, so a recording build that arrives
// meanwhile takes it first. waiting is called once, if it has to wait.
func (rt *Runtime) lockForUploadBuild(ctx context.Context, waiting func()) error {
	said := false
	for {
		if rt.uploadBuildMayStart() && rt.buildExecutionMu.TryLock() {
			// Checked again holding the lock: a recording build queued
			// between the two goes first.
			if rt.uploadBuildMayStart() {
				return nil
			}
			rt.buildExecutionMu.Unlock()
		}
		if !said {
			waiting()
			said = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-rt.ctx.Done():
			return rt.ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (rt *Runtime) uploadBuildMayStart() bool {
	return len(rt.buildQueue) == 0 && rt.recordingBuildsWaiting.Load() == 0 && rt.buildCanStartNow()
}

// errAudioBuildYielded is a build stopped because a recording started, or one
// that could not start yet; either way it runs again later, not a failure.
var errAudioBuildYielded = errors.New("the build yielded to a recording")

// errAudioTranscriptionWait is transcription unable to run yet for a reason
// that passes (the model installing, memory in use).
type errAudioTranscriptionWait struct{ cause error }

func (e errAudioTranscriptionWait) Error() string { return e.cause.Error() }

// buildAudioMeeting runs `zirmeto-nc build` over the prepared input until it
// finishes, waiting out recordings and transcription that cannot run yet.
// report is told when it is waiting and when it is transcribing.
func (imp *meetingImporter) buildAudioMeeting(ctx context.Context, input, out, title, recordedAt, style string, duration time.Duration, report importPhaseFunc) error {
	if report == nil {
		report = func(string, string) {}
	}
	// The build waits for recordings, the build lock and transcription, for
	// hours on a busy server: none of that is an import slot's to wait for, so
	// the slot goes back now (see importSlotHold). It is not taken again: a
	// built meeting queued behind other imports could run out its time limit
	// and lose its transcript. The disk it reserved stays reserved: its files
	// are on disk.
	importSlotHoldFrom(ctx).yield()
	rt := imp.sink.rt
	if rt == nil || strings.TrimSpace(imp.sink.zirmetoBin) == "" {
		return fmt.Errorf("build the meeting: the operator cannot run builds here")
	}
	// Like a recording's build, transcription that keeps not fitting is
	// given up after as many waits, and the meeting keeps its audio.
	waits := 0
	for {
		withoutTranscript := waits >= rt.buildResourceDeferralLimit()
		err := imp.buildAudioMeetingOnce(ctx, rt, input, out, title, recordedAt, style, duration, withoutTranscript, report)
		var wait errAudioTranscriptionWait
		switch {
		case errors.Is(err, errAudioBuildYielded):
			imp.logf("audio import: the build yielded to a recording; it starts again when the recording is done")
		case errors.As(err, &wait):
			waits++
			imp.logf("audio import: transcription cannot run yet (%v); asking again in %s", wait.cause, audioTranscriptionRetry)
			report(importStateValidating, importPhaseWaitingTranscription)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(audioTranscriptionRetry):
			}
		default:
			return err
		}
		// What an interrupted build left is not resumed.
		if err := os.RemoveAll(out); err != nil {
			return fmt.Errorf("build the meeting: discard the interrupted build: %w", err)
		}
		if err := os.RemoveAll(audioBuildWorkDir(out)); err != nil {
			return fmt.Errorf("build the meeting: discard the interrupted build: %w", err)
		}
	}
}

// buildAudioMeetingOnce is one attempt, behind the same gate as a recording's
// build: the build lock, recordings idle, then the speech model admitted.
func (imp *meetingImporter) buildAudioMeetingOnce(ctx context.Context, rt *Runtime, input, out, title, recordedAt, style string, duration time.Duration, withoutTranscript bool, report importPhaseFunc) error {
	if report == nil {
		report = func(string, string) {}
	}
	if err := rt.lockForUploadBuild(ctx, func() { report(importStateValidating, importPhaseWaitingBuild) }); err != nil {
		return err
	}
	defer rt.buildExecutionMu.Unlock()
	buildCtx, release, err := rt.beginBackgroundBuildFor(ctx)
	if err != nil {
		return err
	}
	defer release()

	settings := rt.currentSettings()
	settings.TranscriptStyle = style
	limits := resourceLimitsFromEnv()
	device, model, mode, reason := deviceCPU, "", "off", "disabled"
	if withoutTranscript {
		imp.logf("audio import: transcription still cannot run after %d waits; building without a transcript", rt.buildResourceDeferralLimit())
		reason = transcriptionReasonInsufficientResources
	} else if settings.TranscriptionEnabled {
		selected, admitted, err := rt.admitTranscription(buildCtx, settings, limits, false)
		switch {
		case err == nil:
			settings = admitted
			device, model, mode, reason = selected, admitted.ActiveModel, "on", ""
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(context.Cause(buildCtx), errRecordingPriority):
			return errAudioBuildYielded
		case transientResourceError(err):
			return errAudioTranscriptionWait{cause: err}
		default:
			// Transcription is on but cannot run here at all (no model, a
			// device this host lacks): the meeting keeps its audio, as a
			// recording would, and the log says why.
			imp.logf("audio import: transcription unavailable, building without a transcript: %v", err)
			reason = transcriptionReasonModelUnavailable
		}
	}
	if err := limits.waitForMemory(buildCtx, limits.minFreeMemForBuild(device, model), imp.logf); err != nil {
		if errors.Is(context.Cause(buildCtx), errRecordingPriority) && ctx.Err() == nil {
			return errAudioBuildYielded
		}
		if transientResourceError(err) {
			return errAudioTranscriptionWait{cause: err}
		}
		return err
	}

	// The speech and summary settings ride in the environment, as for a
	// recording's build. The operator's own credentials do not: whoever
	// uploaded chose the bytes this child parses (D-700).
	env := withoutEnv(settings.ChildEnv(rt.childEnv()), operatorOnlySecretEnv())
	env = setEnvKey(env, envCacheRoot, rt.cfg.ModelCacheRoot)
	env = setEnvKey(env, envDisallowModelDownload, "1")
	env = setEnvKey(env, "CASSINI_TRANSCRIPTION", mode)
	env = setEnvKey(env, "CASSINI_TRANSCRIPTION_REASON", reason)
	// Scratch stays beside the import's other files, on the work volume
	// whose space the import reserved.
	env = setEnvKey(env, "TMPDIR", filepath.Dir(out))
	env, err = limits.applyToEnv(env, device, model)
	if err != nil {
		return errAudioTranscriptionWait{cause: err}
	}

	report(importStateValidating, importPhaseTranscribing)
	// The build stops when a recording needs the host (buildCtx) and when the
	// person cancels (ctx); and it is bounded by the recording's length.
	runCtx, cancelRun := context.WithCancel(buildCtx)
	defer cancelRun()
	stop := context.AfterFunc(ctx, cancelRun)
	defer stop()
	runCtx, cancelTimeout := context.WithTimeout(runCtx, mediaTimeoutFor(duration, 30*time.Minute, 24*time.Hour))
	defer cancelTimeout()
	args := []string{"build", input, "--out", out, "--title", title}
	if recordedAt != "" {
		args = append(args, "--recorded-at", recordedAt)
	}
	tail := newTailBuffer(8 << 10)
	runBuild := func(args []string, env []string) error {
		cmd := exec.CommandContext(runCtx, imp.sink.zirmetoBin, args...)
		cmd.Env = env
		cmd.Stdout, cmd.Stderr = io.Writer(tail), io.Writer(tail)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
		return cmd.Run()
	}
	err = runBuild(args, env)
	if err != nil && mode == "on" && runCtx.Err() == nil {
		// Transcription crashed (a native inference failure, out of GPU
		// memory). Keep the audio rather than lose the upload, as a
		// recording's build does.
		imp.logf("audio import: the build failed with transcription on, building without a transcript: %v: %s", err, tailOfOutput(tail.String()))
		if rmErr := os.RemoveAll(audioBuildWorkDir(out)); rmErr != nil {
			return fmt.Errorf("build the meeting: %w", rmErr)
		}
		env = setEnvKey(setEnvKey(env, "CASSINI_TRANSCRIPTION", "off"), "CASSINI_TRANSCRIPTION_REASON", transcriptionReasonFailed)
		err = runBuild(append(args, "--transcription", "off"), env)
	}
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(context.Cause(buildCtx), errRecordingPriority):
			return errAudioBuildYielded
		}
		return fmt.Errorf("build the meeting: %v: %s", err, tailOfOutput(tail.String()))
	}
	if info, err := os.Stat(out); err != nil || info.Size() <= 0 {
		return fmt.Errorf("build the meeting: the build wrote no meeting file")
	}
	return nil
}

// audioBuildWorkDir is where `zirmeto-nc build` keeps a portable build's work,
// which it resumes from; a build started over must not.
func audioBuildWorkDir(out string) string {
	return filepath.Join(filepath.Dir(out), ".zirmeto-work")
}

// runAudio is the audio sibling of run: probe, prepare, build, then validate
// and deliver the built meeting exactly like an imported one.
func (imp *meetingImporter) runAudio(ctx context.Context, req meetingImportRequest, title, recordedAt string, report importPhaseFunc) (meetingImportResult, error) {
	if report == nil {
		report = func(string, string) {}
	}
	if req.ImportID == "" || req.CreatedBy == "" || req.LocalPath == "" || strings.TrimSpace(title) == "" {
		return meetingImportResult{}, fmt.Errorf("invalid audio import request")
	}
	report(importStateValidating, importPhasePreparing)
	staging, err := os.MkdirTemp(filepath.Dir(req.LocalPath), ".audio-"+req.ImportID+"-")
	if err != nil {
		return meetingImportResult{}, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	// A precise refusal up front; the length is measured again on the
	// converted copy, as a header can lie.
	if _, err := probeAudioSource(ctx, req.LocalPath); err != nil {
		return meetingImportResult{}, err
	}
	input, duration, err := audioToBuildInput(ctx, req.LocalPath, staging)
	if err != nil {
		return meetingImportResult{}, err
	}
	// The upload is not needed past this point; its space goes back.
	if err := os.Remove(req.LocalPath); err != nil {
		return meetingImportResult{}, fmt.Errorf("remove the fetched upload: %w", err)
	}
	built := filepath.Join(staging, "meeting.opus")
	if err := imp.buildAudioMeeting(ctx, input, built, title, recordedAt, req.transcriptStyle, duration, report); err != nil {
		return meetingImportResult{}, err
	}
	if err := os.Remove(input); err != nil {
		return meetingImportResult{}, fmt.Errorf("remove the build input: %w", err)
	}
	req.LocalPath = built
	req.Uploaded = true
	return imp.run(ctx, req, report)
}
