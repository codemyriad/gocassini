package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// movingArchive is the owner's meetings folder: files by name, each with a
// Nextcloud id a move keeps.
type movingArchive struct {
	mu      sync.Mutex
	files   map[string]int64 // name -> file id
	moves   []string
	deleted []string
	// leafFailsAfterMove makes Nextcloud fail to answer for a single file
	// once something has moved: a slow or briefly refusing server.
	leafFailsAfterMove bool
}

func (a *movingArchive) server(t *testing.T) *httptest.Server {
	t.Helper()
	dir := "/remote.php/dav/files/" + ncRecordingsOwner + "/" + ncRecordingsRoot + "/meetings"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		p := r.URL.Path
		name := strings.TrimPrefix(p, dir+"/")
		switch {
		case r.Method == "PROPFIND" && strings.TrimSuffix(p, "/") == dir:
			var b strings.Builder
			b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
			b.WriteString(`<d:response><d:href>` + dir + `/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>1</oc:fileid><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`)
			for n, id := range a.files {
				fmt.Fprintf(&b, `<d:response><d:href>%s/%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>%d</oc:fileid><d:resourcetype/></d:prop></d:propstat></d:response>`, dir, (&url.URL{Path: n}).EscapedPath(), id)
			}
			b.WriteString(`</d:multistatus>`)
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(b.String()))
		case r.Method == "PROPFIND" && a.leafFailsAfterMove && len(a.moves) > 0:
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == "PROPFIND":
			id, ok := a.files[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:getcontentlength>10</d:getcontentlength><oc:fileid>%d</oc:fileid><d:getetag>"e"</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, p, id)
		case r.Method == "MOVE":
			dest, _ := url.Parse(r.Header.Get("Destination"))
			to := strings.TrimPrefix(dest.Path, dir+"/")
			id, ok := a.files[name]
			if _, taken := a.files[to]; !ok || taken || r.Header.Get("Overwrite") != "F" {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			delete(a.files, name)
			a.files[to] = id
			a.moves = append(a.moves, name+" -> "+to)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodDelete:
			delete(a.files, name)
			a.deleted = append(a.deleted, name)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet:
			if _, ok := a.files[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte("not a recording"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func renameFixture(t *testing.T, archive *movingArchive) (*Runtime, ExAppConfig, *http.Client, *bytes.Buffer) {
	t.Helper()
	t.Setenv("CASSINI_REPO_ROOT", filepath.Clean(filepath.Join("..", "..", "..")))
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	metadata, err := openMeetingMetadataStore(filepath.Join(t.TempDir(), "meetings.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { metadata.Close() })
	var logs bytes.Buffer
	rt := &Runtime{store: store, meetingMetadata: metadata, logger: log.New(&logs, "", 0)}
	srv := archive.server(t)
	cfg := testExAppConfig(srv.URL)
	cfg.lifecycle = store
	return rt, cfg, srv.Client(), &logs
}

func indexRenameMeeting(t *testing.T, rt *Runtime, fileID int64, id, title string) {
	t.Helper()
	entry := fmt.Sprintf(`{"id":%q,"title":%q,"createdAtUtc":"2026-11-02T09:00:00Z","audioPath":"./meetings/%s.opus"}`, id, title, id)
	if err := rt.meetingMetadata.Put(context.Background(), fileID, meetingRef{ID: id, Format: meetingFormatOpus}, json.RawMessage(entry)); err != nil {
		t.Fatal(err)
	}
}

// The pass at start renames this installation's <id>.opus files after their
// day and title, adopting each first; a file it did not publish or import,
// and one already readable, are left alone. Running it again moves nothing.
func TestTheRenamePassGivesOldFilesReadableNames(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{
		"01KWBR2JG1Q61ZD5FWYDAAVQ63.opus": 21, // published here
		"01KWCTHAGYBB70CJJSV90RYAWR.opus": 22, // imported here
		"FOREIGN.opus":                    23, // not this installation's
		"2026-11-01 Done (ABCDEF).opus":   24, // readable already
	}}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	seedJobRow(t, rt.store.db, seededJobRow{ID: "01KWBR2JG1Q61ZD5FWYDAAVQ63", Stage: "done", State: "succeeded", CreatedAt: "2026-11-02T09:00:00.000000000Z"})
	imported := queueTestJob("01KWCTHAGYBB70CJJSV90RYAWR", "bob")
	if err := rt.store.CreateImportJobs(ctx, []ImportJob{imported}); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.SetImportJobOutcome(ctx, imported.ID, imported.ID+".opus", 22, "2026-11-03T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	indexRenameMeeting(t, rt, 21, "01KWBR2JG1Q61ZD5FWYDAAVQ63", "Board: Q4 review")
	indexRenameMeeting(t, rt, 22, "01KWCTHAGYBB70CJJSV90RYAWR", "Imported call")
	indexRenameMeeting(t, rt, 23, "FOREIGN", "Not ours")

	failed, err := rt.renameLegacyFiles(ctx, cfg, client)
	if err != nil || failed != 0 {
		t.Fatalf("pass: failed=%d err=%v\n%s", failed, err, logs.String())
	}
	want := map[string]int64{
		"2026-11-02 Board Q4 review (AAVQ63).opus": 21,
		"2026-11-02 Imported call (0RYAWR).opus":   22,
		"FOREIGN.opus":                             23,
		"2026-11-01 Done (ABCDEF).opus":            24,
	}
	if fmt.Sprint(archive.files) != fmt.Sprint(want) {
		t.Fatalf("archive = %v\nwant %v", archive.files, want)
	}
	for id, name := range map[string]string{"01KWBR2JG1Q61ZD5FWYDAAVQ63": "2026-11-02 Board Q4 review (AAVQ63).opus", "01KWCTHAGYBB70CJJSV90RYAWR": "2026-11-02 Imported call (0RYAWR).opus"} {
		row, ok, err := rt.store.meetingLifecycle(ctx, id)
		if err != nil || !ok || row.Path != ncRecordingsRoot+"/meetings/"+name {
			t.Fatalf("%s: row = %+v, %v, %v", id, row, ok, err)
		}
	}
	moves := len(archive.moves)
	if failed, err := rt.renameLegacyFiles(ctx, cfg, client); err != nil || failed != 0 || len(archive.moves) != moves {
		t.Fatalf("second pass: failed=%d err=%v moves=%v", failed, err, archive.moves)
	}
}

// A meeting renamed in Cassini moves its file to the new name, keeping its
// Nextcloud id, once; another file under that name makes the id end longer.
func TestARenamedMeetingMovesItsFile(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{
		"2026-11-02 Standup (AAVQ63).opus": 21,
		"2026-11-02 Retro (AAVQ63).opus":   99, // someone else's, by chance
	}}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, "2026-11-02 Standup (AAVQ63).opus")
	indexRenameMeeting(t, rt, 21, "01KWBR2JG1Q61ZD5FWYDAAVQ63", "Standup")
	if moved, err := rt.renameToReadable(ctx, cfg, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); err != nil || moved {
		t.Fatalf("unchanged title: moved=%v err=%v", moved, err)
	}
	indexRenameMeeting(t, rt, 21, "01KWBR2JG1Q61ZD5FWYDAAVQ63", "Retro")
	if moved, err := rt.renameToReadable(ctx, cfg, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); err != nil || !moved {
		t.Fatalf("renamed: moved=%v err=%v\n%s", moved, err, logs.String())
	}
	if id := archive.files["2026-11-02 Retro (YDAAVQ63).opus"]; id != 21 {
		t.Fatalf("archive = %v", archive.files)
	}
	if row, _, _ := rt.store.meetingLifecycle(ctx, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); row.Path != ncRecordingsRoot+"/meetings/2026-11-02 Retro (YDAAVQ63).opus" {
		t.Fatalf("row path = %q", row.Path)
	}
}

// A file renamed in Files since Cassini last saw it is moved from where it
// is now; a readable name keeps its day when only the title changes, even
// when the meeting's dates say another day or none.
func TestARenameFollowsTheFileAndKeepsItsDay(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"my notes.opus": 21}}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, "2026-10-05 Standup (AAVQ63).opus")
	entry := `{"id":"01KWBR2JG1Q61ZD5FWYDAAVQ63","title":"Retro","audioPath":"./meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus"}`
	if err := rt.meetingMetadata.Put(ctx, 21, meetingRef{ID: "01KWBR2JG1Q61ZD5FWYDAAVQ63", Format: meetingFormatOpus}, json.RawMessage(entry)); err != nil {
		t.Fatal(err)
	}
	// "my notes.opus" has no day: the name takes today's.
	if moved, err := rt.renameToReadable(ctx, cfg, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); err != nil || !moved {
		t.Fatalf("moved=%v err=%v\n%s", moved, err, logs.String())
	}
	if len(archive.moves) != 1 || !strings.HasPrefix(archive.moves[0], "my notes.opus -> ") {
		t.Fatalf("moves = %v", archive.moves)
	}
	// Someone renames it in Files, keeping a day; a later title change keeps it.
	archive.files = map[string]int64{"2025-01-02 Retro (AAVQ63).opus": 21}
	if err := rt.store.moveMeetingLifecyclePath(ctx, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, rowPath(t, rt), ncRecordingsRoot+"/meetings/stale.opus"); err != nil {
		t.Fatal(err)
	}
	if moved, err := rt.renameToReadable(ctx, cfg, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); err != nil || moved {
		t.Fatalf("same title on its own day: moved=%v err=%v", moved, err)
	}
	if got := rowPath(t, rt); got != ncRecordingsRoot+"/meetings/2025-01-02 Retro (AAVQ63).opus" {
		t.Fatalf("row path = %q, want the file's real path", got)
	}
}

func rowPath(t *testing.T, rt *Runtime) string {
	t.Helper()
	row, ok, err := rt.store.meetingLifecycle(context.Background(), "01KWBR2JG1Q61ZD5FWYDAAVQ63")
	if err != nil || !ok {
		t.Fatalf("row: %v %v", ok, err)
	}
	return row.Path
}

// Once Nextcloud has taken a move, the ledger records it, even when
// Nextcloud then fails to confirm the file is there.
func TestAMoveIsRecordedEvenWhenItsCheckFails(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"2026-11-02 Standup (AAVQ63).opus": 21}, leafFailsAfterMove: true}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, "2026-11-02 Standup (AAVQ63).opus")
	indexRenameMeeting(t, rt, 21, "01KWBR2JG1Q61ZD5FWYDAAVQ63", "Retro")
	if moved, err := rt.renameToReadable(ctx, cfg, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); err != nil || !moved {
		t.Fatalf("moved=%v err=%v\n%s", moved, err, logs.String())
	}
	if got := rowPath(t, rt); got != ncRecordingsRoot+"/meetings/2026-11-02 Retro (AAVQ63).opus" {
		t.Fatalf("row path = %q", got)
	}
	if !strings.Contains(logs.String(), "WARNING: readable name") {
		t.Fatalf("the failed check is not logged:\n%s", logs.String())
	}
}

