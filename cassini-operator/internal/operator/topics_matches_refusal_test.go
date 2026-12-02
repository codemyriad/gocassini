package operator

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestDraftPreviewSaysWhyItCannotRun(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seedRoomMeeting(t, s, "shown.opus", "room", 1, 1, v, uvec(0, 0, 0, 1), "sample")
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='k' WHERE opus_name='shown.opus'`); err != nil {
		t.Fatal(err)
	}
	scope := tagScope{visible: []string{"shown.opus"}, entries: []catalogHydration{{id: "shown", opusName: "shown.opus"}}}
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	// A new definition needs the model, which a recording keeps for itself.
	s.rt.cfg.ProcessingPolicy = policyRecordingFirst
	s.rt.recordSlots <- struct{}{}
	_, err = s.matchDraft(ctx, scope, "A draft to preview", "", 0)
	if status, code := previewRefusal(err); status != http.StatusServiceUnavailable || code != "preview-waiting" {
		t.Fatalf("while recording: %d %q (%v)", status, code, err)
	}
	<-s.rt.recordSlots
	s.rt.priorityMu.Lock()
	s.rt.lastRecordFinished = time.Time{}
	s.rt.priorityMu.Unlock()
	if _, err := s.matchDraft(ctx, scope, "A draft to preview", "", 0); err != nil {
		t.Fatalf("idle again: %v", err)
	}
	if status, code := previewRefusal(errPreviewPreparing); status != http.StatusServiceUnavailable || code != "preview-preparing" {
		t.Fatalf("index preparing: %d %q", status, code)
	}
	if status, code := previewRefusal(errPreviewTooLong); status != http.StatusUnprocessableEntity || code != "definition-too-long" {
		t.Fatalf("too long: %d %q", status, code)
	}
	if status, code := previewRefusal(errors.New("boom")); status != http.StatusServiceUnavailable || code != "preview-unavailable" {
		t.Fatalf("other failure: %d %q", status, code)
	}
}
