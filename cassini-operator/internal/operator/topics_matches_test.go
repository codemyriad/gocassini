package operator

import (
	"context"
	"testing"
)

func TestDraftPreviewUsesVisibleCurrentPassagesAndLeavesNoTopic(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The fake CLI embeds the new draft on the fourth axis.
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for i, name := range []string{"shown.opus", "hidden.opus", "stale.opus"} {
		seedRoomMeeting(t, s, name, "room", i+1, int64(i+1), v, uvec(0, 0, 0, 1), "sample from "+name)
		if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key=? WHERE opus_name=?`, "k"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='replaced' WHERE opus_name='stale.opus'`); err != nil {
		t.Fatal(err)
	}
	scope := tagScope{visible: []string{"shown.opus", "stale.opus"}, entries: []catalogHydration{{id: "shown", opusName: "shown.opus"}, {id: "stale", opusName: "stale.opus"}}}
	const definition = "A draft to preview"
	out, err := s.matchDraft(ctx, scope, definition, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Checked != 1 || out.Available != 2 || out.Matched == 0 || len(out.Matches) == 0 || len(out.Closest) != previewExampleLimit {
		t.Fatalf("preview %+v", out)
	}
	for _, p := range out.Matches {
		if p.MeetingID != "shown" || p.Quote != "sample from shown.opus" {
			t.Fatalf("match %+v", p)
		}
	}
	for _, p := range out.Closest {
		if p.MeetingID != "shown" {
			t.Fatalf("other %+v", p)
		}
		for _, m := range out.Matches {
			if p.StartMS < m.EndMS && p.EndMS > m.StartMS {
				t.Fatalf("matched span in both groups: %+v", p)
			}
		}
	}
	if _, persisted, err := s.store.textVector(ctx, topicTextDefinition, topicTextSHA(definition), v); err != nil || persisted {
		t.Fatalf("draft persisted %v: %v", persisted, err)
	}
	for _, table := range []string{"topic_library", "topic_suggestion", "topic_verdict"} {
		var n int
		if err := s.store.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("preview changed %s: %d %v", table, n, err)
		}
	}
	cli.write("too-long", "too many")
	if _, err := s.matchDraft(ctx, scope, "too many tokens", ""); err != errPreviewTooLong {
		t.Fatalf("oversize draft: %v", err)
	}
}
