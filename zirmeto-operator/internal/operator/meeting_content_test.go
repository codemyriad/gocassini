package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func contentID(c byte) string { return "mtg_" + strings.Repeat(string(c), 64) }

// The table names, for each recording, the live meetings holding it: a
// deleted or expired meeting no longer counts, and an archive that already
// holds one recording twice is recorded as it is and reported.
func TestMeetingContentFindsLiveHolders(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	a, b := contentID('a'), contentID('b')
	for id, content := range map[string]string{"JOB1": a, "JOB2": a, "JOB3": b} {
		if err := store.recordMeetingContent(ctx, id, content); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO meeting_lifecycle(name,file_id,document_path,state,age_anchor,anchor_source) VALUES('JOB2',2,'p2','retired','x','y')`); err != nil {
		t.Fatal(err)
	}
	held, err := store.meetingsWithContent(ctx, a)
	if err != nil || !reflect.DeepEqual(held, []string{"JOB1"}) {
		t.Fatalf("holders of a = %v, %v; want only the live JOB1", held, err)
	}
	if dups, err := store.duplicatedContent(ctx); err != nil || len(dups) != 0 {
		t.Fatalf("duplicates = %v, %v; want none while the twin is retired", dups, err)
	}
	if err := store.recordMeetingContent(ctx, "JOB4", a); err != nil {
		t.Fatalf("a second live holder was refused: %v", err)
	}
	if dups, err := store.duplicatedContent(ctx); err != nil || !reflect.DeepEqual(dups, map[string][]string{a: {"JOB1", "JOB4"}}) {
		t.Fatalf("duplicates = %v, %v; want a held by JOB1 and JOB4", dups, err)
	}
	// A meeting holds one recording: recording another replaces it.
	if err := store.recordMeetingContent(ctx, "JOB1", b); err != nil {
		t.Fatal(err)
	}
	if held, _ := store.meetingsWithContent(ctx, b); !reflect.DeepEqual(held, []string{"JOB1", "JOB3"}) {
		t.Fatalf("holders of b = %v; want JOB1 and JOB3", held)
	}
	if err := store.forgetMeetingContent(ctx, "JOB3"); err != nil {
		t.Fatal(err)
	}
	if held, _ := store.meetingsWithContent(ctx, b); !reflect.DeepEqual(held, []string{"JOB1"}) {
		t.Fatalf("holders of b after forgetting JOB3 = %v", held)
	}
	known, err := store.meetingsWithKnownContent(ctx)
	if err != nil || !reflect.DeepEqual(known, map[string]bool{"JOB1": true, "JOB2": true, "JOB4": true}) {
		t.Fatalf("known = %v, %v", known, err)
	}
	if err := store.recordMeetingContent(ctx, "JOB5", "mtg_short"); err == nil {
		t.Fatal("a malformed content id was recorded")
	}
	if err := store.recordMeetingContent(ctx, "JOB5.opus", a); err == nil {
		t.Fatal("a file name was recorded as a meeting id")
	}
}

// duplicateFixture is an archive where JOB1 (readable by alice) holds
// recording a and JOB2 (not readable by her) holds recording b.
func duplicateFixture(t *testing.T) (*Store, ExAppConfig, *http.Client) {
	t.Helper()
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := store.recordMeetingContent(ctx, "JOB1", contentID('a')); err != nil {
		t.Fatal(err)
	}
	if err := store.recordMeetingContent(ctx, "JOB2", contentID('b')); err != nil {
		t.Fatal(err)
	}
	srv := searchUpstream{catalog: searchTestCatalog, visible: []string{"JOB1"}}.server(t)
	t.Cleanup(srv.Close)
	return store, searchTestConfig(srv.URL), srv.Client()
}

// An import of a recording the archive holds is refused. The importer who can
// read the meeting is pointed at it; one who cannot learns nothing of it.
// Their own meeting is not a duplicate of itself, so a re-run passes.
func TestAnImportOfAHeldRecordingIsRefused(t *testing.T) {
	store, cfg, client := duplicateFixture(t)
	sink := &nextcloudFilesPublishSink{cfg: cfg, client: client, rt: &Runtime{store: store}}
	ctx := context.Background()
	req := meetingImportRequest{ImportID: "NEWIMPORT", CreatedBy: "alice", LocalPath: "x"}

	for _, tc := range []struct {
		content     string
		wantMeeting string
		wantVisible bool
		wantCode    string
	}{
		{contentID('a'), "JOB1", true, importFailDuplicate},
		{contentID('b'), "JOB2", false, importFailDuplicateHidden},
	} {
		_, err := sink.refuseDuplicateImport(ctx, req, tc.content)
		var dup *duplicateImportError
		if !errors.As(err, &dup) || dup.MeetingID != tc.wantMeeting || dup.Visible != tc.wantVisible {
			t.Fatalf("%s: err = %v; want a duplicate of %s (visible %t)", tc.content, err, tc.wantMeeting, tc.wantVisible)
		}
		if code := importFailureCode(err.Error()); code != tc.wantCode {
			t.Fatalf("%s: code = %q; want %q", tc.content, code, tc.wantCode)
		}
		if got := asDuplicateImport(err); got == nil || got.ContentID != tc.content {
			t.Fatalf("asDuplicateImport = %+v; want content %s", got, tc.content)
		}
		// The refusal released the content lock.
		release, err := importContentLocks.acquire(ctx, tc.content)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}

	// A new recording passes, and holds its lock until released.
	release, err := sink.refuseDuplicateImport(ctx, req, contentID('c'))
	if err != nil {
		t.Fatalf("a new recording was refused: %v", err)
	}
	held, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := importContentLocks.acquire(held, contentID('c')); err == nil {
		t.Fatal("a second import of the same recording got past the held lock")
	}
	release()

	// A re-run of the import that delivered JOB1 is not its own duplicate.
	release, err = sink.refuseDuplicateImport(ctx, meetingImportRequest{ImportID: "JOB1", CreatedBy: "alice"}, contentID('a'))
	if err != nil {
		t.Fatalf("a re-run was refused as its own duplicate: %v", err)
	}
	release()
	// No content id (a file whose digest could not be read): no check.
	if release, err := sink.refuseDuplicateImport(ctx, req, ""); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
}

// A failed duplicate lists the content id the Import sheet opens the meeting
// by, and never the meeting's own id.
func TestAFailedDuplicateListsItsContentID(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, tc := range []struct {
		id      string
		dup     *duplicateImportError
		code    string
		content string
	}{
		{"DUPSEEN", &duplicateImportError{MeetingID: "JOB1", ContentID: contentID('a'), Visible: true}, importFailDuplicate, contentID('a')},
		{"DUPHIDDEN", &duplicateImportError{MeetingID: "JOB1", ContentID: contentID('a')}, importFailDuplicateHidden, contentID('a')},
	} {
		if err := store.CreateImportJobs(ctx, []ImportJob{queueTestJob(tc.id, "alice")}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetImportJobDuplicate(ctx, tc.id, tc.dup); err != nil {
			t.Fatal(err)
		}
		if err := store.SetImportJobState(ctx, tc.id, importStateFailed, "", tc.dup.Error()); err != nil {
			t.Fatal(err)
		}
		job, ok, err := store.ImportJob(ctx, tc.id)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if job.ErrorCode != tc.code || job.ContentID != tc.content || job.duplicateOf != "JOB1" {
			t.Fatalf("%s: code %q content %q duplicateOf %q", tc.id, job.ErrorCode, job.ContentID, job.duplicateOf)
		}
		encoded, _ := json.Marshal(job)
		if strings.Contains(string(encoded), "JOB1") {
			t.Fatalf("%s: the listing names the meeting it duplicates: %s", tc.id, encoded)
		}
		// Any later failure clears the meeting.
		if err := store.SetImportJobDuplicate(ctx, tc.id, nil); err != nil {
			t.Fatal(err)
		}
		if job, _, _ := store.ImportJob(ctx, tc.id); job.duplicateOf != "" {
			t.Fatalf("%s: duplicateOf kept after another failure", tc.id)
		}
	}
}

// The Import sheet asks before uploading which picked files the archive
// holds: a readable meeting comes back by id, another only as held.
func TestImportDuplicatesEndpoint(t *testing.T) {
	store, cfg, client := duplicateFixture(t)
	s := importHandlerService(t)
	s.rt.store, s.exapp, s.client = store, cfg, client

	body := `{"contentIds":["` + strings.ToUpper(contentID('b')[:4]) + contentID('b')[4:] + `","` + contentID('a') + `","` + contentID('c') + `","` + contentID('a') + `"]}`
	w := importDo(t, s, http.MethodPost, importsURLPath+"/duplicates", "alice", body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Duplicates []importDuplicate `json:"duplicates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []importDuplicate{
		{ContentID: contentID('a'), Visible: true},
		{ContentID: contentID('b')},
	}
	if !reflect.DeepEqual(got.Duplicates, want) {
		t.Fatalf("duplicates = %+v; want %+v", got.Duplicates, want)
	}
	if strings.Contains(w.Body.String(), "JOB") {
		t.Fatalf("the answer names a meeting alice cannot read: %s", w.Body.String())
	}

	for _, tc := range []struct {
		method, body string
		want         int
	}{
		{http.MethodGet, "", http.StatusMethodNotAllowed},
		{http.MethodPost, `{"contentIds":["JOB1"]}`, http.StatusBadRequest},
		{http.MethodPost, `not json`, http.StatusBadRequest},
		{http.MethodPost, `{"contentIds":[` + strings.TrimSuffix(strings.Repeat(`"`+contentID('a')+`",`, importBatchLimit+1), ",") + `]}`, http.StatusBadRequest},
	} {
		if w := importDo(t, s, tc.method, importsURLPath+"/duplicates", "alice", tc.body); w.Code != tc.want {
			t.Fatalf("%s %q: status = %d; want %d", tc.method, tc.body, w.Code, tc.want)
		}
	}
	if w := importDo(t, s, http.MethodPost, importsURLPath+"/duplicates", "", body); w.Code == http.StatusOK {
		t.Fatal("an anonymous caller was answered")
	}
}

