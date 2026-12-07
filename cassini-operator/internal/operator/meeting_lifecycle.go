package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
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
	if !validLifecycleKey(m.Name) || (m.Format != meetingFormatOpus && m.Format != meetingFormatJSON) || m.FileID <= 0 || m.State != "active" || m.AnchorSource == "" {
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

func (c ExAppConfig) currentOwnerMeetingPath(ctx context.Context, ref meetingRef) (string, error) {
	if !validLifecycleKey(ref.lifecycleKey()) {
		return "", fmt.Errorf("invalid meeting name")
	}
	m, ok, err := c.lifecycle.meetingLifecycle(ctx, ref.lifecycleKey())
	if err != nil {
		return "", err
	}
	if ok {
		if m.State == "retiring" || m.State == "retired" {
			return "", errMeetingRetired
		}
		return m.Path, nil
	}
	return ref.legacyArchivePath(), nil
}

// ownerPathForFileName is currentOwnerMeetingPath for a caller that holds the
// meeting as a file name of the form <id>.<ext>.
func (c ExAppConfig) ownerPathForFileName(ctx context.Context, name string) (string, error) {
	ref, ok := meetingRefFromFileName(name)
	if !ok {
		return "", fmt.Errorf("invalid meeting name")
	}
	return c.currentOwnerMeetingPath(ctx, ref)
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
	if meetingID == "" || path.Base(meetingID) != meetingID {
		return meetingLifecycle{}, false, fmt.Errorf("invalid meeting name")
	}
	for _, key := range lifecycleKeysForID(meetingID) {
		m, ok, err := s.meetingLifecycle(ctx, key)
		if err != nil {
			return meetingLifecycle{}, false, err
		}
		if ok && (m.State == "retiring" || m.State == "retired") {
			return m, true, nil
		}
	}
	return meetingLifecycle{}, false, nil
}

// meetingLifecycleByID is the lifecycle row of the meeting with this id, in
// whichever format it was published.
func (s *Store) meetingLifecycleByID(ctx context.Context, meetingID string) (meetingLifecycle, bool, error) {
	for _, key := range lifecycleKeysForID(meetingID) {
		m, ok, err := s.meetingLifecycle(ctx, key)
		if err != nil || ok {
			return m, ok, err
		}
	}
	return meetingLifecycle{}, false, nil
}

// remoteOperationPending reports whether a retention operation on the
// meeting with this id is journalled and not completed.
func (s *Store) remoteOperationPending(ctx context.Context, meetingID string) (bool, error) {
	keys := lifecycleKeysForID(meetingID)
	if len(keys) == 0 {
		return false, nil
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return false, err
	}
	var pending bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM remote_retention_operation WHERE name IN (SELECT value FROM json_each(?)) AND status!='completed')`, string(encoded)).Scan(&pending)
	return pending, err
}

// validLifecycleKeyOrEmpty passes a well-formed key through and turns
// anything else into "", which no row has.
func validLifecycleKeyOrEmpty(key string) string {
	if !validLifecycleKey(key) {
		return ""
	}
	return key
}
