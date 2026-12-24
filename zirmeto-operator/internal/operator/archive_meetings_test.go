package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func adoptTestMeeting(t *testing.T, store *Store, id string, fileID int64, name string) {
	t.Helper()
	m := meetingLifecycle{Name: id, Format: meetingFormatOpus, FileID: fileID, Path: ncRecordingsRoot + "/meetings/" + name, State: "active", CreatedAtUTC: "2026-12-01T10:00:00Z"}
	if err := setMeetingRetentionAge(&m); err != nil {
		t.Fatal(err)
	}
	if err := store.adoptMeetingLifecycle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

// Which meeting an archive file holds is decided by its Nextcloud id, then a
// name from before readable names, then its tags. Its readable name is never
// read as an id, and a file nothing names is left out.
func TestArchiveFilesAreNamedByIDNotName(t *testing.T) {
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	archiveTagReads.Range(func(key, _ any) bool { archiveTagReads.Delete(key); return true })
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	adoptTestMeeting(t, store, "LEDGER", 10, "2026-12-01 Standup (LEDG).opus")
	seedJobRow(t, store.db, seededJobRow{ID: "RECORDED", Stage: "publish", State: "done", CreatedAt: "2026-12-01T10:00:00.000000000Z"})
	imported := queueTestJob("IMPORTED", "bob")
	imported.State, imported.ContentID, imported.DeliveredName = importStateDone, contentID('b'), "IMPORTED.opus"
	if err := store.CreateImportJobs(ctx, []ImportJob{imported}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE import_jobs SET state=?, content_id=?, delivered_name=? WHERE id=?`, importStateDone, contentID('b'), "IMPORTED.opus", "IMPORTED"); err != nil {
		t.Fatal(err)
	}

	head := []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	recording := func(comments ...string) []byte {
		return oggStream(1, 255, head, opusTagsPacket(comments...), bytes.Repeat([]byte{1}, 100))
	}
	files := map[string][]byte{
		"2026-12-02 Retro (RECO).opus":  recording("CASSINI_JOB_ID=RECORDED", "CASSINI_MEETING_ID="+contentID('a')),
		"2026-12-03 Import (IMPO).opus": recording("CASSINI_JOB_ID=SOMEONE-ELSES-JOB", "CASSINI_MEETING_ID="+contentID('b')),
		"2026-12-04 Stray (STRA).opus":  recording("CASSINI_JOB_ID=UNKNOWN", "CASSINI_MEETING_ID="+contentID('c')),
	}
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[path.Base(r.URL.Path)]
		if r.Method != http.MethodGet || !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gets.Add(1)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	cfg := testExAppConfig(srv.URL)
	cfg.lifecycle = store

	names := map[int64]string{
		10: "2026-12-01 Standup (LEDG) renamed.opus", // the ledger knows it; renamed in Files
		11: "LEGACY.opus",                            // from before readable names
		12: "2026-12-02 Retro (RECO).opus",           // a recording: its job id
		13: "2026-12-03 Import (IMPO).opus",          // an import: its content id
		14: "2026-12-04 Stray (STRA).opus",           // names nothing Cassini knows
		15: "notes.txt",
	}
	want := map[int64]meetingRef{
		10: {ID: "LEDGER", Format: meetingFormatOpus},
		11: {ID: "LEGACY", Format: meetingFormatOpus},
		12: {ID: "RECORDED", Format: meetingFormatOpus},
		13: {ID: "IMPORTED", Format: meetingFormatOpus},
	}
	got := cfg.archiveMeetingRefs(ctx, srv.Client(), names)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v\nwant %+v", got, want)
	}
	if row, _, _ := store.meetingLifecycle(ctx, "LEDGER"); row.Path != ncRecordingsRoot+"/meetings/"+names[10] {
		t.Fatalf("the ledger did not follow the renamed file: %q", row.Path)
	}
	// Tags are read once per file: a second pass reads nothing.
	before := gets.Load()
	if again := cfg.archiveMeetingRefs(ctx, srv.Client(), names); !reflect.DeepEqual(again, want) || gets.Load() != before {
		t.Fatalf("second pass: refs = %+v, %d more reads", again, gets.Load()-before)
	}
}

// A readable name is never taken for a meeting id, not even a pending share's.
func TestAPendingShareIsNamedByItsFileID(t *testing.T) {
	share := ncShare{ID: 7, UIDFileOwner: ncRecordingsOwner, ItemType: "file", FileSource: 42, Path: "/2026-12-01 Standup (01ABCD).opus"}
	if id, ok := pendingRecordingJobID(share, nil); ok {
		t.Fatalf("a readable name was read as meeting %q", id)
	}
	if id, ok := pendingRecordingJobID(share, map[int64]string{42: "01ABCDEFGH"}); !ok || id != "01ABCDEFGH" {
		t.Fatalf("by file id: %q, %v", id, ok)
	}
	share.Path = "/01ABCDEFGH.opus"
	if id, ok := pendingRecordingJobID(share, nil); !ok || id != "01ABCDEFGH" {
		t.Fatalf("a name from before readable names: %q, %v", id, ok)
	}
}

// A meeting the ledger does not know yet is found by the Nextcloud id the
// metadata index has for it, under the name the last listing gave that file.
func TestOwnerMeetingFileFollowsTheFileID(t *testing.T) {
	ctx := context.Background()
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	if err := metadata.Put(ctx, 77, meetingRef{ID: "JOBX", Format: meetingFormatOpus}, json.RawMessage(`{"id":"JOBX","title":"Standup","audioPath":"./meetings/JOBX.opus"}`)); err != nil {
		t.Fatal(err)
	}
	cfg := ExAppConfig{meetingMetadata: metadata, sharePaths: &recordingSharePathCache{
		ownerNames:   map[int64]string{77: "2026-12-01 Standup (JOBX).opus"},
		ownerExpires: time.Now().Add(time.Minute),
	}}
	if got, err := cfg.ownerMeetingFile(ctx, "JOBX"); err != nil || got != ncRecordingsRoot+"/meetings/2026-12-01 Standup (JOBX).opus" {
		t.Fatalf("path = %q, %v", got, err)
	}
	// With the listing stale, the file from before readable names is assumed.
	cfg.sharePaths.ownerExpires = time.Now().Add(-time.Minute)
	if got, err := cfg.ownerMeetingFile(ctx, "JOBX"); err != nil || got != ncRecordingsRoot+"/meetings/JOBX.opus" {
		t.Fatalf("stale listing: path = %q, %v", got, err)
	}
}

// A published recording records its file at once, with its age from the
// meeting's own dates, or from now; one already recorded is left as it is.
func TestPublishingAdoptsTheMeetingsFile(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var logs bytes.Buffer
	rt := &Runtime{store: store, logger: log.New(&logs, "", 0)}
	ctx := context.Background()
	meeting := meetingRef{ID: "JOB1", Format: meetingFormatOpus}
	rt.adoptPublishedMeeting(ctx, meeting, 5, ncRecordingsRoot+"/meetings/JOB1.opus", json.RawMessage(`{"id":"JOB1","createdAtUtc":"2026-12-01T10:00:00Z"}`))
	row, ok, err := store.meetingLifecycle(ctx, "JOB1")
	if err != nil || !ok || row.FileID != 5 || row.Path != ncRecordingsRoot+"/meetings/JOB1.opus" || row.State != "active" {
		t.Fatalf("row = %+v, %v, %v", row, ok, err)
	}
	rt.adoptPublishedMeeting(ctx, meeting, 6, ncRecordingsRoot+"/meetings/other.opus", json.RawMessage(`{"createdAtUtc":"2026-12-02T10:00:00Z"}`))
	if row, _, _ := store.meetingLifecycle(ctx, "JOB1"); row.FileID != 5 {
		t.Fatalf("a republish replaced the row: %+v", row)
	}
	rt.adoptPublishedMeeting(ctx, meetingRef{ID: "JOB2", Format: meetingFormatOpus}, 7, ncRecordingsRoot+"/meetings/JOB2.opus", json.RawMessage(`{"id":"JOB2"}`))
	if row, ok, _ := store.meetingLifecycle(ctx, "JOB2"); !ok || row.FileID != 7 || row.CreatedAtUTC == "" {
		t.Fatalf("a meeting without dates: row = %+v, %v; want one aged from now", row, ok)
	}
	if logs.Len() != 0 {
		t.Fatalf("logged: %s", logs.String())
	}
}

// Nextcloud refusing to hand over a file says nothing about the file: it is
// read again next time, not taken as "no meeting" for an hour. A file whose
// tags name no meeting is remembered.
func TestARefusedTagReadIsNotRemembered(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var refuse atomic.Bool
	refuse.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("not a recording"))
	}))
	defer srv.Close()
	cfg := testExAppConfig(srv.URL)
	cfg.lifecycle = store
	const fileID = int64(9101)
	defer archiveTagReads.Delete(fileID)
	if _, ok := cfg.meetingFromTags(context.Background(), srv.Client(), fileID, "2026-12-01 Standup (ABCDEF).opus", meetingFormatOpus); ok {
		t.Fatal("a refused read named a meeting")
	}
	if _, cached := archiveTagReads.Load(fileID); cached {
		t.Fatal("a refused read was remembered")
	}
	refuse.Store(false)
	cfg.meetingFromTags(context.Background(), srv.Client(), fileID, "2026-12-01 Standup (ABCDEF).opus", meetingFormatOpus)
	if _, cached := archiveTagReads.Load(fileID); !cached {
		t.Fatal("a file that names no meeting was not remembered")
	}
}
