package operator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeZirmeto writes an executable shell script that stands in for the
// zirmeto CLI binary. The script body decides how the fake `zirmeto-nc pack`
// behaves so each test can exercise success and failure paths without ffmpeg.
func writeFakeZirmeto(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "zirmeto")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write fake zirmeto: %v", err)
	}
	return script
}

// seedAttemptMeeting creates a minimal built `.meeting` bundle for one attempt.
func seedAttemptMeeting(t *testing.T, workRoot, jobID string, attemptNumber int) string {
	t.Helper()
	meetingPath := attemptMeetingPath(workRoot, jobID, attemptNumber)
	if err := os.MkdirAll(meetingPath, 0o755); err != nil {
		t.Fatalf("mkdir meeting: %v", err)
	}
	if err := os.WriteFile(filepath.Join(meetingPath, "zirmeto.json"), []byte(`{"kind":"meeting"}`), 0o644); err != nil {
		t.Fatalf("write meeting manifest: %v", err)
	}
	return meetingPath
}

// seedPromotedMeeting creates a minimal promoted `.meeting` bundle in current/.
func seedPromotedMeeting(t *testing.T, workRoot, jobID string) string {
	t.Helper()
	meetingPath := canonicalMeetingPath(workRoot, jobID)
	if err := os.MkdirAll(meetingPath, 0o755); err != nil {
		t.Fatalf("mkdir meeting: %v", err)
	}
	if err := os.WriteFile(filepath.Join(meetingPath, "zirmeto.json"), []byte(`{"kind":"meeting"}`), 0o644); err != nil {
		t.Fatalf("write meeting manifest: %v", err)
	}
	return meetingPath
}

func TestPackAttemptMeetingToOpusWritesTheAttemptScopedOpus(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	meetingPath := seedAttemptMeeting(t, workRoot, jobID, 1)

	// Fake `zirmeto-nc pack <meeting> --out <opus>`: assert it is invoked on this
	// attempt's meeting and write the requested .opus so the success path is
	// exercised end to end.
	bin := writeFakeZirmeto(t, `
if [ "$1" != "pack" ]; then echo "unexpected verb $1" >&2; exit 9; fi
meeting="$2"
if [ "$3" != "--out" ]; then echo "missing --out" >&2; exit 9; fi
out="$4"
if [ ! -d "$meeting" ]; then echo "meeting not a dir: $meeting" >&2; exit 9; fi
printf 'opus-bytes' > "$out"
exit 0
`)

	opusPath, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "", "", "", "", 0, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
	if opusPath != attemptOpusPath(workRoot, jobID, 1) {
		t.Fatalf("opusPath = %q, want %q", opusPath, attemptOpusPath(workRoot, jobID, 1))
	}
	if _, err := os.Stat(opusPath); err != nil {
		t.Fatalf("expected .opus written: %v", err)
	}
	// The `.meeting` bundle must remain untouched: it stays as attempt-scoped
	// retry/debug material until D-425's retention decision retires it.
	if _, err := os.Stat(meetingPath); err != nil {
		t.Fatalf("attempt .meeting must survive packing: %v", err)
	}
	// The seal lands in the attempt's own directory under runs/, beside the
	// attempt it belongs to — not in current/, where two attempts of one job
	// would collide (D-583). Its file name stays the job id, because the
	// exporter derives the catalog id from the stem.
	if filepath.Dir(opusPath) != attemptSealDir(workRoot, jobID, 1) {
		t.Fatalf("sealed opus must live in the attempt seal dir, got %q", opusPath)
	}
	if filepath.Base(opusPath) != jobID+".opus" {
		t.Fatalf("sealed opus must be named for the job, got %q", filepath.Base(opusPath))
	}
}

// Two attempts of one job seal two separate files. Before D-583 both packs
// wrote current/<job>.opus and the winner was whichever finished last.
func TestPackAttemptMeetingToOpusKeepsAttemptsApart(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)
	seedAttemptMeeting(t, workRoot, jobID, 2)
	bin := writeFakeZirmeto(t, `printf '%s' "$2" > "$4"; exit 0`)

	first, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "", "", "", "", 0, nil)
	if err != nil {
		t.Fatalf("seal attempt 1: %v", err)
	}
	second, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 2), attemptOpusPath(workRoot, jobID, 2), "", "", "", "", 0, nil)
	if err != nil {
		t.Fatalf("seal attempt 2: %v", err)
	}
	if first == second {
		t.Fatalf("two attempts must not seal the same path, both = %q", first)
	}
	firstBody, err := os.ReadFile(first)
	if err != nil {
		t.Fatalf("read attempt 1 seal: %v", err)
	}
	if string(firstBody) != attemptMeetingPath(workRoot, jobID, 1) {
		t.Fatalf("attempt 1 seal was overwritten: %q", string(firstBody))
	}
}

