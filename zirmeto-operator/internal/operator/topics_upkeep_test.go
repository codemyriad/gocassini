package operator

import (
	"context"
	"log"
	"strings"
	"testing"
	"time"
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
			if _, err := s.store.db.Exec(`DELETE FROM topic_meeting WHERE meeting_id=?`, retired); err != nil {
				t.Fatal(err)
			}
			retireTopicTestMeeting(t, s, retired)
			s.targets = func(context.Context) ([]searchBackfillTarget, error) {
				return []searchBackfillTarget{{"job-kept", fileFormat(kept)}, {"job-retired", fileFormat(retired)}}, nil
			}
			s.delivered = func(context.Context, meetingRef) (string, bool, error) { return "", false, nil }
			// An earlier pass listed it and a later one found it gone.
			seenInTopicTestFolder(t, s, 0, gone, kept)
			if err := s.vectors.markMeetingsMissing(ctx, []string{gone}, time.Now().Add(-topicsVanishedConfirmAfter)); err != nil {
				t.Fatal(err)
			}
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
			if err := s.vectors.db.QueryRow(`SELECT COUNT(*) FROM passage WHERE meeting_id=?`, retired).Scan(&passages); err != nil || passages != 0 {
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
				return []searchBackfillTarget{{"job-retired", fileFormat(retired)}}, nil
			}
			s.upkeep(ctx, &u)
			if held := topicTestHoldings(t, s, kept); held != topicTestAllHoldings {
				t.Fatalf("removed again within the hour: %s", held)
			}
		})
	}
}

// A blocked meeting is not left blocked for ever: the reconciler tries it
// again a day after its failures blocked it, and once the model it failed
// under has been replaced.
func TestTopicsReconcileGivesOldBlocksANewTry(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	embedTopicTestControls(t, s)
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, job := range []string{"job-failed-old", "job-failed-new", "job-fault-same", "job-fault-other"} {
		names[job] = publishTopicTestMeeting(t, s, job, "transcript of "+job, 1)
	}
	// Each attempt fails on a model fault; the CLI exits 4.
	cli.write("exit", "4")
	cli.write("stderr", "zirmeto-nc topics embed: model fault: NaN")
	for range 4 {
		s.runOnce(ctx)
	}
	cli.remove("exit")
	for job, name := range names {
		if row := topicRow(t, s, name); row.State != topicStateBlocked || row.Reason != topicReasonModelFault {
			t.Fatalf("%s: %+v", job, row)
		}
	}
	now := s.store.now()
	for _, q := range []struct {
		job, sql string
		args     []any
	}{
		{"job-failed-old", `UPDATE topic_meeting SET reason=?,attempts=?,finished_at=? WHERE meeting_id=?`, []any{topicReasonFailed, topicMaxAttempts, now.Add(-topicBlockedRetryAfter - time.Minute).Unix()}},
		{"job-failed-new", `UPDATE topic_meeting SET reason=?,attempts=?,finished_at=? WHERE meeting_id=?`, []any{topicReasonFailed, topicMaxAttempts, now.Add(-time.Hour).Unix()}},
		{"job-fault-other", `UPDATE topic_meeting SET model_revision=? WHERE meeting_id=?`, []any{"a-replaced-model"}},
	} {
		if _, err := s.store.db.Exec(q.sql, append(q.args, names[q.job])...); err != nil {
			t.Fatal(err)
		}
	}
	if row := topicRow(t, s, names["job-fault-same"]); row.State != topicStateBlocked {
		t.Fatalf("setup: %+v", row)
	}
	var model string
	if err := s.store.db.QueryRow(`SELECT model_revision FROM topic_meeting WHERE meeting_id=?`, names["job-fault-same"]).Scan(&model); err != nil || model != v.ModelRevision {
		t.Fatalf("a model fault does not record its model: %q %v", model, err)
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string]string{
		"job-failed-old":  topicStateQueued,
		"job-failed-new":  topicStateBlocked,
		"job-fault-same":  topicStateBlocked,
		"job-fault-other": topicStateQueued,
	} {
		row := topicRow(t, s, names[job])
		if row.State != want {
			t.Errorf("%s: %+v, want %s", job, row, want)
		}
		if want == topicStateQueued && (row.Attempts != 0 || row.Reason != "") {
			t.Errorf("%s is not tried afresh: %+v", job, row)
		}
	}
}

// Starter topics that cannot be installed do not stop the rest of the pass:
// a meeting the vectors file lost is still queued again.
func TestTopicsReconcileGoesOnWhenStartersCannotBeInstalled(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	lost := publishTopicTestMeeting(t, s, "job-lost", "transcript A", 1)
	s.runOnce(ctx)
	if _, err := s.vectors.db.Exec(`DELETE FROM passage_set WHERE meeting_id=?`, lost); err != nil {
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
