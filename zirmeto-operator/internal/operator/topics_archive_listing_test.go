package operator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The topic reconciler's listing names the meetings folder it was read from,
// out of the same PROPFIND as the recordings, and a cached listing keeps the
// folder it was read from: a folder renamed and replaced since is another
// folder, not the one whose recordings the listing names.
func TestTopicsArchiveListingCarriesTheFolderItWasListedFrom(t *testing.T) {
	folder := "41"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" {
			t.Errorf("unexpected inventory request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`+
			`<d:response><d:href>/remote.php/dav/files/cassini/CassiniRecordings/meetings/</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>`+folder+`</oc:fileid><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`+
			`<d:response><d:href>/remote.php/dav/files/cassini/CassiniRecordings/meetings/01JOBA.opus</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><oc:fileid>11</oc:fileid><d:resourcetype/></d:prop></d:propstat></d:response>`+
			`</d:multistatus>`)
	}))
	defer server.Close()
	cfg := ExAppConfig{NextcloudURL: server.URL, AppID: "cassini", AppVersion: "1", AppSecret: "secret", sharePaths: &recordingSharePathCache{}}
	listing, err := cfg.topicsArchiveListing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if listing.folderID != 41 || len(listing.targets) != 1 || listing.targets[0].JobID != "01JOBA" || listing.targets[0].Format != meetingFormatOpus {
		t.Fatalf("listing = %+v, want 01JOBA.opus from folder 41", listing)
	}
	folder = "42"
	cached, err := cfg.topicsArchiveListing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || cached.folderID != 41 {
		t.Fatalf("cached listing = %+v after %d calls, want the folder it was read from", cached, calls)
	}
}

// A listing of a meetings folder that is not there names no folder.
func TestTopicsArchiveListingOfAMissingFolderNamesNoFolder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()
	cfg := ExAppConfig{NextcloudURL: server.URL, AppID: "cassini", AppVersion: "1", AppSecret: "secret"}
	listing, err := cfg.topicsArchiveListing(context.Background())
	if err != nil || listing.folderID != 0 || len(listing.targets) != 0 {
		t.Fatalf("listing = %+v, %v", listing, err)
	}
}
