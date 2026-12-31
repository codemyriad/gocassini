-- Existing unfinished attempts used implicit Verbatim. New work supplies its snapshot.
ALTER TABLE job_attempts ADD COLUMN transcript_style TEXT NOT NULL DEFAULT 'verbatim';
ALTER TABLE import_jobs ADD COLUMN transcript_style TEXT NOT NULL DEFAULT 'verbatim';
