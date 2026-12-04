package startertopics

import (
	"regexp"
	"slices"
	"strings"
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

// The samples reach what the patterns cannot show. Each starter has a sample
// that its pattern matches once in the normalized text and not at all in the
// raw text, so Cues on raw text, or a rule of two hits, changes its bits and
// so CueVersion. Each other apostrophe sits where a plain one gives the
// action-items bit, so normalize reading it as an apostrophe changes them too.
func TestCueSamplesShowHowCuesMatch(t *testing.T) {
	var action uint16
	for _, starter := range Catalog {
		if starter.Key == "action-items" {
			action = starter.Bit
		}
		found := false
		for _, sample := range cueSamples {
			if Cues(sample) != starter.Bit {
				continue
			}
			found = true
			if starter.cue.MatchString(sample) {
				t.Errorf("%s: sample %q matches before normalize", starter.Key, sample)
			}
			if hits := len(starter.cue.FindAllStringIndex(normalize(sample), -1)); hits != 1 {
				t.Errorf("%s: sample %q has %d hits, want 1", starter.Key, sample, hits)
			}
		}
		if !found {
			t.Errorf("%s: no sample in cueSamples gives only bit %d", starter.Key, starter.Bit)
		}
	}
	for _, apostrophe := range []string{"‘", "ʼ"} {
		found := false
		for _, sample := range cueSamples {
			if !strings.Contains(sample, apostrophe) {
				continue
			}
			found = true
			if got := Cues(strings.ReplaceAll(sample, apostrophe, "'")); got != action {
				t.Errorf("sample %q with a plain apostrophe gives bits %d, want action-items %d", sample, got, action)
			}
		}
		if !found {
			t.Errorf("no sample in cueSamples has the apostrophe %q", apostrophe)
		}
	}
}
