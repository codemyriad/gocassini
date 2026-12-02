package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestAnnotationsSchema7And8UpgradeToTopicsKeepingMarksAndReceipts(t *testing.T) {
	// 7 is the last release; 8 adds the meeting title (D-862) before topics.
	for _, from := range []int{7, 8} {
		t.Run(fmt.Sprintf("from %d", from), func(t *testing.T) { testAnnotationsUpgradeToTopics(t, from, false) })
	}
	// A pre-release build of the topics work left its tables at version 8.
	t.Run("from 8 with topic tables", func(t *testing.T) { testAnnotationsUpgradeToTopics(t, 8, true) })
}

func testAnnotationsUpgradeToTopics(t *testing.T, from int, keepTopics bool) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), annotationsStoreFilename)
	store, err := openAnnotationStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	var result annotateResult
	if err := json.Unmarshal([]byte(annTestApplied), &result); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(ctx, "kept.opus", result); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO annotation_receipt(caller,request_id,opus_name,request_hash,response,snapshot) VALUES('alice','r1','kept.opus','h','{}',1)`); err != nil {
		t.Fatal(err)
	}
	// Back to what schema 7 or 8 looked like: no topic tables.
	for _, table := range []string{"topic_library", "topic_library_event", "topic_tag_alias", "topic_verdict", "topic_receipt", "topic_receipt_target",
		"topic_text_vector", "topic_meeting", "topic_evidence", "topic_suggestion", "topic_proposal_member", "topic_proposal", "topic_room_dirty", "topic_meta"} {
		if keepTopics {
			break
		}
		if _, err := store.db.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatal(err)
		}
	}
	if from < 8 {
		// Schema 7 has no meeting title. SQLite cannot drop that column from
		// this table, so the table is rebuilt without it.
		if _, err := store.db.Exec(`PRAGMA foreign_keys=OFF;
CREATE TABLE meeting_annotations_v7 (
  opus_name        TEXT PRIMARY KEY,
  state            TEXT NOT NULL,
  revision         INTEGER NOT NULL DEFAULT 0,
  resolved         INTEGER NOT NULL DEFAULT 1,
  namespace        TEXT NOT NULL DEFAULT '',
  container_sha256 TEXT NOT NULL DEFAULT ''
);
INSERT INTO meeting_annotations_v7 SELECT opus_name,state,revision,resolved,namespace,container_sha256 FROM meeting_annotations;
DROP TABLE meeting_annotations;
ALTER TABLE meeting_annotations_v7 RENAME TO meeting_annotations;
PRAGMA foreign_keys=ON;`); err != nil {
			t.Fatal(err)
		}
		var title int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('meeting_annotations') WHERE name='title'`).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title != 0 {
			t.Fatal("the schema 7 fixture still has the title column")
		}
	}
	if _, err := store.db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, from)); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store, err = openAnnotationStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if v, err := store.userVersion(); err != nil || v != 9 {
		t.Fatalf("version %d %v", v, err)
	}
	var marks, receipts, topics int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM annotation_tag WHERE opus_name='kept.opus'`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM annotation_receipt`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE 'topic_%'`).Scan(&topics); err != nil {
		t.Fatal(err)
	}
	if marks == 0 || receipts != 1 || topics != 14 {
		t.Fatalf("marks %d receipts %d topic tables %d", marks, receipts, topics)
	}
	var title string
	if err := store.db.QueryRow(`SELECT title FROM meeting_annotations WHERE opus_name='kept.opus'`).Scan(&title); err != nil || title != "" {
		t.Fatalf("meeting title after the upgrade: %q %v", title, err)
	}
	got, err := store.document(ctx, "kept.opus")
	if err != nil || string(got.Annotations) != string(result.Annotations) {
		t.Fatalf("the document survives: %v", err)
	}
}

func TestTopicScoresWriteSuggestionsEvidenceAndDirectVerdicts(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	// The meeting already carries "hiring" (desired snapshot: a mark).
	if err := store.Record(ctx, "m.opus", guardTestDoc(1, "tag_hire_local", "Hiring")); err != nil {
		t.Fatal(err)
	}
	topic := func(id, label string) topicForScoring {
		return topicForScoring{TagID: id, LabelFolded: label, DefinitionSHA: "sha-" + id, Vector: []float32{1, 0, 0, 0}}
	}
	passages := []topicPassage{
		{StartMS: 0, EndMS: 9000, WordCount: 50, Vector: []float32{1, 0, 0, 0}},
		{StartMS: 9500, EndMS: 19000, WordCount: 50, Vector: []float32{1, 0, 0, 0}},
	}
	in := topicScoringInputs{Controls: [][]float32{{0, 0, 0, 1}}, Topics: []topicForScoring{
		topic("tag_release", "release"), topic("tag_hire", "hiring"), topic("tag_decided", "decided"), topic("tag_rejected", "rejected"),
	}}
	if _, err := store.db.Exec(`INSERT INTO topic_suggestion(opus_name,tag_id,state,rule,support_words,definition_sha,scorer_key,created_at,updated_at) VALUES('m.opus','tag_decided','decided','short-strong',40,'x','y',1,1);
INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at) VALUES('m.opus','tag_rejected','rejected','review','alice',1)`); err != nil {
		t.Fatal(err)
	}
	apply := func(scores []topicMeetingScore) {
		t.Helper()
		if err := store.inTx(ctx, func(tx *sql.Tx) error { return store.applyScores(ctx, tx, "m.opus", "payload", scores) }); err != nil {
			t.Fatal(err)
		}
	}
	apply(scoreMeetingTopics(passages, in))

	var state, rule string
	var words int
	if err := store.db.QueryRow(`SELECT state,rule,support_words FROM topic_suggestion WHERE opus_name='m.opus' AND tag_id='tag_release'`).Scan(&state, &rule, &words); err != nil || state != "pending" || rule != "supporting-words" || words != 100 {
		t.Fatalf("release: %s %s %d %v", state, rule, words, err)
	}
	var evidence int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM topic_evidence WHERE opus_name='m.opus' AND tag_id='tag_release' AND counted=1`).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if evidence != 1 {
		t.Fatalf("one joined span of evidence, got %d", evidence)
	}
	var verdict, source string
	if err := store.db.QueryRow(`SELECT verdict,source FROM topic_verdict WHERE opus_name='m.opus' AND tag_id='tag_hire'`).Scan(&verdict, &source); err != nil || verdict != "confirmed" || source != "direct" {
		t.Fatalf("a carried topic is confirmed directly: %s %s %v", verdict, source, err)
	}
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE tag_id IN ('tag_hire','tag_rejected')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("no suggestion for a carried or rejected topic")
	}
	if err := store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE tag_id='tag_decided'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "decided" {
		t.Fatalf("a decided row is never touched: %s", state)
	}

	// The transcript changes and the topic no longer qualifies: withdrawn.
	apply(scoreMeetingTopics([]topicPassage{{WordCount: 50, Vector: []float32{0, 0, 0, 1}}}, in))
	if err := store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE tag_id='tag_release'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "withdrawn" {
		t.Fatalf("release after the change: %s", state)
	}
}

