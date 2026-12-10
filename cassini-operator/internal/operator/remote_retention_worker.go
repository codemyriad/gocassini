package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

type remoteRetentionJournalError struct{ error }

type remoteRetentionOperation struct {
	Name      string `json:"name"`
	Action    string `json:"action"`
	Source    string `json:"source"`
	FileID    int64  `json:"fileId"`
	InputETag string `json:"inputETag"`
	Revision  int    `json:"revision"`
}

func (s *Store) saveRemoteOperation(ctx context.Context, op remoteRetentionOperation, status string) error {
	raw, err := json.Marshal(op)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO remote_retention_operation(name,operation_json,status,updated_at) VALUES(?,?,?,?) ON CONFLICT(name) DO UPDATE SET operation_json=excluded.operation_json,status=excluded.status,last_error='',updated_at=excluded.updated_at`, op.Name, raw, status, nowUTCString())
	if err != nil {
		return remoteRetentionJournalError{err}
	}
	return nil
}
func (s *Store) pendingRemoteOperations(ctx context.Context) ([]remoteRetentionOperation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT operation_json FROM remote_retention_operation WHERE status!='completed' ORDER BY updated_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []remoteRetentionOperation{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var op remoteRetentionOperation
		if err := json.Unmarshal(raw, &op); err != nil {
			return nil, err
		}
		result = append(result, op)
	}
	return result, rows.Err()
}

// Reconcile only identities already tied to successful Cassini publication.
// Unknown Files entries are not adopted based on a filename alone.
func (s *annotationService) retentionInventory(ctx context.Context) ([]meetingLifecycle, []remoteRetentionEffect, error) {
	// List the archive first: resolving it records where renamed files are
	// now, so the ledger rows read next carry their current paths. The
	// listing may be minutes old: prepareRemoteRetention looks again.
	names, err := s.exapp.ownerRecordingNames(ctx, s.client)
	if err != nil {
		return nil, nil, err
	}
	refs, fromTags := s.exapp.archiveMeetingRefsBySource(ctx, s.client, names)
	existing, err := s.rt.store.retainedMeetings(ctx)
	if err != nil {
		return nil, nil, err
	}
	byName := map[string]meetingLifecycle{}
	for _, m := range existing {
		byName[m.Name] = m
	}
	jobs, err := s.rt.store.ListJobs(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids := map[string]int64{}
	formats := map[int64]meetingFormat{}
	// Two files for one meeting, one per format, leave it unclear which one
	// retention manages. That meeting is left alone; the others go ahead.
	// A meeting the ledger already tracks is managed by its file id, so no
	// other file makes it unclear; and a file only its tags tie to a meeting
	// (a copy made in Files) does not compete with one its name ties to.
	ambiguous := map[string]bool{}
	// Which meeting a file holds comes from its Nextcloud id (or, before
	// readable names, its name, or else its tags); a file none of those
	// names has no provenance to establish.
	byMeeting := map[string][]int64{}
	for id, ref := range refs {
		formats[id] = ref.Format
		byMeeting[ref.ID] = append(byMeeting[ref.ID], id)
	}
	for logical, files := range byMeeting {
		if _, tracked := byName[logical]; tracked {
			continue
		}
		strong := files[:0:0]
		for _, id := range files {
			if !fromTags[id] {
				strong = append(strong, id)
			}
		}
		if len(strong) > 0 {
			files = strong
		}
		if len(files) > 1 {
			ambiguous[logical] = true
		}
		ids[logical] = files[0]
	}
	skipped := []remoteRetentionEffect{}
	for logical := range ambiguous {
		delete(ids, logical)
		skipped = append(skipped, remoteRetentionEffect{Name: logical, Decision: "keep", Action: "skip", Reason: "The meeting has a file in each format, so which one retention manages is unclear; both left unchanged."})
	}
	for _, job := range jobs {
		name := job.ID
		if !validMeetingID(name) || ambiguous[name] {
			continue
		}
		if _, ok := byName[name]; ok {
			continue
		}
		id := ids[name]
		if id == 0 {
			continue
		}
		published, err := s.rt.store.HasSuccessfulPublish(ctx, job.ID)
		if err != nil {
			return nil, nil, err
		}
		if !published {
			continue
		}
		byName[name] = meetingLifecycle{Name: name, Format: formats[id], FileID: id, Path: ncRecordingsRoot + "/meetings/" + names[id], State: "active"}
	}
	// Imports are the second provenance source (D-828): a done import row is
	// this installation's own record that it deliberately placed that file in
	// the archive, exactly as a successful publish is for a recording job. The
	// import engine adopts the lifecycle row eagerly, so this matters after a
	// rebuild of the lifecycle ledger, when adoption has to be re-established.
	imports, err := s.rt.store.doneImportIDs(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range imports {
		if _, ok := byName[name]; ok {
			continue
		}
		id := ids[name]
		if id == 0 {
			continue
		}
		byName[name] = meetingLifecycle{Name: name, Format: formats[id], FileID: id, Path: ncRecordingsRoot + "/meetings/" + names[id], State: "active"}
	}
	meetings := []meetingLifecycle{}
	for name, m := range byName {
		delete(ids, name)
		if m.State == "active" {
			if err := s.loadMeetingRetentionAge(ctx, &m); err != nil {
				skipped = append(skipped, remoteRetentionEffect{Name: name, CreatedAtUTC: m.CreatedAtUTC, RecordedAtLocal: m.RecordedAtLocal, RecordedAtUTC: m.RecordedAtUTC, Decision: "keep", Action: "skip", Reason: "Published meeting timestamps could not be established; file left unchanged."})
				continue
			}
		}
		meetings = append(meetings, m)
	}
	for name := range ids {
		skipped = append(skipped, remoteRetentionEffect{Name: name, Decision: "keep", Action: "skip", Reason: "Managed provenance could not be established; file left unchanged."})
	}
	sort.Slice(meetings, func(i, j int) bool { return meetings[i].Name < meetings[j].Name })
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].Name < skipped[j].Name })
	return meetings, skipped, nil
}

func (s *annotationService) reconcileRetentionInventory(ctx context.Context) ([]meetingLifecycle, error) {
	meetings, _, err := s.retentionInventory(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range meetings {
		if _, ok, err := s.rt.store.meetingLifecycle(ctx, m.Name); err != nil {
			return nil, err
		} else if ok {
			if m.State == "active" {
				if _, err := s.rt.store.db.ExecContext(ctx, `UPDATE meeting_lifecycle SET age_anchor=?,anchor_source=?,created_at_utc=?,recorded_at_local=?,recorded_at_utc=? WHERE name=? AND state='active' AND file_id=? AND document_path=? AND anchor_source NOT IN `+meetingAgeFrozenSourcesSQL, m.Anchor, m.AnchorSource, m.CreatedAtUTC, m.RecordedAtLocal, m.RecordedAtUTC, m.Name, m.FileID, m.Path); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := s.rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
			return nil, err
		}
	}
	return meetings, nil
}

func (s *annotationService) runRemoteRetention(ctx context.Context, now time.Time) error {
	s.rt.retention.mu.Lock()
	forever := s.rt.retention.settings.Nextcloud.Meetings.Forever
	disabled := s.rt.retention.loadErr != nil
	s.rt.retention.mu.Unlock()
	if disabled {
		return errRetentionUnavailable
	}
	if forever {
		pending, err := s.rt.store.pendingRemoteOperations(ctx)
		if err != nil || len(pending) == 0 {
			return err
		}
	}
	if err := s.remoteRetentionCapability(ctx); err != nil {
		return err
	}
	recovery, err := s.recoverRemoteRetentionPass(ctx)
	if err != nil {
		return errors.Join(recovery.failures, err)
	}
	meetings, err := s.reconcileRetentionInventory(ctx)
	if err != nil {
		return errors.Join(recovery.failures, err)
	}
	s.rt.retention.mu.Lock()
	settings := s.rt.retention.settings
	s.rt.retention.mu.Unlock()
	failures := recovery.failures
	for _, m := range meetings {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if recovery.pending[m.Name] {
			continue
		}
		effect := evaluateRemoteRetention(m, settings.Nextcloud, now)
		// A restored retired file keeps its tombstone and is removed again only
		// when the original file identity can be verified.
		if effect.Action == "retired" {
			state, err := s.exapp.davRetentionLeaf(ctx, s.client, m.Path)
			if err != nil {
				failures = errors.Join(failures, err)
				continue
			}
			if !state.Exists {
				continue
			}
			if state.FileID != m.FileID {
				failures = errors.Join(failures, fmt.Errorf("restored identity changed: %s", m.Name))
				continue
			}
			effect.Action = "retire"
		}
		if effect.Action != "retire" {
			continue
		}
		if err := s.prepareRemoteRetention(ctx, m, "retire", settings.Revision); err != nil {
			failures = errors.Join(failures, fmt.Errorf("retire %s: %w", m.Name, err))
			var journalErr remoteRetentionJournalError
			if errors.As(err, &journalErr) {
				return failures
			}
		}
	}
	return failures
}
func (s *annotationService) prepareRemoteRetention(ctx context.Context, m meetingLifecycle, action string, revision int) error {
	if action != "retire" {
		return fmt.Errorf("unsupported retention action")
	}
	unlock, ok := s.rt.store.tryLockArtifacts(m.Name)
	if !ok {
		return nil
	}
	defer unlock()
	var pending bool
	if err := s.rt.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM remote_retention_operation WHERE name=? AND status!='completed')`, m.Name).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return nil
	}
	job, err := s.rt.store.GetJob(ctx, m.Name)
	if err != nil {
		return err
	}
	if job.Stage != "done" {
		return nil
	}
	release, err := annotationWriteLocks.acquire(ctx, m.Name)
	if err != nil {
		return err
	}
	defer release()
	current, ok, err := s.rt.store.meetingLifecycle(ctx, m.Name)
	if err != nil {
		return err
	}
	if !ok || (current.State != "active" && current.State != "retired") || current.FileID != m.FileID || current.Path != m.Path {
		return fmt.Errorf("meeting identity or state changed")
	}
	// The file may have been renamed in Files since the listing above was
	// read; a file found nowhere fails the identity check below.
	source := m.Path
	if now, err := s.exapp.currentMeetingPath(ctx, s.client, current); err == nil {
		source = now
	} else if !errors.Is(err, errMeetingFileGone) {
		return err
	}
	state, err := s.exapp.davRetentionLeaf(ctx, s.client, source)
	if err != nil {
		return err
	}
	if !state.Exists || state.FileID != m.FileID {
		return fmt.Errorf("managed file identity changed or is missing")
	}
	op := remoteRetentionOperation{Name: m.Name, Action: "retire", Source: source, FileID: m.FileID, InputETag: state.ETag, Revision: revision}
	// Serialize tombstone installation with annotation acceptance, and refuse a
	// stale settings snapshot before recording irreversible work.
	store := s.rt.annotationReads()
	if store == nil {
		return fmt.Errorf("annotation store unavailable")
	}
	mutation, err := annotationMutationLocks.acquire(ctx, store.path)
	if err != nil {
		return err
	}
	s.rt.retention.mu.Lock()
	if s.rt.retention.settings.Revision != revision {
		s.rt.retention.mu.Unlock()
		mutation()
		return fmt.Errorf("retention settings changed during preparation")
	}
	err = func() error {
		tx, err := s.rt.store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		raw, err := json.Marshal(op)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO remote_retention_operation(name,operation_json,status,updated_at) VALUES(?,?,'prepared',?) ON CONFLICT(name) DO UPDATE SET operation_json=excluded.operation_json,status='prepared',last_error='',updated_at=excluded.updated_at`, op.Name, raw, nowUTCString()); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE meeting_lifecycle SET state='retiring' WHERE name=?`, op.Name); err != nil {
			return err
		}
		return tx.Commit()
	}()
	s.rt.retention.mu.Unlock()
	mutation()
	if err != nil {
		return remoteRetentionJournalError{err}
	}
	return s.resumeRemoteRetention(ctx, op)
}

