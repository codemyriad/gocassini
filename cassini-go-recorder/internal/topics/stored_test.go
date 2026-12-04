package topics

import (
	"fmt"
	"os"
	"regexp"
	"testing"

	"cassini-annotations/startertopics"
)

// storedWithPassages pins, for each chunker version, what an embed stores
// with a meeting's passages besides the vectors: the starter cue bits
// (startertopics.CueVersion) and the detected language (DetectorVersion).
//
// A server reads a meeting again only when its embed key changes, and of
// everything that decides those two only ChunkerVersion is in the key. So a
// changed cue pattern or language detector under the same chunker version
// would leave every meeting already read on the old bits and the old
// language, with nothing to tell the two kinds of meeting apart.
//
// Never edit an entry: add one for the new ChunkerVersion. The one exception
// is a change to what CueVersion digests that gives every passage the same
// bits as before; nothing stores CueVersion itself.
var storedWithPassages = map[string]struct{ cues, detector string }{
	"natural-3": {cues: "eec3114c197f50e2", detector: "whatlanggo-1.0.1/vote-1"},
}

func TestStoredPassageDataFollowsTheChunkerVersion(t *testing.T) {
	pin, ok := storedWithPassages[ChunkerVersion]
	if !ok {
		t.Fatalf("ChunkerVersion %q has no entry in storedWithPassages: add {cues: %q, detector: %q}",
			ChunkerVersion, startertopics.CueVersion(), DetectorVersion)
	}
	const rule = "meetings read before this change would keep what they have. Bump ChunkerVersion (chunk.go), so every server reads its meetings again, and add an entry for it to storedWithPassages; leave the entry for %q as it is"
	if got := startertopics.CueVersion(); got != pin.cues {
		t.Errorf("the starter cue patterns changed (startertopics.CueVersion %s, %s under ChunkerVersion %q): "+rule,
			got, pin.cues, ChunkerVersion, ChunkerVersion)
	}
	if DetectorVersion != pin.detector {
		t.Errorf("the language detector changed (DetectorVersion %q, %q under ChunkerVersion %q): "+rule,
			DetectorVersion, pin.detector, ChunkerVersion, ChunkerVersion)
	}
}

// voteRules pins the numbers behind each "vote-N" of DetectorVersion.
var voteRules = map[string]string{
	"vote-1": "a passage of 12 words votes at confidence 0.5; a language needs 0.6 of the words",
}

// DetectorVersion names the detector library at the version go.mod requires
// and the vote rules as they are, so neither changes without it.
func TestDetectorVersionNamesTheLibraryAndTheVote(t *testing.T) {
	parts := regexp.MustCompile(`^whatlanggo-(\S+)/(vote-\d+)$`).FindStringSubmatch(DetectorVersion)
	if parts == nil {
		t.Fatalf("DetectorVersion %q is not whatlanggo-<version>/vote-<n>", DetectorVersion)
	}
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	required := regexp.MustCompile(`(?m)^\s*github\.com/abadojack/whatlanggo v(\S+)`).FindSubmatch(mod)
	if required == nil {
		t.Fatal("go.mod does not require whatlanggo")
	}
	if string(required[1]) != parts[1] {
		t.Errorf("go.mod requires whatlanggo %s and DetectorVersion says %s: another library version is another detector, name it in DetectorVersion", required[1], parts[1])
	}
	rules := fmt.Sprintf("a passage of %d words votes at confidence %v; a language needs %v of the words",
		MinSupportingWords, passageConfidenceFloor, LanguageConfidenceFloor)
	if want, ok := voteRules[parts[2]]; !ok || want != rules {
		t.Errorf("the vote rules are %q and %s is pinned to %q: changed rules need a new vote number in DetectorVersion and an entry in voteRules", rules, parts[2], want)
	}
}
