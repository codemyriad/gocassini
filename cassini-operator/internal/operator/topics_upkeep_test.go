package operator

import (
	"context"
	"log"
	"strings"
	"testing"
)

// While suggestions are switched off or locked, the worker does not
// reconcile, but it still removes what a meeting deleted in Files or retired
// meanwhile left behind, and as often.
func TestTopicsUpkeepForgetsGoneMeetingsWhileOffOrLocked(t *testing.T) {
	for name, stop := range map[string]func(t *testing.T, s *topicsService){
		"switched off": func(t *testing.T, s *topicsService) {
			settings := s.rt.currentSettings()
			settings.TopicSuggestions.Enabled = false
			s.rt.setSettings(settings)
		},
		"locked": func(t *testing.T, s *topicsService) { lockTopicsPreview(t, s) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			ctx := context.Background()
			gone := topicTestLeftovers(t, s, "job-gone")
			kept := topicTestLeftovers(t, s, "job-kept")
			retired := topicTestLeftovers(t, s, "job-retired")
			// Retired with only its vectors left: what an operator that
			// stopped half-way through retirement leaves.
			if _, err := s.store.db.Exec(`DELETE FROM topic_meeting WHERE opus_name=?`, retired); err != nil {
				t.Fatal(err)
			}
			retireTopicTestMeeting(t, s, retired)
			s.targets = func(context.Context) ([]searchBackfillTarget, error) {
				return []searchBackfillTarget{{"job-kept", kept}, {"job-retired", retired}}, nil
			}
			s.delivered = func(context.Context, string) (string, bool, error) { return "", false, nil }
			stop(t, s)
			if s.on(ctx) {
				t.Fatal("suggestions are still on")
			}
			var u topicsUpkeep
			s.upkeep(ctx, &u)
			if held := topicTestHoldings(t, s, gone); held != "" {
				t.Fatalf("the deleted recording's topic data waits for suggestions to come back: %s", held)
			}
			var passages int
			if err := s.vectors.db.QueryRow(`SELECT COUNT(*) FROM passage WHERE opus_name=?`, retired).Scan(&passages); err != nil || passages != 0 {
				t.Fatalf("the retired meeting keeps %d passages: %v", passages, err)
			}
			if held := topicTestHoldings(t, s, kept); held != topicTestAllHoldings {
				t.Fatalf("a recording the archive still holds lost topic data: %s", held)
			}
			if u.forgotten.IsZero() || !u.reconciled.IsZero() {
				t.Fatalf("upkeep while off: %+v", u)
			}
			// Not again within the hour.
			s.targets = func(context.Context) ([]searchBackfillTarget, error) {
				return []searchBackfillTarget{{"job-retired", retired}}, nil
			}
			s.upkeep(ctx, &u)
			if held := topicTestHoldings(t, s, kept); held != topicTestAllHoldings {
				t.Fatalf("removed again within the hour: %s", held)
			}
		})
	}
}

// Starter topics that cannot be installed do not stop the rest of the pass:
// a meeting the vectors file lost is still queued again.
func TestTopicsReconcileGoesOnWhenStartersCannotBeInstalled(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	lost := publishTopicTestMeeting(t, s, "job-lost", "transcript A", 1)
	s.runOnce(ctx)
	if _, err := s.vectors.db.Exec(`DELETE FROM passage_set WHERE opus_name=?`, lost); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM topic_meta WHERE key LIKE 'starter_library_v%'`,
		`CREATE TRIGGER starters_fail BEFORE INSERT ON topic_meta WHEN NEW.key LIKE 'starter_library_v%' BEGIN SELECT RAISE(ABORT,'starters cannot be written'); END`,
	} {
		if _, err := s.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	var logged strings.Builder
	s.logger = log.New(&logged, "", 0)
	if err := s.reconcile(ctx); err != nil {
		t.Fatalf("a starter failure stopped the reconcile: %v", err)
	}
	if !strings.Contains(logged.String(), "starters cannot be written") {
		t.Fatalf("the starter failure was not logged: %s", logged.String())
	}
	if row := topicRow(t, s, lost); row.State != topicStateQueued {
		t.Fatalf("the rest of the reconcile did not run: %+v", row)
	}
}