type remoteRetentionRecoveryResult struct {
	pending  map[string]bool
	failures error
}

// Startup reports all recovery errors. Sweeps can continue unrelated meetings
// after per-operation failures, but must stop on journal or cancellation errors.
func (s *annotationService) recoverRemoteRetention(ctx context.Context) error {
	result, err := s.recoverRemoteRetentionPass(ctx)
	return errors.Join(result.failures, err)
}

func (s *annotationService) recoverRemoteRetentionPass(ctx context.Context) (remoteRetentionRecoveryResult, error) {
	result := remoteRetentionRecoveryResult{pending: map[string]bool{}}
	operations, err := s.rt.store.pendingRemoteOperations(ctx)
	if err != nil {
		return result, err
	}
	for _, op := range operations {
		result.pending[op.Name] = true
	}
	for _, op := range operations {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		unlock, ok := s.rt.store.tryLockArtifacts(op.Name)
		if !ok {
			continue
		}
		release, err := annotationWriteLocks.acquire(ctx, op.Name)
		if err != nil {
			unlock()
			return result, err
		}
		err = s.resumeRemoteRetention(ctx, op)
		release()
		unlock()
		if err != nil {
			var journalErr remoteRetentionJournalError
			if errors.As(err, &journalErr) {
				return result, err
			}
			result.failures = errors.Join(result.failures, fmt.Errorf("recover %s: %w", op.Name, err))
			if _, journalErr := s.rt.store.db.ExecContext(ctx, `UPDATE remote_retention_operation SET last_error=?,updated_at=? WHERE name=?`, "Remote identity or delivery could not be verified; recovery will retry.", nowUTCString(), op.Name); journalErr != nil {
				return result, fmt.Errorf("persist recovery failure for %s: %w", op.Name, journalErr)
			}
		} else {
			delete(result.pending, op.Name)
		}
	}
	return result, nil
}

