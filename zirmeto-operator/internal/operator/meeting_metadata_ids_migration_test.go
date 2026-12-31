package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

// releasedMeetingMetadataV2Schema is meetings.sqlite3 as released operators
// left it at user_version 2: keyed by file name, <id>.opus or <id>.json.
const releasedMeetingMetadataV2Schema = `
CREATE TABLE meeting_metadata (
  file_id     INTEGER PRIMARY KEY,
  opus_name   TEXT NOT NULL,
  date_label  TEXT NOT NULL DEFAULT '',
  entry_json  TEXT NOT NULL,
  indexed_at  TEXT NOT NULL,
  recorded_at_utc TEXT NOT NULL DEFAULT ''
);
CREATE INDEX meeting_metadata_by_name ON meeting_metadata(opus_name);
CREATE INDEX meeting_metadata_by_date ON meeting_metadata(date_label);
CREATE INDEX meeting_metadata_by_recorded_at ON meeting_metadata(recorded_at_utc);
CREATE TABLE recorded_at_file_backfill (
  opus_name       TEXT PRIMARY KEY,
  recorded_at_utc TEXT NOT NULL,
  state           TEXT NOT NULL DEFAULT 'pending',
  attempts        INTEGER NOT NULL DEFAULT 0,
  retry_at        INTEGER NOT NULL DEFAULT 0,
  last_error      TEXT NOT NULL DEFAULT '',
  updated_at      TEXT NOT NULL,
  last_error_code   TEXT NOT NULL DEFAULT '',
  last_error_params TEXT NOT NULL DEFAULT ''
);
CREATE INDEX recorded_at_file_backfill_due ON recorded_at_file_backfill(state, retry_at);
CREATE TABLE recorded_at_file_backfill_control (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  paused     INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL DEFAULT ''
);
` + roomNamesSchema + `
PRAGMA user_version = 2;`

// A released version 2 database moves to version 3 on open: every row keyed
// by its meeting id with the format beside it, room names untouched, and work
// queued for a transcript dropped where the same id has a recording.
func TestMeetingMetadataV2MovesToMeetingIDs(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), meetingMetadataFilename)
	old, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(releasedMeetingMetadataV2Schema); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO meeting_metadata(file_id,opus_name,date_label,entry_json,indexed_at) VALUES
		  (1,'A.opus','2026-10-21 10:00','{"id":"A","audioPath":"./meetings/A.opus"}','2026-10-21T10:00:00Z'),
		  (2,'B.json','2026-10-22 10:00','{"id":"B","meetingPath":"./meetings/B.json"}','2026-10-22T10:00:00Z'),
		  (3,'A.json','2026-10-21 10:00','{"id":"A","meetingPath":"./meetings/A.json"}','2026-10-20T10:00:00Z')`,
		`INSERT INTO recorded_at_file_backfill(opus_name,recorded_at_utc,state,updated_at) VALUES
		  ('A.opus','2026-10-21T10:00:00Z','pending','now'),
		  ('A.json','2026-10-21T10:00:00Z','needed','now'),
		  ('C.json','2026-10-23T10:00:00Z','needed','now')`,
		`INSERT INTO room_names(room_id,custom_name,updated_at) VALUES('room1','Standup','now')`,
	} {
		if _, err := old.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	s, err := openMeetingMetadataStore(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("version = %d %v", version, err)
	}
	rows := map[int64]string{}
	list, err := s.db.Query(`SELECT file_id, meeting_id || ' ' || format FROM meeting_metadata`)
	if err != nil {
		t.Fatal(err)
	}
	for list.Next() {
		var id int64
		var key string
		if err := list.Scan(&id, &key); err != nil {
			t.Fatal(err)
		}
		rows[id] = key
	}
	list.Close()
	if rows[1] != "A opus" || rows[2] != "B json" || rows[3] != "A json" || len(rows) != 3 {
		t.Fatalf("metadata rows = %v", rows)
	}
	// The newest row for an id decides its format and its file.
	if format, ok, err := s.formatOf(ctx, "A"); err != nil || !ok || format != meetingFormatOpus {
		t.Fatalf("format of A = %q %v %v", format, ok, err)
	}
	if fileID, err := s.FileIDFor(ctx, "A"); err != nil || fileID != 1 {
		t.Fatalf("file of A = %d %v", fileID, err)
	}
	queued := map[string]string{}
	work, err := s.db.Query(`SELECT meeting_id, state FROM recorded_at_file_backfill`)
	if err != nil {
		t.Fatal(err)
	}
	for work.Next() {
		var id, state string
		if err := work.Scan(&id, &state); err != nil {
			t.Fatal(err)
		}
		queued[id] = state
	}
	work.Close()
	if len(queued) != 2 || queued["A"] != "pending" || queued["C"] != "needed" {
		t.Fatalf("queued = %v", queued)
	}
	var room string
	if err := s.db.QueryRow(`SELECT custom_name FROM room_names WHERE room_id='room1'`).Scan(&room); err != nil || room != "Standup" {
		t.Fatalf("room name = %q %v", room, err)
	}
	// The renamed index serves the new key, and a write lands.
	if err := s.Put(ctx, 4, meetingRef{ID: "D", Format: meetingFormatOpus}, json.RawMessage(`{"id":"D","audioPath":"./meetings/D.opus"}`)); err != nil {
		t.Fatalf("put after migration: %v", err)
	}
	s.Close()
	again, err := openMeetingMetadataStore(file, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer again.Close()
	var count int
	if err := again.db.QueryRow(`SELECT count(*) FROM meeting_metadata WHERE meeting_id IN ('A','B','D')`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("rows after reopen = %d %v", count, err)
	}
}
