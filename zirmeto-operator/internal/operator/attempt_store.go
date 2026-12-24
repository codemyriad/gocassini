package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var ErrJobNotEligibleForRerun = errors.New("job is not eligible for rerun")

type JobAttempt struct {
	FilesPresent        map[string]bool `json:"files_present,omitempty"`
	JobID               string          `json:"job_id"`
	AttemptNumber       int             `json:"attempt_number"`
	TriggerKind         string          `json:"trigger_kind"`
	RequestJSON         string          `json:"request_json"`
	Stage               string          `json:"stage"`
	State               string          `json:"state"`
	ArtifactRunPath     *string         `json:"artifact_run_path"`
	ArtifactMeetingPath *string         `json:"artifact_meeting_path"`
	// ArtifactOpusPath is this attempt's sealed portable meeting,
	// runs/<job>--attempt-NNN.opus. It is immutable: no other attempt of the
	// same job can write it, which is what lets the publish worker deliver the
	// exact artifact this attempt sealed (D-583). ArtifactOpusSHA256 is that
	// file's digest.
	ArtifactOpusPath    *string `json:"artifact_opus_path"`
	ArtifactOpusSHA256  *string `json:"artifact_opus_sha256"`
	ArtifactSitePath    *string `json:"artifact_site_path"`
	Error               *string `json:"error"`
	StopReason          *string `json:"stop_reason"`
	StopRequestedAt     *string `json:"stop_requested_at"`
	StopSignalSentAt    *string `json:"stop_signal_sent_at"`
	RecordExitCode      *int    `json:"record_exit_code"`
	RecordStopDetail    *string `json:"record_stop_detail"`
	RecordLogPath       *string `json:"record_log_path"`
	BuildLogPath        *string `json:"build_log_path"`
	SealLogPath         *string `json:"seal_log_path"`
	PublishLogPath      *string `json:"publish_log_path"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
	RecordQueuedAt      *string `json:"record_queued_at"`
	RecordStartedAt     *string `json:"record_started_at"`
	RecordFinishedAt    *string `json:"record_finished_at"`
	BuildQueuedAt       *string `json:"build_queued_at"`
	BuildRetryNotBefore *string `json:"build_retry_not_before"`
	BuildDeferralCount  int     `json:"build_deferral_count"`
	BuildStartedAt      *string `json:"build_started_at"`
	BuildFinishedAt     *string `json:"build_finished_at"`
	SealQueuedAt        *string `json:"seal_queued_at"`
	SealStartedAt       *string `json:"seal_started_at"`
	SealFinishedAt      *string `json:"seal_finished_at"`
	PublishQueuedAt     *string `json:"publish_queued_at"`
	PublishStartedAt    *string `json:"publish_started_at"`
	PublishFinishedAt   *string `json:"publish_finished_at"`
	InterruptedAt       *string `json:"interrupted_at"`
	CompletedAt         *string `json:"completed_at"`
	// What the transcription and summary steps did, copied from the built
	// bundle's manifest once the attempt is built (D-854, D-814). Empty until
	// then, and for attempts built before this was recorded.
	// TranscriptionDetail is the operator's own account of a transcription it
	// dropped: a crashed build's last words, or the resource it ran out of.
	TranscriptionStatus string `json:"transcription_status,omitempty"`
	TranscriptionReason string `json:"transcription_reason,omitempty"`
	TranscriptionDetail string `json:"transcription_detail,omitempty"`
	SummaryStatus       string `json:"summary_status,omitempty"`
	SummaryReason       string `json:"summary_reason,omitempty"`
	// The models the steps ran, from the same manifest (D-816): the speech
	// model, its revision and the device it ran on, and the summary model.
	TranscriptionModel    string `json:"transcription_model,omitempty"`
	TranscriptionRevision string `json:"transcription_revision,omitempty"`
	TranscriptionDevice   string `json:"transcription_device,omitempty"`
	SummaryModel          string `json:"summary_model,omitempty"`
	// What a speaker-edit attempt was asked to do with the summary (D-814):
	// "rewrite", or empty to keep it. The Operator says which (D-816).
	SummaryMode string `json:"summary_mode,omitempty"`
	// When this attempt's summary was written (D-899): the build's model
	// call, or a speaker-edit replay's rewrite. Empty when it wrote none.
	SummaryStartedAt  string `json:"summary_started_at,omitempty"`
	SummaryFinishedAt string `json:"summary_finished_at,omitempty"`
}

func insertInitialAttemptTx(tx *sql.Tx, job Job) error {
	_, err := tx.Exec(`
INSERT INTO job_attempts (
  job_id, attempt_number, trigger_kind, request_json,
  stage, state,
  created_at, updated_at, record_queued_at, transcript_style
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.ID,
		1,
		"initial",
		job.RequestJSON,
		job.Stage,
		job.State,
		job.CreatedAt,
		job.UpdatedAt,
		stringOrNil(job.RecordQueuedAt), job.initialStyle,
	)
	if err != nil {
		return fmt.Errorf("insert initial attempt: %w", err)
	}
	return nil
}

