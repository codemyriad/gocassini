package operator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// topicTestClock replaces the store's clock, which times the worker's holds
// and the queue's retry_at.
type topicTestClock struct{ at time.Time }

func useTopicTestClock(s *topicsService) *topicTestClock {
	clock := &topicTestClock{at: time.Now()}
	s.store.now = func() time.Time { return clock.at }
	return clock
}

func (c *topicTestClock) advance(d time.Duration) { c.at = c.at.Add(d) }

// drainTopics runs the worker as its loop does: until a pass has nothing to do.
func drainTopics(s *topicsService) {
	for s.runOnce(context.Background()) {
	}
}

func queueTopicBackfillRows(t *testing.T, s *topicsService, n int) []string {
	t.Helper()
	names := make([]string, n)
	for i := range n {
		job := fmt.Sprintf("job-%02d", i)
		names[i] = job
		if queued, err := s.store.queueIfMissing(context.Background(), searchBackfillTarget{JobID: job, Format: fileFormat(names[i])}, topicPriorityBackfill); err != nil || queued != 1 {
			t.Fatalf("queue %s: %d %v", job, queued, err)
		}
	}
	return names
}

func topicStateCounts(t *testing.T, s *topicsService) map[string]int {
	t.Helper()
	rows, err := s.store.db.Query(`SELECT state,COUNT(*) FROM topic_meeting GROUP BY state`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			t.Fatal(err)
		}
		counts[state] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

func topicWorkerPaused(s *topicsService) string {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	return s.stats.Paused
}

// A Nextcloud that is down for a maintenance window costs no meeting an
// attempt: the worker asks once per wait, and reads every meeting afterwards.
func TestTopicsAnArchiveOutageHoldsTheWorkerAndUsesNoAttempt(t *testing.T) {
	s, _ := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	clock := useTopicTestClock(s)
	names := queueTopicBackfillRows(t, s, 20)
	down := true
	unavailable := errors.New("PROPFIND Recordings/meetings -> 503")
	reads, probes := 0, 0
	s.delivered = func(context.Context, meetingRef) (string, bool, error) {
		reads++
		if down {
			return "", false, unavailable
		}
		return "", true, nil
	}
	s.archiveAnswers = func(context.Context) error {
		probes++
		if down {
			return unavailable
		}
		return nil
	}
	s.archive = func(_ context.Context, name, dir string) (string, string, error) {
		path := filepath.Join(dir, name)
		return path, "d", os.WriteFile(path, []byte("transcript of "+name), 0o600)
	}
	// The waits double: sweeps at minutes 0, 1, 3, 7 and 15 each find the
	// hold over and ask the archive once.
	for sweep, wait := range []time.Duration{0, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute} {
		clock.advance(wait)
		drainTopics(s)
		// A pass inside the hold asks nothing.
		drainTopics(s)
		if reads != sweep+1 || probes != sweep+1 {
			t.Fatalf("sweep %d: %d archive reads and %d probes, want %d of each", sweep, reads, probes, sweep+1)
		}
		if counts := topicStateCounts(t, s); counts[topicStateQueued] != len(names) {
			t.Fatalf("sweep %d: %v", sweep, counts)
		}
		if got := topicWorkerPaused(s); got != topicReasonArchiveUnavailable {
			t.Fatalf("sweep %d: paused = %q", sweep, got)
		}
	}
	for _, name := range names {
		if row := topicRow(t, s, name); row.Attempts != 0 {
			t.Fatalf("%s lost an attempt to the outage: %+v", name, row)
		}
	}
	down = false
	clock.advance(topicsHoldMax)
	drainTopics(s)
	if counts := topicStateCounts(t, s); counts[topicStateDone] != len(names) {
		t.Fatalf("after the outage: %v", counts)
	}
	if got := topicWorkerPaused(s); got != "" {
		t.Fatalf("paused after the outage = %q", got)
	}
}

// A recording the archive cannot serve while it answers for the rest is that
// meeting's failure: it takes the attempt and the others are read.
func TestTopicsOneUnreadableRecordingTakesItsOwnAttempt(t *testing.T) {
	s, _ := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	names := queueTopicBackfillRows(t, s, 3)
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		if name == names[0] {
			return "", false, errors.New("PROPFIND -> 500")
		}
		return "", true, nil
	}
	s.archiveAnswers = func(context.Context) error { return nil }
	s.archive = func(_ context.Context, name, dir string) (string, string, error) {
		path := filepath.Join(dir, name)
		return path, "d", os.WriteFile(path, []byte("transcript of "+name), 0o600)
	}
	drainTopics(s)
	if row := topicRow(t, s, names[0]); row.State != topicStateQueued || row.Attempts != 1 {
		t.Fatalf("the unreadable recording: %+v", row)
	}
	for _, name := range names[1:] {
		if row := topicRow(t, s, name); row.State != topicStateDone {
			t.Fatalf("%s behind the unreadable one: %+v", name, row)
		}
	}
	if got := topicWorkerPaused(s); got != "" {
		t.Fatalf("paused = %q", got)
	}
}

