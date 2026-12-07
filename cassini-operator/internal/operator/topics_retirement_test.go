package operator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Retirement itself, not the two scrub functions it calls, must leave
// nothing of the meeting in either topic store: Cassini's delete and
// retention expiry both go through it.
func TestTopicsRetirementRemovesTheMeetingFromBothTopicStores(t *testing.T) {
	for _, action := range []string{"retire", remoteRetentionActionDelete} {
		t.Run(action, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			ctx := context.Background()
			gone := topicTestLeftovers(t, s, "job-gone")
			kept := topicTestLeftovers(t, s, "job-kept")
			// The recording is already gone from Files; the operation
			// recorded that it deleted it.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
			defer server.Close()
			cfg := testExAppConfig(server.URL)
			cfg.lifecycle = s.rt.store
			rel := ncRecordingsRoot + "/meetings/" + gone
			m := meetingLifecycle{Name: meetingIDFromFileName(gone), Format: meetingFormatOpus, FileID: 42, Path: rel, State: "active", Anchor: "2026-01-01T00:00:00Z", CreatedAtUTC: "2026-01-01T00:00:00Z", AnchorSource: "createdAtUtc"}
			if err := s.rt.store.adoptMeetingLifecycle(ctx, m); err != nil {
				t.Fatal(err)
			}
			op := remoteRetentionOperation{Name: m.Name, Action: action, Source: rel, FileID: 42, InputETag: `"1"`}
			if err := s.rt.store.saveRemoteOperation(ctx, op, "deleted"); err != nil {
				t.Fatal(err)
			}
			annotations := &annotationService{rt: s.rt, exapp: cfg, client: server.Client()}
			if err := annotations.resumeRemoteRetention(ctx, op); err != nil {
				t.Fatal(err)
			}
			if held := topicTestHoldings(t, s, gone); held != "" {
				t.Fatalf("retirement left topic data: %s", held)
			}
			if held := topicTestHoldings(t, s, kept); held != topicTestAllHoldings {
				t.Fatalf("retirement took another meeting's topic data: %s", held)
			}
			// The meeting's own receipt goes with it.
			var single int
			if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_receipt WHERE request_id='single-job-gone'`).Scan(&single); err != nil || single != 0 {
				t.Fatalf("the meeting's own receipt is kept: %d %v", single, err)
			}
			var state string
			if err := s.store.db.QueryRow(`SELECT state FROM topic_proposal WHERE id='proposal-job-gone'`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != "recompute" {
				t.Fatalf("a proposal drawn on the retired meeting: %s", state)
			}
		})
	}
}
