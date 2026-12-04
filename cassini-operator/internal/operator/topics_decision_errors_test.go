package operator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// A confirm whose verdict was written meanwhile is refused as decided, and
// leaves the standing verdict and the file alone.
func TestAConfirmOverAStandingVerdictIsAlreadyDecided(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	mustExec(t, topics.store.db, `INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,at) VALUES('MEETING1.opus','tag_release','rejected','review',1)`)
	rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"already-decided"`) {
		t.Fatalf("confirm over a verdict: %d %s", rec.Code, rec.Body)
	}
	var verdict string
	if err := topics.store.db.QueryRow(`SELECT verdict FROM topic_verdict WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`).Scan(&verdict); err != nil || verdict != "rejected" {
		t.Fatalf("the standing verdict: %q %v", verdict, err)
	}
	doc, err := s.rt.annotationReads().document(context.Background(), "MEETING1.opus")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc.Annotations), "tag_release") {
		t.Fatalf("a refused confirm marked the file: %s", doc.Annotations)
	}
}

// A request id used again for another write is refused with a cause the
// confirm route can recognise without reading the public sentence.
func TestAnAnnotationRequestCollisionIsRecognisable(t *testing.T) {
	s, _, _ := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	write := func(label string) error {
		raw, _ := json.Marshal(map[string]any{"requestId": "same", "ops": []any{map[string]any{"op": "mark", "tag": map[string]any{"label": label}, "target": map[string]any{"kind": "meeting"}}}})
		_, err := s.commitDocument(ctx, "MEETING1", "MEETING1.opus", annTestRecording, []string{"MEETING1.opus"}, "bob", mustWriteRequest(t, raw))
		return err
	}
	if err := write("first"); err != nil {
		t.Fatal(err)
	}
	if err := write("second"); !errors.Is(err, errAnnotateRequestCollision) {
		t.Fatalf("a reused request id: %v", err)
	}
}

// A batch keeps its answer only when every failure would repeat on a retry;
// otherwise its request id is freed, so a retry runs the failed meetings
// again.
func TestABatchReceiptIsKeptOnlyWhenEveryFailureIsFinal(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	byID := map[string]catalogHydration{"MEETING1": {id: "MEETING1", opusName: "MEETING1.opus"}}
	outcome := func(err error) topicBatchResult { return batchOutcome("MEETING1", topicDecisionReject, err) }
	for _, c := range []struct {
		result topicBatchResult
		kept   bool
	}{
		{outcome(refuseTopic(http.StatusConflict, "not-pending")), true},
		{outcome(refuseTopic(http.StatusConflict, "marks-unresolved")), true},
		{outcome(refuseTopic(http.StatusConflict, "already-decided")), true},
		{outcome(refuseTopic(http.StatusConflict, "topic-retired")), true},
		{outcome(refuseTopic(http.StatusConflict, "evidence-changed")), false},
		{outcome(&annotateFailure{status: http.StatusServiceUnavailable, public: "tag index preparing"}), false},
		{outcome(&annotateFailure{status: http.StatusNotFound, public: "gone"}), true},
		{outcome(errors.New("disk")), false},
		{outcome(nil), true},
	} {
		id := "b-" + c.result.Status + c.result.Error
		if _, err := topics.claimBatchReceipt(ctx, "alice", id, "h"); err != nil {
			t.Fatal(err)
		}
		if err := topics.settleBatchReceipt(ctx, "alice", id, []topicBatchResult{c.result}, byID); err != nil {
			t.Fatal(err)
		}
		r, found, err := lookupTopicReceipt(ctx, topics.store.db, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		if found != c.kept || (found && r.pending()) {
			t.Errorf("%+v: receipt kept %v (%s), want %v", c.result, found, r.Response, c.kept)
		}
	}
}