func currentAttemptNumberTx(ctx context.Context, tx *sql.Tx, jobID string) (int, error) {
	var attemptNumber int
	if err := tx.QueryRowContext(ctx, `
SELECT current_attempt_number
FROM jobs
WHERE id = ?`, jobID).Scan(&attemptNumber); err != nil {
		return 0, fmt.Errorf("query current attempt number: %w", err)
	}
	return attemptNumber, nil
}

func (s *Store) SetAttemptStageLogPath(ctx context.Context, jobID string, attemptNumber int, stage, path string) error {
	var column string
	switch stage {
	case "record":
		column = "record_log_path"
	case "build":
		column = "build_log_path"
	case "seal":
		column = "seal_log_path"
	case "publish":
		column = "publish_log_path"
	default:
		return fmt.Errorf("unknown log stage %q", stage)
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`
UPDATE job_attempts
SET %s = ?, updated_at = ?
WHERE job_id = ? AND attempt_number = ?`, column), path, nowUTCString(), jobID, attemptNumber); err != nil {
		return fmt.Errorf("update attempt %s log path: %w", stage, err)
	}
	s.emitStateChange(ctx, "attempt.updated", jobID, attemptNumber)
	return nil
}

func (s *Store) QueueRerunAttempt(ctx context.Context, job Job, queuedAt string) (Job, error) {
	return s.queueStyledRerun(ctx, job, queuedAt, "clean")
}

