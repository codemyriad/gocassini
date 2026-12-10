-- #475: the lifecycle ledger keys a meeting by its id, not by its file name.
-- A name of the form <id>.opus or <id>.json becomes <id>, and the format
-- moves to its own column. The ledger keeps tombstones of deleted meetings,
-- so this is migrated in place, never rebuilt.

-- On a new database these tables do not exist yet: the operator creates them
-- after the numbered migrations run. Create them here in the shape that code
-- gives them, so the rest of this migration has something to change.
CREATE TABLE IF NOT EXISTS meeting_lifecycle(
 name TEXT PRIMARY KEY, file_id INTEGER NOT NULL UNIQUE, document_path TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL, age_anchor TEXT NOT NULL, anchor_source TEXT NOT NULL,
 created_at_utc TEXT NOT NULL DEFAULT '', recorded_at_local TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL DEFAULT '', recorded_at_utc TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS remote_retention_operation(
 name TEXT PRIMARY KEY REFERENCES meeting_lifecycle(name), operation_json BLOB NOT NULL,
 status TEXT NOT NULL, last_error TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);

ALTER TABLE meeting_lifecycle ADD COLUMN format TEXT NOT NULL DEFAULT 'opus';

-- A meeting with rows under both formats keeps one. A row whose retention
-- operation is unfinished wins, so recovery can still finish what it began;
-- then a tombstone, so a deleted meeting cannot come back; then the
-- recording. The dropped row's completed operation goes with it.
CREATE TEMP TABLE meeting_lifecycle_dropped AS
SELECT name FROM (
  SELECT name, ROW_NUMBER() OVER (
    PARTITION BY substr(name, 1, length(name) - 5)
    ORDER BY EXISTS (SELECT 1 FROM remote_retention_operation o
                     WHERE o.name = meeting_lifecycle.name AND o.status != 'completed') DESC,
             state IN ('retiring', 'retired') DESC, name LIKE '%.opus' DESC, name
  ) AS rank
  FROM meeting_lifecycle WHERE name LIKE '%_.opus' OR name LIKE '%_.json'
) WHERE rank > 1;
DELETE FROM remote_retention_operation WHERE name IN (SELECT name FROM meeting_lifecycle_dropped);
DELETE FROM meeting_lifecycle WHERE name IN (SELECT name FROM meeting_lifecycle_dropped);
DROP TABLE meeting_lifecycle_dropped;

-- The operation journal names its meeting twice: the row's key and the
-- "name" in its JSON. Both change together. The JSON is stored as a BLOB,
-- which SQLite would read as its binary JSON format, so it is read as text.
UPDATE remote_retention_operation
SET operation_json = json_set(CAST(operation_json AS TEXT), '$.name', substr(name, 1, length(name) - 5)),
    name = substr(name, 1, length(name) - 5)
WHERE name LIKE '%_.opus' OR name LIKE '%_.json';

UPDATE meeting_lifecycle
SET format = substr(name, length(name) - 3),
    name = substr(name, 1, length(name) - 5)
WHERE name LIKE '%_.opus' OR name LIKE '%_.json';
