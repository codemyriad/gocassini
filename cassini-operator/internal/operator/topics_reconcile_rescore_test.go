package operator

import (
	"context"
	"testing"
)

// The in-place rescore is topic work like the worker's: a recording that
// starts while a meeting is being scored stops it before it writes, and the
// meeting goes to the worker, which waits for the recording.
func TestTopicsARecordingThatStartsStopsTheInPlaceRescore(t *testing.T) {
	s, _ := newTopicsTestService(t)
	meeting := topicTestStaleScorer(t, s)
	s.rt.cfg.RecordingPriority = true
	s.rescoreBeforeWrite = func() {
		if !s.rt.reserveRecordSlot() {
			t.Fatal("no record slot")
		}
		t.Cleanup(s.rt.releaseRecordSlot)
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := topicRow(t, s, meeting); row.State != topicStateQueued || row.Priority != topicPriorityRescore {
		t.Fatalf("not handed to the worker: %+v", row)
	}
	if key := topicTestScorerKey(t, s, meeting); key == topicsScorerKey() {
		t.Fatal("written while a recording ran")
	}
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE opus_name=?`, meeting).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d suggestions written while a recording ran", n)
	}
	s.statsMu.Lock()
	rescored := s.stats.Rescored
	s.statsMu.Unlock()
	if rescored != 0 {
		t.Fatalf("rescored = %d", rescored)
	}
}

// The in-place rescore reads the library before it scores. A topic edited or
// retired before the write keeps what it had: scores from the older
// definition are not written under the new one, and the topic's own queued
// rescore scores it as it is now.
func TestTopicsTheInPlaceRescoreSkipsATopicThatChangedDuringIt(t *testing.T) {
	for name, change := range map[string]string{
		"edited":  `UPDATE topic_library SET definition='Wyes.',definition_sha='` + topicTextSHA("Wyes.") + `',revision=2 WHERE tag_id='tag_x'`,
		"retired": `UPDATE topic_library SET status='retired',revision=2 WHERE tag_id='tag_x'`,
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			meeting := topicTestStaleScorer(t, s)
			s.rescoreBeforeWrite = func() {
				if _, err := s.store.db.Exec(change); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE opus_name=? AND tag_id='tag_x'`, meeting).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatal("scores from the older topic were written")
			}
			if row := topicRow(t, s, meeting); row.State != topicStateDone {
				t.Fatalf("the meeting went back to waiting: %+v", row)
			}
			if key := topicTestScorerKey(t, s, meeting); key != topicsScorerKey() {
				t.Fatalf("scorer key %q: the other topics were not rescored", key)
			}
		})
	}
}
