-- When the room's chat was told a meeting's summary was sent (#532), so it is
-- told once: on the first summary.completed the receiver accepts.
ALTER TABLE jobs ADD COLUMN summary_notice_posted_at TEXT;
