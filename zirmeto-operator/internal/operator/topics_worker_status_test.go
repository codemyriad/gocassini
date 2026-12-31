package operator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// topicsStatusWire is the part of GET settings/topics the Settings card reads
// to say why the worker waits and what keeps failing.
type topicsStatusWire struct {
	Reason                    string `json:"reason"`
	EstimateSecondsPerMeeting int    `json:"estimateSecondsPerMeeting"`
	Worker                    struct {
		LastError string `json:"lastError"`
		Hold      *struct {
			Reason string `json:"reason"`
			Cause  string `json:"cause"`
		} `json:"hold"`
		Problems []string `json:"problems"`
	} `json:"worker"`
}

func getTopicsStatusWire(t *testing.T, s *topicsService) (topicsStatusWire, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.rt.topicsSettingsHandler(rec, httptest.NewRequest(http.MethodGet, "/settings/topics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings/topics: %d %s", rec.Code, rec.Body)
	}
	var st topicsStatusWire
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("status %s: %v", rec.Body, err)
	}
	return st, rec.Body.String()
}

// A worker-wide hold reaches the card as fields, not as English in lastError:
// worker.hold names it with its cause, status.reason carries it, and once it
// ends the hold is gone from all three.
func TestTopicsStatusSendsTheWorkerWideHoldAsFields(t *testing.T) {
	s, cli := newTopicsTestService(t)
	clock := useTopicTestClock(s)
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	cli.write("texts-exit", "1")
	drainTopics(s)
	st, body := getTopicsStatusWire(t, s)
	if st.Worker.Hold == nil || st.Worker.Hold.Reason != topicReasonDefinitionsFailed || st.Worker.Hold.Cause == "" {
		t.Fatalf("worker.hold during the hold: %s", body)
	}
	if strings.Contains(st.Worker.Hold.Cause, "no meeting is read") {
		t.Fatalf("worker.hold.cause carries the sentence around it: %q", st.Worker.Hold.Cause)
	}
	if st.Reason != topicReasonDefinitionsFailed {
		t.Fatalf("status.reason = %q during the hold", st.Reason)
	}
	if !strings.Contains(st.Worker.LastError, topicReasonDefinitionsFailed) {
		t.Fatalf("worker.lastError no longer reports the hold for logs and older apps: %q", st.Worker.LastError)
	}
	if len(st.Worker.Problems) != 0 {
		t.Fatalf("a hold is not a standing problem: %v", st.Worker.Problems)
	}

	cli.remove("texts-exit")
	clock.advance(2 * time.Minute)
	drainTopics(s)
	st, body = getTopicsStatusWire(t, s)
	if st.Worker.Hold != nil || st.Reason != "" || st.Worker.LastError != "" {
		t.Fatalf("after the hold ended: %s", body)
	}
}

// Ending a hold by hand (an administrator's change) takes its text out of
// lastError, while an error recorded since stays.
func TestTopicsEndingAHoldClearsOnlyItsOwnLastError(t *testing.T) {
	s, _ := newTopicsTestService(t)
	s.holdWorker(topicReasonArchiveUnavailable, context.DeadlineExceeded)
	s.tryNow()
	if st, body := getTopicsStatusWire(t, s); st.Worker.Hold != nil || st.Worker.LastError != "" {
		t.Fatalf("after tryNow: %s", body)
	}
	s.holdWorker(topicReasonArchiveUnavailable, context.DeadlineExceeded)
	s.recordError(context.Canceled)
	s.clearHold(topicReasonArchiveUnavailable)
	if st, body := getTopicsStatusWire(t, s); st.Worker.LastError != context.Canceled.Error() {
		t.Fatalf("an error recorded after the hold was cleared with it: %s", body)
	}
}

// A hold that runs out by time no longer shows in lastError, even before the
// next pass ends it.
func TestTopicsAHoldThatRanOutLeavesLastError(t *testing.T) {
	s, _ := newTopicsTestService(t)
	clock := useTopicTestClock(s)
	s.holdWorker(topicReasonArchiveUnavailable, context.DeadlineExceeded)
	if st, body := getTopicsStatusWire(t, s); st.Worker.Hold == nil || st.Worker.LastError == "" {
		t.Fatalf("during the hold: %s", body)
	}
	clock.advance(topicsHoldMax + time.Minute)
	if st, body := getTopicsStatusWire(t, s); st.Worker.Hold != nil || st.Worker.LastError != "" || st.Reason != "" {
		t.Fatalf("after the hold ran out: %s", body)
	}
}

