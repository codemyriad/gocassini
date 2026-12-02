package operator

import (
	"context"
	"testing"
)

// The topic screens name a meeting by its day. The catalog's date label has
// no time zone, so the passages also carry the start as an instant, which the
// viewer shows in the reader's own zone as the meeting list does.
func TestTopicPassagesCarryTheMeetingStart(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	seedRoomMeeting(t, s, "shown.opus", "room", 1, 1, v, uvec(0, 0, 0, 1), "sample")
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='kshown.opus' WHERE opus_name='shown.opus'`); err != nil {
		t.Fatal(err)
	}
	const start = "2026-11-30T23:30:00Z"
	entries := []catalogHydration{{id: "shown", opusName: "shown.opus", title: "Weekly sync", dateLabel: "2026-11-30 23:30", recordedAtUTC: start}}

	out, err := s.matchDraft(ctx, tagScope{visible: []string{"shown.opus"}, entries: entries}, "A draft to preview", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) == 0 || len(out.Closest) == 0 {
		t.Fatalf("preview %+v", out)
	}
	for _, p := range append(out.Matches, out.Closest...) {
		if p.RecordedAtUTC != start || p.Date != "2026-11-30 23:30" {
			t.Fatalf("preview passage %+v", p.proposalEvidence)
		}
	}

	var quoteErr error
	byName := map[string]catalogHydration{"shown.opus": entries[0]}
	view, err := s.proposalViewFor(ctx, storedProposal{ID: "tp1", State: "open", Members: []proposalCandidate{{Opus: "shown.opus", StartMS: 1000, EndMS: 2000}}}, byName, entries, &quoteErr)
	if err != nil || quoteErr != nil {
		t.Fatal(err, quoteErr)
	}
	if len(view.Evidence) != 1 || view.Evidence[0].RecordedAtUTC != start || view.Evidence[0].Date != "2026-11-30 23:30" {
		t.Fatalf("proposal evidence %+v", view.Evidence)
	}
}
