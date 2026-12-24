package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// downgradeAnnotationsToV9 turns a current store back into the schema 9 a
// released operator left: every meeting key the file name <id>.opus, in a
// column called opus_name.
func downgradeAnnotationsToV9(t *testing.T, store *annotationStore) {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	tables, err := annotationTablesWithColumn(tx, "meeting_id")
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("no table keyed by meeting")
	}
	if _, err := tx.Exec(`PRAGMA defer_foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, err := tx.Exec(`UPDATE "` + table + `" SET meeting_id=meeting_id||'.opus'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`ALTER TABLE "` + table + `" RENAME COLUMN meeting_id TO opus_name`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`PRAGMA user_version=9`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// A schema 9 database moves to 10 on open: every key becomes the meeting id,
// nothing acknowledged is lost, and where an id has rows under both file
// names the recording's are kept.
func TestAnnotationsV9MovesToMeetingIDs(t *testing.T) {
	ctx := context.Background()
	_, _, h, store := asyncFixture(t)
	latest := postAsync(t, h, markRequest("pending", "first"))
	downgradeAnnotationsToV9(t, store)
	for _, stmt := range []string{
		// A twin transcript with its own projection and verdict.
		`INSERT INTO meeting_annotations(opus_name,state,revision) VALUES('MEETING1.json','ready',7)`,
		`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,at) VALUES
		  ('MEETING1.opus','from-recording','accepted','user',1),
		  ('MEETING1.json','from-transcript','accepted','user',1),
		  ('ONLY.json','from-transcript','rejected','user',1),
		  ('ONLY.opus','from-transcript','accepted','user',2)`,
		// A transcript-only meeting with marks, which an old receipt names
		// as a recording: not a twin, so its marks stay.
		`INSERT INTO meeting_annotations(opus_name,state,revision) VALUES('ONLY.json','ready',5)`,
		`INSERT INTO annotation_receipt(caller,request_id,opus_name,request_hash,response,snapshot) VALUES('alice','r1','ONLY.opus','h','{}',0)`,
		`INSERT INTO annotation_tag_job(caller,job_json,targets,op,titles) VALUES('alice','{}',
		  '["MEETING1.json","MEETING1.opus","ONLY.json"]','{}',
		  '{"MEETING1.opus":"Recording","MEETING1.json":"Transcript","ONLY.json":"Only"}')`,
	} {
		if _, err := store.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := openAnnotationStore(store.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if version, err := reopened.userVersion(); err != nil || version != 10 {
		t.Fatalf("schema=%d err=%v", version, err)
	}
	tx, err := reopened.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := annotationTablesWithColumn(tx, "opus_name")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := annotationTablesWithColumn(tx, "meeting_id")
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	if len(legacy) != 0 {
		t.Fatalf("tables still keyed by opus_name: %v", legacy)
	}
	for _, table := range tables {
		var stale int
		if err := reopened.db.QueryRow(`SELECT count(*) FROM "` + table + `" WHERE meeting_id LIKE '%.opus' OR meeting_id LIKE '%.json'`).Scan(&stale); err != nil || stale != 0 {
			t.Fatalf("%s: %d keys still file names (%v)", table, stale, err)
		}
	}
	var fks int
	if err := reopened.db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&fks); err != nil || fks != 0 {
		t.Fatalf("foreign key violations = %d %v", fks, err)
	}

	got, err := reopened.document(ctx, "MEETING1")
	if err != nil {
		t.Fatal(err)
	}
	if got.StateToken != latest.StateToken || got.Sync.State != "pending" || !sameAnnotationDocument(got.Annotations, latest.Annotations) {
		t.Fatalf("migration changed the pending head: %+v", got)
	}
	var revision int
	if err := reopened.db.QueryRow(`SELECT revision FROM meeting_annotations WHERE meeting_id='MEETING1'`).Scan(&revision); err != nil || revision == 7 {
		t.Fatalf("projection kept = revision %d %v, want the recording's", revision, err)
	}
	verdicts := map[string]string{}
	rows, err := reopened.db.Query(`SELECT meeting_id, tag_id FROM topic_verdict`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			t.Fatal(err)
		}
		verdicts[id] += tag
	}
	rows.Close()
	if want := map[string]string{"MEETING1": "from-recording", "ONLY": "from-transcript"}; !reflect.DeepEqual(verdicts, want) {
		t.Fatalf("verdicts = %v, want %v", verdicts, want)
	}
	if err := reopened.db.QueryRow(`SELECT revision FROM meeting_annotations WHERE meeting_id='ONLY'`).Scan(&revision); err != nil || revision != 5 {
		t.Fatalf("transcript-only marks = revision %d %v, want kept", revision, err)
	}
	var verdict string
	if err := reopened.db.QueryRow(`SELECT verdict FROM topic_verdict WHERE meeting_id='ONLY'`).Scan(&verdict); err != nil || verdict != "accepted" {
		t.Fatalf("colliding verdict = %q %v, want the recording's", verdict, err)
	}
	var targets, titles []byte
	if err := reopened.db.QueryRow(`SELECT targets,titles FROM annotation_tag_job WHERE caller='alice'`).Scan(&targets, &titles); err != nil {
		t.Fatal(err)
	}
	var gotTargets []string
	var gotTitles map[string]string
	if err := json.Unmarshal(targets, &gotTargets); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(titles, &gotTitles); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(gotTargets) != "[MEETING1 ONLY]" || !reflect.DeepEqual(gotTitles, map[string]string{"MEETING1": "Recording", "ONLY": "Only"}) {
		t.Fatalf("tag job = %v %v", gotTargets, gotTitles)
	}
}
