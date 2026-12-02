package operator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

// queuedTopicMeetings are the names with a row, in name order.
func queuedTopicMeetings(t *testing.T, s *topicsService) []string {
	t.Helper()
	rows, err := s.store.db.Query(`SELECT opus_name FROM topic_meeting ORDER BY opus_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	return names
}

// A first trial of ten must read the ten latest meetings, not the oldest
// recordings of the install. Names here sort against the recording dates, as
// an imported old recording's does.
func TestBoundedTopicBackfillTakesTheMostRecentMeetings(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	for _, job := range []struct{ id, created string }{
		{"z-last-week", "2026-09-05T10:00:00Z"}, {"b-first-day", "2025-01-05T10:00:00Z"},
		{"c-last-month", "2026-08-05T10:00:00Z"}, {"d-last-year", "2025-09-05T10:00:00Z"},
	} {
		if _, err := s.rt.store.db.Exec(`INSERT INTO jobs(id,provider,request_json,stage,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, job.id, "talk", "{}", "done", "succeeded", job.created, job.created); err != nil {
			t.Fatal(err)
		}
	}
	// As the archive lists them: by name. Two have no job and no retention
	// record; one of them is dated by its job id, between last month's and
	// last week's.
	dated := ulid.MustNew(ulid.Timestamp(time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)), ulid.DefaultEntropy()).String()
	targets := []searchBackfillTarget{
		{dated, dated + ".opus"}, {"b-first-day", "b-first-day.opus"},
		{"c-last-month", "c-last-month.opus"}, {"d-last-year", "d-last-year.opus"},
		{"undated", "undated.opus"}, {"z-last-week", "z-last-week.opus"},
	}
	batch := func(since string, limit int, want ...string) {
		t.Helper()
		from, err := parseTopicSince(since)
		if err != nil {
			t.Fatal(err)
		}
		before := queuedTopicMeetings(t, s)
		result, err := queueTopicBackfill(ctx, s.store, s.rt.store, targets, from, limit)
		if err != nil || result.Queued != len(want) {
			t.Fatalf("queued %d, want %d: %v", result.Queued, len(want), err)
		}
		var added []string
		for _, name := range queuedTopicMeetings(t, s) {
			if !slices.Contains(before, name) {
				added = append(added, strings.TrimSuffix(name, ".opus"))
			}
		}
		if fmt.Sprint(added) != fmt.Sprint(want) {
			t.Fatalf("since %q limit %d read %v, want %v", since, limit, added, want)
		}
	}
	batch("", 2, dated, "z-last-week")
	// The next batch goes on back in time from there.
	batch("", 2, "c-last-month", "d-last-year")
	// With a start date too: never a meeting from before it, and a meeting
	// nobody can date is not held back.
	batch("2025-06-01", 0, "undated")
	batch("", 0, "b-first-day")
}

