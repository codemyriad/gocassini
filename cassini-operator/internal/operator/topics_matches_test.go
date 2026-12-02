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
	out, err := s.matchDraft(ctx, scope, definition, "", 0)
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
	if _, err := s.matchDraft(ctx, scope, "too many tokens", "", 0); err != errPreviewTooLong {
		t.Fatalf("oversize draft: %v", err)
	}
}

func TestDraftPreviewPagesCoverEveryRankedMatch(t *testing.T) {
	// Equal scores keep scan order, including across page boundaries.
	all := make([]previewPassage, 43)
	for i := range all {
		all[i] = previewPassage{proposalEvidence: proposalEvidence{StartMS: int64(i)}, score: float64(i % 2)}
	}
	page := func(n int) topicMatchPreview {
		out := topicMatchPreview{PageSize: previewMatchPageSize, Matches: append([]previewPassage(nil), all...)}
		out.selectMatchPage(n)
		return out
	}
	var ranked []previewPassage
	for i := 1; i <= 3; i++ {
		p := page(i)
		if p.Matched != len(all) || p.Page != i {
			t.Fatalf("page %d: %+v", i, p)
		}
		ranked = append(ranked, p.Matches...)
	}
	if len(ranked) != len(all) {
		t.Fatalf("got %d of %d matches", len(ranked), len(all))
	}
	for i, p := range ranked {
		want := 2*i + 1
		if i >= 21 {
			want = 2 * (i - 21)
		}
		if p.StartMS != int64(want) {
			t.Fatalf("rank %d: got passage %d, want %d", i, p.StartMS, want)
		}
	}
	sample := page(0)
	if len(sample.Matches) != 3 || sample.Matches[2] != ranked[2] {
		t.Fatalf("sample: %+v", sample)
	}
	last := page(500)
	if last.Page != 3 || len(last.Matches) != 3 || last.Matches[2] != ranked[42] {
		t.Fatalf("last page: %+v", last)
	}
}

// The editor words its advice by whether the cue rules or the definition
// decided the preview.
func TestDraftPreviewSaysWhenStarterRulesApplied(t *testing.T) {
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
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='k' WHERE opus_name='shown.opus'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var tagID, definition string
	if err := s.store.db.QueryRow(`SELECT tag_id,definition FROM topic_library WHERE origin='starter:decisions'`).Scan(&tagID, &definition); err != nil {
		t.Fatal(err)
	}
	scope := tagScope{visible: []string{"shown.opus"}, entries: []catalogHydration{{id: "shown", opusName: "shown.opus"}}}
	for text, want := range map[string]bool{definition: true, "Our own idea of a decision.": false} {
		out, err := s.matchDraft(ctx, scope, text, tagID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if out.Starter != want {
			t.Fatalf("%q: starter rules %v, want %v", text, out.Starter, want)
		}
	}
	if out, err := s.matchDraft(ctx, scope, definition, "", 0); err != nil || out.Starter {
		t.Fatalf("a new topic with a starter's words follows the cue rules: %v %v", out.Starter, err)
	}
}
