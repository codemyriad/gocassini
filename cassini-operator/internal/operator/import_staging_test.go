package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stagingFixture(t *testing.T) (*importService, map[string]int64, *[]string) {
	t.Helper()
	s := importHandlerService(t)
	files := map[string]int64{}
	deleted := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ocs/v2.php/cloud/users") {
			fmt.Fprint(w, `{"ocs":{"meta":{"statuscode":200},"data":{"users":["alice","bob"]}}}`)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/remote.php/dav/files/")
		switch r.Method {
		case "PROPFIND":
			if r.Header.Get("Depth") == "1" {
				w.WriteHeader(207)
				fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:">`)
				for file, size := range files {
					if strings.HasPrefix(file, strings.TrimSuffix(path, "/")+"/") {
						fmt.Fprintf(w, `<d:response><d:href>/remote.php/dav/files/%s</d:href><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, file, size)
					}
				}
				fmt.Fprint(w, `</d:multistatus>`)
				return
			}
			size, ok := files[path]
			if !ok {
				w.WriteHeader(404)
				return
			}
			w.WriteHeader(207)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, size)
		case "DELETE":
			if strings.Contains(path, "refused") {
				w.WriteHeader(503)
				return
			}
			deleted = append(deleted, path)
			delete(files, path)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(server.Close)
	s.exapp = testExAppConfig(server.URL)
	s.client = server.Client()
	return s, files, &deleted
}

func prepareUpload(t *testing.T, s *importService, user, name string) ImportJob {
	t.Helper()
	body := fmt.Sprintf(`{"prepare":true,"files":[{"stagedPath":".CassiniImports/%s","sourceName":"%s","expectedBytes":10,"share":false}]}`, name, name)
	w := importDo(t, s, "POST", "/imports", user, body)
	if w.Code != 202 {
		t.Fatalf("prepare: %d %s", w.Code, w.Body.String())
	}
	var response struct {
		Imports []ImportJob `json:"imports"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Imports[0]
}

func TestUploadTrackingSurvivesLostCompletionAndRestart(t *testing.T) {
	s, files, _ := stagingFixture(t)
	job := prepareUpload(t, s, "alice", "complete.opus")
	if job.State != importStateUploading {
		t.Fatal(job)
	}
	files["alice/"+job.StagedPath] = 10
	// Startup must not enqueue an upload just because it has a DB record.
	if _, err := s.rt.store.RequeueUnfinishedImports(context.Background()); err != nil {
		t.Fatal(err)
	}
	current, _, _ := s.rt.store.ImportJob(context.Background(), job.ID)
	if current.State != importStateUploading {
		t.Fatal(current.State)
	}
	// The PUT succeeded but the browser disappeared before confirmation.
	_, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := importDo(t, s, "GET", "/imports", "alice", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"staged"`) {
		t.Fatal(w.Body.String())
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/retry", "alice", ""); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Repeated submission addresses the same row, not a second import.
	body := fmt.Sprintf(`{"files":[{"stagedPath":%q}]}`, job.StagedPath)
	if w := importDo(t, s, "POST", "/imports", "alice", body); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	jobs, _ := s.rt.store.ImportJobsFor(context.Background(), "alice")
	if len(jobs) != 1 || jobs[0].ID != job.ID || jobs[0].State != importStateQueued {
		t.Fatal(jobs)
	}
}

func TestPartialUploadCannotRetryAndRemovalIsDurable(t *testing.T) {
	s, files, _ := stagingFixture(t)
	job := prepareUpload(t, s, "alice", "partial.opus")
	files["alice/"+job.StagedPath] = 3
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/staged", "alice", ""); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/retry", "alice", ""); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "bob", ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "alice", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// A second Remove click from the owner is idempotent rather than a 404, while
	// another user still learns nothing about the row.
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "alice", ""); w.Code != 200 {
		t.Fatalf("repeat remove: %d %s", w.Code, w.Body.String())
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "bob", ""); w.Code != 404 {
		t.Fatalf("stranger repeat remove: %d", w.Code)
	}
	jobs, _ := s.rt.store.ImportJobsFor(context.Background(), "alice")
	if len(jobs) != 0 || len(files) != 0 {
		t.Fatal(jobs, files)
	}
	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/retry", "alice", ""); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestStagingSweepAllUsersPreservesActiveAndSuccessfulHistory(t *testing.T) {
	s, files, _ := stagingFixture(t)
	active := prepareUpload(t, s, "alice", "active.opus")
	failed := prepareUpload(t, s, "alice", "failed.opus")
	done := prepareUpload(t, s, "alice", "done.opus")
	refused := prepareUpload(t, s, "alice", "refused.opus")
	expired := prepareUpload(t, s, "alice", "expired.opus")
	files["alice/"+expired.StagedPath] = 3
	s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), expired.ID)
	for _, job := range []ImportJob{active, failed, done, refused} {
		files["alice/"+job.StagedPath] = 10
	}
	ctx := context.Background()
	s.rt.store.SetImportJobState(ctx, failed.ID, importStateUploadFailed, "", "failed upload")
	s.rt.store.SetImportJobState(ctx, refused.ID, importStateUploadFailed, "", "failed upload")
	s.rt.store.SetImportJobOutcome(ctx, done.ID, "done.opus", 12, nowUTCString())
	// Bob has an old orphan but no DB records at all.
	files["bob/.CassiniImports/orphan.opus"] = 4
	if err := s.sweepImportStaging(ctx); err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["alice/"+active.StagedPath] != 10 || files["alice/"+refused.StagedPath] != 10 {
		t.Fatal(files)
	}
	// Files go; rows stay. The sweep hides nothing — a failed row keeps its
	// error on the list until its owner removes it, only without a Retry.
	jobs, _ := s.rt.store.ImportJobsFor(ctx, "alice")
	if len(jobs) != 5 {
		t.Fatal(jobs)
	}
	current, _, _ := s.rt.store.ImportJob(ctx, done.ID)
	if current.State != importStateDone || current.StagingState != "removed" || current.ClearedAt != "" {
		t.Fatal(current)
	}
	swept, _, _ := s.rt.store.ImportJob(ctx, failed.ID)
	if swept.State != importStateUploadFailed || swept.StagingState != "removed" || swept.ClearedAt != "" || swept.Error == "" {
		t.Fatal(swept)
	}
	if w := importDo(t, s, "POST", "/imports/"+failed.ID+"/retry", "alice", ""); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	// The explicit Remove is what hides it.
	if w := importDo(t, s, "POST", "/imports/"+failed.ID+"/remove", "alice", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if jobs, _ := s.rt.store.ImportJobsFor(ctx, "alice"); len(jobs) != 4 {
		t.Fatal(jobs)
	}
	deliveries, _ := s.rt.store.doneImportDeliveries(ctx)
	if len(deliveries) != 1 || deliveries[0] != "done.opus" {
		t.Fatal(deliveries)
	}
	// Removing a live upload must not race its PUT.
	if w := importDo(t, s, "POST", "/imports/"+active.ID+"/remove", "alice", ""); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestNextStagingSweepIs0303UTC(t *testing.T) {
	for _, tc := range []struct{ now, want string }{
		{"2026-10-20T03:02:59Z", "2026-10-20T03:03:00Z"},
		{"2026-10-20T03:03:00Z", "2026-10-21T03:03:00Z"},
		{"2026-10-20T05:02:00+02:00", "2026-10-20T03:03:00Z"},
	} {
		now, _ := time.Parse(time.RFC3339, tc.now)
		if got := nextImportStagingSweep(now).Format(time.RFC3339); got != tc.want {
			t.Fatalf("%s: %s != %s", tc.now, got, tc.want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A Nextcloud that is slow for one user's staging work must not stall another
// user's list or registration: staging is serialized per user, never across
// users, and the service mutex is held only around the worker's running job.
func TestStagingWorkForOneUserDoesNotBlockAnother(t *testing.T) {
	s, files, _ := stagingFixture(t)
	ctx := context.Background()
	bob := prepareUpload(t, s, "bob", "slow.opus")
	files["bob/"+bob.StagedPath] = 10
	s.rt.store.SetImportJobState(ctx, bob.ID, importStateUploadFailed, "", "failed upload")

	gate := make(chan struct{})
	inFlight := make(chan struct{}, 1)
	base := s.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "DELETE" && strings.Contains(r.URL.Path, "/files/bob/") {
			select {
			case inFlight <- struct{}{}:
			default:
			}
			<-gate
		}
		return base.RoundTrip(r)
	})}
	cleared := make(chan error, 1)
	go func() { cleared <- s.clearUserStaging(ctx, "bob") }()
	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("bob's DELETE never started")
	}
	defer func() { close(gate); <-cleared }()

	started := time.Now()
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	alice := prepareUpload(t, s, "alice", "quick.opus")
	if w := importDo(t, s, "POST", "/imports/"+alice.ID+"/heartbeat", "alice", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Fatalf("alice waited %s behind bob's staging work", waited)
	}
}

func TestStagingSeparateOperationDeadlineAndCodedTimeout(t *testing.T) {
	s, files, _ := stagingFixture(t)
	prevLock, prevOp, prevBackoff, prevTries := stagingLockTimeout, stagingOpTimeout, uploadInspectBackoff, uploadInspectMaxTries
	stagingLockTimeout = 120 * time.Millisecond
	stagingOpTimeout = 400 * time.Millisecond
	uploadInspectBackoff = 40 * time.Millisecond
	uploadInspectMaxTries = 2
	t.Cleanup(func() {
		stagingLockTimeout = prevLock
		stagingOpTimeout = prevOp
		uploadInspectBackoff = prevBackoff
		uploadInspectMaxTries = prevTries
	})

	job := prepareUpload(t, s, "alice", "large.opus")
	files["alice/"+job.StagedPath] = 10

	// Hold alice's staging lock for half of stagingLockTimeout, then let
	// PROPFIND take longer than stagingLockTimeout (but within stagingOpTimeout).
	// Previously both shared one 10 s context and failed with raw "context deadline exceeded".
	release, err := s.userLocks.acquire(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		release()
	}()

	var propfindDelay time.Duration = 150 * time.Millisecond
	var propfindStatus int
	var propfindCalls atomic.Int32
	base := s.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			propfindCalls.Add(1)
			if propfindStatus != 0 {
				return &http.Response{
					StatusCode: propfindStatus,
					Body:       http.NoBody,
					Header:     make(http.Header),
				}, nil
			}
			select {
			case <-time.After(propfindDelay):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return base.RoundTrip(r)
	})}

	if w := importDo(t, s, "POST", "/imports/"+job.ID+"/staged", "alice", ""); w.Code != 200 {
		t.Fatalf("staged after lock wait + slow PROPFIND: %d %s", w.Code, w.Body.String())
	}
	if current, _, _ := s.rt.store.ImportJob(context.Background(), job.ID); current.State != importStateStaged {
		t.Fatalf("expected staged, got %s", current.State)
	}

	// Polling GET /imports while no upload lease has expired does not wait on userLocks.
	holdRelease, err := s.userLocks.acquire(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	pollStart := time.Now()
	listResp := importDo(t, s, "GET", "/imports", "alice", "")
	pollWait := time.Since(pollStart)
	holdRelease()
	if listResp.Code != 200 || pollWait >= stagingLockTimeout {
		t.Fatalf("poll waited on staging lock (%s): %d %s", pollWait, listResp.Code, listResp.Body.String())
	}

	// When Nextcloud genuinely exceeds stagingOpTimeout, the response carries
	// import_timed_out (504) and never leaks raw Go "context deadline exceeded" or internal URLs.
	slow := prepareUpload(t, s, "alice", "stalled-dav.opus")
	files["alice/"+slow.StagedPath] = 10
	stagingOpTimeout = 40 * time.Millisecond
	propfindDelay = 250 * time.Millisecond
	w := importDo(t, s, "POST", "/imports/"+slow.ID+"/staged", "alice", "")
	if w.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on DAV timeout, got %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"error_code":"import_timed_out"`) {
		t.Fatalf("missing import_timed_out code: %s", body)
	}
	for _, leaked := range []string{"context deadline exceeded", "127.0.0.1", "Propfind"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("leaked internal error detail %q in %s", leaked, body)
		}
	}

	// Lease-expiry reconciliation that times out must leave uninspected complete
	// uploads pending rather than permanently failing them, so the next check confirms them.
	_, err = s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), slow.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.reconcileUploads(context.Background(), "alice")
	if current, _, _ := s.rt.store.ImportJob(context.Background(), slow.ID); current.State != importStateUploading {
		t.Fatalf("timed-out reconciliation failed a complete upload: %+v", current)
	}
	// Backoff keeps immediate polls off DAV and off userLocks until uploadInspectBackoff elapses.
	callsBefore := propfindCalls.Load()
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != 200 {
		t.Fatalf("list during backoff: %d %s", w.Code, w.Body.String())
	}
	if propfindCalls.Load() != callsBefore {
		t.Fatalf("poll retried PROPFIND before uploadInspectBackoff elapsed")
	}
	time.Sleep(uploadInspectBackoff + 15*time.Millisecond)
	stagingOpTimeout = 400 * time.Millisecond
	propfindDelay = 0
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"`+slow.ID+`"`) {
		t.Fatalf("list after recovery: %d %s", w.Code, w.Body.String())
	}
	if current, _, _ := s.rt.store.ImportJob(context.Background(), slow.ID); current.State != importStateStaged {
		t.Fatalf("expected staged once DAV recovered, got %+v", current)
	}

	// An upstream HTTP 504 from Nextcloud's proxy is also coded as import_timed_out,
	// whereas a permanent DAV refusal (403) settles an expired upload to upload_failed
	// so it does not stay stuck in uploading forever.
	upstream504 := prepareUpload(t, s, "alice", "proxy-timeout.opus")
	propfindStatus = http.StatusGatewayTimeout
	if gw := importDo(t, s, "POST", "/imports/"+upstream504.ID+"/staged", "alice", ""); gw.Code != http.StatusGatewayTimeout || !strings.Contains(gw.Body.String(), `"error_code":"import_timed_out"`) {
		t.Fatalf("expected 504 import_timed_out for upstream 504, got %d %s", gw.Code, gw.Body.String())
	}
	forbidden := prepareUpload(t, s, "alice", "forbidden.opus")
	_, err = s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), forbidden.ID)
	if err != nil {
		t.Fatal(err)
	}
	propfindStatus = http.StatusForbidden
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != 200 {
		t.Fatalf("list with 403 upload: %d %s", w.Code, w.Body.String())
	}
	if current, _, _ := s.rt.store.ImportJob(context.Background(), forbidden.ID); current.State != importStateUploadFailed {
		t.Fatalf("permanent 403 should settle expired upload to upload_failed, got %+v", current)
	}

	// Persistent transient DAV failures also eventually settle to upload_failed
	// after uploadInspectMaxTries so the row never remains unremovable forever.
	persistent504 := prepareUpload(t, s, "alice", "persistent-504.opus")
	_, err = s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), persistent504.ID)
	if err != nil {
		t.Fatal(err)
	}
	propfindStatus = http.StatusGatewayTimeout
	s.reconcileUploads(context.Background(), "alice")
	if current, _, _ := s.rt.store.ImportJob(context.Background(), persistent504.ID); current.State != importStateUploading {
		t.Fatalf("first transient 504 should stay uploading, got %+v", current)
	}
	time.Sleep(uploadInspectBackoff + 15*time.Millisecond)
	s.reconcileUploads(context.Background(), "alice")
	if current, _, _ := s.rt.store.ImportJob(context.Background(), persistent504.ID); current.State != importStateUploadFailed {
		t.Fatalf("exhausted transient 504s should settle to upload_failed, got %+v", current)
	}
}

func TestReconcileMultipleSlowExpiredUploadsYieldsToHeartbeat(t *testing.T) {
	s, files, _ := stagingFixture(t)
	prevLock, prevOp, prevBackoff := stagingLockTimeout, stagingOpTimeout, uploadInspectBackoff
	stagingLockTimeout = 250 * time.Millisecond
	stagingOpTimeout = 800 * time.Millisecond
	uploadInspectBackoff = 80 * time.Millisecond
	t.Cleanup(func() {
		stagingLockTimeout = prevLock
		stagingOpTimeout = prevOp
		uploadInspectBackoff = prevBackoff
	})

	exp1 := prepareUpload(t, s, "alice", "expired-1.opus")
	exp2 := prepareUpload(t, s, "alice", "expired-2.opus")
	live := prepareUpload(t, s, "alice", "live.opus")
	oldLiveLease := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)
	if _, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, oldLiveLease, live.ID); err != nil {
		t.Fatal(err)
	}
	for _, job := range []ImportJob{exp1, exp2} {
		files["alice/"+job.StagedPath] = 10
		if _, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), job.ID); err != nil {
			t.Fatal(err)
		}
	}

	var propfindCalls atomic.Int32
	var heartbeatBeforeSecond atomic.Bool
	firstPropfind := make(chan struct{})
	var propfindDelay atomic.Int64
	propfindDelay.Store(int64(160 * time.Millisecond))

	base := s.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			n := propfindCalls.Add(1)
			if n == 1 {
				close(firstPropfind)
			} else if n == 2 {
				if current, ok, _ := s.rt.store.ImportJob(context.Background(), live.ID); ok && current.UpdatedAt != oldLiveLease {
					heartbeatBeforeSecond.Store(true)
				}
			}
			select {
			case <-time.After(time.Duration(propfindDelay.Load())):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return base.RoundTrip(r)
	})}

	// Two 160 ms inspections exceed stagingLockTimeout (250 ms) together, so holding
	// userLocks across the whole loop would starve a concurrent heartbeat (503).
	// Releasing userLocks between items lets the heartbeat interleave cleanly.
	listDone := make(chan int, 1)
	go func() {
		w := importDo(t, s, "GET", "/imports", "alice", "")
		listDone <- w.Code
	}()
	select {
	case <-firstPropfind:
	case <-time.After(2 * time.Second):
		t.Fatal("first PROPFIND never started")
	}

	hb := importDo(t, s, "POST", "/imports/"+live.ID+"/heartbeat", "alice", "")
	if hb.Code != http.StatusOK {
		t.Fatalf("heartbeat starved by multi-upload reconciliation: %d %s", hb.Code, hb.Body.String())
	}
	if code := <-listDone; code != http.StatusOK {
		t.Fatalf("GET /imports failed: %d", code)
	}
	if !heartbeatBeforeSecond.Load() {
		t.Fatalf("expected heartbeat to acquire userLocks before second PROPFIND (calls=%d)", propfindCalls.Load())
	}
	for _, id := range []string{exp1.ID, exp2.ID} {
		if current, _, _ := s.rt.store.ImportJob(context.Background(), id); current.State != importStateStaged {
			t.Fatalf("expected %s staged, got %+v", id, current)
		}
	}

	// When one inspection holds userLocks past stagingLockTimeout, the pass stops
	// after that upload and cools down for uploadInspectBackoff so back-to-back polls
	// cannot chain multi-timeout lock holds against a live upload.
	exp3 := prepareUpload(t, s, "alice", "expired-3.opus")
	exp4 := prepareUpload(t, s, "alice", "expired-4.opus")
	for _, job := range []ImportJob{exp3, exp4} {
		files["alice/"+job.StagedPath] = 10
		if _, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Minute).UTC().Format(time.RFC3339Nano), job.ID); err != nil {
			t.Fatal(err)
		}
	}
	propfindDelay.Store(int64(300 * time.Millisecond))
	callsBefore := propfindCalls.Load()
	slowPoll1 := make(chan int, 1)
	slowPoll2 := make(chan int, 1)
	go func() {
		slowPoll1 <- importDo(t, s, "GET", "/imports", "alice", "").Code
	}()
	// Start an overlapping poll while exp3's PROPFIND has < stagingLockTimeout left:
	// it passes the pre-lock check, waits for userLocks, and must honor the cooldown
	// poll 1 sets upon finishing rather than immediately inspecting exp4.
	time.Sleep(150 * time.Millisecond)
	go func() {
		slowPoll2 <- importDo(t, s, "GET", "/imports", "alice", "").Code
	}()
	if code := <-slowPoll1; code != http.StatusOK {
		t.Fatalf("first slow poll failed: %d", code)
	}
	if code := <-slowPoll2; code != http.StatusOK {
		t.Fatalf("overlapping slow poll failed: %d", code)
	}
	if got := propfindCalls.Load() - callsBefore; got != 1 {
		t.Fatalf("expected slow pass + overlapping poll to stop after 1 inspection, ran %d", got)
	}
	// Immediate poll during cooldown stays off DAV so heartbeats run uncontested.
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != http.StatusOK {
		t.Fatalf("list during cooldown: %d %s", w.Code, w.Body.String())
	}
	if got := propfindCalls.Load() - callsBefore; got != 1 {
		t.Fatalf("poll during cooldown ran another PROPFIND (%d)", got)
	}
	if hb2 := importDo(t, s, "POST", "/imports/"+live.ID+"/heartbeat", "alice", ""); hb2.Code != http.StatusOK {
		t.Fatalf("heartbeat during cooldown failed: %d %s", hb2.Code, hb2.Body.String())
	}
	time.Sleep(uploadInspectBackoff + 20*time.Millisecond)
	propfindDelay.Store(0)
	if w := importDo(t, s, "GET", "/imports", "alice", ""); w.Code != http.StatusOK {
		t.Fatalf("list after cooldown: %d %s", w.Code, w.Body.String())
	}
	for _, id := range []string{exp3.ID, exp4.ID} {
		if current, _, _ := s.rt.store.ImportJob(context.Background(), id); current.State != importStateStaged {
			t.Fatalf("expected %s staged after cooldown, got %+v", id, current)
		}
	}
	s.mu.Lock()
	remainingCooldowns := len(s.userInspectCooldown)
	s.mu.Unlock()
	if remainingCooldowns != 0 {
		t.Fatalf("expected expired userInspectCooldown entries evicted, got %d", remainingCooldowns)
	}
}
