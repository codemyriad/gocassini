package operator

import (
	"context"
	"fmt"
	"testing"
)

// topicTestMoreTopics adds active topics with definition vectors, so that a
// meeting is scored against several.
func topicTestMoreTopics(t *testing.T, s *topicsService, ids ...string) {
	t.Helper()
	ctx := context.Background()
	versions, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		definition := "About " + id + "."
		sha := topicTextSHA(definition)
		if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES(?,?,?,?,?,'active','manual',1,'a',1,'a',1)`, id, id, id, definition, sha); err != nil {
			t.Fatal(err)
		}
		if err := s.store.putTextVector(ctx, topicTextDefinition, sha, versions, []float32{1, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
	}
}

// topicTestStartRecordingAt reserves a record slot while the topic at index
// at is scored, and records which topics scoring reached.
func topicTestStartRecordingAt(t *testing.T, s *topicsService, at int) *[]int {
	t.Helper()
	s.rt.cfg.RecordingPriority = true
	var reached []int
	s.beforeScoringTopic = func(i int) {
		reached = append(reached, i)
		if i != at {
			return
		}
		if !s.rt.reserveRecordSlot() {
			t.Fatal("no record slot")
		}
		t.Cleanup(s.rt.releaseRecordSlot)
	}
	return &reached
}

// A recording that starts while the in-place rescore scores a meeting stops
// the scoring at the next topic, not after the whole library, and the
// meeting goes to the worker.
func TestTopicsARecordingThatStartsDuringTheInPlaceScoringStopsIt(t *testing.T) {
	s, _ := newTopicsTestService(t)
	meeting := topicTestStaleScorer(t, s)
	topicTestMoreTopics(t, s, "tag_y", "tag_z", "tag_w")
	reached := topicTestStartRecordingAt(t, s, 1)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(*reached) != "[0 1]" {
		t.Fatalf("scored topics %v after the recording started", *reached)
	}
	if row := topicRow(t, s, meeting); row.State != topicStateQueued || row.Priority != topicPriorityRescore {
		t.Fatalf("not handed to the worker: %+v", row)
	}
	if key := topicTestScorerKey(t, s, meeting); key == topicsScorerKey() {
		t.Fatal("written while a recording ran")
	}
}

// The worker's scoring stops the same way: the meeting waits for the
// recording with no attempt charged, and nothing is written.
func TestTopicsARecordingThatStartsDuringTheWorkersScoringStopsIt(t *testing.T) {
	s, _ := newTopicsTestService(t)
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	topicTestMoreTopics(t, s, "tag_x", "tag_y", "tag_z", "tag_w")
	reached := topicTestStartRecordingAt(t, s, 1)
	s.runOnce(context.Background())
	if fmt.Sprint(*reached) != "[0 1]" {
		t.Fatalf("scored topics %v after the recording started", *reached)
	}
	row := topicRow(t, s, name)
	if row.State != topicStateQueued || row.Attempts != 0 {
		t.Fatalf("the meeting does not wait for the recording: %+v", row)
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE meeting_id=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d suggestions written while a recording ran", n)
	}
	s.statsMu.Lock()
	preemptions := s.stats.Preemptions
	s.statsMu.Unlock()
	if preemptions != 1 {
		t.Fatalf("preemptions = %d", preemptions)
	}
}

// topicTestLastTopic is the index of the last topic a meeting is scored
// against.
func topicTestLastTopic(t *testing.T, s *topicsService) int {
	t.Helper()
	ctx := context.Background()
	versions, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inputs, ready, err := s.store.scoringInputs(ctx, versions)
	if err != nil || !ready || len(inputs.Topics) == 0 {
		t.Fatalf("scoring inputs: ready=%t topics=%d %v", ready, len(inputs.Topics), err)
	}
	return len(inputs.Topics) - 1
}

// A recording that starts during the last topic finds no next topic to stop
// at: the worker's write stops instead, and the meeting waits for the
// recording as it does when stopped between two topics.
func TestTopicsARecordingThatStartsDuringTheWorkersLastTopicStopsTheWrite(t *testing.T) {
	s, _ := newTopicsTestService(t)
	topicTestMoreTopics(t, s, "tag_x", "tag_y")
	// A first meeting gives the control definitions their vectors.
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(context.Background())
	name := publishTopicTestMeeting(t, s, "job-b", "transcript B", 1)
	last := topicTestLastTopic(t, s)
	reached := topicTestStartRecordingAt(t, s, last)
	s.runOnce(context.Background())
	if len(*reached) != last+1 {
		t.Fatalf("scored topics %v, want all %d", *reached, last+1)
	}
	row := topicRow(t, s, name)
	if row.State != topicStateQueued || row.Attempts != 0 {
		t.Fatalf("marked done while a recording ran: %+v", row)
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE meeting_id=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d suggestions written while a recording ran", n)
	}
	s.statsMu.Lock()
	preemptions := s.stats.Preemptions
	s.statsMu.Unlock()
	if preemptions != 1 {
		t.Fatalf("preemptions = %d", preemptions)
	}
}

// The in-place rescore writes under the same context, so a recording that
// starts during its last topic hands the meeting to the worker unwritten.
func TestTopicsARecordingThatStartsDuringTheInPlaceLastTopicStopsTheWrite(t *testing.T) {
	s, _ := newTopicsTestService(t)
	meeting := topicTestStaleScorer(t, s)
	topicTestMoreTopics(t, s, "tag_y", "tag_z")
	last := topicTestLastTopic(t, s)
	reached := topicTestStartRecordingAt(t, s, last)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*reached) != last+1 {
		t.Fatalf("scored topics %v, want all %d", *reached, last+1)
	}
	if row := topicRow(t, s, meeting); row.State != topicStateQueued || row.Priority != topicPriorityRescore {
		t.Fatalf("not handed to the worker: %+v", row)
	}
	if key := topicTestScorerKey(t, s, meeting); key == topicsScorerKey() {
		t.Fatal("written while a recording ran")
	}
}