func (s *annotationService) resumeRemoteRetention(ctx context.Context, op remoteRetentionOperation) error {
	if !validMeetingID(op.Name) || (op.Action != "retire" && op.Action != remoteRetentionActionDelete) {
		return fmt.Errorf("invalid retirement intent")
	}
	if err := retentionLeafPath(op.Source); err != nil {
		return err
	}
	m, ok, err := s.rt.store.meetingLifecycle(ctx, op.Name)
	if err != nil {
		return err
	}
	if !ok || m.FileID != op.FileID || m.Path != op.Source {
		return fmt.Errorf("retirement identity conflicts with lifecycle")
	}
	return s.resumeRemoteRetirement(ctx, op)
}
func (s *annotationService) finishRemoteRetention(ctx context.Context, op remoteRetentionOperation) error {
	op.InputETag = ""
	if op.Action != remoteRetentionActionDelete {
		return s.rt.store.saveRemoteOperation(ctx, op, "completed")
	}
	// The remote journal must remain recoverable until local disposal is
	// durably admitted. Commit both together so a crash or canceled request
	// cannot leave a completed delete without its cleanup obligation.
	raw, err := json.Marshal(op)
	if err != nil {
		return remoteRetentionJournalError{err}
	}
	tx, err := s.rt.store.db.BeginTx(ctx, nil)
	if err != nil {
		return remoteRetentionJournalError{err}
	}
	defer tx.Rollback()
	if err := enqueueDeletedMeetingDisposal(ctx, tx, op.Name); err != nil {
		return remoteRetentionJournalError{err}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE remote_retention_operation SET operation_json=?,status='completed',last_error='',updated_at=? WHERE name=?`, raw, nowUTCString(), op.Name); err != nil {
		return remoteRetentionJournalError{err}
	}
	if err := tx.Commit(); err != nil {
		return remoteRetentionJournalError{err}
	}
	return nil
}
func (s *annotationService) recoverRemoteRetentionAtStartup(ctx context.Context) error {
	pending, err := s.rt.store.pendingRemoteOperations(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	if err := s.remoteRetentionCapability(ctx); err != nil {
		return err
	}
	return s.recoverRemoteRetention(ctx)
}