// The startup backfill reads the content id of every listed meeting that has
// none: recordings from their tags, a transcript-only meeting from its
// document. It leaves recorded meetings unread, counts a file without the tag
// as unreadable, and reports a recording the archive holds twice. Nextcloud
// refusing the app after an upgrade (401) is retried: the listing, then one
// file; a file without the tag is not a reason to try again.
func TestBackfillRecordsTheArchivesContentIDs(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.recordMeetingContent(ctx, "KNOWN", contentID('f')); err != nil {
		t.Fatal(err)
	}
	head := []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	recording := func(comments ...string) string {
		return string(oggStream(1, 255, head, opusTagsPacket(comments...), bytes.Repeat([]byte{1}, 100)))
	}
	files := map[string]string{
		"JOB1.opus":  recording("CASSINI_MEETING_ID=" + contentID('a')),
		"JOB2.json":  `{"kind":"cassini-transcription","tags":{"CASSINI_MEETING_ID":"` + contentID('b') + `"}}`,
		"JOB3.opus":  recording("TITLE=before tags"),
		"JOB4.opus":  recording("CASSINI_MEETING_ID=" + contentID('a')),
		"KNOWN.opus": "never read",
	}
	var reads sync.Map
	var listingRefused, fileRefused atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir := "/remote.php/dav/files/" + ncRecordingsOwner + "/" + ncRecordingsRoot + "/meetings"
		switch {
		case r.Method == "PROPFIND" && !listingRefused.Swap(true):
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/JOB2.json") && !fileRefused.Swap(true):
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == "PROPFIND" && strings.TrimSuffix(r.URL.Path, "/") == dir:
			var b strings.Builder
			b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
			b.WriteString(`<d:response><d:href>` + dir + `/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>1</oc:fileid><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`)
			id := 10
			for name := range files {
				id++
				fmt.Fprintf(&b, `<d:response><d:href>%s/%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>%d</oc:fileid><d:resourcetype/></d:prop></d:propstat></d:response>`, dir, name, id)
			}
			b.WriteString(`</d:multistatus>`)
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, b.String())
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, dir+"/"):
			name := path.Base(r.URL.Path)
			reads.Store(name, true)
			body, ok := files[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	var logs bytes.Buffer
	var waits int
	rt := &Runtime{store: store, logger: log.New(&logs, "", 0),
		meetingContentWait: func(context.Context, time.Duration) bool { waits++; return true }}
	rt.backfillMeetingContentUntilRead(ctx, testExAppConfig(srv.URL), srv.Client(), []time.Duration{time.Second, time.Second, time.Second})
	if waits != 2 {
		t.Fatalf("backfill waited %d times, want 2 (refused listing, refused file):\n%s", waits, logs.String())
	}
	for id, want := range map[string]string{"JOB1": contentID('a'), "JOB2": contentID('b'), "JOB4": contentID('a')} {
		held, err := store.meetingsWithContent(ctx, want)
		if err != nil || !slices.Contains(held, id) {
			t.Fatalf("%s: holders of %s = %v, %v", id, want, held, err)
		}
	}
	if known, _ := store.meetingsWithKnownContent(ctx); known["JOB3"] {
		t.Fatal("a file without the tag was recorded")
	}
	if _, read := reads.Load("KNOWN.opus"); read {
		t.Fatal("a meeting with a recorded content id was read again")
	}
	for _, want := range []string{"recorded=2 unreadable=1 failed=1", "recorded=1 unreadable=1 failed=0", "JOB3", "one recording in 2 meetings", "JOB1, JOB4"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, logs.String())
		}
	}
}

