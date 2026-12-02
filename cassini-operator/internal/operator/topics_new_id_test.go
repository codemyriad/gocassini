package operator

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A create and a proposal approval take a new topic's id by one rule.
func TestANewTopicAdoptsAVisibleTagUnlessItIsATopic(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	seedSuggestion(t, topics, "tag_active", "Active", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_retired", "Retired", "MEETING1.opus")
	mustExec(t, db, `UPDATE topic_library SET status='retired' WHERE tag_id='tag_retired'`)
	for _, c := range []struct {
		name      string
		candidate string
		separate  bool
		adopted   bool
		refusal   string
	}{
		{"no visible tag", "", false, false, ""},
		{"a tag that is no topic", "tag_hiring", false, true, ""},
		{"an active topic", "tag_active", false, false, "label-taken"},
		{"an active topic, even kept apart", "tag_active", true, false, "label-taken"},
		{"a retired topic", "tag_retired", false, false, "topic-retired"},
		{"a retired topic kept apart", "tag_retired", true, false, ""},
	} {
		id, minted, err := newTopicID(ctx, db, c.candidate, c.separate)
		var refusal *topicError
		switch {
		case c.refusal != "":
			if !errors.As(err, &refusal) || refusal.code != c.refusal || refusal.body["tagId"] != c.candidate {
				t.Errorf("%s: %v, want %s", c.name, err, c.refusal)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.adopted && (id != c.candidate || minted):
			t.Errorf("%s: id %q minted %v, want the candidate", c.name, id, minted)
		case !c.adopted && (!minted || !strings.HasPrefix(id, "tag_") || id == c.candidate):
			t.Errorf("%s: id %q minted %v, want a new id", c.name, id, minted)
		}
	}
}
