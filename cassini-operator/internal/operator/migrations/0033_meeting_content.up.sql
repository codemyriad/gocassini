-- Which recording each meeting holds (#475): its content id, mtg_ followed by
-- the digest of its audio, the same for every copy of the recording. An
-- import whose content id a meeting already has is the same recording, and
-- is refused rather than stored twice.
--
-- Not unique: archives from before this table may already hold the same
-- recording twice, and those must still be recorded and reported.
CREATE TABLE meeting_content (
  meeting_id TEXT PRIMARY KEY,
  content_id TEXT NOT NULL
);
CREATE INDEX meeting_content_by_content ON meeting_content(content_id);

-- The meeting a duplicate import found, so the importer can be pointed at
-- it, or (when they cannot see it) its owner asked for access.
ALTER TABLE import_jobs ADD COLUMN duplicate_of TEXT NOT NULL DEFAULT '';