// An import cancelled or failed after it delivered its meeting leaves that
// meeting shared with nobody. The import duplicate check and access requests
// do not count it, so the recording can be imported again; which meeting the
// file belongs to still does. A retry counts it again.
func TestImportHoldersSkipAbandonedImports(t *testing.T) {
	store, err := openTestStore(t, filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	a := contentID('a')
	if err := store.CreateImportJobs(ctx, []ImportJob{queueTestJob("IMPCANCEL", "alice"), queueTestJob("IMPFAIL", "alice"), queueTestJob("IMPDONE", "bob")}); err != nil {
		t.Fatal(err)
	}
	for id, state := range map[string]string{"IMPFAIL": importStateFailed, "IMPDONE": importStateDone} {
		if err := store.SetImportJobState(ctx, id, state, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CancelImportJob(ctx, "IMPCANCEL"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"IMPCANCEL", "IMPFAIL"} {
		if err := store.recordMeetingContent(ctx, id, a); err != nil {
			t.Fatal(err)
		}
	}
	if held, err := store.importHoldersOfContent(ctx, a); err != nil || len(held) != 0 {
		t.Fatalf("import holders = %v, %v; want none: both imports were abandoned", held, err)
	}
	if held, _ := store.meetingsWithContent(ctx, a); !reflect.DeepEqual(held, []string{"IMPCANCEL", "IMPFAIL"}) {
		t.Fatalf("holders = %v; the files still belong to their meetings", held)
	}
	if err := store.recordMeetingContent(ctx, "IMPDONE", a); err != nil {
		t.Fatal(err)
	}
	if err := store.SetImportJobState(ctx, "IMPFAIL", importStateQueued, "", ""); err != nil {
		t.Fatal(err)
	}
	if held, _ := store.importHoldersOfContent(ctx, a); !reflect.DeepEqual(held, []string{"IMPDONE", "IMPFAIL"}) {
		t.Fatalf("import holders = %v; want the done import and the retried one", held)
	}
}
