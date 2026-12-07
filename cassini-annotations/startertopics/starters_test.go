package startertopics

import "testing"

func TestCuesAcrossMeetingTypes(t *testing.T) {
	cases := []struct{ key, yes, no string }{
		{"agenda", "There are three topics to discuss at this committee meeting.", "I wrote up the minutes from last month."},
		{"agenda", "Okay, let's get started. Who wants to go first?", "I'll start working on the fence next week."},
		{"small-talk", "How was your weekend? We took the kids out on the lake.", "Let's work through the staffing numbers."},
		{"tech-check", "You're on mute. Can everyone see my screen now?", "The proposed equipment includes a new microphone."},
		{"tech-check", "Sorry, my connection is bad, I lost you for a moment.", "The recording had clear audio in every room."},
		{"decisions", "That's settled. We'll stick with the current supplier.", "We still need to decide which supplier to use."},
		{"decisions", "In the end we decided not to renew the lease.", "I agree with you that the lease is expensive."},
		{"action-items", "I'll book the hall and send the confirmation on Tuesday.", "I booked the hall and sent the confirmation yesterday."},
		{"action-items", "Could you share the budget sheet? Let me know when it is ready.", "Can you hear the difference between the two?"},
		{"wrap-up", "Any more before we go? Thanks everyone, bye.", "Next week we start work on the extension."},
		{"scheduling", "I'll be away on Thursday, so can we meet tomorrow at ten?", "The release slipped by a month."},
		{"scheduling", "Let's talk tomorrow at 10:30.", "We shipped 10 fixes at 3 sites."},
		{"open-questions", "We haven't decided who signs the lease, so let's come back to that next week.", "Does that answer your question? Yes, it does."},
		{"concerns", "I'm a bit worried about the cost, and the main risk is the deadline.", "As far as I'm concerned, the repair went well."},
	}
	for _, c := range cases {
		t.Run(c.key, func(t *testing.T) {
			for _, s := range Catalog {
				if s.Key == c.key {
					if Cues(c.yes)&s.Bit == 0 || Cues(c.no)&s.Bit != 0 {
						t.Fatal("unexpected cue match")
					}
					return
				}
			}
			t.Fatal("missing starter")
		})
	}
}

// Speech recognition writes hesitations and stutters between the words of a
// cue. The wide cues were measured on text without them.
func TestCuesIgnoreFillersAndRepeatedWords(t *testing.T) {
	const actionItems = 16
	for _, text := range []string{"I'll send the minutes tomorrow.", "I'll, uh, send the minutes tomorrow.", "I I I'll um send send the minutes tomorrow."} {
		if Cues(text)&actionItems == 0 {
			t.Fatalf("no action item cue in %q", text)
		}
	}
	if normalize("Uh, the the UNMUTED mic’s fine") != "the unmuted mic's fine" {
		t.Fatalf("normalize: %q", normalize("Uh, the the UNMUTED mic’s fine"))
	}
}

// Stored passages carry these bits, and library topics are recognised by
// their key and definition. A reused bit or a definition that is also an
// earlier one would silently change what old data means.
func TestCatalogBitsAndDefinitionsAreDistinct(t *testing.T) {
	bits := map[uint16]string{}
	texts := map[string]string{}
	for _, s := range Catalog {
		if s.Bit == 0 || s.Bit&(s.Bit-1) != 0 || bits[s.Bit] != "" {
			t.Fatalf("%s: bit %d is not a free single bit", s.Key, s.Bit)
		}
		bits[s.Bit] = s.Key
		for _, text := range append([]string{s.Definition}, s.Earlier...) {
			if len([]rune(text)) > 1000 || texts[text] != "" {
				t.Fatalf("%s: definition reused or too long: %q", s.Key, text)
			}
			texts[text] = s.Key
		}
	}
	for key, bit := range map[string]uint16{"agenda": 1, "small-talk": 2, "tech-check": 4, "decisions": 8, "action-items": 16, "wrap-up": 32} {
		if bits[bit] != key {
			t.Fatalf("bit %d moved from %s to %q", bit, key, bits[bit])
		}
	}
}
