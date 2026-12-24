package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

var meetingProjectionLocks keyedLocks

var errMeetingRetired = errors.New("meeting has expired")

type meetingLifecycle struct {
	CreatedAtUTC    string `json:"createdAtUtc"`
	RecordedAtLocal string `json:"recordedAtLocal"`
	RecordedAtUTC   string `json:"recordedAtUtc,omitempty"`
	// Name is the meeting id (migration 0032), Format its file's format.
	Name         string        `json:"name"`
	Format       meetingFormat `json:"format"`
	FileID       int64         `json:"fileId"`
	Path         string        `json:"documentPath"`
	State        string        `json:"state"`
	Anchor       string        `json:"ageAnchor"`
	AnchorSource string        `json:"anchorSource"`
	// Reason distinguishes why a tombstone exists: "expired" for retention
	// expiry, "deleted" for a user-initiated delete. Legacy rows carry "".
	Reason string `json:"reason,omitempty"`
}

// retireReasonLabel is the user-facing word for a tombstoned meeting.
// Rows written before the reason column existed are retention expiries.
func retireReasonLabel(reason string) string {
	if reason == meetingRetireReasonDeleted {
		return meetingRetireReasonDeleted
	}
	return meetingRetireReasonExpired
}

const (
	meetingRetireReasonExpired = "expired"
	meetingRetireReasonDeleted = "deleted"
)