func TestPackAttemptMeetingToOpusPassesTitle(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	// A resolved Talk room name must reach `zirmeto-nc pack` as --title so the
	// packed meeting carries the human-readable name (D-462).
	bin := writeFakeZirmeto(t, `
if [ "$5" != "--title" ]; then echo "missing --title, got $5" >&2; exit 9; fi
if [ "$6" != "Daily Meeting" ]; then echo "wrong title: $6" >&2; exit 9; fi
printf 'opus-bytes' > "$4"
exit 0
`)

	if _, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "Daily Meeting", "", "", "", 0, nil); err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

func TestPackAttemptMeetingToOpusOmitsEmptyTitle(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	bin := writeFakeZirmeto(t, `
if [ "$#" != "4" ]; then echo "unexpected extra args: $#" >&2; exit 9; fi
printf 'opus-bytes' > "$4"
exit 0
`)

	if _, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "   ", "", "", "", 0, nil); err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

func TestPackAttemptMeetingToOpusPassesTheRoom(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	// The room travels as its own flags alongside --title, so a consumer can
	// group meetings by conversation instead of parsing a display string
	// (D-622).
	bin := writeFakeZirmeto(t, `
out="$4"
if [ "$5" != "--title" ] || [ "$6" != "Daily Meeting" ]; then echo "wrong title args: $5 $6" >&2; exit 9; fi
if [ "$7" != "--room-token" ] || [ "$8" != "tok123" ]; then echo "wrong room token args: $7 $8" >&2; exit 9; fi
if [ "$9" != "--room-name" ]; then echo "missing --room-name, got $9" >&2; exit 9; fi
shift 9
if [ "$1" != "Daily Meeting" ]; then echo "wrong room name: $1" >&2; exit 9; fi
printf 'opus-bytes' > "$out"
exit 0
`)

	_, err := packAttemptMeetingToOpus(context.Background(), bin,
		attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1),
		"Daily Meeting", "tok123", "Daily Meeting", "", 0, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

// A failed room-name lookup still knows the token, and that half must reach the
// pack on its own — otherwise a transient Nextcloud outage during recording
// costs the meeting its room permanently.
func TestPackAttemptMeetingToOpusPassesRoomTokenWithoutAName(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	bin := writeFakeZirmeto(t, `
if [ "$#" != "6" ]; then echo "unexpected arg count $#: $*" >&2; exit 9; fi
if [ "$5" != "--room-token" ] || [ "$6" != "tok123" ]; then echo "wrong room token args: $5 $6" >&2; exit 9; fi
printf 'opus-bytes' > "$4"
exit 0
`)

	_, err := packAttemptMeetingToOpus(context.Background(), bin,
		attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1),
		"", "tok123", "", "", 0, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

// The job and attempt reach the pack as their own flags (D-640). The job id is
// already the artifact's published name, so it discloses nothing new; the
// attempt is the only thing that tells a rerun's output apart from the output it
// replaced, and it is recoverable from nothing else in the file.
func TestPackAttemptMeetingToOpusPassesTheJobAndAttempt(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "01K3Q7W8ZC9F0MJXQ2NB8V4RTD"
	seedAttemptMeeting(t, workRoot, jobID, 3)

	bin := writeFakeZirmeto(t, `
out="$4"
if [ "$#" != "8" ]; then echo "unexpected arg count $#: $*" >&2; exit 9; fi
if [ "$5" != "--job-id" ] || [ "$6" != "01K3Q7W8ZC9F0MJXQ2NB8V4RTD" ]; then echo "wrong job args: $5 $6" >&2; exit 9; fi
if [ "$7" != "--attempt-number" ] || [ "$8" != "3" ]; then echo "wrong attempt args: $7 $8" >&2; exit 9; fi
printf 'opus-bytes' > "$out"
exit 0
`)

	_, err := packAttemptMeetingToOpus(context.Background(), bin,
		attemptMeetingPath(workRoot, jobID, 3), attemptOpusPath(workRoot, jobID, 3),
		"", "", "", jobID, 3, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

// Attempts are 1-based, so a non-positive value is "unknown" rather than a
// legal attempt, and passing it on would assert an attempt that cannot exist.
func TestPackAttemptMeetingToOpusOmitsANonPositiveAttempt(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	bin := writeFakeZirmeto(t, `
if [ "$#" != "6" ]; then echo "unexpected arg count $#: $*" >&2; exit 9; fi
if [ "$5" != "--job-id" ] || [ "$6" != "job1" ]; then echo "wrong job args: $5 $6" >&2; exit 9; fi
printf 'opus-bytes' > "$4"
exit 0
`)

	_, err := packAttemptMeetingToOpus(context.Background(), bin,
		attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1),
		"", "", "", jobID, 0, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
}

func TestPackAttemptMeetingToOpusErrorsWhenMeetingMissing(t *testing.T) {
	workRoot := t.TempDir()
	bin := writeFakeZirmeto(t, "exit 0\n")
	if _, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, "missing", 1), attemptOpusPath(workRoot, "missing", 1), "", "", "", "", 0, nil); err == nil {
		t.Fatal("expected error when the attempt meeting bundle is absent")
	}
}

func TestPackAttemptMeetingToOpusErrorsWhenCommandFails(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	// Simulate a zirmeto binary that predates `zirmeto-nc pack` (unknown verb,
	// exit 2). This used to be survivable — `.meeting` was still the publish
	// input — and is now a seal failure, because nothing falls back to it.
	bin := writeFakeZirmeto(t, "echo 'unknown command \"pack\"' >&2\nexit 2\n")
	if _, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "", "", "", "", 0, nil); err == nil {
		t.Fatal("expected error when zirmeto-nc pack fails")
	}
	// No partial .opus should be left claiming success.
	if _, err := os.Stat(attemptOpusPath(workRoot, jobID, 1)); err == nil {
		t.Fatal("no .opus should exist after a failed pack")
	}
}

func TestPackAttemptMeetingToOpusErrorsWhenOutputMissing(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	// A zirmeto that exits 0 but writes nothing must be treated as a failure
	// so we never report a phantom sealed artifact.
	bin := writeFakeZirmeto(t, "exit 0\n")
	_, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "", "", "", "", 0, nil)
	if err == nil || !strings.Contains(err.Error(), "pack output missing") {
		t.Fatalf("expected pack output missing error, got %v", err)
	}
}

