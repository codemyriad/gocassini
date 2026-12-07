package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// retiredReceipt is what a single-meeting annotation receipt holds once its
// meeting is retired: only the reason it went away, {"expired":true} or
// {"deleted":true}. The topics vanished pass (storedMeetingNames) also skips
// a topic receipt that holds exactly these bytes.
func retiredReceipt(reason string) []byte {
	raw, _ := json.Marshal(map[string]bool{reason: true})
	return raw
}

func (s *annotationService) resumeRemoteRetirement(ctx context.Context, op remoteRetentionOperation) error {
	store := s.rt.annotationReads()
	if store == nil {
		return fmt.Errorf("annotation store unavailable")
	}
	// Receipts and tag-job outcomes name the reason the meeting went away:
	// "expired" for retention expiry, "deleted" for a user-initiated delete.
	reason := meetingRetireReasonExpired
	if op.Action == remoteRetentionActionDelete {
		reason = meetingRetireReasonDeleted
	}
	terminalReceipt := retiredReceipt(reason)
	release, err := annotationMutationLocks.acquire(ctx, store.path)
	if err != nil {
		return err
	}
	_, err = s.rt.store.db.ExecContext(ctx, `UPDATE meeting_lifecycle SET state='retiring' WHERE name=?`, op.Name)
	release()
	if err != nil {
		return err
	}
	var status string
	if err = s.rt.store.db.QueryRowContext(ctx, `SELECT status FROM remote_retention_operation WHERE name=?`, op.Name).Scan(&status); err != nil {
		return err
	}
	state, err := s.exapp.davRetentionLeaf(ctx, s.client, op.Source)
	if err != nil {
		return err
	}
	if state.Exists {
		if state.FileID != op.FileID || state.ETag != op.InputETag {
			return fmt.Errorf("retirement source changed")
		}
		if err = s.rt.store.saveRemoteOperation(ctx, op, "delete-intent"); err != nil {
			return err
		}
		if err = s.exapp.davRetentionDelete(ctx, s.client, op.Source, state.ETag); err != nil {
			return err
		}
		after, err := s.exapp.davRetentionLeaf(ctx, s.client, op.Source)
		if err != nil {
			return err
		}
		if after.Exists {
			return fmt.Errorf("retired file is still present")
		}
	} else if status != "delete-intent" && status != "deleted" && status != "cleanup" {
		return fmt.Errorf("missing file without recorded deletion intent")
	}
	if err = s.rt.store.saveRemoteOperation(ctx, op, "deleted"); err != nil {
		return err
	}
	// Tombstone denies every serving path while independent stores are scrubbed.
	if _, err = s.rt.store.db.ExecContext(ctx, `UPDATE meeting_lifecycle SET state='retired',reason=? WHERE name=?`, reason, op.Name); err != nil {
		return err
	}
	// The ledger keys the meeting by id; the projections and the annotation
	// sidecar still key it by file name. Scrub both formats: an id names one
	// meeting, so the other format's keys hold nothing of anyone else's.
	refs := meetingRefsForID(op.Name)
	for _, ref := range refs {
		if err = s.forgetRetiredProjections(ctx, ref, op.FileID); err != nil {
			return err
		}
	}
	release, err = annotationMutationLocks.acquire(ctx, store.path)
	if err != nil {
		return err
	}
	defer release()
	err = store.inTx(ctx, func(tx *sql.Tx) error {
		for _, ref := range refs {
			name := ref.annotationsKey()
			if err := deleteAnnotationRows(ctx, tx, name); err != nil {
				return err
			}
			if err := forgetTopicMeeting(ctx, tx, name, reason); err != nil {
				return err
			}
			// Keep single-request hashes and explicit terminal outcomes for idempotency.
			if _, err := tx.ExecContext(ctx, `UPDATE annotation_receipt SET response=?,snapshot=0 WHERE opus_name=?`, terminalReceipt, name); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT caller,request_id,response FROM annotation_batch_receipt WHERE (caller,request_id) IN (SELECT caller,request_id FROM annotation_batch_target WHERE opus_name=?)`, name)
			if err != nil {
				return err
			}
			type receipt struct {
				caller, id string
				raw        []byte
			}
			receipts := []receipt{}
			for rows.Next() {
				var r receipt
				if err := rows.Scan(&r.caller, &r.id, &r.raw); err != nil {
					rows.Close()
					return err
				}
				receipts = append(receipts, r)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			for _, r := range receipts {
				raw, err := scrubRetiredResult(r.raw, name, reason)
				if err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, `UPDATE annotation_batch_receipt SET response=? WHERE caller=? AND request_id=?`, raw, r.caller, r.id); err != nil {
					return err
				}
			}
			if err := s.scrubRetiredTagJobs(ctx, tx, name, reason); err != nil {
				return err
			}
			for _, query := range []string{`DELETE FROM annotation_batch_target WHERE opus_name=?`, `DELETE FROM annotation_head WHERE opus_name=?`, `DELETE FROM annotation_snapshot WHERE opus_name=?`} {
				if _, err := tx.ExecContext(ctx, query, name); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.finishRemoteRetention(ctx, op); err != nil {
		return err
	}
	// Completion durably enqueued the user delete's local disposal. This nudge
	// is optional: if it cannot run or we crash here, the worker finds the row.
	// Expiry leaves the working copy to container retention.
	if op.Action == remoteRetentionActionDelete {
		s.rt.cleanupMediaAfterStage(meetingIDFromLifecycleKey(op.Name))
	}
	return nil
}

// forgetRetiredProjections drops one file name's rows from the metadata,
// search and topic-vector projections, under the lock their writers take.
func (s *annotationService) forgetRetiredProjections(ctx context.Context, ref meetingRef, fileID int64) error {
	release, err := meetingProjectionLocks.acquire(ctx, ref.fileName())
	if err != nil {
		return err
	}
	defer release()
	if s.rt.meetingMetadata != nil {
		if err := s.rt.meetingMetadata.Forget(ctx, fileID); err != nil {
			return err
		}
	}
	if s.rt.searchStore != nil {
		if err := s.rt.searchStore.ForgetMeeting(ctx, ref.searchKey()); err != nil {
			return err
		}
	}
	if s.rt.topics != nil {
		if err := s.rt.topics.vectors.forgetMeeting(ctx, ref.topicsKey()); err != nil {
			return err
		}
	}
	return nil
}

// scrubRetiredTagJobs takes a retired meeting's title out of every saved tag
// job, in tx, and out of the matching job in memory: its failures name the
// file and the reason it went away instead. A saved job that has recorded
// failures is always the caller's last job in memory, because a new job
// replaces the last one there only after its own save commits. A job whose
// save has committed but that is not installed yet has no failures to scrub.
func (s *annotationService) scrubRetiredTagJobs(ctx context.Context, tx *sql.Tx, name, reason string) error {
	tagRows, err := tx.QueryContext(ctx, `SELECT caller,titles,job_json FROM annotation_tag_job`)
	if err != nil {
		return err
	}
	type tagRecord struct {
		caller      string
		titles, job []byte
	}
	tagRecords := []tagRecord{}
	for tagRows.Next() {
		var r tagRecord
		if err := tagRows.Scan(&r.caller, &r.titles, &r.job); err != nil {
			tagRows.Close()
			return err
		}
		tagRecords = append(tagRecords, r)
	}
	if err := errors.Join(tagRows.Err(), tagRows.Close()); err != nil {
		return err
	}
	for _, r := range tagRecords {
		var titles map[string]string
		if err := json.Unmarshal(r.titles, &titles); err != nil {
			return err
		}
		title, exists := titles[name]
		if !exists {
			continue
		}
		delete(titles, name)
		var job tagJob
		if err := json.Unmarshal(r.job, &job); err != nil {
			return err
		}
		for i := range job.Failed {
			if job.Failed[i].Meeting == title || job.Failed[i].Meeting == name {
				job.Failed[i] = tagJobFailure{Meeting: name, Error: reason}
			}
		}
		s.jobs.mu.Lock()
		if live := s.jobs.last[r.caller]; live != nil && live.ID == job.ID {
			for i := range live.Failed {
				if live.Failed[i].Meeting == title || live.Failed[i].Meeting == name {
					live.Failed[i] = tagJobFailure{Meeting: name, Error: reason}
				}
			}
		}
		s.jobs.mu.Unlock()
		labels, _ := json.Marshal(titles)
		data, _ := json.Marshal(job)
		if _, err := tx.ExecContext(ctx, `UPDATE annotation_tag_job SET titles=?,job_json=?,op=CASE WHEN ? THEN ? ELSE op END WHERE caller=?`, labels, data, len(titles) == 0, []byte(`{"ops":[]}`), r.caller); err != nil {
			return err
		}
	}
	return nil
}

// Remove this meeting's response content without touching other batch targets.
// name is the meeting's annotations key; a target matches by it or by its id.
func scrubRetiredResult(raw []byte, name, reason string) ([]byte, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	id := meetingIDFromAnnotationsKey(name)
	var scrub func(any) any
	scrub = func(v any) any {
		switch item := v.(type) {
		case map[string]any:
			if target, ok := item["meetingId"].(string); ok && (target == id || target == name) {
				return map[string]any{"meetingId": target, reason: true}
			}
			for k, child := range item {
				item[k] = scrub(child)
			}
		case []any:
			for i, child := range item {
				item[i] = scrub(child)
			}
		}
		return v
	}
	return json.Marshal(scrub(value))
}