func (s *Store) ensureMeetingLifecycleSchema() error {
	// Migration 0032 creates these tables first on a real store; this keeps
	// the same shape for one opened without the numbered migrations.
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS meeting_lifecycle(
 name TEXT PRIMARY KEY, format TEXT NOT NULL DEFAULT 'opus', file_id INTEGER NOT NULL UNIQUE, document_path TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL, age_anchor TEXT NOT NULL,
 anchor_source TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS remote_retention_operation(
 name TEXT PRIMARY KEY REFERENCES meeting_lifecycle(name), operation_json BLOB NOT NULL,
 status TEXT NOT NULL, last_error TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);`)
	if err != nil {
		return err
	}
	for _, column := range []string{"created_at_utc", "recorded_at_local", "reason", "recorded_at_utc"} {
		var present int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('meeting_lifecycle') WHERE name=?`, column).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := s.db.Exec(`ALTER TABLE meeting_lifecycle ADD COLUMN ` + column + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) meetingLifecycle(ctx context.Context, name string) (meetingLifecycle, bool, error) {
	var m meetingLifecycle
	if s == nil {
		return m, false, nil
	}
	err := s.db.QueryRowContext(ctx, `SELECT name,format,file_id,document_path,state,age_anchor,anchor_source,created_at_utc,recorded_at_local,recorded_at_utc,reason FROM meeting_lifecycle WHERE name=?`, validLifecycleKeyOrEmpty(name)).Scan(&m.Name, &m.Format, &m.FileID, &m.Path, &m.State, &m.Anchor, &m.AnchorSource, &m.CreatedAtUTC, &m.RecordedAtLocal, &m.RecordedAtUTC, &m.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

// Adoption is an explicit operation after verifying managed provenance. A
// conflicting file ID/anchor cannot silently replace an existing logical record.
func (s *Store) adoptMeetingLifecycle(ctx context.Context, m meetingLifecycle) error {
	if !validMeetingID(m.Name) || (m.Format != meetingFormatOpus && m.Format != meetingFormatJSON) || m.FileID <= 0 || m.State != "active" || m.AnchorSource == "" {
		return fmt.Errorf("invalid managed meeting lifecycle")
	}
	if err := retentionLeafPath(m.Path); err != nil {
		return err
	}
	if _, err := time.Parse(time.RFC3339Nano, m.Anchor); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO meeting_lifecycle(name,format,file_id,document_path,state,age_anchor,anchor_source,created_at_utc,recorded_at_local,recorded_at_utc,reason) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(name) DO NOTHING`, m.Name, m.Format, m.FileID, m.Path, m.State, m.Anchor, m.AnchorSource, m.CreatedAtUTC, m.RecordedAtLocal, m.RecordedAtUTC, m.Reason)
	if err != nil {
		return err
	}
	current, _, err := s.meetingLifecycle(ctx, m.Name)
	if err != nil {
		return err
	}
	if current.FileID != m.FileID || current.Anchor != m.Anchor {
		return fmt.Errorf("managed meeting identity or original age conflicts")
	}
	return nil
}

// ownerMeetingFile is where the owner's archive keeps the meeting with this
// id: the path its lifecycle row records; or else the file with the Nextcloud
// id the metadata index records, as the last archive listing names it; or
// else, for a file from before readable names, <id>.<ext> in the format the
// index records, a recording when nothing knows it.
func (c ExAppConfig) ownerMeetingFile(ctx context.Context, meetingID string) (string, error) {
	return c.ownerMeetingFileAs(ctx, meetingRef{ID: meetingID})
}

// ownerMeetingFileAs is ownerMeetingFile for a caller that already knows the
// meeting's format from the archive's own listing: without a ledger row, that
// format names the file, before the metadata index's guess. A process that
// opens no metadata index (the backfill commands) relies on it to find a
// transcript-only meeting.
func (c ExAppConfig) ownerMeetingFileAs(ctx context.Context, meeting meetingRef) (string, error) {
	meetingID := meeting.ID
	if !validMeetingID(meetingID) {
		return "", fmt.Errorf("invalid meeting name")
	}
	if c.lifecycle != nil {
		m, ok, err := c.lifecycle.meetingLifecycle(ctx, meetingID)
		if err != nil {
			return "", err
		}
		if ok {
			if m.State == "retiring" || m.State == "retired" {
				return "", errMeetingRetired
			}
			return m.Path, nil
		}
	}
	// No ledger row: the metadata index may know the file's Nextcloud id,
	// and the last archive listing what that file is called now.
	if c.meetingMetadata != nil {
		fileID, err := c.meetingMetadata.FileIDFor(ctx, meetingID)
		if err != nil {
			return "", err
		}
		if name, ok := c.cachedOwnerName(fileID); ok {
			return ncRecordingsRoot + "/meetings/" + name, nil
		}
	}
	if meeting.Format != "" {
		return meeting.legacyArchivePath(), nil
	}
	ref := meetingRef{ID: meetingID, Format: meetingFormatOpus}
	if c.meetingMetadata != nil {
		format, ok, err := c.meetingMetadata.formatOf(ctx, meetingID)
		if err != nil {
			return "", err
		}
		if ok {
			ref.Format = format
		}
	}
	return ref.legacyArchivePath(), nil
}

// meetingNotRetiredByID answers errMeetingRetired while the meeting with this id
// is expired or deleted, in whichever format it was published. After #475 a
// meeting is one lifecycle row per id, so the check is per id already.
func (c ExAppConfig) meetingNotRetiredByID(ctx context.Context, meetingID string) error {
	_, retired, err := c.lifecycle.retiredMeeting(ctx, meetingID)
	if err != nil {
		return err
	}
	if retired {
		return errMeetingRetired
	}
	return nil
}

// retiredMeetingReasonByID answers why the meeting with this id is tombstoned —
// "expired" or "deleted" — and "" while it is still served, or when the
// ledger cannot be read (the caller is only labelling an outcome).
func (c ExAppConfig) retiredMeetingReasonByID(ctx context.Context, meetingID string) string {
	m, retired, err := c.lifecycle.retiredMeeting(ctx, meetingID)
	if err != nil {
		log.Printf("retired meeting reason meeting=%s: %v", meetingID, err)
		return ""
	}
	if !retired {
		return ""
	}
	return retireReasonLabel(m.Reason)
}

// retiredMeeting finds the tombstone of the meeting with this id, if any.
func (s *Store) retiredMeeting(ctx context.Context, meetingID string) (meetingLifecycle, bool, error) {
	if !validMeetingID(meetingID) {
		return meetingLifecycle{}, false, fmt.Errorf("invalid meeting name")
	}
	m, ok, err := s.meetingLifecycle(ctx, meetingID)
	if err != nil || !ok || (m.State != "retiring" && m.State != "retired") {
		return meetingLifecycle{}, false, err
	}
	return m, true, nil
}

// meetingLifecycleByID is the lifecycle row of the meeting with this id, or
// none for a malformed id.
func (s *Store) meetingLifecycleByID(ctx context.Context, meetingID string) (meetingLifecycle, bool, error) {
	if !validMeetingID(meetingID) {
		return meetingLifecycle{}, false, nil
	}
	return s.meetingLifecycle(ctx, meetingID)
}

// remoteOperationPending reports whether a retention operation on the
// meeting with this id is journalled and not completed.
func (s *Store) remoteOperationPending(ctx context.Context, meetingID string) (bool, error) {
	if !validMeetingID(meetingID) {
		return false, nil
	}
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM remote_retention_operation WHERE name=? AND status!='completed')`, meetingID).Scan(&pending)
	return pending, err
}

// validLifecycleKeyOrEmpty passes a well-formed key through and turns
// anything else into "", which no row has.
func validLifecycleKeyOrEmpty(key string) string {
	if !validMeetingID(key) {
		return ""
	}
	return key
}

// meetingLifecyclesByFileID is every lifecycle row, by its file's Nextcloud
// id: which meeting each archive file holds, whatever it is called.
func (s *Store) meetingLifecyclesByFileID(ctx context.Context) (map[int64]meetingLifecycle, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name,format,file_id,document_path,state FROM meeting_lifecycle WHERE file_id>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]meetingLifecycle{}
	for rows.Next() {
		var m meetingLifecycle
		if err := rows.Scan(&m.Name, &m.Format, &m.FileID, &m.Path, &m.State); err != nil {
			return nil, err
		}
		out[m.FileID] = m
	}
	return out, rows.Err()
}

// moveMeetingLifecyclePath records that a meeting's file is now at to: it
// was renamed or moved in the meetings folder, and kept its file id. Only a
// row still at from with that file id moves, so a concurrent change wins.
func (s *Store) moveMeetingLifecyclePath(ctx context.Context, meetingID string, fileID int64, from, to string) error {
	if err := checkMeetingID(meetingID); err != nil {
		return err
	}
	if err := retentionLeafPath(to); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE meeting_lifecycle SET document_path=? WHERE name=? AND file_id=? AND document_path=?`, to, meetingID, fileID, from)
	return err
}

// retargetMeetingLifecycle records that a meeting's file is now another
// file: a re-run delivered it in the other format, or a delivery made a new
// file for one deleted from the archive. Only an active row moves, and only
// from the file the caller saw.
func (s *Store) retargetMeetingLifecycle(ctx context.Context, meetingID string, fromFileID, toFileID int64, toPath string, format meetingFormat) error {
	if err := checkMeetingID(meetingID); err != nil {
		return err
	}
	if err := retentionLeafPath(toPath); err != nil {
		return err
	}
	if toFileID <= 0 || (format != meetingFormatOpus && format != meetingFormatJSON) {
		return fmt.Errorf("retarget meeting %s: invalid file %d or format %q", meetingID, toFileID, format)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE meeting_lifecycle SET file_id=?, document_path=?, format=? WHERE name=? AND file_id=? AND state='active'`, toFileID, toPath, string(format), meetingID, fromFileID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("retarget meeting %s: no active row for file %d", meetingID, fromFileID)
	}
	return nil
}