// A zero-byte `.opus` passes every later existence check and fails only in the
// viewer. Catch it while it is still a seal failure.
func TestPackAttemptMeetingToOpusErrorsWhenOutputIsEmpty(t *testing.T) {
	workRoot := t.TempDir()
	jobID := "job1"
	seedAttemptMeeting(t, workRoot, jobID, 1)

	bin := writeFakeZirmeto(t, ": > \"$4\"\nexit 0\n")
	_, err := packAttemptMeetingToOpus(context.Background(), bin, attemptMeetingPath(workRoot, jobID, 1), attemptOpusPath(workRoot, jobID, 1), "", "", "", "", 0, nil)
	if err == nil || !strings.Contains(err.Error(), "pack output is empty") {
		t.Fatalf("expected empty pack output error, got %v", err)
	}
}

// A seal task with no meeting bundle recorded has nothing to pack. It cannot
// reach the packer through the dispatcher (ListQueuedSealTasks filters the
// column out) but the guard is what makes that a contract rather than a
// coincidence.
func TestPackAttemptMeetingToOpusErrorsWithoutAMeetingPath(t *testing.T) {
	workRoot := t.TempDir()
	bin := writeFakeZirmeto(t, "exit 0\n")
	_, err := packAttemptMeetingToOpus(context.Background(), bin, "   ", attemptOpusPath(workRoot, "job1", 1), "", "", "", "", 0, nil)
	if err == nil || !strings.Contains(err.Error(), "no meeting bundle to seal") {
		t.Fatalf("expected a missing-meeting-path error, got %v", err)
	}
}

// The seal packs the bundle its task carries, not one re-derived from the job
// id and attempt number. The two agree in production; the point is that the
// recorded value is what is honoured.
func TestPackAttemptMeetingToOpusPacksTheBundleItIsGiven(t *testing.T) {
	workRoot := t.TempDir()
	// A bundle that does not follow the attempt naming convention at all.
	elsewhere := filepath.Join(t.TempDir(), "recovered.meeting")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatalf("mkdir bundle: %v", err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "zirmeto.json"), []byte(`{"kind":"meeting"}`), 0o644); err != nil {
		t.Fatalf("write bundle manifest: %v", err)
	}
	bin := writeFakeZirmeto(t, `printf '%s' "$2" > "$4"; exit 0`)

	opusPath, err := packAttemptMeetingToOpus(context.Background(), bin, elsewhere, attemptOpusPath(workRoot, "job1", 1), "", "", "", "", 0, nil)
	if err != nil {
		t.Fatalf("packAttemptMeetingToOpus() error = %v", err)
	}
	body, err := os.ReadFile(opusPath)
	if err != nil {
		t.Fatalf("read sealed opus: %v", err)
	}
	if string(body) != elsewhere {
		t.Fatalf("packed %q, want the bundle the task carried (%q)", string(body), elsewhere)
	}
}