// A store the pass cannot read is a failure, retried, not a skipped file.
func TestTheRenamePassCountsUnreadableMetadataAsFailed(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"01KWBR2JG1Q61ZD5FWYDAAVQ63.opus": 21}}
	rt, cfg, client, _ := renameFixture(t, archive)
	ctx := context.Background()
	seedJobRow(t, rt.store.db, seededJobRow{ID: "01KWBR2JG1Q61ZD5FWYDAAVQ63", Stage: "done", State: "succeeded", CreatedAt: "2026-11-02T09:00:00.000000000Z"})
	indexRenameMeeting(t, rt, 21, "01KWBR2JG1Q61ZD5FWYDAAVQ63", "Standup")
	rt.meetingMetadata.Close()
	if failed, err := rt.renameLegacyFiles(ctx, cfg, client); err != nil || failed != 1 || len(archive.moves) != 0 {
		t.Fatalf("failed=%d err=%v moves=%v", failed, err, archive.moves)
	}
}

// A re-run sealed in the other format replaces the meeting's file: the
// ledger moves to the new one and the old file is deleted, so it is not
// left shared after retention retires the meeting. A meeting whose file was
// deleted in Files gets a new one the same way.
func TestADeliveryInTheOtherFormatReplacesTheMeetingsFile(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"2026-11-02 Standup (AAVQ63).opus": 21}}
	rt, cfg, client, _ := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, "2026-11-02 Standup (AAVQ63).opus")
	entry := json.RawMessage(`{"title":"Standup","createdAtUtc":"2026-11-02T09:00:00Z"}`)
	ref := meetingRef{ID: "01KWBR2JG1Q61ZD5FWYDAAVQ63", Format: meetingFormatJSON}
	ours := func(string, string) bool { return true }
	target, err := rt.meetingDeliveryTarget(ctx, cfg, client, entry, ref, ours)
	if err != nil || target.replaces == nil || target.replaces.FileID != 21 || target.remote != ncRecordingsRoot+"/meetings/2026-11-02 Standup (AAVQ63).json" {
		t.Fatalf("target = %+v, %v", target, err)
	}
	archive.files[path.Base(target.remote)] = 22 // the re-run's upload
	if err := rt.replaceMeetingFile(ctx, cfg, client, *target.replaces, ref, 22, target.remote); err != nil {
		t.Fatal(err)
	}
	row, _, _ := rt.store.meetingLifecycle(ctx, ref.ID)
	if row.FileID != 22 || row.Format != meetingFormatJSON || row.Path != target.remote {
		t.Fatalf("row = %+v, target %q", row, target.remote)
	}
	if fmt.Sprint(archive.deleted) != "[2026-11-02 Standup (AAVQ63).opus]" {
		t.Fatalf("deleted = %v", archive.deleted)
	}
	// Its file deleted in Files, the meeting gets a new one.
	delete(archive.files, path.Base(target.remote))
	target, err = rt.meetingDeliveryTarget(ctx, cfg, client, entry, ref, ours)
	if err != nil || target.replaces == nil || target.replaces.FileID != 22 {
		t.Fatalf("after deletion: target = %+v, %v", target, err)
	}
}

