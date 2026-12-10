package operator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestMeetingLifecycleSurvivesReopenAndConflicts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.sqlite")
	s, err := OpenStore(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m := meetingLifecycle{Name: "meeting", Format: meetingFormatOpus, FileID: 42, Path: ncRecordingsRoot + "/meetings/meeting.opus", State: "active", Anchor: "2026-01-01T00:00:00Z", AnchorSource: "recording-completed"}
	if err = s.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err = s.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	m.Anchor = "2026-02-01T00:00:00Z"
	if err = s.adoptMeetingLifecycle(ctx, m); err == nil {
		t.Fatal("age reset accepted")
	}
	m.Anchor = "2026-01-01T00:00:00Z"
	m.FileID = 43
	if err = s.adoptMeetingLifecycle(ctx, m); err == nil {
		t.Fatal("identity replacement accepted")
	}
	s.Close()
	s, err = OpenStore(file)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := ExAppConfig{lifecycle: s}
	rel, err := cfg.ownerMeetingFile(ctx, m.Name)
	if err != nil || rel != m.Path {
		t.Fatalf("locator: %q %v", rel, err)
	}
	if _, err = s.db.Exec(`UPDATE meeting_lifecycle SET state='retiring' WHERE name=?`, m.Name); err != nil {
		t.Fatal(err)
	}
	if _, err = cfg.ownerMeetingFile(ctx, m.Name); !errors.Is(err, errMeetingRetired) {
		t.Fatal("retirement did not deny access", err)
	}
}

func TestRetiredProjectionCannotBeRebuilt(t *testing.T) {
	rt, close := newBareSealRuntime(t)
	defer close()
	ctx := context.Background()
	m := meetingLifecycle{Name: "m", Format: meetingFormatOpus, FileID: 42, Path: ncRecordingsRoot + "/meetings/m.opus", State: "active", Anchor: "2026-01-01T00:00:00Z", AnchorSource: "recording-completed"}
	if err := rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "metadata.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	metadata.lifecycle = rt.store
	search, err := openSearchStore(filepath.Join(t.TempDir(), "search.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer search.Close()
	search.lifecycle = rt.store
	if _, err = rt.store.db.Exec(`UPDATE meeting_lifecycle SET state='retired' WHERE name=?`, m.Name); err != nil {
		t.Fatal(err)
	}
	if err = metadata.Put(ctx, m.FileID, meetingRef{ID: m.Name, Format: m.Format}, []byte(`{"id":"m","title":"expired title","audioPath":"meetings/m.opus"}`)); !errors.Is(err, errMeetingRetired) {
		t.Fatal("metadata resurrection", err)
	}
	if err = search.ReplaceMeeting(ctx, meetingRef{ID: m.Name, Format: m.Format}.ID, "digest", searchRowSourceWords, []searchRow{{Text: "expired words"}}); !errors.Is(err, errMeetingRetired) {
		t.Fatal("search resurrection", err)
	}
	var count int
	if err = search.db.QueryRow(`SELECT COUNT(*) FROM segment_ref`).Scan(&count); err != nil || count != 0 {
		t.Fatal("expired text returned to index", err)
	}
}

func TestMeetingLifecycleTimestampSchemaUpgrade(t *testing.T) {
	rt, close := newBareSealRuntime(t)
	defer close()
	// Simulate the previous schema with an existing retirement tombstone.
	if _, err := rt.store.db.Exec(`ALTER TABLE meeting_lifecycle DROP COLUMN created_at_utc;
 ALTER TABLE meeting_lifecycle DROP COLUMN recorded_at_local;
 INSERT INTO meeting_lifecycle(name,file_id,document_path,state,age_anchor,anchor_source)
 VALUES('m',42,'Cassini/meetings/m.opus','retired','2020-01-01T00:00:00Z','recording-completed');`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := rt.store.ensureMeetingLifecycleSchema(); err != nil {
			t.Fatal(err)
		}
	}
	m, ok, err := rt.store.meetingLifecycle(context.Background(), "m")
	if err != nil || !ok || m.State != "retired" || m.Anchor != "2020-01-01T00:00:00Z" || m.CreatedAtUTC != "" || m.RecordedAtLocal != "" {
		t.Fatal(m, ok, err)
	}
}

// Without a ledger row, the format the archive listing gave names the file,
// even in a process with no metadata index (the backfill commands): a
// transcript-only meeting is fetched as .json, not guessed as .opus. The
// ledger, when it has the meeting, still wins.
func TestOwnerMeetingFileUsesTheListedFormat(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(filepath.Join(t.TempDir(), "jobs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := ExAppConfig{lifecycle: s}
	transcript := meetingRef{ID: "T", Format: meetingFormatJSON}
	if rel, err := cfg.ownerMeetingFileAs(ctx, transcript); err != nil || rel != ncRecordingsRoot+"/meetings/T.json" {
		t.Fatalf("listed transcript = %q %v", rel, err)
	}
	if rel, err := cfg.ownerMeetingFile(ctx, "T"); err != nil || rel != ncRecordingsRoot+"/meetings/T.opus" {
		t.Fatalf("unlisted meeting = %q %v, want the .opus default", rel, err)
	}
	m := meetingLifecycle{Name: "T", Format: meetingFormatJSON, FileID: 7, Path: ncRecordingsRoot + "/meetings/Renamed.json", State: "active", Anchor: "2026-01-01T00:00:00Z", AnchorSource: "recording-completed"}
	if err := s.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	if rel, err := cfg.ownerMeetingFileAs(ctx, transcript); err != nil || rel != m.Path {
		t.Fatalf("ledger path = %q %v", rel, err)
	}
}
