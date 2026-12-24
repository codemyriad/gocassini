package topics

import "testing"

// embedKeyGolden is the key of the payload "p", the model "m@r", the chunker
// "c" and the recipe "r". cassini-operator computes keys with its own copy of
// the formula and pins the same value (TestTopicsEmbedKeyIsTheRecordersFormula
// there): were the two to differ, the operator would find every stored key
// stale and queue every meeting again on every pass.
const embedKeyGolden = "5d24aa81e113afc2bc8697490f6030125ed50b9a6141eec5d84c1d33f106632d"

func TestEmbedKeyFormulaIsPinned(t *testing.T) {
	if got := embedKey("p", "m@r", "c", "r"); got != embedKeyGolden {
		t.Fatalf("embedKey(p, m@r, c, r) = %s, want %s: the formula changed; cassini-operator's topicVersions.embedKey and its golden must change with it", got, embedKeyGolden)
	}
	if EmbedKey("p", "m@r") != embedKey("p", "m@r", ChunkerVersion, EmbedRecipeVersion) {
		t.Fatal("EmbedKey does not use this binary's chunker and recipe versions")
	}
	for name, other := range map[string]string{
		"payload": embedKey("q", "m@r", "c", "r"), "model": embedKey("p", "m@s", "c", "r"),
		"chunker": embedKey("p", "m@r", "d", "r"), "recipe": embedKey("p", "m@r", "c", "s"),
	} {
		if other == embedKeyGolden {
			t.Errorf("the key ignores the %s", name)
		}
	}
}
