package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// A meeting's content id names the recording it holds: mtg_ and the digest of
// its audio, carried in the file's CASSINI_MEETING_ID tag and the same in
// every copy (#475). The meeting id names one meeting in this archive. The
// meeting_content table maps one to the other, so an import of a recording
// the archive already holds is found and refused instead of stored twice.

// recordMeetingContent records which recording a meeting holds. A meeting
// keeps one content id: recording it again replaces the old one.
func (s *Store) recordMeetingContent(ctx context.Context, meetingID, contentID string) error {
	if err := checkMeetingID(meetingID); err != nil {
		return err
	}
	if !validContentID(contentID) {
		return fmt.Errorf("invalid content id %q", contentID)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO meeting_content(meeting_id,content_id) VALUES(?,?)
ON CONFLICT(meeting_id) DO UPDATE SET content_id=excluded.content_id`, meetingID, contentID)
	return err
}

// meetingsWithContent lists the meetings, oldest id first, that hold this
// recording and have not been deleted or expired.
func (s *Store) meetingsWithContent(ctx context.Context, contentID string) ([]string, error) {
	return s.queryMeetingsWithContent(ctx, contentID, "")
}

// importHoldersOfContent is meetingsWithContent without the meetings of
// imports that ended cancelled or failed. Such an import can have delivered
// its meeting before it stopped, usually shared with nobody: counting it
// would refuse every later import of the recording, the importer's own
// included, as held by a meeting nobody can open, and leave nobody to ask for
// access. One whose sharing failed partway may be open to some people
// already; importing the recording again then makes a second meeting, which
// is the lesser harm. A retried import counts again once it is no longer
// cancelled or failed. Only the import duplicate check and access requests
// use it; which meeting a file belongs to still counts every holder.
func (s *Store) importHoldersOfContent(ctx context.Context, contentID string) ([]string, error) {
	return s.queryMeetingsWithContent(ctx, contentID, `
AND NOT EXISTS (SELECT 1 FROM import_jobs j WHERE j.id=c.meeting_id AND j.state IN ('`+importStateCanceled+`','`+importStateFailed+`'))`)
}

func (s *Store) queryMeetingsWithContent(ctx context.Context, contentID, filter string) ([]string, error) {
	if !validContentID(contentID) {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.meeting_id FROM meeting_content c
LEFT JOIN meeting_lifecycle l ON l.name=c.meeting_id
WHERE c.content_id=? AND COALESCE(l.state,'active')='active'`+filter+`
ORDER BY c.meeting_id`, contentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// meetingsWithKnownContent is the set of meetings whose content id is
// recorded, retired ones included.
func (s *Store) meetingsWithKnownContent(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT meeting_id FROM meeting_content`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		known[id] = true
	}
	return known, rows.Err()
}

// duplicatedContent lists each recording held by more than one live meeting,
// with the meetings that hold it.
func (s *Store) duplicatedContent(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.content_id,c.meeting_id FROM meeting_content c
LEFT JOIN meeting_lifecycle l ON l.name=c.meeting_id
WHERE COALESCE(l.state,'active')='active'
  AND c.content_id IN (SELECT c2.content_id FROM meeting_content c2
    LEFT JOIN meeting_lifecycle l2 ON l2.name=c2.meeting_id
    WHERE COALESCE(l2.state,'active')='active'
    GROUP BY c2.content_id HAVING COUNT(*)>1)
ORDER BY c.content_id,c.meeting_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dups := map[string][]string{}
	for rows.Next() {
		var content, id string
		if err := rows.Scan(&content, &id); err != nil {
			return nil, err
		}
		dups[content] = append(dups[content], id)
	}
	return dups, rows.Err()
}

// forgetMeetingContent drops a retired meeting's content id, so the recording
// may be imported again, and the access requests for it.
func (s *Store) forgetMeetingContent(ctx context.Context, meetingID string) error {
	if err := checkMeetingID(meetingID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM meeting_content WHERE meeting_id=?`, meetingID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM access_requests WHERE meeting_id=?`, meetingID)
	return err
}

// doneImportWithContent is the import that delivered the recording with this
// content id, when one did: an imported meeting's id is its import's.
func (s *Store) doneImportWithContent(ctx context.Context, contentID string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM import_jobs WHERE state=? AND content_id=? AND delivered_name!='' ORDER BY updated_at DESC LIMIT 1`, importStateDone, contentID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}
