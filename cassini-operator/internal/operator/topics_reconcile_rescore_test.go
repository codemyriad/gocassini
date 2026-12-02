package operator

import (
	"context"
	"encoding/json"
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

// The in-place rescore reads the library before it scores. A topic edited,
// retired or given a new gate before the write keeps what it had: scores
// from the older definition or gate are not written under the new one, and
// the topic's own queued rescore scores it as it is now.
func TestTopicsTheInPlaceRescoreSkipsATopicThatChangedDuringIt(t *testing.T) {
	exec := func(q string) func(*testing.T, *topicsService) {
		return func(t *testing.T, s *topicsService) {
			if _, err := s.store.db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, change := range map[string]func(*testing.T, *topicsService){
		"edited":  exec(`UPDATE topic_library SET definition='Wyes.',definition_sha='` + topicTextSHA("Wyes.") + `',revision=2 WHERE tag_id='tag_x'`),
		"retired": exec(`UPDATE topic_library SET status='retired',revision=2 WHERE tag_id='tag_x'`),
		"given a new gate": func(t *testing.T, s *topicsService) {
			versions, err := s.currentVersions(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			gate := topicGate{
				Threshold: topicScorerDefaults.Threshold + 0.05, Margin: topicScorerDefaults.Margin,
				DefinitionSHA: topicTextSHA("Exes."), ModelRevision: versions.ModelRevision, RecipeVersion: versions.RecipeVersion,
				GlobalKey: topicsScorerKey(), Rule: topicGateRule,
			}
			if !gate.fitted() || !gate.appliesTo(topicForScoring{TagID: "tag_x", DefinitionSHA: gate.DefinitionSHA}, versions) {
				t.Fatal("setup: the gate does not change the topic's scorer key")
			}
			raw, err := json.Marshal(gate)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`INSERT INTO topic_meta(key,value) VALUES(?,?)`, topicGateMetaPrefix+"tag_x", string(raw)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			meeting := topicTestStaleScorer(t, s)
			s.rescoreBeforeWrite = func() { change(t, s) }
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
