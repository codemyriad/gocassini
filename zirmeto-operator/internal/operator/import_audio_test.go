package operator

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// What an audio upload says about its meeting is checked when it is
// registered: a title, and optionally when it started, in UTC.
func TestAudioUploadFields(t *testing.T) {
	future := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		kind, title, at string
		ok              bool
	}{
		{"", "", "", true},
		{"meeting", "", "", true},
		{"meeting", "Board call", "", false},
		{"audio", "Board call", "", true},
		{"audio", "Board call", "2026-03-11T09:30:00Z", true},
		{"audio", "", "", false},
		{"audio", "two\nlines", "", false},
		{"audio", strings.Repeat("é", 81), "", false},
		{"audio", "Board call", "2026-03-11T09:30:00+01:00", false},
		{"audio", "Board call", "2026-03-11 09:30", false},
		{"audio", "Board call", future, false},
		{"video", "Board call", "", false},
	} {
		_, _, _, err := audioUploadFields(tc.kind, tc.title, tc.at)
		if (err == nil) != tc.ok {
			t.Errorf("%q %q %q: err %v, want ok=%v", tc.kind, tc.title, tc.at, err, tc.ok)
		}
	}
}

// The kind, title and start are fixed when the upload is registered; a submit
// that tries to change them is refused.
func TestPrepareRegistersAnAudioUpload(t *testing.T) {
	s := importHandlerService(t)
	s.rt.settings.TranscriptStyle = "verbatim"
	w := importDo(t, s, http.MethodPost, importsURLPath, "alice",
		`{"prepare":true,"files":[{"stagedPath":".ZirmetoImports/call.mp3","sourceName":"call.mp3","expectedBytes":10,"kind":"audio","title":"Board call","recordedAt":"2026-03-11T09:30:00Z"}]}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("prepare: %d %s", w.Code, w.Body.String())
	}
	s.rt.settings.TranscriptStyle = "clean"
	jobs, err := s.rt.store.ImportJobsFor(context.Background(), "alice")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v %v", jobs, err)
	}
	if j := jobs[0]; j.transcriptStyle != "verbatim" || j.Kind != importKindAudio || j.AudioTitle != "Board call" || j.AudioRecordedAtUTC != "2026-03-11T09:30:00Z" {
		t.Fatalf("job: %+v", j)
	}
	for _, body := range []string{
		`{"files":[{"stagedPath":".ZirmetoImports/call.mp3","kind":"audio"}]}`,
		`{"files":[{"stagedPath":".ZirmetoImports/call.mp3","title":"Other"}]}`,
		`{"prepare":true,"files":[{"stagedPath":".ZirmetoImports/b.mp3","expectedBytes":10,"kind":"audio"}]}`,
		`{"prepare":true,"files":[{"stagedPath":".ZirmetoImports/c.opus","expectedBytes":10,"title":"Retro"}]}`,
	} {
		if w := importDo(t, s, http.MethodPost, importsURLPath, "alice", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
}

// An audio upload reserves room for its build beside the upload, and has a
// time limit long enough to wait for recordings and to be transcribed.
func TestAnAudioUploadsDiskAndTime(t *testing.T) {
	audio := ImportJob{Kind: importKindAudio, ExpectedBytes: 100 << 20}
	if got := importDiskNeed(audio); got != 100<<20+importAudioWorkBytes {
		t.Fatalf("disk need %d", got)
	}
	if got := importTimeLimit(audio); got != importAudioTimeLimit {
		t.Fatalf("time limit %s", got)
	}
	if got := importDiskNeed(ImportJob{ExpectedBytes: 100 << 20}); got != 200<<20 {
		t.Fatalf("a portable meeting's disk need changed: %d", got)
	}
}

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
}

// writeTone writes a short recording in the given container.
func writeTone(t *testing.T, path string, seconds string) {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration="+seconds, path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
}

// Readable audio is probed and turned into the build's input; anything else
// is refused as an invalid file the person can act on.
func TestAudioIsProbedAndPrepared(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	mp3 := filepath.Join(dir, "staged")
	writeTone(t, mp3+".mp3", "2")
	if err := os.Rename(mp3+".mp3", mp3); err != nil {
		t.Fatal(err)
	}
	probe, err := probeAudioSource(context.Background(), mp3)
	if err != nil {
		t.Fatal(err)
	}
	if probe.Duration < 1500*time.Millisecond || probe.Duration > 3*time.Second {
		t.Fatalf("duration %s", probe.Duration)
	}
	input, measured, err := audioToBuildInput(context.Background(), mp3, dir)
	if err != nil {
		t.Fatal(err)
	}
	if measured < 1500*time.Millisecond || measured > 3*time.Second {
		t.Fatalf("measured %s", measured)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,channels,sample_rate", "-of", "csv=p=0", input).Output()
	if err != nil || strings.TrimSpace(string(out)) != "flac,48000,1" {
		t.Fatalf("build input: %q %v", out, err)
	}

	text := filepath.Join(dir, "notes")
	if err := os.WriteFile(text, []byte("not audio at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := probeAudioSource(context.Background(), text); err == nil || importFailureCode(err.Error()) != importFailInvalidFile {
		t.Fatalf("text: %v", err)
	}
}

// The length a file claims is not trusted: what is decoded is cut at the
// longest length allowed and measured, so a header saying one second for an
// hour cannot fill the disk. Its tags are dropped, as the build would read
// some as the speaker's name.
func TestAudioIsMeasuredNotTrustedAndLosesItsTags(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	tagged := filepath.Join(dir, "staged")
	out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=4",
		"-metadata:s:a:0", "TITLE=Someone Else", "-metadata:s:a:0", "PARTICIPANT_NAME=Mallory", "-c:a", "libopus", "-f", "ogg", tagged).CombinedOutput()
	if err != nil {
		t.Skipf("no Opus encoder: %v: %s", err, out)
	}
	input, _, err := audioToBuildInput(context.Background(), tagged, dir)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream_tags:format_tags", "-of", "json", input).Output()
	if err != nil || strings.Contains(string(tags), "Mallory") || strings.Contains(string(tags), "Someone Else") {
		t.Fatalf("tags kept: %s %v", tags, err)
	}

	defer func(old time.Duration) { maxAudioDuration = old }(maxAudioDuration)
	maxAudioDuration = time.Second
	if _, _, err := audioToBuildInput(context.Background(), tagged, t.TempDir()); err == nil || importFailureCode(err.Error()) != importFailInvalidFile {
		t.Fatalf("a recording longer than allowed: %v", err)
	}
}

// A playlist that names another file on this host is refused: the person's
// bytes must not make the build read someone else's recording.
func TestAudioThatPointsElsewhereIsRefused(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.aac")
	writeTone(t, secret, "1")
	playlist := filepath.Join(dir, "staged")
	body := "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1.0,\n" + secret + "\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(playlist, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := probeAudioSource(context.Background(), playlist); err == nil {
		t.Fatal("a playlist naming a local file was accepted")
	}
	if _, _, err := audioToBuildInput(context.Background(), playlist, dir); err == nil {
		t.Fatal("a playlist naming a local file was converted")
	}
}

// audioBuildRuntime is a runtime that can schedule one build: recordings
// first, as configured in production.
func audioBuildRuntime(t *testing.T) *Runtime {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &Runtime{
		ctx: ctx, cancel: cancel, logger: log.New(io.Discard, "", 0),
		cfg:         Config{WorkRoot: t.TempDir(), RecordingPriority: true, RecordingIdleGrace: 10 * time.Millisecond},
		recordSlots: make(chan struct{}, 2), buildQueue: make(chan buildTask, 2),
	}
}

// fakeBuild stands in for `zirmeto-nc build`: it records its arguments and
// environment, and writes the meeting named by --out. body runs first.
func fakeBuild(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "zirmeto")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
env > "$0.env"
` + body + `
out=""
while [ $# -gt 0 ]; do [ "$1" = "--out" ] && out="$2"; shift; done
printf 'meeting' > "$out"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

type phaseLog struct {
	mu     sync.Mutex
	phases []string
}

func (p *phaseLog) report(_, phase string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phases = append(p.phases, phase)
}

func (p *phaseLog) has(phase string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, got := range p.phases {
		if got == phase {
			return true
		}
	}
	return false
}

// The build is the ordinary `zirmeto-nc build`, given the title and start the
// person entered, and none of the operator's own credentials.
func TestAudioBuildCarriesTheTitleAndNoOperatorSecrets(t *testing.T) {
	t.Setenv(envAppSecret, "operator-secret")
	rt := audioBuildRuntime(t)
	bin := fakeBuild(t, "")
	imp := &meetingImporter{sink: &nextcloudFilesPublishSink{zirmetoBin: bin, rt: rt}}
	dir := t.TempDir()
	var phases phaseLog
	out := filepath.Join(dir, "meeting.opus")
	if err := imp.buildAudioMeeting(context.Background(), filepath.Join(dir, "audio.mkv"), out, "Board call", "2026-03-11T09:30:00Z", "clean", time.Minute, phases.report); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(bin + ".args")
	if !strings.Contains(string(args), "--title\nBoard call\n--recorded-at\n2026-03-11T09:30:00Z") {
		t.Fatalf("args:\n%s", args)
	}
	env, _ := os.ReadFile(bin + ".env")
	if strings.Contains(string(env), "operator-secret") || !strings.Contains(string(env), "CASSINI_TRANSCRIPTION=off") {
		t.Fatalf("env:\n%s", env)
	}
	if !phases.has(importPhaseTranscribing) {
		t.Fatalf("phases %v", phases.phases)
	}
}

// While a recording runs the upload waits, saying so, and a cancel ends the
// wait at once.
func TestAudioBuildWaitsForARecordingAndCanBeCanceled(t *testing.T) {
	rt := audioBuildRuntime(t)
	bin := fakeBuild(t, "")
	imp := &meetingImporter{sink: &nextcloudFilesPublishSink{zirmetoBin: bin, rt: rt}}
	if !rt.reserveRecordSlot() {
		t.Fatal("reserve")
	}
	ctx, cancel := context.WithCancel(context.Background())
	var phases phaseLog
	done := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		done <- imp.buildAudioMeeting(ctx, filepath.Join(dir, "audio.mkv"), filepath.Join(dir, "meeting.opus"), "Board call", "", "clean", time.Minute, phases.report)
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(bin + ".args"); err == nil {
		t.Fatal("built while a recording ran")
	}
	if !phases.has(importPhaseWaitingBuild) {
		t.Fatalf("phases %v", phases.phases)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the cancel did not end the wait")
	}
}

// A recording that starts during the build stops it; it starts again once
// the recording is done, rather than failing the upload.
func TestAudioBuildYieldsToARecordingAndStartsAgain(t *testing.T) {
	rt := audioBuildRuntime(t)
	// The first run waits to be stopped; the second finishes.
	bin := fakeBuild(t, `if [ ! -f "$0.ran" ]; then touch "$0.ran"; sleep 30; exit 1; fi`)
	imp := &meetingImporter{sink: &nextcloudFilesPublishSink{zirmetoBin: bin, rt: rt}}
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		done <- imp.buildAudioMeeting(context.Background(), filepath.Join(dir, "audio.mkv"), filepath.Join(dir, "meeting.opus"), "Board call", "", "clean", time.Minute, nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(bin + ".ran"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the build never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !rt.reserveRecordSlot() {
		t.Fatal("reserve")
	}
	time.Sleep(200 * time.Millisecond)
	rt.releaseRecordSlot()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the build did not finish after the recording")
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "meeting.opus")); err != nil || string(raw) != "meeting" {
		t.Fatalf("meeting: %q %v", raw, err)
	}
}

// A recording build waiting for the lock goes before an upload's build that
// was waiting too, even once it has left the queue.
func TestARecordingBuildGoesBeforeAnUpload(t *testing.T) {
	rt := audioBuildRuntime(t)
	rt.recordingBuildsWaiting.Add(1)
	var phases phaseLog
	got := make(chan error, 1)
	go func() {
		got <- rt.lockForUploadBuild(context.Background(), func() { phases.report("", importPhaseWaitingBuild) })
	}()
	select {
	case <-got:
		t.Fatal("the upload took the lock before the recording build")
	case <-time.After(300 * time.Millisecond):
	}
	if !phases.has(importPhaseWaitingBuild) {
		t.Fatal("the wait was not reported")
	}
	rt.recordingBuildsWaiting.Add(-1)
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
		rt.buildExecutionMu.Unlock()
	case <-time.After(2 * time.Second):
		t.Fatal("the upload never got the lock")
	}
	// A queued recording build, likewise.
	rt.buildQueue <- buildTask{JobID: "rec"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := rt.lockForUploadBuild(ctx, func() {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("took the lock with a recording build queued: %v", err)
	}
}

// Transcription that keeps not fitting is given up, as for a recording: the
// meeting is built with its audio.
func TestAnUploadStopsWaitingForTranscriptionInTheEnd(t *testing.T) {
	rt := audioBuildRuntime(t)
	rt.maxBuildResourceDeferrals = 1
	bin := fakeBuild(t, "")
	imp := &meetingImporter{sink: &nextcloudFilesPublishSink{zirmetoBin: bin, rt: rt}}
	dir := t.TempDir()
	if err := imp.buildAudioMeetingOnce(context.Background(), rt, filepath.Join(dir, "audio.mkv"), filepath.Join(dir, "meeting.opus"), "Board call", "", "clean", time.Minute, true, nil); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(bin + ".env")
	if !strings.Contains(string(env), "CASSINI_TRANSCRIPTION=off") || !strings.Contains(string(env), "CASSINI_TRANSCRIPTION_REASON="+transcriptionReasonInsufficientResources) {
		t.Fatalf("env:\n%s", env)
	}
}

// An upload waiting for a recording, the build lock or transcription is not
// waiting for an import slot: it gives its slot back when its build starts,
// so other people's imports run, and finishes without taking one again, so a
// built meeting never queues behind other imports and runs out its time.
func TestAnUploadGivesItsImportSlotBackWhileItsBuildWaits(t *testing.T) {
	rt := audioBuildRuntime(t)
	bin := fakeBuild(t, "")
	imp := &meetingImporter{sink: &nextcloudFilesPublishSink{zirmetoBin: bin, rt: rt}}
	pool := newImportSlotPool(1)
	release, err := pool.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	slot := &importSlotHold{held: true, release: release}
	if !rt.reserveRecordSlot() {
		t.Fatal("reserve")
	}
	var phases phaseLog
	done := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		done <- imp.buildAudioMeeting(withImportSlotHold(context.Background(), slot), filepath.Join(dir, "audio.mkv"), filepath.Join(dir, "meeting.opus"), "Board call", "", "clean", time.Minute, phases.report)
	}()
	// Another import gets the only slot while the upload waits.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	other, err := pool.acquire(ctx)
	if err != nil {
		t.Fatalf("no slot for another import while the upload waited: %v", err)
	}
	defer other()
	// The upload builds and finishes while the other import holds the slot.
	rt.releaseRecordSlot()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the upload waited for a slot after its build")
	}
	if slot.held || pool.inUse() != 1 {
		t.Fatalf("held=%v in use=%d; want only the other import holding a slot", slot.held, pool.inUse())
	}
	slot.yield() // the run's own deferred yield: a no-op now
	if pool.inUse() != 1 {
		t.Fatalf("in use=%d; the slot was given back twice", pool.inUse())
	}
}
