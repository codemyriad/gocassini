package operator

import (
	"context"
	"testing"
	"time"
)

// The annotations store has one connection. Here the job lookups go to that
// same connection, so they answer only once the scan of topic_meeting has
// let go of it: held open, every lookup waits until the test's deadline and
// the rerun is never found.
func TestTopicsStaleScanFreesTheStoreBeforeAskingTheJobDatabase(t *testing.T) {
	store := newTopicsStore(newTestAnnotationStore(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, q := range []string{
		`CREATE TABLE artifact_availability(job_id TEXT PRIMARY KEY, published_attempt INTEGER)`,
		`INSERT INTO artifact_availability(job_id,published_attempt) VALUES('job-a',2)`,
		`INSERT INTO topic_meeting(opus_name,job_id,state,priority,published_attempt,queued_at) VALUES('job-a.opus','job-a','done',2,1,1)`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	queued, err := store.requeueStale(ctx, &Store{db: store.db}, topicVersions{}, "")
	if err != nil || queued != 1 {
		t.Fatalf("queued %d: %v", queued, err)
	}
	var state string
	var priority, attempt int
	if err := store.db.QueryRow(`SELECT state,priority,published_attempt FROM topic_meeting WHERE opus_name='job-a.opus'`).Scan(&state, &priority, &attempt); err != nil {
		t.Fatal(err)
	}
	if state != topicStateQueued || priority != topicPriorityPublish || attempt != 2 {
		t.Fatalf("the rerun was not found: %s priority %d attempt %d", state, priority, attempt)
	}
}