// The annotations store has one connection. Here the job lookups go to that
// same connection, so they answer only once the scan of topic_meeting has
// let go of it: held open, every lookup waits until the test's deadline and
// the rerun is never found.
func TestTopicsStaleScanFreesTheStoreBeforeAskingTheJobDatabase(t *testing.T) {
	store := newTopicsStore(newTestAnnotationStore(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, q := range []string{
		`CREATE TABLE artifact_availability(job_id TEXT PRIMARY KEY, published_attempt INTEGER)`,
		`INSERT INTO artifact_availability(job_id,published_attempt) VALUES('job-a',2)`,
		`INSERT INTO topic_meeting(opus_name,job_id,state,priority,published_attempt,queued_at) VALUES('job-a.opus','job-a','done',2,1,1)`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := store.requeueStale(ctx, &Store{db: store.db}, topicVersions{}, "", nil)
	if err != nil || queued != 1 {
		t.Fatalf("queued %d: %v", queued, err)
	}
	var state string
	var priority, attempt int
	if err := store.db.QueryRow(`SELECT state,priority,published_attempt FROM topic_meeting WHERE opus_name='job-a.opus'`).Scan(&state, &priority, &attempt); err != nil {
		t.Fatal(err)
	}
	if state != topicStateQueued || priority != topicPriorityPublish || attempt != 2 {
		t.Fatalf("the rerun was not found: %s priority %d attempt %d", state, priority, attempt)
	}
}

// The reconciler queues what was published with no row since the first
// switch-on. A fresh one lost its hook to a crash and is read at once; the
// ones published while suggestions were off or locked wait as past meetings
// do, behind new recordings and builds.
func TestTopicsMeetingsPublishedWhileOffComeBackAsPastMeetings(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	now := time.Now()
	if err := s.store.setMeta(ctx, topicMetaEnabledAt, formatUTCString(now.AddDate(0, -6, 0))); err != nil {
		t.Fatal(err)
	}
	for id, finished := range map[string]time.Time{
		"while-off": now.AddDate(0, -3, 0), "lost-hook": now.Add(-10 * time.Minute), "before-enable": now.AddDate(-1, 0, 0),
	} {
		at := formatUTCString(finished)
		if _, err := s.rt.store.db.Exec(`INSERT INTO jobs(id,provider,request_json,stage,state,created_at,updated_at,publish_finished_at) VALUES(?,?,?,?,?,?,?,?)`, id, "talk", "{}", "done", "succeeded", at, at, at); err != nil {
			t.Fatal(err)
		}
	}
	s.targets = func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"before-enable", "before-enable.opus"}, {"lost-hook", "lost-hook.opus"}, {"while-off", "while-off.opus"}}, nil
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(queuedTopicMeetings(t, s)); got != "[lost-hook.opus while-off.opus]" {
		t.Fatalf("queued %s", got)
	}
	if row := topicRow(t, s, "lost-hook.opus"); row.Priority != topicPriorityPublish {
		t.Fatalf("a publish whose hook was lost: %+v", row)
	}
	if row := topicRow(t, s, "while-off.opus"); row.Priority != topicPriorityBackfill {
		t.Fatalf("a meeting published while suggestions were off: %+v", row)
	}
}

// The backfill command runs beside a serving operator, and every commit of a
// second process can fail a write the operator is in the middle of. So a
// batch is one transaction: here the second insert fails, and the first is
// not left behind as its own commit.
func TestTopicBackfillQueuesABatchInOneTransaction(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	if _, err := store.db.Exec(`CREATE TRIGGER refuse_one BEFORE INSERT ON topic_meeting WHEN NEW.opus_name='b.opus' BEGIN SELECT RAISE(ABORT,'refused'); END`); err != nil {
		t.Fatal(err)
	}
	targets := []searchBackfillTarget{{"a", "a.opus"}, {"b", "b.opus"}, {"c", "c.opus"}}
	if _, err := queueTopicBackfill(ctx, store, nil, targets, time.Time{}, 0); err == nil {
		t.Fatal("the refused insert was expected to fail the batch")
	}
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM topic_meeting`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d meetings were committed one by one: %v", n, err)
	}
	if _, err := store.db.Exec(`DROP TRIGGER refuse_one`); err != nil {
		t.Fatal(err)
	}
	// A bounded batch stops inside the transaction, and a second one takes
	// what is left.
	for _, want := range []int{2, 1, 0} {
		result, err := queueTopicBackfill(ctx, store, nil, targets, time.Time{}, 2)
		if err != nil || result.Queued != want {
			t.Fatalf("queued %d, want %d: %v", result.Queued, want, err)
		}
	}
}

// A vectors file put back from an older copy keeps its generation, so the
// generation alone does not say that a checked meeting's vectors are there.
func TestTopicsACheckedMeetingWhoseVectorsAreGoneIsEmbeddedAgain(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	lost := publishTopicTestMeeting(t, s, "job-lost", "transcript A", 1)
	s.runOnce(ctx)
	held := publishTopicTestMeeting(t, s, "job-held", "transcript B", 1)
	s.runOnce(ctx)
	if _, err := s.vectors.db.Exec(`DELETE FROM passage_set WHERE opus_name=?`, lost); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if row := topicRow(t, s, lost); row.State != topicStateQueued || row.Priority != topicPriorityBackfill {
		t.Fatalf("the meeting without vectors still counts as checked: %+v", row)
	}
	if row := topicRow(t, s, held); row.State != topicStateDone {
		t.Fatalf("a meeting with its vectors was queued: %+v", row)
	}
	embeds := cli.count("embeds")
	s.runOnce(ctx)
	if _, ok, _ := s.vectors.meeting(ctx, lost); !ok || cli.count("embeds") != embeds+1 || topicRow(t, s, lost).State != topicStateDone {
		t.Fatalf("the meeting was not embedded again: %+v", topicRow(t, s, lost))
	}
}
