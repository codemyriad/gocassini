package operator

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAConfirmMarksTheTagTheFileKnowsByTheTopicsName(t *testing.T) {
	teal := "teal"
	topic := topicLibraryRow{TagID: "tag_release", Label: "Release planning", Color: &teal}
	doc := func(tags ...string) json.RawMessage {
		var list []map[string]string
		for i := 0; i+1 < len(tags); i += 2 {
			list = append(list, map[string]string{"id": tags[i], "label": tags[i+1]})
		}
		raw, _ := json.Marshal(map[string]any{"tags": list})
		return raw
	}
	for _, c := range []struct {
		name string
		doc  json.RawMessage
		want topicMark
	}{
		{"no document", nil, topicMark{id: "tag_release", label: "Release planning"}},
		{"unreadable", json.RawMessage(`{`), topicMark{id: "tag_release", label: "Release planning"}},
		{"other tags only", doc("tag_x", "Budget"), topicMark{id: "tag_release", label: "Release planning"}},
		{"its own tag, renamed on the file", doc("tag_release", "Releases"), topicMark{id: "tag_release", label: "Releases"}},
		{"a local tag of that name", doc("tag_local", "release planning"), topicMark{id: "tag_local", label: "release planning", alias: true}},
		{"its own tag wins over a namesake", doc("tag_local", "Release Planning", "tag_release", "Release planning"), topicMark{id: "tag_release", label: "Release planning"}},
	} {
		if got := chooseMarkTag(c.doc, topic); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	mark := topicMark{id: "tag_local", label: "release planning", alias: true}
	styles := confirmTagStyles(mark, topic)
	if len(styles) != 1 || styles[0].Label != "release planning" || styles[0].Color != "teal" || styles[0].Icon != "" {
		t.Fatalf("styles %+v", styles)
	}
	if confirmTagStyles(mark, topicLibraryRow{TagID: "tag_plain"}) != nil {
		t.Fatal("a topic without a colour makes a plain tag")
	}
}

// Every topic quote, in the queue, the proposals and the preview, is read the
// same way: segments without words add nothing, not even a space.
func TestAQuoteSkipsSegmentsWithoutWords(t *testing.T) {
	quote, start := quoteSegments([]searchRow{{StartMS: 0, Text: " "}, {StartMS: 1000, Text: "We cut"}, {StartMS: 2000, Text: ""}, {StartMS: 3000, Text: " the release. "}})
	if quote != "We cut the release." || start != 1000 {
		t.Fatalf("quote %q at %d", quote, start)
	}
	long, _ := quoteSegments([]searchRow{{Text: strings.Repeat("word ", 100)}})
	if n := len([]rune(long)); n != topicQuoteRunes || !strings.HasSuffix(long, "…") {
		t.Fatalf("a long quote: %d runes %q", n, long)
	}
	if quote, _ := quoteSegments(nil); quote != "" {
		t.Fatalf("no segments: %q", quote)
	}
}

func TestAConfirmMarksTheMeetingOrEachChosenPassage(t *testing.T) {
	mark := topicMark{id: "tag_release", label: "Release planning"}
	whole := confirmOps(mark, nil)
	if len(whole) != 1 || !strings.Contains(string(whole[0]), `"target":{"kind":"meeting"}`) || !strings.Contains(string(whole[0]), `"id":"tag_release"`) {
		t.Fatalf("whole meeting: %s", whole)
	}
	ranges := confirmOps(mark, []topicPassageRange{{StartMS: 0, EndMS: 1000}, {StartMS: 5000, EndMS: 9000}})
	if len(ranges) != 2 || !strings.Contains(string(ranges[1]), `"endMs":9000`) || !strings.Contains(string(ranges[1]), `"kind":"time-range"`) {
		t.Fatalf("passages: %s", ranges)
	}
}
