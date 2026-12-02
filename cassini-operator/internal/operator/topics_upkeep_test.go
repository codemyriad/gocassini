package operator

import (
	"context"
	"log"
	"strings"
	"testing"
)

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
