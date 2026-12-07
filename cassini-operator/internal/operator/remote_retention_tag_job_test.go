package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A new tag job waits to be saved while another process holds the database's
// write lock, and in that moment retention retires a meeting named in the
// caller's last job. The new job's save then fails. The last job the caller
// sees must be the scrubbed one: it names the file and why it went away, never
// the retired meeting's title.
func TestATagJobThatCannotBeSavedLeavesTheRetiredTitleScrubbed(t *testing.T) {
	store := newTestAnnotationStore(t)
	s, _ := tagChangeService(t, untouchedUpstream(t).URL, fakeCassini(t, "exit 9"), store)
	ctx := context.Background()

	previous := &tagJob{ID: "job_before", Kind: tagJobRename, TagID: "tag_hiring", Actor: "alice", State: tagJobFinished, Total: 1, Done: 1,
		Failed: []tagJobFailure{{Meeting: "Quarterly planning", Error: "could not be changed"}}}
	if err := s.persistTagJob(previous, []string{"m.opus"}, json.RawMessage(`{"ops":[]}`), map[string]string{"m.opus": "Quarterly planning"}); err != nil {
		t.Fatal(err)
	}
	s.jobs.start(previous)
	if _, err := store.db.Exec(`CREATE TRIGGER save_fails BEFORE INSERT ON annotation_tag_job BEGIN SELECT RAISE(FAIL, 'the job cannot be saved'); END`); err != nil {
		t.Fatal(err)
	}

	other, err := openSidecarAt(store.path, "annotations", true)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.db.BeginTx(ctx, nil) // immediate: holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	type outcome struct {
		job    *tagJob
		status int
	}
	done := make(chan outcome, 1)
	go func() {
		scope := tagScope{store: store, caller: "alice"}
		job, status, _ := s.startTagJobFor(ctx, scope, tagJob{Kind: tagJobDelete, TagID: "tag_budget"}, map[string]any{"ops": []any{}})
		done <- outcome{job, status}
	}()
	for deadline := time.Now().Add(3 * time.Second); !s.jobs.running("alice"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the new job was never reserved")
		}
	}

	if err := s.scrubRetiredTagJobs(ctx, tx, "m.opus", meetingRetireReasonDeleted); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.job != nil || got.status != http.StatusServiceUnavailable {
		t.Fatalf("a job that cannot be saved does not start: %+v %d", got.job, got.status)
	}

	last := s.jobs.snapshot("alice")
	if last == nil || last.ID != previous.ID {
		t.Fatalf("alice's last job is still the one before: %+v", last)
	}
	if len(last.Failed) != 1 || last.Failed[0].Meeting != "m.opus" || last.Failed[0].Error != meetingRetireReasonDeleted {
		t.Fatalf("the retired meeting's title is back in alice's last job: %+v", last.Failed)
	}
	if s.jobs.running("alice") {
		t.Fatal("the job that was never saved still holds alice's slot")
	}
}

// A new tag job captures the titles of the caller's meetings and waits to be
// saved while retention retires one of them and commits its scrub. Both
// meetings carry the tag, so both are targets, and the change fails on each.
// The save must not write the retired title back, and the job that runs must
// not carry it either: its failure line names the file, never the title.
func TestATagJobSavedAfterARetentionScrubLeavesTheRetiredTitleOut(t *testing.T) {
	store := newTestAnnotationStore(t)
	for i, name := range []string{"kept.opus", "gone.opus"} {
		recordMarks(t, store, name, annotatedFile(t, fmt.Sprintf("c%d", i), testTagNamespaceA,
			[]testTag{{"tag_budget", "budget"}}, meetingMark("m1", "tag_budget")))
	}
	// Nextcloud cannot find either recording, so the change fails on each.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(down.Close)
	s, _ := tagChangeService(t, down.URL, fakeCassini(t, "exit 9"), store)
	// The ExApp here reads no meeting lifecycle, so a failure line falls back
	// on the titles the running job carries instead of a retirement reason.
	// That is what lets this test see those titles.
	s.exapp.lifecycle = nil
	jobs, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	s.rt.store = jobs
	ctx := context.Background()

	other, err := openSidecarAt(store.path, "annotations", true)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.db.BeginTx(ctx, nil) // immediate: holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	type outcome struct {
		job    *tagJob
		status int
	}
	done := make(chan outcome, 1)
	go func() {
		scope := tagScope{store: store, caller: "alice", visible: []string{"kept.opus", "gone.opus"}, entries: []catalogHydration{
			{opusName: "kept.opus", title: "Weekly sync"},
			{opusName: "gone.opus", title: "Quarterly planning"},
		}}
		job, status, _ := s.startTagJobFor(ctx, scope, tagJob{Kind: tagJobDelete, TagID: "tag_budget"}, map[string]any{"ops": []any{}})
		done <- outcome{job, status}
	}()
	for deadline := time.Now().Add(3 * time.Second); !s.jobs.running("alice"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the new job was never reserved")
		}
	}

	// Retention's order: the tombstone in the job database, then the scrub
	// of the annotations database.
	retireMeeting(t, s.rt, "gone.opus")
	if err := s.scrubRetiredTagJobs(ctx, tx, "gone.opus", meetingRetireReasonExpired); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.job == nil {
		t.Fatalf("the job starts: %d", got.status)
	}

	var raw []byte
	if err := store.db.QueryRow(`SELECT titles FROM annotation_tag_job WHERE caller='alice'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var titles map[string]string
	if err := json.Unmarshal(raw, &titles); err != nil {
		t.Fatal(err)
	}
	if _, ok := titles["gone.opus"]; ok || titles["kept.opus"] != "Weekly sync" {
		t.Fatalf("the saved titles carry the retired meeting or lost the live one: %v", titles)
	}
	if got.job.Total != 2 {
		t.Fatalf("both meetings are targets of the job: %+v", got.job)
	}
	finished := waitTagJob(t, s, "alice")
	labels := map[string]bool{}
	for _, failure := range finished.Failed {
		labels[failure.Meeting] = true
	}
	if len(finished.Failed) != 2 || !labels["Weekly sync"] || !labels["gone.opus"] {
		t.Fatalf("the running job carries the retired meeting's title or lost the live one: %+v", finished.Failed)
	}
	last, _ := json.Marshal(s.jobs.snapshot("alice"))
	if strings.Contains(string(last), "Quarterly planning") {
		t.Fatalf("the job in memory names the retired meeting: %s", last)
	}
}

// The retired titles a tag job drops are looked up for the job's own
// meetings only, under either file name a lifecycle row may carry.
func TestRetiredAmongReadsOnlyTheGivenMeetings(t *testing.T) {
	jobs, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	for name, state := range map[string]string{"a.json": "retired", "b.opus": "retiring", "c.opus": "active", "z.opus": "retired"} {
		ref, _ := meetingRefFromFileName(name)
		if _, err := jobs.db.Exec(`INSERT INTO meeting_lifecycle(name,format,file_id,document_path,state,age_anchor,anchor_source,created_at_utc,recorded_at_local,reason)
VALUES(?,?,?,?,?,'2026-01-01T00:00:00Z','test','','','')`, ref.ID, ref.Format, testMeetingFileID(name), ncRecordingsRoot+"/meetings/"+name, state); err != nil {
			t.Fatal(err)
		}
	}
	got, err := jobs.retiredAmong(context.Background(), []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatalf("retired among a, b and c: %v", got)
	}
}
