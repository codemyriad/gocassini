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

// A server that installed the first library gets the newer starters and the
// current wording, without touching what people changed.
func TestStarterLibraryUpgradeAddsNewStartersAndRewordsUneditedOnes(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	db := s.store.db
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	// Back to what the first library left: its starters, on the wording of then.
	reworded := 0
	for _, starter := range startertopics.Catalog {
		if starter.Added > 1 {
			if _, err := db.Exec(`DELETE FROM topic_library WHERE origin=?`, starterOrigin+starter.Key); err != nil {
				t.Fatal(err)
			}
		} else if len(starter.Earlier) > 0 {
			reworded++
			if _, err := db.Exec(`UPDATE topic_library SET definition=?,definition_sha=? WHERE origin=?`, starter.Earlier[0], topicDefinitionSHA(starter.Earlier[0]), starterOrigin+starter.Key); err != nil {
				t.Fatal(err)
			}
		}
	}
	if reworded < 3 {
		t.Fatalf("the catalogue rewords %d first-library starters; this test needs three", reworded)
	}
	if _, err := db.Exec(`UPDATE topic_library SET definition='Ours',definition_sha=? WHERE origin='starter:agenda'`, topicDefinitionSHA("Ours")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE topic_library SET status='retired' WHERE origin='starter:wrap-up'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM topic_meta WHERE key IN ('starter_library_v2',?)`, topicMetaRescore); err != nil {
		t.Fatal(err)
	}

	for pass := 0; pass < 2; pass++ {
		if err := s.store.installStarters(ctx); err != nil {
			t.Fatal(err)
		}
	}
	queue, err := s.store.rescoreQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, starter := range startertopics.Catalog {
		var id, definition, status string
		var revision, events int
		if err := db.QueryRow(`SELECT tag_id,definition,status,revision FROM topic_library WHERE origin=?`, starterOrigin+starter.Key).Scan(&id, &definition, &status, &revision); err != nil {
			t.Fatalf("%s: %v", starter.Key, err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM topic_library_event WHERE tag_id=? AND actor=?`, id, starterAuthor).Scan(&events); err != nil {
			t.Fatal(err)
		}
		wantDefinition, wantRevision, wantQueued := starter.Definition, 1, starter.Added > 1
		switch {
		case starter.Key == "agenda":
			wantDefinition = "Ours"
		case starter.Added == 1 && len(starter.Earlier) > 0:
			wantRevision, wantQueued = 2, status == topicStatusActive
		}
		if definition != wantDefinition || revision != wantRevision || events != wantRevision || (queue[id] == 1) != wantQueued {
			t.Fatalf("%s: definition %q, revision %d, %d events, queued %d", starter.Key, definition, revision, events, queue[id])
		}
	}
	if agenda := currentStarter("starter:agenda", topicDefinitionSHA("Ours")); agenda != nil {
		t.Fatal("an edited starter kept the cue rules")
	}
}

// Until the library is upgraded, a starter on its earlier wording keeps the
// cue rules instead of falling to the scorer for custom definitions.
func TestEarlierStarterWordingKeepsCueRules(t *testing.T) {
	seen := false
	for _, starter := range startertopics.Catalog {
		for _, earlier := range starter.Earlier {
			seen = true
			if got := currentStarter(starterOrigin+starter.Key, topicDefinitionSHA(earlier)); got == nil || got.Key != starter.Key {
				t.Fatalf("%s lost its rules on the earlier wording", starter.Key)
			}
		}
		if starter.Added < 1 || starter.Added > startertopics.LibraryVersion {
			t.Fatalf("%s: no library version installs it", starter.Key)
		}
	}
	if !seen {
		t.Fatal("no starter has an earlier wording")
	}
}

func TestStarterMayAskForMoreSimilarityThanTheDefault(t *testing.T) {
	strict := &startertopics.Starter{Bit: 1, Similarity: 0.66}
	plain := &startertopics.Starter{Bit: 1}
	p := topicPassage{EndMS: 10000, WordCount: 8, StarterCues: 1}
	if starterMatch(strict, p, 10000, 0.65, 0.2) || !starterMatch(strict, p, 10000, 0.66, 0.2) {
		t.Fatal("a starter's own threshold was not applied")
	}
	if !starterMatch(plain, p, 10000, 0.61, 0.2) || starterMatch(plain, p, 10000, 0.60, 0.2) {
		t.Fatal("the default threshold moved")
	}
}
