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
		{`{"titles":["Team meeting","Solar panels","Solar panels rollout"]}`, "Solar panels rollout"},
		{`{"titles":["光伏发电","Hello","未提及"]}`, "光伏发电"},
		{`{"titles":["Team meeting","Solar panels invented","Solar solar"]}`, ""},
		{`{"titles":["Solar panels",`, ""},
		{`{"titles":["Solar\npanels","<think>",""]}`, ""},
	} {
		got, err := best(tc.out, "Team meeting about solar panels rollout 光伏发电")
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q %v", tc.out, got, err)
		}
	}
}