func TestTopicEnqueueKeepsBlockedRowsAndRaisesPriority(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	if _, err := store.enqueue(ctx, "a.opus", "a", topicPriorityBackfill, topicEnqueue{}); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.enqueue(ctx, "a.opus", "a", topicPriorityPublish, topicEnqueue{Digest: "d", Attempt: 2}); err != nil || !changed {
		t.Fatalf("a publish raises a backfill row: %v %v", changed, err)
	}
	var priority, attempt int
	if err := store.db.QueryRow(`SELECT priority,published_attempt FROM topic_meeting WHERE opus_name='a.opus'`).Scan(&priority, &attempt); err != nil {
		t.Fatal(err)
	}
	if priority != topicPriorityPublish || attempt != 2 {
		t.Fatalf("priority %d attempt %d", priority, attempt)
	}
	if _, err := store.db.Exec(`UPDATE topic_meeting SET state='blocked' WHERE opus_name='a.opus'`); err != nil {
		t.Fatal(err)
	}
	if changed, _ := store.enqueue(ctx, "a.opus", "a", topicPriorityBackfill, topicEnqueue{}); changed {
		t.Fatal("the reconciler and backfill never unblock a meeting")
	}
	if err := store.enqueuePublished(ctx, "a.opus", "a", "d2", 3); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := store.db.QueryRow(`SELECT state FROM topic_meeting WHERE opus_name='a.opus'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != topicStateQueued {
		t.Fatalf("a new delivery unblocks it: %s", state)
	}
}

func TestTopicsARowWhoseFinishingWriteFailedIsQueuedAgain(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	state := func(name string) (state string) {
		t.Helper()
		if err := store.db.QueryRow(`SELECT state FROM topic_meeting WHERE opus_name=?`, name).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	for _, name := range []string{"a.opus", "b.opus"} {
		if _, err := store.enqueue(ctx, name, name, topicPriorityPublish, topicEnqueue{}); err != nil {
			t.Fatal(err)
		}
	}
	row, ok, err := store.claimNext(ctx, true)
	if err != nil || !ok || row.OpusName != "a.opus" {
		t.Fatalf("claim: %+v %v %v", row, ok, err)
	}
	if n, err := store.recoverRunning(ctx); err != nil || n != 0 || state("a.opus") != topicStateRunning {
		t.Fatalf("the meeting being processed was recovered: %d %v", n, err)
	}
	// The write that gives the row back fails, and the worker moves on.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.release(gone, row, time.Now(), ""); err == nil {
		t.Fatal("the release was expected to fail")
	}
	if state("a.opus") != topicStateRunning {
		t.Fatal("the failed release changed the row")
	}
	next, ok, err := store.claimNext(ctx, true)
	if err != nil || !ok || next.OpusName != "b.opus" {
		t.Fatalf("next claim: %+v %v %v", next, ok, err)
	}
	if n, err := store.recoverRunning(ctx); err != nil || n != 1 {
		t.Fatalf("recovered %d: %v", n, err)
	}
	if state("a.opus") != topicStateQueued || state("b.opus") != topicStateRunning {
		t.Fatalf("a.opus %s, b.opus %s", state("a.opus"), state("b.opus"))
	}
	// The same when nothing else is claimed afterwards.
	if _, err := store.fail(gone, next, errors.New("embed failed")); err == nil {
		t.Fatal("the failure record was expected to fail")
	}
	if n, err := store.recoverRunning(ctx); err != nil || n != 1 || state("b.opus") != topicStateQueued {
		t.Fatalf("recovered %d: %v, b.opus %s", n, err, state("b.opus"))
	}
}

func TestTopicsWorkAskedForDuringABackfillRunKeepsItsPriority(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		ask  func(store *topicsStore, row topicMeetingRow) error
		want int
	}{
		"the hook delivers a new build": {func(store *topicsStore, row topicMeetingRow) error {
			return store.enqueuePublished(ctx, row.OpusName, row.JobID, "digest", 2)
		}, topicPriorityPublish},
		"the reconciler finds it stale": {func(store *topicsStore, row topicMeetingRow) error {
			_, err := store.enqueue(ctx, row.OpusName, row.JobID, topicPriorityRescore, topicEnqueue{})
			return err
		}, topicPriorityRescore},
	} {
		t.Run(name, func(t *testing.T) {
			store := newTopicsStore(newTestAnnotationStore(t))
			if _, err := store.enqueue(ctx, "a.opus", "a", topicPriorityBackfill, topicEnqueue{}); err != nil {
				t.Fatal(err)
			}
			row, ok, err := store.claimNext(ctx, true)
			if err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			if err := tc.ask(store, row); err != nil {
				t.Fatal(err)
			}
			// The run ends, and the row goes back for what was asked.
			if err := store.markUnavailable(ctx, row, "no-transcript"); err != nil {
				t.Fatal(err)
			}
			var state string
			var priority int
			if err := store.db.QueryRow(`SELECT state,priority FROM topic_meeting WHERE opus_name='a.opus'`).Scan(&state, &priority); err != nil {
				t.Fatal(err)
			}
			if state != topicStateQueued || priority != tc.want {
				t.Fatalf("queued behind the backfill: %s priority %d, want %d", state, priority, tc.want)
			}
		})
	}
}

func TestTopicsBackfillIsClaimedNewestFirstAndPublishesInOrder(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	at := time.Unix(1_700_000_000, 0)
	store.now = func() time.Time { return at }
	queue := func(name string, priority int) {
		t.Helper()
		if _, err := store.enqueue(ctx, name, name, priority, topicEnqueue{}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
	}
	// Job ids sort by time: 01A is the oldest meeting, 01C the newest. The
	// oldest is queued first, as an earlier batch would have.
	queue("01A.opus", topicPriorityBackfill)
	queue("01C.opus", topicPriorityBackfill)
	queue("01B.opus", topicPriorityBackfill)
	queue("01E.opus", topicPriorityPublish)
	queue("01D.opus", topicPriorityPublish)
	var got []string
	for {
		row, ok, err := store.claimNext(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		got = append(got, row.OpusName)
	}
	want := []string{"01E.opus", "01D.opus", "01C.opus", "01B.opus", "01A.opus"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("claimed %v, want %v", got, want)
	}
}

// A queueing keeps the delivered digest when it knows none, sets it when it
// knows one, and clears it when the digest belongs to an older delivery:
// whether the row is queued, running or done.
func TestTopicEnqueueKeepsSetsOrClearsTheDeliveredDigest(t *testing.T) {
	ctx := context.Background()
	store := newTopicsStore(newTestAnnotationStore(t))
	digest := func() sql.NullString {
		t.Helper()
		var d sql.NullString
		if err := store.db.QueryRow(`SELECT delivered_digest FROM topic_meeting WHERE opus_name='a.opus'`).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	setState := func(state string) {
		t.Helper()
		if _, err := store.db.Exec(`UPDATE topic_meeting SET state=? WHERE opus_name='a.opus'`, state); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.enqueuePublished(ctx, "a.opus", "a", "d1", 1); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{topicStateQueued, topicStateRunning, topicStateDone} {
		for _, step := range []struct {
			opt  topicEnqueue
			want sql.NullString
		}{
			{topicEnqueue{Digest: "d1"}, sql.NullString{String: "d1", Valid: true}},
			{topicEnqueue{}, sql.NullString{String: "d1", Valid: true}},
			{topicEnqueue{Digest: "d2"}, sql.NullString{String: "d2", Valid: true}},
			{topicEnqueue{Digest: "d3", ResetDigest: true}, sql.NullString{}},
			{topicEnqueue{}, sql.NullString{}},
		} {
			setState(state)
			if _, err := store.enqueue(ctx, "a.opus", "a", topicPriorityBackfill, step.opt); err != nil {
				t.Fatal(err)
			}
			if got := digest(); got != step.want {
				t.Fatalf("%s row, enqueue %+v: digest %+v, want %+v", state, step.opt, got, step.want)
			}
		}
	}
}
