package operator

import (
	"context"
	"testing"
)

// The rescore of one reopened (meeting, topic) applies the same checks as the
// topic's own rescore: vectors made under another recipe are in another
// vector space, and are not scored against the current definition vectors.
func TestARescoreOfOneMeetingSkipsVectorsOfAnotherRecipe(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	f.seed(t, "old.opus", 0.80, "", "", false)
	set := topicPassageSet{EmbedKey: "kold.opus", ModelRevision: f.v.ModelRevision, ChunkerVersion: f.v.ChunkerVersion, RecipeVersion: "r0",
		Passages: []topicStoredPassage{{topicPassage: topicPassage{StartMS: 0, EndMS: 60000, WordCount: 120, Vector: gateVector(0.80)}}}}
	if err := f.s.vectors.replaceMeeting(ctx, "old.opus", set); err != nil {
		t.Fatal(err)
	}
	if err := f.s.rescoreMeetingTopic(ctx, "old.opus", "tag_x"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE opus_name='old.opus'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("vectors of an older recipe were scored")
	}
	// The same meeting with vectors under the current recipe is scored.
	f.addVectors(t, "old.opus", 0.80)
	if err := f.s.rescoreMeetingTopic(ctx, "old.opus", "tag_x"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE opus_name='old.opus' AND state='pending'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("current vectors: %d pending suggestions, want 1", n)
	}
}

func TestTopicVersionsCompareTheirVectorSpace(t *testing.T) {
	v := topicVersions{ModelRevision: "m", ChunkerVersion: "c", RecipeVersion: "r", DetectorVersion: "d"}
	for _, c := range []struct {
		o                     topicVersions
		sameSpace, samePassed bool
	}{
		{v, true, true},
		{topicVersions{ModelRevision: "m", ChunkerVersion: "c", RecipeVersion: "r"}, true, true},
		{topicVersions{ModelRevision: "m", ChunkerVersion: "c2", RecipeVersion: "r"}, true, false},
		{topicVersions{ModelRevision: "m", ChunkerVersion: "c", RecipeVersion: "r2"}, false, false},
		{topicVersions{ModelRevision: "m2", ChunkerVersion: "c", RecipeVersion: "r"}, false, false},
	} {
		if got := v.sameSpace(c.o); got != c.sameSpace {
			t.Errorf("sameSpace(%+v) = %v", c.o, got)
		}
		if got := v.samePassages(c.o); got != c.samePassed {
			t.Errorf("samePassages(%+v) = %v", c.o, got)
		}
	}
	if got := bestControlCosine([]float32{1, 0}, [][]float32{{0, 1}, {0.6, 0.8}}); got < 0.59 || got > 0.61 {
		t.Fatalf("bestControlCosine = %v", got)
	}
}
