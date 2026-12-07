package operator

import (
	"context"
	"testing"
)

// topicTestDirectVerdicts counts tag_x's direct confirmations on a meeting.
func topicTestDirectVerdicts(t *testing.T, s *topicsService, name string) int {
	t.Helper()
	var n int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_verdict WHERE meeting_id=? AND tag_id='tag_x' AND source=?`, name, topicVerdictSourceDirect).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A topic renamed while a meeting is scored is matched to the meeting's tags
// by its new name. The meeting carries another tag with the topic's old
// name: that is not the topic, so it is suggested, not confirmed.
func TestTopicsTheInPlaceRescoreMatchesARenamedTopicByItsNewName(t *testing.T) {
	s, _ := newTopicsTestService(t)
	meeting := topicTestStaleScorer(t, s)
	if err := s.store.Record(context.Background(), meeting, guardTestDoc(1, "tag_local", "X")); err != nil {
		t.Fatal(err)
	}
	s.rescoreBeforeWrite = func() {
		if _, err := s.store.db.Exec(`UPDATE topic_library SET label='Y',label_folded='y',revision=2 WHERE tag_id='tag_x'`); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := topicTestDirectVerdicts(t, s, meeting); n != 0 {
		t.Fatal("the renamed topic was confirmed on a tag that carries its old name")
	}
	var state string
	if err := s.store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE meeting_id=? AND tag_id='tag_x'`, meeting).Scan(&state); err != nil || state != topicSuggestionPending {
		t.Fatalf("the renamed topic is not suggested: %q %v", state, err)
	}
}

// The worker writes through the same step: a topic renamed after the
// library was read is not confirmed on its old name either.
func TestTopicsTheWorkerMatchesARenamedTopicByItsNewName(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	sha := topicTextSHA("Exes.")
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, sha); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Record(ctx, name, guardTestDoc(1, "tag_local", "X")); err != nil {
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
	inputs := topicScoringInputs{Topics: []topicForScoring{{TagID: "tag_x", LabelFolded: "x", DefinitionSHA: sha, Vector: []float32{1, 0, 0, 0}}}, Controls: [][]float32{{0, 0, 0, 1}}}
	scores := scoreMeetingTopics([]topicPassage{{WordCount: 90, Vector: []float32{1, 0, 0, 0}}}, inputs)
	if _, err := s.store.db.Exec(`UPDATE topic_library SET label='Y',label_folded='y',revision=2 WHERE tag_id='tag_x'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.finishMeeting(ctx, row, s.vectors.generation, topicEmbedResult{EmbedKey: "k1", PayloadSHA256: "p1", Versions: versions}, scores); err != nil {
		t.Fatal(err)
	}
	if n := topicTestDirectVerdicts(t, s, name); n != 0 {
		t.Fatal("the renamed topic was confirmed on a tag that carries its old name")
	}
}
