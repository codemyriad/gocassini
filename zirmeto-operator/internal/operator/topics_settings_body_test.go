package operator

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The settings routes read their body as every other topic write does: a
// field the route does not know, anything after the object or a body over
// the limit is refused before anything changes.
func TestTopicSettingsRoutesReadTheirBodyStrictly(t *testing.T) {
	s, _ := newTopicsTestService(t)
	routes := []struct {
		method, path, valid string
	}{
		{http.MethodPut, "/settings/topics", `{"threads":2}`},
		{http.MethodPost, "/settings/topics/backfill", `{"limit":1}`},
		{http.MethodPost, "/settings/topics/retry", `{"meetings":[]}`},
	}
	for _, route := range routes {
		for _, body := range []string{
			strings.TrimSuffix(route.valid, "}") + `,"unknown":true}`,
			route.valid + `{}`,
		} {
			rec := httptest.NewRecorder()
			s.rt.topicsSettingsHandler(rec, httptest.NewRequest(route.method, route.path, strings.NewReader(body)))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s %s: %d %s, want 400", route.method, route.path, body, rec.Code, rec.Body)
			}
		}
		rec := httptest.NewRecorder()
		huge := `{"meetings":["` + strings.Repeat("a", maxTopicBodyBytes) + `"]}`
		s.rt.topicsSettingsHandler(rec, httptest.NewRequest(route.method, route.path, strings.NewReader(huge)))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s with a body over the limit: %d, want 413", route.method, route.path, rec.Code)
		}
	}
	if s.rt.currentSettings().TopicSuggestions.Threads == 2 {
		t.Error("a refused PUT changed the thread count")
	}
}
