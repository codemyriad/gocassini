package operator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A create and an edit answer the topic with the use the library shows for
// it, not with empty counts.
func TestALibraryWriteAnswersTheTopicsUsage(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Hiring", "Recruiting new people.")))
	if hiring.TagID != "tag_hiring" || hiring.Usage.Meetings != 1 {
		t.Fatalf("create of a tag on one visible meeting: %+v", hiring)
	}
	seedSuggestion(t, topics, "tag_hiring", "Hiring", "MEETING1.opus")
	edited := decodeTopic(t, topicCall(h, http.MethodPost, "/library/tag_hiring", "alice", `{"requestId":"r2","expectRevision":1,"definition":"Recruiting and onboarding."}`))
	if edited.Usage != (topicUsage{Meetings: 1, Pending: 1}) {
		t.Fatalf("edit: %+v", edited.Usage)
	}
	rec := topicCall(h, http.MethodGet, "", "alice", "")
	var out struct {
		Library []topicView `json:"library"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Library) != 1 || out.Library[0].Usage != edited.Usage {
		t.Fatalf("the library shows %+v", out.Library)
	}
}

// A create and a proposal approval take a new topic's id by one rule. A
// topic's id is adopted too: the write refuses it inside its transaction,
// after the replay check (refuseTopicID).
func TestANewTopicAdoptsAVisibleTagUnlessKeptApartFromARetiredTopic(t *testing.T) {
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
	}{
		{"no visible tag", "", false, false},
		{"a tag that is no topic", "tag_hiring", false, true},
		{"an active topic", "tag_active", false, true},
		{"an active topic, even kept apart", "tag_active", true, true},
		{"a retired topic", "tag_retired", false, true},
		{"a retired topic kept apart", "tag_retired", true, false},
	} {
		id, minted, err := newTopicID(ctx, db, c.candidate, c.separate)
		switch {
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.adopted && (id != c.candidate || minted):
			t.Errorf("%s: id %q minted %v, want the candidate", c.name, id, minted)
		case !c.adopted && (!minted || !strings.HasPrefix(id, "tag_") || id == c.candidate):
			t.Errorf("%s: id %q minted %v, want a new id", c.name, id, minted)
		}
	}
}

// A new topic under an id that is a topic already is refused, naming it.
func TestRefuseTopicIDNamesTheTopic(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	seedSuggestion(t, topics, "tag_active", "Active", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_retired", "Retired", "MEETING1.opus")
	mustExec(t, db, `UPDATE topic_library SET status='retired' WHERE tag_id='tag_retired'`)
	for id, want := range map[string]string{"tag_active": "label-taken", "tag_retired": "topic-retired", "tag_hiring": ""} {
		err := refuseTopicID(ctx, db, id)
		var refusal *topicError
		switch {
		case want == "":
			if err != nil {
				t.Errorf("%s: %v, want no refusal", id, err)
			}
		case !errors.As(err, &refusal) || refusal.code != want || refusal.body["tagId"] != id:
			t.Errorf("%s: %v, want %s", id, err, want)
		}
	}
}

// A create retried while its first try is still running, and adopting a
// visible tag, is answered as a replay once the first try has made the
// topic: that the adopted tag is a topic now is no reason to refuse it.
func TestARetriedCreateThatAdoptsATagReplaysTheFirstTry(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	body := createTopicBody("r1", "Hiring", "Recruiting new people.")
	var first *httptest.ResponseRecorder
	topics.libraryBeforeResolve = func() {
		// The first try commits in the retry's gap between its replay
		// check and resolving the id.
		topics.libraryBeforeResolve = nil
		first = topicCall(h, http.MethodPost, "/library", "alice", body)
	}
	retry := topicCall(h, http.MethodPost, "/library", "alice", body)
	if first == nil || first.Code != http.StatusOK {
		t.Fatalf("the first try: %v", first)
	}
	if retry.Code != http.StatusOK || !strings.Contains(retry.Body.String(), `"replayed":true`) {
		t.Fatalf("the retry: %d %s", retry.Code, retry.Body)
	}
	if got := decodeTopic(t, retry); got.TagID != "tag_hiring" {
		t.Fatalf("the retry answers %+v", got)
	}
}
