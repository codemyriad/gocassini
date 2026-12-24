package operator

import (
	"context"
	"database/sql"
	"time"
)

// topicsMeetingFolderSQL is the table in topics.sqlite3 that remembers, per
// meeting with topic data, the meetings folder the archive was last listed
// with it in. It is created on every open, so a file written before it
// existed gains it without a rebuild; a rebuilt file starts it empty.
//
// folder_id is the file id of that folder (0 where the listing names no
// folder). missing_since is when a pass first found the recording gone from
// that same folder, NULL while nothing says so. The vanished-meeting pass
// (forgetVanishedMeetings) reads both.
const topicsMeetingFolderSQL = `
CREATE TABLE IF NOT EXISTS meeting_folder (
  meeting_id TEXT PRIMARY KEY,
  folder_id INTEGER NOT NULL,
  missing_since INTEGER);
`

// topicsVanishedConfirmAfter is how long a recording must stay gone from the
// folder it was last listed in before its topic data goes: two passes that
// both find it gone, at least this far apart. It is two lifetimes of the
// cached owner inventory, so the two passes never share a listing.
const topicsVanishedConfirmAfter = 2 * ownerInventoryCacheFor

// topicMeetingFolder is what meeting_folder holds for one meeting.
// missingSince is 0 while the recording is not known to be gone.
type topicMeetingFolder struct {
	folder       int64
	missingSince int64
}

// meetingFolders reads every row of meeting_folder.
func (s *topicsVectorStore) meetingFolders(ctx context.Context) (map[string]topicMeetingFolder, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT meeting_id,folder_id,COALESCE(missing_since,0) FROM meeting_folder`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]topicMeetingFolder{}
	for rows.Next() {
		var name string
		var m topicMeetingFolder
		if err := rows.Scan(&name, &m.folder, &m.missingSince); err != nil {
			return nil, err
		}
		out[name] = m
	}
	return out, rows.Err()
}

// markMeetingsListed records that a listing of the folder named the
// meetings: it is now the folder each was last seen in, and nothing says it
// is gone.
func (s *topicsVectorStore) markMeetingsListed(ctx context.Context, names []string, folder int64) error {
	return s.eachMeetingFolder(ctx, names, `INSERT INTO meeting_folder(meeting_id,folder_id,missing_since) VALUES(?1,?2,NULL)
 ON CONFLICT(meeting_id) DO UPDATE SET folder_id=excluded.folder_id, missing_since=NULL`, folder)
}

// markMeetingsFound records that a lookup found the recordings.
func (s *topicsVectorStore) markMeetingsFound(ctx context.Context, names []string) error {
	return s.eachMeetingFolder(ctx, names, `UPDATE meeting_folder SET missing_since=NULL WHERE meeting_id=?1`)
}

// markMeetingsMissing records the first pass that found the recordings gone
// from the folder they were last seen in; a later pass keeps that time.
func (s *topicsVectorStore) markMeetingsMissing(ctx context.Context, names []string, at time.Time) error {
	return s.eachMeetingFolder(ctx, names, `UPDATE meeting_folder SET missing_since=?2 WHERE meeting_id=?1 AND missing_since IS NULL`, at.Unix())
}

// forgetMeetingFolders drops the rows of the meetings.
func (s *topicsVectorStore) forgetMeetingFolders(ctx context.Context, names []string) error {
	return s.eachMeetingFolder(ctx, names, `DELETE FROM meeting_folder WHERE meeting_id=?1`)
}

// eachMeetingFolder runs query once per name, in one transaction: ?1 is the
// name and ?2 on are args.
func (s *topicsVectorStore) eachMeetingFolder(ctx context.Context, names []string, query string, args ...any) error {
	if len(names) == 0 {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, query)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, name := range names {
			if _, err := stmt.ExecContext(ctx, append([]any{name}, args...)...); err != nil {
				return err
			}
		}
		return nil
	})
}
