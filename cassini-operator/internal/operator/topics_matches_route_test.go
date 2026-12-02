package operator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cassini-operator/internal/operator/appapi"
)

// The preview route, driven through the router: it reads the caller's
// meetings only, maps its errors to answers, and is refused like every other
// topic write while the preview is locked or switched off.
func TestTopicMatchesRouteReadsTheCallersMeetingsOnly(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	// Two checked meetings with the same passages; alice reads MEETING1 only.
	var v topicVersions
	for _, name := range []string{"MEETING1.opus", "SECRET.opus"} {
		seedSuggestion(t, topics, "tag_release", "Release planning", name)
		v = seedScoring(t, topics, name)
	}
	const definition = "Shipping a release."
	sha := topicDefinitionSHA(definition)
	if _, err := topics.store.db.Exec(`UPDATE topic_library SET definition=?,definition_sha=? WHERE tag_id='tag_release'`, definition, sha); err != nil {
		t.Fatal(err)
	}
	if err := topics.store.putTextVector(ctx, topicTextDefinition, sha, v, []float32{1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	// The embedding model is installed and ready.
	s.rt.modelInventoryMu.Lock()
	s.rt.modelInventoryCache = map[string]modelInventoryEntry{deviceCPU: {models: []modelInfo{{ID: defaultEmbeddingModel, Kind: modelKindEmbedding, Installed: true, Ready: true}}, at: time.Now()}}
	s.rt.modelInventoryMu.Unlock()
	preview := func(body string) *httptest.ResponseRecorder {
		return reviewCall(h, http.MethodPost, "matches", "alice", body)
	}

	rec := preview(`{"definition":"Shipping a release.","tagId":"tag_release"}`)
	var out topicMatchPreview
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	if out.Available != 1 || out.Checked != 1 || out.Matched == 0 || len(out.Matches) == 0 {
		t.Fatalf("preview over alice's meetings: %+v", out)
	}
	for _, group := range [][]previewPassage{out.Matches, out.Closest} {
		for _, p := range group {
			if p.MeetingID != "MEETING1" {
				t.Fatalf("a passage of a meeting alice cannot read: %+v", p)
			}
		}
	}
	if strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatalf("the preview names a meeting alice cannot read: %s", rec.Body)
	}

	for body, want := range map[string]int{
		`{"definition":"Shipping a release.","tagId":"tag_unknown"}`: http.StatusNotFound,
		`{"definition":"   "}`: http.StatusBadRequest,
		`{"definition":"` + strings.Repeat("a", maxTopicDefinitionRunes+1) + `"}`: http.StatusBadRequest,
		`{"definition":"Shipping a release.","page":-1}`:                          http.StatusBadRequest,
	} {
		if rec := preview(body); rec.Code != want {
			t.Errorf("%.60s: %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}

	// One preview runs at a time: a request that cannot get the slot before
	// its deadline is answered busy.
	topics.previewSlot <- struct{}{}
	req := httptest.NewRequest(http.MethodPost, "/annotations/topics/matches", strings.NewReader(`{"definition":"Shipping a release."}`))
	gone, cancel := context.WithTimeout(appapi.WithUserID(req.Context(), "alice"), 200*time.Millisecond)
	defer cancel()
	busy := httptest.NewRecorder()
	h.ServeHTTP(busy, req.WithContext(gone))
	<-topics.previewSlot
	if busy.Code != http.StatusServiceUnavailable || !strings.Contains(busy.Body.String(), "preview-busy") {
		t.Fatalf("a preview while another runs: %d %s", busy.Code, busy.Body)
	}

	// Switched off and locked, the route answers as every topic write does.
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Enabled = false
	s.rt.setSettings(settings)
	off := preview(`{"definition":"Shipping a release."}`)
	settings.TopicSuggestions.Enabled = true
	s.rt.setSettings(settings)
	lockTopicsPreview(t, topics)
	locked := preview(`{"definition":"Shipping a release."}`)
	for name, rec := range map[string]*httptest.ResponseRecorder{"off": off, "locked": locked} {
		if rec.Code != http.StatusConflict || rec.Body.String() != "{\"error\":\"disabled\"}\n" {
			t.Errorf("preview while %s: %d %s", name, rec.Code, rec.Body)
		}
	}
}