func (s *Store) queueStyledRerun(ctx context.Context, job Job, queuedAt, style string) (Job, error) {
	unlock := s.lockArtifacts(job.ID)
	defer unlock()
	fresh, err := s.GetJob(ctx, job.ID)
	if err != nil {
		return Job{}, err
	}
	if deletesSourceMedia(fresh) {
		return Job{}, fmt.Errorf("%w: source media is scheduled for deletion after processing", ErrJobNotEligibleForRerun)
	}
	if s.meetingDeleted(ctx, fresh.ID) {
		return Job{}, fmt.Errorf("%w: the meeting was deleted", ErrJobNotEligibleForRerun)
	}
	if pending, expired := s.artifactAdmission(ctx, job.ID); pending || expired {
		return Job{}, ErrJobNotEligibleForRerun
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin rerun attempt: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// A rerun rebuilds from the capture, which knows nothing of the speaker
	// edits people made since. Replaying them is part of the rerun, frozen
	// here in the same transaction, or the next rerun would silently undo
	// every split and name.
	snapshot, err := speakerEditsReplaySnapshotTx(ctx, tx, job.ID)
	if err != nil {
		return Job{}, err
	}
	nextAttemptNumber, err := queueAttemptTx(ctx, tx, job.ID, triggerKindRerun, snapshot, queuedAt)
	if err != nil {
		return Job{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE job_attempts SET transcript_style=? WHERE job_id=? AND attempt_number=?", style, job.ID, nextAttemptNumber); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit rerun attempt: %w", err)
	}
	s.emitStateChange(ctx, "job.updated", job.ID, nextAttemptNumber)
	return s.GetJob(ctx, job.ID)
}

// artifactAdmission says why jobID cannot take a new attempt now: an archive
// operation (a promotion or an expiry) is journalled and not finished, a
// Nextcloud retention operation on the published meeting is not completed, or
// retention removed the capture every attempt rebuilds from. A pending check
// that cannot be read counts as pending. The caller holds the job's artifact
// lock, so neither can start between this and the attempt it queues.
func (s *Store) artifactAdmission(ctx context.Context, jobID string) (pending, sourceExpired bool) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM artifact_operations WHERE job_id=?) +
 (SELECT count(*) FROM remote_retention_operation WHERE name=? AND status!='completed')`, jobID, jobID).Scan(&n); err != nil || n != 0 {
		return true, false
	}
	return false, s.artifactSourceExpired(ctx, jobID)
}

// artifactSourceExpired reports whether retention removed jobID's capture.
func (s *Store) artifactSourceExpired(ctx context.Context, jobID string) bool {
	var source string
	_ = s.db.QueryRowContext(ctx, `SELECT source FROM artifact_availability WHERE job_id=?`, jobID).Scan(&source)
	return source == "expired"
}

// queueAttemptTx inserts the next attempt of jobID at build/queued and points
// the job at it. Every attempt kind after the first enters here: the build
// worker, its claim and the requeue dispatcher all key on build/queued with a
// run path, so a kind that skips this would never be dispatched.
func queueAttemptTx(ctx context.Context, tx *sql.Tx, jobID, kind string, speakerEdits *string, queuedAt string) (int, error) {
	var state string
	var requestJSON string
	var currentAttemptNumber int
	var artifactRunPath sql.NullString
	if err := tx.QueryRowContext(ctx, `
SELECT state, request_json, current_attempt_number, artifact_run_path
FROM jobs
WHERE id = ?`, jobID).Scan(&state, &requestJSON, &currentAttemptNumber, &artifactRunPath); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		return 0, fmt.Errorf("load job for %s: %w", kind, err)
	}
	if state != "failed" && state != "succeeded" && state != "interrupted" && state != "blocked" {
		return 0, ErrJobNotEligibleForRerun
	}

	readyRunPath := strings.TrimSpace(artifactRunPath.String)
	if readyRunPath == "" {
		return 0, ErrJobNotEligibleForRerun
	}
	// A summarize reads only the published meeting, so it is dispatched
	// under the run path even after retention removed the capture.
	if kind != triggerKindSummarize {
		manifest, err := readRunManifest(filepath.Join(readyRunPath, "cassini.json"))
		if err != nil || manifest.State != bundleStateReady || manifest.Stage != "ready" {
			return 0, ErrJobNotEligibleForRerun
		}
		if _, err := requireReadyRunBundle(readyRunPath); err != nil {
			return 0, ErrJobNotEligibleForRerun
		}
	}

	nextAttemptNumber := currentAttemptNumber + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO job_attempts (
  job_id, attempt_number, trigger_kind, request_json,
  stage, state,
  artifact_run_path, speaker_edits_json,
  created_at, updated_at, build_queued_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		jobID,
		nextAttemptNumber,
		kind,
		requestJSON,
		"build",
		"queued",
		readyRunPath,
		speakerEdits,
		queuedAt,
		queuedAt,
		queuedAt,
	); err != nil {
		return 0, fmt.Errorf("insert %s attempt: %w", kind, err)
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE jobs
SET stage = ?, state = ?,
    current_attempt_number = ?, rerun_count = ?,
    artifact_run_path = ?,
    error = NULL,
    updated_at = ?,
	    build_queued_at = ?, build_retry_not_before = NULL, build_deferral_count = 0, build_started_at = NULL, build_finished_at = NULL,
    seal_queued_at = NULL, seal_started_at = NULL, seal_finished_at = NULL,
    publish_queued_at = NULL, publish_started_at = NULL, publish_finished_at = NULL,
    interrupted_at = NULL, completed_at = NULL
WHERE id = ?`,
		"build", "queued",
		nextAttemptNumber, nextAttemptNumber-1,
		readyRunPath,
		queuedAt,
		queuedAt,
		jobID,
	); err != nil {
		return 0, fmt.Errorf("update job summary for %s: %w", kind, err)
	}
	return nextAttemptNumber, nil
}

