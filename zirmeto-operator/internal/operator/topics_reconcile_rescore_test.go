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
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE meeting_id=?`, meeting).Scan(&n); err != nil {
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
			if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE meeting_id=? AND tag_id='tag_x'`, meeting).Scan(&n); err != nil {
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

// The worker scores a meeting from the library it read before the embed. A
// topic edited while that ran must not get scores from its older definition,
// and since its own rescore may already have passed this meeting (not done
// yet then), the topic is queued for a rescore again.
func TestTopicsTheWorkerSkipsATopicThatChangedWhileTheMeetingWasScored(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged", true: "edited"}[edited], func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			ctx := context.Background()
			name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
			sha := topicTextSHA("Exes.")
			if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, sha); err != nil {
				t.Fatal(err)
			}
			versions, err := s.currentVersions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			row, ok, err := s.store.claimNext(ctx, true)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			inputs := topicScoringInputs{Topics: []topicForScoring{{TagID: "tag_x", DefinitionSHA: sha, Vector: []float32{1, 0, 0, 0}}}, Controls: [][]float32{{0, 0, 0, 1}}}
			scores := scoreMeetingTopics([]topicPassage{{WordCount: 90, Vector: []float32{1, 0, 0, 0}}}, inputs)
			if !scores[0].Decision.qualifies() {
				t.Fatal("setup: the topic must be suggested")
			}
			if edited {
				if _, err := s.store.db.Exec(`UPDATE topic_library SET definition='Wyes.',definition_sha=?,revision=2 WHERE tag_id='tag_x'`, topicTextSHA("Wyes.")); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.store.finishMeeting(ctx, row, s.vectors.generation, topicEmbedResult{EmbedKey: "k1", PayloadSHA256: "p1", Versions: versions}, scores); err != nil {
				t.Fatal(err)
			}
			if got := topicRow(t, s, name); got.State != topicStateDone {
				t.Fatalf("the meeting must be done: %+v", got)
			}
			var n int
			if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE meeting_id=? AND tag_id='tag_x'`, name).Scan(&n); err != nil {
				t.Fatal(err)
			}
			queue, err := s.store.rescoreQueue(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, queued := queue["tag_x"]
			if edited && (n != 0 || !queued) {
				t.Fatalf("an edited topic: %d suggestions written, rescore queued %v", n, queued)
			}
			if !edited && (n != 1 || queued) {
				t.Fatalf("an unchanged topic: %d suggestions written, rescore queued %v", n, queued)
			}
		})
	}
}