// An administrator's Retry does not wait for the hold to run out.
func TestTopicsRetryEndsAHold(t *testing.T) {
	s, _ := newTopicsTestService(t)
	s.holdWorker(topicReasonArchiveUnavailable, errors.New("test"))
	if s.held() == "" {
		t.Fatal("no hold")
	}
	s.tryNow()
	if got := s.held(); got != "" {
		t.Fatalf("held = %q after an administrator asked", got)
	}
}

// A model that stopped loading while the inventory still calls it ready is
// tried with one meeting per wait, not with every queued meeting in turn.
func TestTopicsAModelThatWentAwayHoldsTheWorker(t *testing.T) {
	s, cli := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	clock := useTopicTestClock(s)
	first := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	second := publishTopicTestMeeting(t, s, "job-b", "transcript B", 1)
	cli.write("exit", "3")
	cli.write("stderr", "zirmeto-nc topics embed: the model is not installed")
	drainTopics(s)
	if n := cli.count("inputs"); n != 1 {
		t.Fatalf("%d meetings were tried against a model that is gone, want 1", n)
	}
	for _, name := range []string{first, second} {
		if row := topicRow(t, s, name); row.State != topicStateQueued || row.Attempts != 0 {
			t.Fatalf("%s: %+v", name, row)
		}
	}
	if got := topicWorkerPaused(s); got != topicReasonModelUnavailable {
		t.Fatalf("paused = %q", got)
	}
	s.statsMu.Lock()
	lastError := s.stats.LastError
	s.statsMu.Unlock()
	if lastError == "" {
		t.Fatal("the worker's last error does not say the model went away")
	}
	cli.remove("exit")
	clock.advance(2 * time.Minute)
	drainTopics(s)
	for _, name := range []string{first, second} {
		if row := topicRow(t, s, name); row.State != topicStateDone {
			t.Fatalf("%s after the model came back: %+v", name, row)
		}
	}
}

// Definitions that cannot be embedded stop the worker before any claim. It
// starts the CLI again once per wait, not on every pass.
func TestTopicsFailingDefinitionEmbedsBackOff(t *testing.T) {
	s, cli := newTopicsTestService(t)
	clock := useTopicTestClock(s)
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	cli.write("texts-exit", "1")
	for range 3 {
		drainTopics(s)
	}
	if calls := cli.calls(); len(calls) != 1 {
		t.Fatalf("the CLI was started on every pass: %v", calls)
	}
	if got := topicWorkerPaused(s); got != topicReasonDefinitionsFailed {
		t.Fatalf("paused = %q", got)
	}
	clock.advance(time.Minute)
	drainTopics(s)
	if calls := cli.calls(); len(calls) != 2 {
		t.Fatalf("after the wait: %v", calls)
	}
	cli.remove("texts-exit")
	clock.advance(2 * time.Minute)
	drainTopics(s)
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("after the definitions embed again: %+v", row)
	}
}