func (s *Store) ListJobAttempts(ctx context.Context, jobID string) ([]JobAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT job_id, attempt_number, trigger_kind, request_json,
       stage, state,
       artifact_run_path, artifact_meeting_path, artifact_opus_path, artifact_opus_sha256, artifact_site_path,
       error, stop_reason, stop_requested_at, stop_signal_sent_at, record_exit_code, record_stop_detail,
       record_log_path, build_log_path, seal_log_path, publish_log_path,
       created_at, updated_at,
       record_queued_at, record_started_at, record_finished_at,
       build_queued_at, build_retry_not_before, build_deferral_count, build_started_at, build_finished_at,
       seal_queued_at, seal_started_at, seal_finished_at,
       publish_queued_at, publish_started_at, publish_finished_at,
       interrupted_at, completed_at,
       transcription_status, transcription_reason, transcription_detail, summary_status, summary_reason,
       transcription_model, transcription_revision, transcription_device, summary_model, summary_mode,
       summary_started_at, summary_finished_at
FROM job_attempts
WHERE job_id = ?
ORDER BY attempt_number DESC`, jobID)
	if err != nil {
		return nil, fmt.Errorf("query job attempts: %w", err)
	}
	defer rows.Close()

	var attempts []JobAttempt
	for rows.Next() {
		attempt, err := scanJobAttempt(rows)
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate job attempts: %w", err)
	}
	if attempts == nil {
		attempts = []JobAttempt{}
	}
	return attempts, nil
}

func scanJobAttempt(scanner rowScanner) (JobAttempt, error) {
	var attempt JobAttempt
	var artifactRunPath sql.NullString
	var artifactMeetingPath sql.NullString
	var artifactOpusPath sql.NullString
	var artifactOpusSHA256 sql.NullString
	var artifactSitePath sql.NullString
	var attemptError sql.NullString
	var stopReason sql.NullString
	var stopRequestedAt sql.NullString
	var stopSignalSentAt sql.NullString
	var recordExitCode sql.NullInt64
	var recordStopDetail sql.NullString
	var recordLogPath sql.NullString
	var buildLogPath sql.NullString
	var sealLogPath sql.NullString
	var publishLogPath sql.NullString
	var recordQueuedAt sql.NullString
	var recordStartedAt sql.NullString
	var recordFinishedAt sql.NullString
	var buildQueuedAt sql.NullString
	var buildRetryNotBefore sql.NullString
	var buildStartedAt sql.NullString
	var buildFinishedAt sql.NullString
	var sealQueuedAt sql.NullString
	var sealStartedAt sql.NullString
	var sealFinishedAt sql.NullString
	var publishQueuedAt sql.NullString
	var publishStartedAt sql.NullString
	var publishFinishedAt sql.NullString
	var interruptedAt sql.NullString
	var completedAt sql.NullString

	err := scanner.Scan(
		&attempt.JobID,
		&attempt.AttemptNumber,
		&attempt.TriggerKind,
		&attempt.RequestJSON,
		&attempt.Stage,
		&attempt.State,
		&artifactRunPath,
		&artifactMeetingPath,
		&artifactOpusPath,
		&artifactOpusSHA256,
		&artifactSitePath,
		&attemptError,
		&stopReason,
		&stopRequestedAt,
		&stopSignalSentAt,
		&recordExitCode,
		&recordStopDetail,
		&recordLogPath,
		&buildLogPath,
		&sealLogPath,
		&publishLogPath,
		&attempt.CreatedAt,
		&attempt.UpdatedAt,
		&recordQueuedAt,
		&recordStartedAt,
		&recordFinishedAt,
		&buildQueuedAt,
		&buildRetryNotBefore,
		&attempt.BuildDeferralCount,
		&buildStartedAt,
		&buildFinishedAt,
		&sealQueuedAt,
		&sealStartedAt,
		&sealFinishedAt,
		&publishQueuedAt,
		&publishStartedAt,
		&publishFinishedAt,
		&interruptedAt,
		&completedAt,
		&attempt.TranscriptionStatus,
		&attempt.TranscriptionReason,
		&attempt.TranscriptionDetail,
		&attempt.SummaryStatus,
		&attempt.SummaryReason,
		&attempt.TranscriptionModel,
		&attempt.TranscriptionRevision,
		&attempt.TranscriptionDevice,
		&attempt.SummaryModel,
		&attempt.SummaryMode,
		&attempt.SummaryStartedAt,
		&attempt.SummaryFinishedAt,
	)
	if err != nil {
		return JobAttempt{}, fmt.Errorf("scan job attempt: %w", err)
	}

	attempt.ArtifactRunPath = nullableStringPtr(artifactRunPath)
	attempt.ArtifactMeetingPath = nullableStringPtr(artifactMeetingPath)
	attempt.ArtifactOpusPath = nullableStringPtr(artifactOpusPath)
	attempt.ArtifactOpusSHA256 = nullableStringPtr(artifactOpusSHA256)
	attempt.ArtifactSitePath = nullableStringPtr(artifactSitePath)
	attempt.Error = nullableStringPtr(attemptError)
	attempt.StopReason = nullableStringPtr(stopReason)
	attempt.StopRequestedAt = nullableStringPtr(stopRequestedAt)
	attempt.StopSignalSentAt = nullableStringPtr(stopSignalSentAt)
	attempt.RecordExitCode = nullableIntPtr(recordExitCode)
	attempt.RecordStopDetail = nullableStringPtr(recordStopDetail)
	attempt.RecordLogPath = nullableStringPtr(recordLogPath)
	attempt.BuildLogPath = nullableStringPtr(buildLogPath)
	attempt.SealLogPath = nullableStringPtr(sealLogPath)
	attempt.PublishLogPath = nullableStringPtr(publishLogPath)
	attempt.RecordQueuedAt = nullableStringPtr(recordQueuedAt)
	attempt.RecordStartedAt = nullableStringPtr(recordStartedAt)
	attempt.RecordFinishedAt = nullableStringPtr(recordFinishedAt)
	attempt.BuildQueuedAt = nullableStringPtr(buildQueuedAt)
	attempt.BuildRetryNotBefore = nullableStringPtr(buildRetryNotBefore)
	attempt.BuildStartedAt = nullableStringPtr(buildStartedAt)
	attempt.BuildFinishedAt = nullableStringPtr(buildFinishedAt)
	attempt.SealQueuedAt = nullableStringPtr(sealQueuedAt)
	attempt.SealStartedAt = nullableStringPtr(sealStartedAt)
	attempt.SealFinishedAt = nullableStringPtr(sealFinishedAt)
	attempt.PublishQueuedAt = nullableStringPtr(publishQueuedAt)
	attempt.PublishStartedAt = nullableStringPtr(publishStartedAt)
	attempt.PublishFinishedAt = nullableStringPtr(publishFinishedAt)
	attempt.InterruptedAt = nullableStringPtr(interruptedAt)
	attempt.CompletedAt = nullableStringPtr(completedAt)
	return attempt, nil
}
