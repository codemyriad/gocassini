-- An uploaded audio recording, built into a meeting here (#505), next to the
-- portable meetings imported whole.
--
-- kind is "meeting" (a portable Cassini file, as before) or "audio" (a raw
-- recording to transcribe and summarise). It is fixed when the upload is
-- registered, like its sharing, so staged bytes are never reinterpreted.
-- audio_title and audio_recorded_at_utc are what the person entered before
-- uploading: the meeting's title, and when it started (RFC 3339 UTC, or empty
-- when not given). Both are empty for a portable meeting, whose file says.
ALTER TABLE import_jobs ADD COLUMN kind TEXT NOT NULL DEFAULT 'meeting';
ALTER TABLE import_jobs ADD COLUMN audio_title TEXT NOT NULL DEFAULT '';
ALTER TABLE import_jobs ADD COLUMN audio_recorded_at_utc TEXT NOT NULL DEFAULT '';
