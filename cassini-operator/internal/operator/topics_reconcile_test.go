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
	queued, _, err := store.requeueStale(ctx, &Store{db: store.db}, topicVersions{}, "", nil, nil)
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

// A backfill batch looks the tombstones up before its transaction. Here the
// job database is the one-connection store itself, so a lookup made inside
// the transaction would wait for the connection that transaction holds.
func TestTopicBackfillLooksUpTombstonesBeforeItsTransaction(t *testing.T) {
	store := newTopicsStore(newTestAnnotationStore(t))
	jobs := &Store{db: store.db}
	if err := jobs.ensureMeetingLifecycleSchema(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO meeting_lifecycle(name,file_id,document_path,state,age_anchor,anchor_source) VALUES('gone.opus',1,'meetings/gone.opus','retired','2026-01-01T00:00:00Z','test')`); err != nil {
		t.Fatal(err)
	}
	store.lifecycle = jobs
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	targets := []searchBackfillTarget{{"kept", "kept.opus"}, {"gone", "gone.opus"}}
	queued, err := store.queueMissing(ctx, nil, targets, topicPriorityBackfill, 0)
	if err != nil || queued != 1 {
		t.Fatalf("queued %d: %v", queued, err)
	}
	names, err := store.meetingNames(context.Background())
	if err != nil || len(names) != 1 || !names["kept.opus"] {
		t.Fatalf("queued %v: %v", names, err)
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

// The reconciler reads the stored keys before it scans the rows. A meeting
// the worker finished between the two reads has a newer key in its row than
// in that snapshot; it is not stale and stays checked.
func TestTopicsAMeetingFinishedDuringTheStaleScanStaysChecked(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(ctx)
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("not checked: %+v", row)
	}
	versions, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The snapshot as it was before the worker replaced the vectors.
	before := map[string]string{name: "key-before-the-worker-finished"}
	queued, _, err := s.store.requeueStale(ctx, s.rt.store, versions, s.vectors.generation, before, s.vectors.embedKey)
	if err != nil || queued != 0 {
		t.Fatalf("queued %d: %v", queued, err)
	}
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("a meeting finished during the scan was queued again: %+v", row)
	}
	// A file that still disagrees after the second read is stale.
	if _, err := s.vectors.db.Exec(`UPDATE passage_set SET embed_key='an-older-copy' WHERE opus_name=?`, name); err != nil {
		t.Fatal(err)
	}
	stored, err := s.vectors.embedKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued, _, err = s.store.requeueStale(ctx, s.rt.store, versions, s.vectors.generation, stored, s.vectors.embedKey)
	if err != nil || queued != 1 || topicRow(t, s, name).State != topicStateQueued {
		t.Fatalf("queued %d: %v %+v", queued, err, topicRow(t, s, name))
	}
}

// topicTestStaleScorer checks a meeting, then makes it look as a release with
// other scorer constants finds it: checked by another scorer, with a library
// topic its passages match and no suggestion for it yet.
func topicTestStaleScorer(t *testing.T, s *topicsService) string {
	t.Helper()
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(ctx)
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("not checked: %+v", row)
	}
	sha := topicDefinitionSHA("Exes.")
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, sha); err != nil {
		t.Fatal(err)
	}
	versions, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.putTextVector(ctx, topicTextDefinition, sha, versions, []float32{1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET scorer_key='another release' WHERE opus_name=?`, name); err != nil {
		t.Fatal(err)
	}
	return name
}

func topicTestScorerKey(t *testing.T, s *topicsService, name string) (key string) {
	t.Helper()
	if err := s.store.db.QueryRow(`SELECT COALESCE(scorer_key,'') FROM topic_meeting WHERE opus_name=?`, name).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// A release that changes a scorer constant must not send every checked
// meeting back through the worker: the vectors are there, so the meetings
// are scored again from them and stay checked throughout.
func TestTopicsAChangedScorerRescoresCheckedMeetingsFromTheirStoredVectors(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	name := topicTestStaleScorer(t, s)
	calls := len(cli.calls())
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("the meeting went back to waiting: %+v", row)
	}
	if key := topicTestScorerKey(t, s, name); key != topicsScorerKey() {
		t.Fatalf("scorer key %q", key)
	}
	var state string
	if err := s.store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE opus_name=? AND tag_id='tag_x'`, name).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("the meeting was not scored again: %q %v", state, err)
	}
	if got := len(cli.calls()); got != calls {
		t.Fatalf("the rescore ran the CLI: %v", cli.calls()[calls:])
	}
	s.statsMu.Lock()
	rescored := s.stats.Rescored
	s.statsMu.Unlock()
	if rescored != 1 {
		t.Fatalf("rescored = %d", rescored)
	}
	// Up to date now: another pass has nothing to do.
	if _, err := s.store.db.Exec(`DELETE FROM topic_suggestion`); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion`).Scan(&n)
	if n != 0 {
		t.Fatal("a meeting with the current scorer was scored again")
	}
}

// What cannot be scored from stored vectors goes to the worker, which reads
// the transcript again and gives way to recordings.
func TestTopicsAChangedScorerQueuesWhatCannotBeRescoredInPlace(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, s *topicsService, meeting string){
		"the control definitions have no vectors yet": func(t *testing.T, s *topicsService, _ string) {
			if _, err := s.store.db.Exec(`DELETE FROM topic_text_vector WHERE kind=?`, topicTextControl); err != nil {
				t.Fatal(err)
			}
		},
		"the stored vectors were cut by another chunker": func(t *testing.T, s *topicsService, meeting string) {
			if _, err := s.vectors.db.Exec(`UPDATE passage_set SET chunker_version='older' WHERE opus_name=?`, meeting); err != nil {
				t.Fatal(err)
			}
		},
		"a recording is running": func(t *testing.T, s *topicsService, _ string) {
			s.rt.cfg.RecordingPriority = true
			if !s.rt.reserveRecordSlot() {
				t.Fatal("no record slot")
			}
			t.Cleanup(s.rt.releaseRecordSlot)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			meeting := topicTestStaleScorer(t, s)
			prepare(t, s, meeting)
			if err := s.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			if row := topicRow(t, s, meeting); row.State != topicStateQueued || row.Priority != topicPriorityRescore {
				t.Fatalf("not handed to the worker: %+v", row)
			}
			if key := topicTestScorerKey(t, s, meeting); key == topicsScorerKey() {
				t.Fatal("marked as scored by the current scorer without being scored")
			}
		})
	}
}
