package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func TestStagingSeparateBudgetsCodedTimeoutsAndIdempotentRemove(t *testing.T) {
	s, files, _ := stagingFixture(t)
	ctx := context.Background()

	prevLock, prevOp, prevBackoff, prevTries := stagingLockTimeout, stagingOpTimeout, uploadInspectBackoff, uploadInspectMaxTries
	stagingLockTimeout = 2 * time.Second
	stagingOpTimeout = 10 * time.Second
	uploadInspectBackoff = 30 * time.Second
	uploadInspectMaxTries = 2
	t.Cleanup(func() {
		stagingLockTimeout = prevLock
		stagingOpTimeout = prevOp
		uploadInspectBackoff = prevBackoff
		uploadInspectMaxTries = prevTries
		s.userLocks.mu.Lock()
		s.userLocks.onWait = nil
		s.userLocks.mu.Unlock()
	})

	base := s.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}

	// 1. GET /imports skips userLocks when no upload lease is expired, and
	// waiting on userLocks does not eat into stagingOpTimeout for WebDAV PROPFIND.
	job := prepareUpload(t, s, "alice", "slow-confirm.opus")
	files["alice/"+job.StagedPath] = 10
	lockContended := make(chan struct{}, 1)
	s.userLocks.mu.Lock()
	s.userLocks.onWait = func(key string) {
		if key == "alice" {
			select {
			case lockContended <- struct{}{}:
			default:
			}
		}
	}
	s.userLocks.mu.Unlock()

	propfindDeadline := make(chan time.Time, 1)
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			dl, ok := r.Context().Deadline()
			if !ok {
				return nil, fmt.Errorf("missing operation deadline on PROPFIND")
			}
			select {
			case propfindDeadline <- dl:
			default:
			}
		}
		return base.RoundTrip(r)
	})}
	release, err := s.userLocks.acquire(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Poll completes while alice's staging lock is held because job's lease is fresh.
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		release()
		t.Fatalf("GET /imports blocked on userLocks without expired uploads: %d %s", lw.Code, lw.Body.String())
	}
	stagedDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		stagedDone <- importDo(t, s, "POST", "/imports/"+job.ID+"/staged", "alice", "")
	}()
	select {
	case <-lockContended:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("POST /staged never contended on alice's staging lock")
	}
	releasedAt := time.Now()
	release()
	sw := <-stagedDone
	if sw.Code != http.StatusOK {
		t.Fatalf("staged confirmation failed after lock wait: %d %s", sw.Code, sw.Body.String())
	}
	dl := <-propfindDeadline
	// PROPFIND must receive a fresh stagingOpTimeout (10 s) minted after lock
	// release, rather than being bounded by stagingLockTimeout (2 s).
	if budget := dl.Sub(releasedAt); budget <= stagingLockTimeout || budget > stagingOpTimeout+time.Second {
		t.Fatalf("expected fresh operation budget (~%s) after lock release, got %s", stagingOpTimeout, budget)
	}

	// 2. A WebDAV timeout answers 504 import_timed_out without leaking Go's raw
	// "context deadline exceeded" or internal WebDAV URLs.
	slowJob := prepareUpload(t, s, "alice", "timed-out.opus")
	files["alice/"+slowJob.StagedPath] = 10
	stagingOpTimeout = 30 * time.Millisecond
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return base.RoundTrip(r)
	})}
	tw := importDo(t, s, "POST", "/imports/"+slowJob.ID+"/staged", "alice", "")
	if tw.Code != http.StatusGatewayTimeout ||
		!strings.Contains(tw.Body.String(), importRefusalTimedOut) ||
		strings.Contains(tw.Body.String(), "context deadline exceeded") ||
		strings.Contains(tw.Body.String(), "/remote.php/dav/") {
		t.Fatalf("expected coded 504 without raw Go timeout text, got %d %s", tw.Code, tw.Body.String())
	}

	// 3. Multi-upload lease reconciliation stops iterating once opCtx expires so
	// unattempted uploads do not accumulate false failures without reaching Nextcloud.
	exp1 := prepareUpload(t, s, "alice", "multi-exp-1.opus")
	exp2 := prepareUpload(t, s, "alice", "multi-exp-2.opus")
	files["alice/"+exp1.StagedPath] = 10
	files["alice/"+exp2.StagedPath] = 10
	expiredAt := time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339Nano)
	for _, id := range []string{exp1.ID, exp2.ID} {
		if _, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, expiredAt, id); err != nil {
			t.Fatal(err)
		}
	}
	var propfindMu sync.Mutex
	propfindAttempts := map[string]int{}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			propfindMu.Lock()
			for _, candidate := range []ImportJob{exp1, exp2} {
				if strings.HasSuffix(r.URL.Path, "/"+candidate.StagedPath) {
					propfindAttempts[candidate.ID]++
				}
			}
			propfindMu.Unlock()
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return base.RoundTrip(r)
	})}

	// Pass 1: one upload exhausts opCtx (fails=1, backed off); the sibling is not
	// attempted at all and must keep fails=0.
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	propfindMu.Lock()
	totalAfterPass1 := propfindAttempts[exp1.ID] + propfindAttempts[exp2.ID]
	firstID := exp1.ID
	secondID := exp2.ID
	if propfindAttempts[exp2.ID] == 1 {
		firstID, secondID = exp2.ID, exp1.ID
	}
	propfindMu.Unlock()
	if totalAfterPass1 != 1 {
		t.Fatalf("expected exactly 1 PROPFIND before opCtx expiry stopped iteration, got %v", propfindAttempts)
	}
	s.mu.Lock()
	firstFails := s.inspectRetries[firstID].fails
	_, secondRecorded := s.inspectRetries[secondID]
	// Expire firstID's backoff while Nextcloud still times out: Pass 2 fails
	// firstID on its 2nd real attempt, while secondID remains untouched (0 attempts).
	r1 := s.inspectRetries[firstID]
	r1.next = time.Now().Add(-time.Second)
	s.inspectRetries[firstID] = r1
	s.mu.Unlock()
	if firstFails != 1 || secondRecorded {
		t.Fatalf("unattempted upload accumulated retry failure: first=%d secondRecorded=%v", firstFails, secondRecorded)
	}

	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	firstAfter2, _, _ := s.rt.store.ImportJob(ctx, firstID)
	secondAfter2, _, _ := s.rt.store.ImportJob(ctx, secondID)
	propfindMu.Lock()
	secondCalls := propfindAttempts[secondID]
	propfindMu.Unlock()
	if firstAfter2.State != importStateUploadFailed {
		t.Fatalf("expected first upload to settle upload_failed after %d real timeouts, got %s", uploadInspectMaxTries, firstAfter2.State)
	}
	if secondAfter2.State != importStateUploading || secondCalls != 0 {
		t.Fatalf("expected unattempted sibling to remain uploading with 0 calls, got state=%s calls=%d", secondAfter2.State, secondCalls)
	}

	// Once Nextcloud recovers (after one transient error on secondID to verify
	// backoff recovery too), secondID settles cleanly as staged.
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			return nil, fmt.Errorf("transient upstream reset")
		}
		return base.RoundTrip(r)
	})}
	stagingOpTimeout = 2 * time.Second
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	secondAfterTransient, _, _ := s.rt.store.ImportJob(ctx, secondID)
	if secondAfterTransient.State != importStateUploading {
		t.Fatalf("expected first transient error on secondID to back off, got %s", secondAfterTransient.State)
	}
	s.client = &http.Client{Transport: base}
	s.mu.Lock()
	r2 := s.inspectRetries[secondID]
	r2.next = time.Now().Add(-time.Second)
	s.inspectRetries[secondID] = r2
	s.mu.Unlock()
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	secondRecovered, _, _ := s.rt.store.ImportJob(ctx, secondID)
	if secondRecovered.State != importStateStaged {
		t.Fatalf("expected recovered PROPFIND to settle sibling staged, got %s", secondRecovered.State)
	}

	// Also verify partial-budget starvation: if a first upload consumes most of
	// opCtx and succeeds, a second upload cut short by the remaining shared
	// batch deadline is not charged a failure.
	part1 := prepareUpload(t, s, "alice", "partial-exp-1.opus")
	part2 := prepareUpload(t, s, "alice", "partial-exp-2.opus")
	files["alice/"+part1.StagedPath] = 10
	files["alice/"+part2.StagedPath] = 10
	for _, id := range []string{part1.ID, part2.ID} {
		if _, err := s.rt.store.db.Exec(`UPDATE import_jobs SET updated_at=? WHERE id=?`, expiredAt, id); err != nil {
			t.Fatal(err)
		}
	}
	stagingOpTimeout = 30 * time.Millisecond
	var partialCall int
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PROPFIND" {
			propfindMu.Lock()
			partialCall++
			n := partialCall
			propfindMu.Unlock()
			if n == 1 {
				return base.RoundTrip(r)
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return base.RoundTrip(r)
	})}
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	p1After, _, _ := s.rt.store.ImportJob(ctx, part1.ID)
	p2After, _, _ := s.rt.store.ImportJob(ctx, part2.ID)
	unsettledID := part2.ID
	if p2After.State == importStateStaged {
		unsettledID = part1.ID
	} else if p1After.State != importStateStaged {
		t.Fatalf("expected first partial-budget upload to settle staged: p1=%s p2=%s", p1After.State, p2After.State)
	}
	s.mu.Lock()
	_, unsettledCharged := s.inspectRetries[unsettledID]
	s.mu.Unlock()
	if unsettledCharged {
		t.Fatalf("upload cut short by shared batch deadline must not be charged a retry failure")
	}
	stagingOpTimeout = 2 * time.Second
	s.client = &http.Client{Transport: base}
	if lw := importDo(t, s, "GET", "/imports", "alice", ""); lw.Code != http.StatusOK {
		t.Fatal(lw.Code)
	}
	if settled, _, _ := s.rt.store.ImportJob(ctx, unsettledID); settled.State != importStateStaged {
		t.Fatalf("expected second partial-budget upload to settle staged on next pass, got %s", settled.State)
	}

	// 4. Repeated Remove by the row's owner is idempotent (200 OK), while other
	// users continue to receive 404 non-disclosure.
	if rw1 := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "alice", ""); rw1.Code != http.StatusOK {
		t.Fatalf("first Remove: %d %s", rw1.Code, rw1.Body.String())
	}
	if rw2 := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "alice", ""); rw2.Code != http.StatusOK {
		t.Fatalf("repeat Remove by owner must answer 200 instead of 404, got %d %s", rw2.Code, rw2.Body.String())
	}
	if rwBob := importDo(t, s, "POST", "/imports/"+job.ID+"/remove", "bob", ""); rwBob.Code != http.StatusNotFound {
		t.Fatalf("Remove by non-owner must answer 404, got %d", rwBob.Code)
	}

	// 5. Submit batch validates every path before queueing any row.
	batchOk := prepareUpload(t, s, "alice", "batch-ok.opus")
	files["alice/"+batchOk.StagedPath] = 10
	if sw := importDo(t, s, "POST", "/imports/"+batchOk.ID+"/staged", "alice", ""); sw.Code != http.StatusOK {
		t.Fatal(sw.Code)
	}
	submitBody := fmt.Sprintf(`{"files":[{"stagedPath":%q},{"stagedPath":".CassiniImports/missing.opus"}]}`, batchOk.StagedPath)
	if bw := importDo(t, s, "POST", "/imports", "alice", submitBody); bw.Code != http.StatusConflict {
		t.Fatalf("expected 409 for missing second path in batch, got %d %s", bw.Code, bw.Body.String())
	}
	batchAfter, _, _ := s.rt.store.ImportJob(ctx, batchOk.ID)
	if batchAfter.State != importStateStaged {
		t.Fatalf("failed batch half-queued first row into %s", batchAfter.State)
	}
}
