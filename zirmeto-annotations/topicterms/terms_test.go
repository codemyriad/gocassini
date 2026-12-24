package topicterms

import (
	"reflect"
	"testing"
)

func TestSplitKeepsWordsOfThreeRunesOrMore(t *testing.T) {
	for text, want := range map[string][]string{
		"Release planning, Q3: go!": {"release", "planning"},
		"मीरा शर्मा":                {"मीरा", "शर्मा"},
		"José-María de la Cruz":     {"josé", "maría", "cruz"},
		"2026 budget budget":        {"2026", "budget", "budget"},
		"":                          nil,
	} {
		if got := Split(text); !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%q) = %q, want %q", text, got, want)
		}
	}
}
