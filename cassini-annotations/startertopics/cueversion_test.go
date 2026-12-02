package startertopics

import (
	"regexp"
	"slices"
	"testing"
)

// CueVersion moves with each thing that can change a stored cue bit, and
// with nothing else: the recorder's pin on it must fail for a changed
// pattern and stay quiet for a reworded definition.
func TestCueVersionFollowsWhatDecidesTheBits(t *testing.T) {
	base := CueVersion()
	if len(base) != 16 || base != CueVersion() {
		t.Fatalf("CueVersion %q is not a stable 16-character digest", base)
	}
	catalog := slices.Clone(Catalog)
	t.Cleanup(func() { Catalog = catalog })
	change := func(name string, want bool, edit func()) {
		t.Helper()
		Catalog = slices.Clone(catalog)
		edit()
		if got := CueVersion() != base; got != want {
			t.Errorf("%s: version changed = %t, want %t", name, got, want)
		}
		Catalog = slices.Clone(catalog)
	}
	change("a pattern", true, func() {
		Catalog[0].cue = regexp.MustCompile(Catalog[0].cue.String() + `|\bfirst of all\b`)
	})
	change("a bit", true, func() { Catalog[0].Bit = 1 << 15 })
	change("a key", true, func() { Catalog[0].Key += "-2" })
	change("a starter fewer", true, func() { Catalog = Catalog[1:] })
	change("a filler", true, func() {
		fillers["like"] = true
		t.Cleanup(func() { delete(fillers, "like") })
	})
	delete(fillers, "like")
	// What the scorer reads, and the order of the catalogue, change no bit.
	change("a definition, a label, a position and a similarity", false, func() {
		Catalog[0].Definition, Catalog[0].Label = "Other words.", "Other"
		Catalog[0].Position, Catalog[0].Similarity = Closing, 0.9
	})
	change("the order", false, func() { slices.Reverse(Catalog) })
}

// The sample CueVersion normalizes shows every rule of normalize, so a
// changed rule changes the version.
func TestCueVersionSampleShowsEveryNormalizeRule(t *testing.T) {
	if got, want := normalize(normalizeSample), "the call's at 10 30 it's un muted monday ok"; got != want {
		t.Fatalf("normalize(%q) = %q, want %q", normalizeSample, got, want)
	}
}