// A re-publish goes back over the meeting's file where it is now, renamed
// in Files or not: never a second copy at the old name.
func TestADeliveryFindsTheMeetingsRenamedFile(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"Board minutes.opus": 21}}
	rt, cfg, client, _ := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 21, "2026-11-02 Standup (AAVQ63).opus")
	ref := meetingRef{ID: "01KWBR2JG1Q61ZD5FWYDAAVQ63", Format: meetingFormatOpus}
	target, err := rt.meetingDeliveryTarget(ctx, cfg, client, json.RawMessage(`{}`), ref, nil)
	if err != nil || target.replaces != nil || target.remote != ncRecordingsRoot+"/meetings/Board minutes.opus" {
		t.Fatalf("target = %+v, %v", target, err)
	}
	if got := rowPath(t, rt); got != target.remote {
		t.Fatalf("row path = %q", got)
	}
}

// Writing marks or a title into a meeting's file looks for it where it is
// now: renamed in Files, it is found by its Nextcloud id and the ledger
// follows; found nowhere, the caller is told it is gone, never handed the
// recorded path, where another file may sit now.
func TestAFileWriteFindsTheFileRenamedInFiles(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"Marco test renamed in Files.opus": 1713}}
	rt, cfg, client, _ := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 1713, "2026-12-09 Hermes import test 560 (AAVQ63).opus")
	got, err := cfg.ownerMeetingFileNow(ctx, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63")
	if want := ncRecordingsRoot + "/meetings/Marco test renamed in Files.opus"; err != nil || got != want {
		t.Fatalf("path = %q, %v; want %q", got, err, want)
	}
	if rowPath(t, rt) != got {
		t.Fatalf("the ledger did not follow the file: %q", rowPath(t, rt))
	}
	archive.files = map[string]int64{}
	if got, err := cfg.ownerMeetingFileNow(ctx, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); !errors.Is(err, errMeetingFileGone) {
		t.Fatalf("gone: path = %q, %v; want errMeetingFileGone", got, err)
	}
}

