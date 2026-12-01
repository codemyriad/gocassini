package operator

import (
	"context"
	"testing"

	"cassini-annotations/startertopics"
)

func TestStarterLibraryInstalledOnceAndPreservesExistingTopics(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	seedSuggestion(t, s, "tag_existing", "Agenda", "archive.opus")
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&count); err != nil || count != len(startertopics.Catalog)-1 {
		t.Fatalf("installed %d starters: %v", count, err)
	}
	if _, err := s.store.db.Exec(`UPDATE topic_library SET status='retired',label='Old name' WHERE origin='starter:tech-check'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.store.db.QueryRow(`SELECT status FROM topic_library WHERE origin='starter:tech-check'`).Scan(&state); err != nil || state != "retired" {
		t.Fatalf("retired starter: %q, %v", state, err)
	}
}
func TestStarterMatchesShortEvidenceInItsPartOfTheMeeting(t *testing.T) {
	for i := range startertopics.Catalog {
		s := &startertopics.Catalog[i]
		if currentStarter(starterOrigin+s.Key, "edited") != nil || currentStarter("manual", topicTextSHA(s.Definition)) != nil {
			t.Fatal("special rules leaked into an edited or custom definition")
		}
		topic := topicForScoring{Starter: currentStarter(starterOrigin+s.Key, topicTextSHA(s.Definition)), Vector: []float32{1, 0}}
		var passages []topicPassage
		for _, at := range []int64{0, 600000, 1190000} {
			passages = append(passages, topicPassage{StartMS: at, EndMS: at + 10000, WordCount: 8, Vector: []float32{1, 0}, StarterCues: s.Bit})
		}
		passages = append(passages, topicPassage{StartMS: 2000, EndMS: 3000, WordCount: 30, Vector: []float32{1, 0}})
		decision := scoreStarter(passages, topic, [][]float32{{0, 1}})
		want := 3
		if s.Position != startertopics.Anywhere {
			want = 1
		}
		if decision.Reason != topicReasonStarter || len(decision.Spans) != want {
			t.Fatalf("%s: %+v", s.Key, decision)
		}
		if s.Position == startertopics.Opening && decision.Spans[0].StartMS != 0 || s.Position == startertopics.Closing && decision.Spans[0].StartMS != 1190000 {
			t.Fatal("wrong meeting position")
		}
	}
}
