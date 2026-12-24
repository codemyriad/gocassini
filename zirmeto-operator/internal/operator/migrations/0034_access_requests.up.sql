-- People who asked for access to a meeting holding a recording they tried to
-- import (#475). One row per person and meeting: the meeting's owner is
-- asked at most once a week by the same person.
CREATE TABLE access_requests (
  requester  TEXT NOT NULL,
  meeting_id TEXT NOT NULL,
  asked_at   TEXT NOT NULL,
  PRIMARY KEY (requester, meeting_id)
);
CREATE INDEX access_requests_by_time ON access_requests(requester, asked_at);