// A meeting whose file was deleted, with another meeting's file since
// renamed to the name it had, is gone: the file at its path is not its file,
// and a write or a share must not reach it.
func TestAFileWriteNeverTakesAnotherFileAtTheMeetingsPath(t *testing.T) {
	archive := &movingArchive{files: map[string]int64{"2026-12-09 Standup (AAVQ63).opus": 9999}}
	rt, cfg, client, _ := renameFixture(t, archive)
	ctx := context.Background()
	adoptTestMeeting(t, rt.store, "01KWBR2JG1Q61ZD5FWYDAAVQ63", 1713, "2026-12-09 Standup (AAVQ63).opus")
	if got, err := cfg.ownerMeetingFileNow(ctx, client, "01KWBR2JG1Q61ZD5FWYDAAVQ63"); !errors.Is(err, errMeetingFileGone) {
		t.Fatalf("path = %q, %v; want errMeetingFileGone", got, err)
	}
	if got := rowPath(t, rt); got != ncRecordingsRoot+"/meetings/2026-12-09 Standup (AAVQ63).opus" {
		t.Fatalf("row path = %q", got)
	}
}

// A meeting with a file in each format (0.4 never removed the other one when
// a meeting was built again) is left alone, both files and no ledger row,
// rather than adopting whichever file the listing gives first: the other would
// never be retired. Once the ledger names its file, that file is renamed.
func TestTheRenamePassLeavesAMeetingWithAFileInEachFormat(t *testing.T) {
	const id = "01KWBR2JG1Q61ZD5FWYDAAVQ63"
	archive := &movingArchive{files: map[string]int64{id + ".opus": 31, id + ".json": 32}}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	seedJobRow(t, rt.store.db, seededJobRow{ID: id, Stage: "done", State: "succeeded", CreatedAt: "2026-11-02T09:00:00.000000000Z"})
	indexRenameMeeting(t, rt, 31, id, "Board review")
	indexRenameMeeting(t, rt, 32, id, "Board review")

	for range 5 { // map order varies between runs
		if failed, err := rt.renameLegacyFiles(ctx, cfg, client); err != nil || failed != 0 {
			t.Fatalf("pass: failed=%d err=%v\n%s", failed, err, logs.String())
		}
		if len(archive.moves) != 0 {
			t.Fatalf("moved %v; want both files left unchanged", archive.moves)
		}
		if _, ok, err := rt.store.meetingLifecycleByID(ctx, id); err != nil || ok {
			t.Fatalf("ledger row adopted (%v, %v); want none", ok, err)
		}
	}
	if !strings.Contains(logs.String(), "a file in each format") {
		t.Fatalf("log does not say why:\n%s", logs.String())
	}

	m := meetingLifecycle{Name: id, Format: meetingFormatOpus, FileID: 31, Path: ncRecordingsRoot + "/meetings/" + id + ".opus", State: "active", CreatedAtUTC: "2026-11-02T09:00:00Z"}
	if err := setMeetingRetentionAge(&m); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
		t.Fatal(err)
	}
	if failed, err := rt.renameLegacyFiles(ctx, cfg, client); err != nil || failed != 0 {
		t.Fatalf("tracked pass: failed=%d err=%v\n%s", failed, err, logs.String())
	}
	if len(archive.moves) != 1 || !strings.HasPrefix(archive.moves[0], id+".opus -> ") {
		t.Fatalf("moves = %v; want only the tracked .opus renamed", archive.moves)
	}
}

