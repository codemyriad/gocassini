package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// movingArchive is the owner's meetings folder: files by name, each with a
// Nextcloud id a move keeps.
type movingArchive struct {
	mu    sync.Mutex
	files map[string]int64 // name -> file id
	moves []string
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