// The worker's standing problems come as one sentence each, and the
// estimate is the CPU-seconds a 30-minute meeting takes.
func TestTopicsStatusSendsTheStandingProblemsAsAList(t *testing.T) {
	s, cli := newTopicsTestService(t)
	if _, err := s.store.db.Exec(`INSERT INTO topic_meta(key,value) VALUES(?,'{not json') ON CONFLICT(key) DO UPDATE SET value=excluded.value`, topicMetaRescore); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_long','Essays','essays',?,?,'active','manual',1,'a',1,'a',1)`,
		"TOOLONG essays.", topicTextSHA("TOOLONG essays.")); err != nil {
		t.Fatal(err)
	}
	cli.write("too-long", "TOOLONG")
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	if !s.runOnce(context.Background()) {
		t.Fatal("nothing ran")
	}
	st, body := getTopicsStatusWire(t, s)
	if len(st.Worker.Problems) != 2 || !strings.HasPrefix(st.Worker.Problems[0], "rescore: ") ||
		!strings.HasPrefix(st.Worker.Problems[1], "a definition is too long") || !strings.Contains(st.Worker.Problems[1], "Essays") {
		t.Fatalf("worker.problems: %s", body)
	}
	if st.Worker.LastError != strings.Join(st.Worker.Problems, "; ") {
		t.Fatalf("worker.lastError %q is not the problems joined", st.Worker.LastError)
	}
	if st.Worker.Hold != nil || st.Reason != "" {
		t.Fatalf("standing problems are not a hold: %s", body)
	}
	if st.EstimateSecondsPerMeeting != 25 {
		t.Fatalf("estimateSecondsPerMeeting = %d, want the measured 25 CPU-seconds", st.EstimateSecondsPerMeeting)
	}
}

// A hold that runs out while the status is being put together shows either
// in both status.reason and worker.hold or in neither: the card trusts the
// reason, so a reason without its hold would show Paused for a hold that is
// over.
func TestTopicsStatusSamplesTheHoldOnce(t *testing.T) {
	s, _ := newTopicsTestService(t)
	start := time.Now()
	for expireAfter := 0; expireAfter <= 30; expireAfter++ {
		s.store.now = func() time.Time { return start }
		s.tryNow()
		s.holdWorker(topicReasonArchiveUnavailable, context.DeadlineExceeded)
		var mu sync.Mutex
		calls := 0
		// The hold is in force for the first expireAfter reads of the clock
		// and over from the next one on.
		s.store.now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls > expireAfter {
				return start.Add(topicsHoldMax + time.Minute)
			}
			return start
		}
		st, body := getTopicsStatusWire(t, s)
		if (st.Reason == topicReasonArchiveUnavailable) != (st.Worker.Hold != nil) {
			t.Fatalf("hold over after %d clock reads: reason and worker.hold disagree: %s", expireAfter, body)
		}
	}
}

// worker.problems is always sent, as [] when nothing fails: the card takes a
// present list as a newer operator, and then never falls back to lastError,
// which still names an ended hold until a meeting completes.
func TestTopicsStatusAlwaysSendsTheProblemsList(t *testing.T) {
	s, _ := newTopicsTestService(t)
	if _, body := getTopicsStatusWire(t, s); !strings.Contains(body, `"problems":[]`) {
		t.Fatalf("no problems list when nothing fails: %s", body)
	}
	topics := s.rt.topics
	s.rt.topics = nil
	unavailable, err := json.Marshal(s.rt.topicsStatus(context.Background()))
	s.rt.topics = topics
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unavailable), `"problems":[]`) {
		t.Fatalf("no problems list where topic suggestions cannot run: %s", unavailable)
	}
}

// The hold is read after everything else the status reads: the version
// check runs the CLI and the counts wait on the database, and a hold that
// ran out meanwhile would reach the card as Paused until its next refresh.
// Here the hold is over from the moment the status reads the age of the
// oldest waiting meeting, the one read of the clock among those reads.
func TestTopicsStatusReadsTheHoldLast(t *testing.T) {
	s, _ := newTopicsTestService(t)
	start := time.Now()
	s.store.now = func() time.Time { return start }
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.holdWorker(topicReasonArchiveUnavailable, context.DeadlineExceeded)
	var mu sync.Mutex
	calls := 0
	s.store.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls > 1 {
			return start.Add(topicsHoldMax + time.Minute)
		}
		return start
	}
	st, body := getTopicsStatusWire(t, s)
	if calls < 2 {
		t.Fatalf("the status read the clock %d times; the test needs the waiting meeting's age read before the hold", calls)
	}
	if st.Worker.Hold != nil || st.Reason != "" {
		t.Fatalf("a hold that ran out while the status was read still shows: %s", body)
	}
}
