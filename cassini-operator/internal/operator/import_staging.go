package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// A browser renews this lease while its PUT is live. A closed browser leaves
// durable intent; reconciliation checks the actual file after the lease ends.
const importUploadLease = 2 * time.Minute

// Staging work — confirming an upload, removing a staged file, sweeping the
// folder — is serialized per user through userLocks. Waiting for the lock is
// bounded by stagingLockTimeout so contention fails fast, while the WebDAV and
// database work inside the lock runs under a fresh stagingOpTimeout (above
// ncFilesProxyHeadersTTL, 30 s) so waiting for the lock never starves Nextcloud.
// Variables so tests can shorten them.
var (
	stagingLockTimeout    = 10 * time.Second
	stagingOpTimeout      = 45 * time.Second
	uploadInspectBackoff  = 30 * time.Second
	uploadInspectMaxTries = 3
)

type uploadInspectRetry struct {
	fails int
	next  time.Time
}

func uploadLeaseExpired(job ImportJob) bool {
	if job.State != importStateUploading {
		return false
	}
	updated, err := time.Parse(time.RFC3339Nano, job.UpdatedAt)
	return err == nil && time.Since(updated) >= importUploadLease
}

func (s *importService) hasDueExpiredUploads(jobs []ImportJob) bool {
	var expiredIDs []string
	for _, job := range jobs {
		if uploadLeaseExpired(job) {
			expiredIDs = append(expiredIDs, job.ID)
		}
	}
	if len(expiredIDs) == 0 {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range expiredIDs {
		if !now.Before(s.inspectRetries[id].next) {
			return true
		}
	}
	return false
}

func (s *importService) clearInspectRetry(id string) {
	s.mu.Lock()
	delete(s.inspectRetries, id)
	s.mu.Unlock()
}

func (s *importService) recordInspectFailure(id string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inspectRetries == nil {
		s.inspectRetries = map[string]uploadInspectRetry{}
	}
	cur := s.inspectRetries[id]
	cur.fails++
	if cur.fails >= uploadInspectMaxTries {
		delete(s.inspectRetries, id)
		return true
	}
	cur.next = now.Add(uploadInspectBackoff)
	s.inspectRetries[id] = cur
	return false
}

func (s *importService) stagingAction(w http.ResponseWriter, r *http.Request, job ImportJob, action string) {
	jobID := job.ID
	var respond func()
	lockErr := s.withUserLock(r.Context(), job.CreatedBy, func(ctx context.Context) error {
		// Re-read under the lock: another tab may have settled the row.
		job, ok, err := s.rt.store.ImportJob(ctx, jobID)
		if err != nil {
			respond = func() { s.writeImportError(w, "read job "+jobID, err) }
			return nil
		}
		if !ok {
			respond = func() { http.NotFound(w, r) }
			return nil
		}
		if job.ClearedAt != "" {
			if action == "remove" {
				// ownJob already verified caller owns this row: make repeated
				// Remove requests idempotent so duplicate clicks or tabs do not
				// surface a spurious 404.
				respond = func() { writeJSON(w, http.StatusOK, map[string]bool{"accepted": true}) }
				return nil
			}
			respond = func() { http.NotFound(w, r) }
			return nil
		}
		switch action {
		case "heartbeat":
			touched, err := s.rt.store.TouchImportUpload(ctx, job.ID)
			if err == nil && !touched {
				respond = func() {
					writeImportRefusal(w, http.StatusConflict, importRefusalAddAgain, "upload is no longer active")
				}
				return nil
			}
			if err != nil {
				respond = func() { s.writeImportError(w, "heartbeat upload "+jobID, err) }
				return nil
			}
			s.clearInspectRetry(job.ID)
		case "staged":
			if job.State == importStateStaged {
				respond = func() { writeJSON(w, http.StatusOK, job) }
				return nil
			}
			if job.State != importStateUploading {
				respond = func() {
					writeImportRefusal(w, http.StatusConflict, importRefusalAddAgain, "upload is no longer active")
				}
				return nil
			}
			staged, err := s.inspectUpload(ctx, job)
			if err != nil {
				respond = func() { s.writeImportError(w, "confirm staged upload "+jobID, err) }
				return nil
			}
			if !staged {
				respond = func() {
					writeImportRefusal(w, http.StatusConflict, importRefusalAddAgain, "upload is incomplete; add the file again")
				}
				return nil
			}
		case "upload-failed":
			if job.State == importStateUploading {
				if _, err := s.inspectUpload(ctx, job); err != nil {
					respond = func() { s.writeImportError(w, "settle failed upload "+jobID, err) }
					return nil
				}
			}
		case "remove":
			if importUsesStaging(job) || s.isRunning(job.ID) {
				respond = func() {
					writeImportRefusal(w, http.StatusConflict, importRefusalUploading, "upload or import is still active")
				}
				return nil
			}
			if _, pathErr := sanitizeStagedImportPath(job.StagedPath); pathErr != nil {
				respond = func() { writeJSONError(w, http.StatusConflict, "this job does not have a Nextcloud staging file") }
				return nil
			}
			if err := s.removeStaging(ctx, job); err != nil {
				respond = func() { s.writeImportError(w, "remove staged upload "+jobID, err) }
				return nil
			}
		}
		respond = func() { writeJSON(w, http.StatusOK, map[string]bool{"accepted": true}) }
		return nil
	})
	if lockErr != nil {
		if r.Context().Err() != nil && !errors.Is(lockErr, errStagingBusy) {
			return
		}
		s.writeImportError(w, action+" upload "+jobID, lockErr)
		return
	}
	if respond != nil {
		respond()
	}
}

func importUsesStaging(job ImportJob) bool {
	switch job.State {
	case importStateUploading, importStateQueued, importStateFetching, importStateValidating, importStateDelivering, importStateSharing, importStateIndexing:
		return true
	}
	return false
}

// inspectUpload settles an uploading row from what is actually in the caller's
// Files: the whole file means staged, anything else means upload_failed.
// Once Nextcloud has answered PROPFIND, the verdict is saved on a detached
// local deadline so an expiring request timer cannot answer 500/504 after the
// upload was already confirmed.
func (s *importService) inspectUpload(ctx context.Context, job ImportJob) (bool, error) {
	leaf, err := s.exapp.davPropfindLeafState(ctx, s.client, job.CreatedBy, job.StagedPath)
	if err != nil {
		return false, err
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if !leaf.Exists || leaf.Size != job.ExpectedBytes {
		err := s.rt.store.SetImportJobState(dbCtx, job.ID, importStateUploadFailed, "", "Upload did not complete. Add the file again to import it.")
		if err == nil {
			s.clearInspectRetry(job.ID)
		}
		return false, err
	}
	if err := s.rt.store.ConfirmImportUpload(dbCtx, job.ID); err != nil {
		return false, err
	}
	s.clearInspectRetry(job.ID)
	current, ok, err := s.rt.store.ImportJob(dbCtx, job.ID)
	if err != nil {
		return false, err
	}
	return ok && current.State == importStateStaged, nil
}

// reconcileUploads settles the caller's uploads whose lease has lapsed — the
// browser went away without reporting the PUT's outcome, so the file decides.
// Transient WebDAV errors back off across uploadInspectMaxTries attempts before
// settling the row as upload_failed.
func (s *importService) reconcileUploads(ctx context.Context, caller string) bool {
	inspected := false
	_ = s.withUserLock(ctx, caller, func(opCtx context.Context) error {
		jobs, err := s.rt.store.ImportJobsFor(opCtx, caller)
		if err != nil {
			return nil
		}
		attempts := 0
		for _, job := range jobs {
			if opCtx.Err() != nil {
				break
			}
			if !uploadLeaseExpired(job) {
				continue
			}
			now := time.Now()
			s.mu.Lock()
			due := !now.Before(s.inspectRetries[job.ID].next)
			s.mu.Unlock()
			if !due {
				continue
			}
			attempts++
			inspected = true
			if _, err := s.inspectUpload(opCtx, job); err != nil {
				s.logf("inspect upload %s: %v", job.ID, err)
				// Only count an opCtx timeout against the upload that received the
				// full operation budget; later uploads cut short by a shared batch
				// deadline get their own full budget on the next pass.
				sharedBudgetExpired := attempts > 1 && opCtx.Err() != nil && ctx.Err() == nil
				if ctx.Err() == nil && !sharedBudgetExpired && s.recordInspectFailure(job.ID, time.Now()) {
					dbCtx, cancel := context.WithTimeout(context.WithoutCancel(opCtx), 5*time.Second)
					_ = s.rt.store.SetImportJobState(dbCtx, job.ID, importStateUploadFailed, "", "Upload could not be confirmed. Add the file again to import it.")
					cancel()
				}
				if opCtx.Err() != nil {
					break
				}
			}
		}
		return nil
	})
	return inspected
}

// removeStaging is the explicit Remove: the staged file goes (unless another
// active attempt uses the same path), and the row is hidden from its owner's
// list. Nothing else ever hides a row.
func (s *importService) removeStaging(ctx context.Context, job ImportJob) error {
	rows, err := s.rt.store.importJobsIncludingCleared(ctx, job.CreatedBy)
	if err != nil {
		return err
	}
	running := s.runningIDs()
	sharedWithActive := false
	for _, other := range rows {
		if other.ID == job.ID || other.StagedPath != job.StagedPath {
			continue
		}
		if (other.ClearedAt == "" && importUsesStaging(other)) || running[other.ID] {
			sharedWithActive = true
			break
		}
	}
	if !sharedWithActive && job.StagingState != "removed" {
		if err := s.exapp.davDeleteUserFile(ctx, s.client, job.CreatedBy, job.StagedPath); err != nil {
			return err
		}
	}
	s.clearInspectRetry(job.ID)
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if !sharedWithActive && job.StagingState != "removed" {
		if err := s.rt.store.MarkImportStagingRemoved(dbCtx, job.ID); err != nil {
			return err
		}
	}
	return s.rt.store.ClearImportJob(dbCtx, job.ID)
}

func nextImportStagingSweep(now time.Time) time.Time {
	now = now.UTC()
	next := time.Date(now.Year(), now.Month(), now.Day(), 3, 3, 0, 0, time.UTC)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func (s *importService) startStagingGC() {
	s.rt.workerWG.Add(1)
	go func() {
		defer s.rt.workerWG.Done()
		for {
			timer := time.NewTimer(time.Until(nextImportStagingSweep(time.Now())))
			select {
			case <-s.rt.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				s.logf("staging GC: starting scheduled 03:03 UTC sweep")
				if err := s.sweepImportStaging(s.rt.ctx); err != nil {
					s.logf("staging GC: %v", err)
				}
			}
		}
	}()
}

// stagingUsers is everyone whose staging folder may hold files: every user who
// ever registered an import, plus every Nextcloud user, which also covers
// orphan uploads that never got a row. Known owners remain sweepable even when
// Nextcloud's user-list endpoint is temporarily unavailable.
func (s *importService) stagingUsers(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	seen := map[string]bool{}
	known, err := s.rt.store.ImportCreators(ctx)
	if err != nil {
		return nil, err
	}
	for _, user := range known {
		seen[user] = true
	}
	var listErr error
	for offset := 0; ; offset += 100 {
		status, body, err := s.exapp.apiGet(ctx, s.client, s.exapp.ocsURL(fmt.Sprintf("/cloud/users?limit=100&offset=%d", offset)))
		if err != nil || status/100 != 2 || ocsRefusal(status, body) != "" {
			listErr = fmt.Errorf("list users for staging GC: HTTP %d: %v", status, err)
			break
		}
		var env struct {
			OCS struct {
				Data struct {
					Users []string `json:"users"`
				} `json:"data"`
			} `json:"ocs"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			listErr = err
			break
		}
		for _, user := range env.OCS.Data.Users {
			seen[user] = true
		}
		if len(env.OCS.Data.Users) < 100 {
			break
		}
	}
	users := make([]string, 0, len(seen))
	for user := range seen {
		users = append(users, user)
	}
	return users, listErr
}

func (s *importService) sweepImportStaging(ctx context.Context) error {
	users, listErr := s.stagingUsers(ctx)
	for _, user := range users {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = s.reconcileUploads(ctx, user)
		if err := s.clearUserStaging(ctx, user); err != nil {
			s.logf("staging GC user %s: %v", user, err)
		}
	}
	s.logf("staging GC: finished sweep across %d users", len(users))
	return listErr
}

// clearUserStaging deletes every inactive file in one user's staging folder —
// the nightly sweep, and the "Clear staged files" button. Files go; rows stay.
// A row whose file was deleted is marked so (no Retry), and remains listed
// with its error until its owner removes it.
func (s *importService) clearUserStaging(ctx context.Context, user string) error {
	return s.withUserLock(ctx, user, func(ctx context.Context) error {
		entries, _, err := s.exapp.davListSizes(ctx, s.client, user, importStagingDir)
		if err != nil {
			return err
		}
		rows, err := s.rt.store.importJobsIncludingCleared(ctx, user)
		if err != nil {
			return err
		}
		byPath := map[string][]ImportJob{}
		for _, job := range rows {
			byPath[job.StagedPath] = append(byPath[job.StagedPath], job)
		}
		// Include absent files: an earlier DELETE may have succeeded before the DB
		// update failed, or the user may have removed the file in Nextcloud Files.
		paths := map[string]bool{}
		for path, jobs := range byPath {
			if _, err := sanitizeStagedImportPath(path); err != nil {
				continue
			}
			for _, job := range jobs {
				if job.StagingState != "removed" {
					paths[path] = true
					break
				}
			}
		}
		for _, entry := range entries {
			if entry.collection {
				continue
			}
			if _, err := sanitizeStagedImportPath(entry.relPath); err == nil {
				paths[entry.relPath] = true
			}
		}
		running := s.runningIDs()
		var firstErr error
		for path := range paths {
			jobs := byPath[path]
			active := false
			for _, job := range jobs {
				if (job.ClearedAt == "" && importUsesStaging(job)) || running[job.ID] {
					active = true
				}
			}
			if active {
				continue
			}
			if err := s.exapp.davDeleteUserFile(ctx, s.client, user, path); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			for _, job := range jobs {
				if err := s.rt.store.MarkImportStagingRemoved(ctx, job.ID); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
		return firstErr
	})
}
