ALTER TABLE jobs DROP COLUMN summary_notice_posted_at;
ALTER TABLE jobs DROP COLUMN summary_sent_queued_at;
ALTER TABLE jobs DROP COLUMN summary_sent_reason;
ALTER TABLE jobs DROP COLUMN summary_sent_host;

ALTER TABLE event_outbox DROP COLUMN notice_reason;
ALTER TABLE event_outbox DROP COLUMN notice_host;
ALTER TABLE event_outbox DROP COLUMN job_id;
