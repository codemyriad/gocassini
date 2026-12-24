-- Back to keying the lifecycle ledger by file name, <id>.<format>. A row
-- dropped on the way up, the active twin of a tombstone, is not restored.
UPDATE remote_retention_operation
SET operation_json = json_set(CAST(operation_json AS TEXT), '$.name', name || '.' || COALESCE(
      (SELECT l.format FROM meeting_lifecycle l WHERE l.name = remote_retention_operation.name), 'opus')),
    name = name || '.' || COALESCE(
      (SELECT l.format FROM meeting_lifecycle l WHERE l.name = remote_retention_operation.name), 'opus');

UPDATE meeting_lifecycle SET name = name || '.' || format;

ALTER TABLE meeting_lifecycle DROP COLUMN format;
