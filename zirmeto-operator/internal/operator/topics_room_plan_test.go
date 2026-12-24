package operator

import (
	"reflect"
	"testing"
)

func TestARoomPlanKeepsDecisionsAndCapsOpenProposals(t *testing.T) {
	member := func(name string) []proposalCandidate { return []proposalCandidate{{Opus: name}} }
	groups := []proposalGroup{
		{Members: member("a.opus")}, // continues a dismissed proposal
		{Members: member("b.opus")}, // part of that dismissed proposal
		{Members: member("c.opus")}, // continues an open proposal
		{Members: member("d.opus")}, // new
		{Members: member("e.opus")}, // new, over the cap
	}
	stored := []storedProposal{{ID: "dismissed", State: proposalDismissed}, {ID: "open", State: proposalOpen}}
	match := []int{0, -1, 1, -1, -1}
	partOf := []int{-1, 0, -1, -1, -1}
	plans, parts := planRoomProposals(groups, stored, match, partOf, 2)
	want := []roomProposalPlan{{0, 0, false}, {2, 1, true}, {3, -1, true}}
	if !reflect.DeepEqual(plans, want) {
		t.Fatalf("plans %+v, want %+v", plans, want)
	}
	if len(parts) != 1 || len(parts[0]) != 1 || parts[0][0].Opus != "b.opus" {
		t.Fatalf("the decided proposal keeps its other half: %+v", parts)
	}
	// A decided proposal is kept whatever the cap.
	if plans, _ := planRoomProposals(groups, stored, match, partOf, 0); !reflect.DeepEqual(plans, []roomProposalPlan{{0, 0, false}}) {
		t.Fatalf("no open proposals allowed: %+v", plans)
	}
}