// An old catalog entry with none of the meeting's dates does not age the
// meeting from the upgrade day for good: its ledger row is adopted with an
// age retention does not trust, so retention reads the dates from the file
// first. An entry with a date ages it as before.
func TestTheRenamePassLeavesTheAgeOfADatelessMeetingToRetention(t *testing.T) {
	const dateless, dated = "01KWBR2JG1Q61ZD5FWYDAAVQ63", "01KWCTHAGYBB70CJJSV90RYAWR"
	archive := &movingArchive{files: map[string]int64{dateless + ".opus": 41, dated + ".opus": 42}}
	rt, cfg, client, logs := renameFixture(t, archive)
	ctx := context.Background()
	for _, id := range []string{dateless, dated} {
		seedJobRow(t, rt.store.db, seededJobRow{ID: id, Stage: "done", State: "succeeded", CreatedAt: "2026-11-02T09:00:00.000000000Z"})
	}
	entry := fmt.Sprintf(`{"id":%q,"title":"Old call","audioPath":"./meetings/%s.opus"}`, dateless, dateless)
	if err := rt.meetingMetadata.Put(ctx, 41, meetingRef{ID: dateless, Format: meetingFormatOpus}, json.RawMessage(entry)); err != nil {
		t.Fatal(err)
	}
	entry = fmt.Sprintf(`{"id":%q,"title":"Dated call","recordedAtUtc":"2025-03-04T10:00:00Z","audioPath":"./meetings/%s.opus"}`, dated, dated)
	if err := rt.meetingMetadata.Put(ctx, 42, meetingRef{ID: dated, Format: meetingFormatOpus}, json.RawMessage(entry)); err != nil {
		t.Fatal(err)
	}

	if failed, err := rt.renameLegacyFiles(ctx, cfg, client); err != nil || failed != 0 {
		t.Fatalf("pass: failed=%d err=%v\n%s", failed, err, logs.String())
	}
	row, ok, err := rt.store.meetingLifecycleByID(ctx, dateless)
	if err != nil || !ok || row.AnchorSource != anchorSourceLegacyRename || meetingAgeSourceFrozen(row.AnchorSource) || row.FileID != 41 {
		t.Fatalf("dateless row = %+v, %v, %v; want an unfrozen %s age", row, ok, err, anchorSourceLegacyRename)
	}
	if effect := evaluateRemoteRetention(row, nextcloudRetentionSettings{}, time.Now()); effect.Age != nil {
		t.Fatalf("retention ages the dateless meeting: %+v", effect)
	}
	row, ok, err = rt.store.meetingLifecycleByID(ctx, dated)
	if err != nil || !ok || row.AnchorSource != ageSourceRecordedAtUTC || !strings.HasPrefix(row.Anchor, "2025-03-04") {
		t.Fatalf("dated row = %+v, %v, %v; want aged from its recording", row, ok, err)
	}
	if len(archive.moves) != 2 {
		t.Fatalf("moves = %v; want both renamed", archive.moves)
	}
}
