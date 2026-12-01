package startertopics

import "testing"

func TestCuesAcrossMeetingTypes(t *testing.T) {
	cases := []struct{ key, yes, no string }{
		{"agenda", "There are three topics to discuss at this committee meeting.", "I wrote up the minutes from last month."},
		{"small-talk", "How was your weekend? We took the kids out on the lake.", "Let's work through the staffing numbers."},
		{"tech-check", "You're on mute. Can everyone see my screen now?", "The proposed equipment includes a new microphone."},
		{"decisions", "That's settled. We'll stick with the current supplier.", "We still need to decide which supplier to use."},
		{"action-items", "I'll book the hall and send the confirmation on Tuesday.", "I booked the hall and sent the confirmation yesterday."},
		{"wrap-up", "Any more before we go? Thanks everyone, bye.", "Next week we start work on the extension."},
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
