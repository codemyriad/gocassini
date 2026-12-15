package localtitle

import (
	"strings"
	"testing"
)

func TestTitleAnchor(t *testing.T) {
	for _, n := range []int{600, 50000, 100000} {
		text := strings.Repeat("語", n) + "middle" + strings.Repeat("è", n)
		if got := anchor(text); got != strings.Repeat("語", 600)+"\n"+strings.Repeat("è", 600) {
			t.Fatal("wrong Unicode anchor")
		}
	}
}
func TestGroundedTitle(t *testing.T) {
	for _, tc := range []struct{ out, want string }{
		{`{"candidates":["Team meeting","Solar panels","Solar panels rollout"],"best_title":"Team meeting"}`, "Solar panels rollout"},
		{`{"candidates":["光伏发电","会议纪要","未提及"],"best_title":"会议纪要"}`, "光伏发电"},
		{`{"candidates":["Team meeting","Solar panels invented","Solar solar"]}`, ""},
		{`{"candidates":["Solar panels rollout","Solar panels","Team meeting"],"best_title":"Solar panels"}`, "Solar panels"},
		{"Team meeting\nSolar panels\nInvented budget", "Solar panels"},
		{`{"candidates":["Solar panels",`, ""},
		{`{"candidates":["Solar\npanels","<think>",""]}`, ""},
	} {
		got, err := best(tc.out, "Team meeting about solar panels rollout 光伏发电 会议纪要")
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q %v", tc.out, got, err)
		}
	}
}
