package operator

import (
	"context"
	"net/http"
	"testing"
)

// The library reads the vectors of its active topics' definitions only: a
// vector that does not decode, of a retired topic or of a definition since
// replaced, does not fail the library.
func TestTheLibraryReadsOnlyTheVectorsOfActiveDefinitions(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	versions, err := topics.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Hiring", "Recruiting new people.")))
	if err := topics.store.putTextVector(ctx, topicTextDefinition, topicDefinitionSHA("Recruiting new people."), versions, []float32{1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	seedSuggestion(t, topics, "tag_old", "Old", "MEETING1.opus")
	mustExec(t, topics.store.db, `UPDATE topic_library SET status='retired' WHERE tag_id='tag_old'`)
	var oldSHA string
	mustScan(t, topics.store.db.QueryRow(`SELECT definition_sha FROM topic_library WHERE tag_id='tag_old'`), &oldSHA)
	for _, sha := range []string{oldSHA, topicDefinitionSHA("A definition since replaced.")} {
		mustExec(t, topics.store.db, `INSERT INTO topic_text_vector(kind,sha,model_revision,recipe_version,vector) VALUES(?,?,?,?,?)`,
			topicTextDefinition, sha, versions.ModelRevision, versions.RecipeVersion, []byte{1, 2, 3})
	}
	library, err := topics.libraryViews(ctx, []string{"MEETING1.opus"})
	if err != nil {
		t.Fatalf("a bad vector of no active topic fails the library: %v", err)
	}
	for _, v := range library {
		if v.TagID == hiring.TagID && v.Preparing {
			t.Fatalf("an active topic with its vector shows as preparing: %+v", v)
		}
	}
	if len(library) != 2 {
		t.Fatalf("library %+v", library)
	}
}
