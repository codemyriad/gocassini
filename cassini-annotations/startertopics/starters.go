// Package startertopics describes editable meeting-navigation topics and the
// English speech cues the recorder can recognise without storing transcript text.
package startertopics

import (
	"regexp"
	"strings"
	"unicode"
)

type Position int

const (
	Anywhere Position = iota
	Opening
	Closing
)

// Cue bits are part of the recorder's passage format. Keep their values stable.
type Starter struct {
	Key, Label, Definition string
	Bit                    uint8
	Position               Position
	cue                    *regexp.Regexp
}

func cue(patterns ...string) *regexp.Regexp {
	return regexp.MustCompile(`\b(?:` + strings.Join(patterns, "|") + `)\b`)
}

var Catalog = []Starter{
	{"agenda", "Agenda", "Setting out the purpose of this meeting, listing the topics to cover or agreeing what to discuss first.", 1, Opening,
		cue(
			`on (?:our|the|today's) agenda`,
			`today's agenda`,
			`agenda (?:for today|item)`,
			`what (?:we(?:'re going to| need to| want to| should)|i(?:'d like to| want to)) (?:cover|discuss) (?:today|first|on this call)`,
			`purpose of (?:this|the) (?:meeting|call)`,
			`(?:two|three|four|a few) (?:things|items|topics) (?:to|we (?:need|want) to) (?:cover|discuss|go (?:over|through))`,
		)},
	{"small-talk", "Chitchat", "Greeting each other and catching up about life outside work, such as the weekend, holidays or the weather, before the meeting gets underway.", 2, Opening,
		cue(
			`how (?:was|is) your (?:weekend|holiday|vacation|trip)`,
			`how (?:are you(?: doing)?|have you been)`,
			`good (?:morning|afternoon) (?:everyone|everybody|all)`,
			`nice to see you`,
			`(?:cold|hot|sunny|rainy|snowing|raining) (?:here|today|outside)`,
			`(?:very|really|so) (?:cold|hot)`,
			`how(?:'s| is) (?:it going|the weather)`,
			`did you have a (?:good|nice) weekend`,
			`(?:the )?weather (?:here|today|is|was)`,
			`what(?:'s| is) the weather`,
		)},
	{"tech-check", "Tech check", "Checking or fixing the live call when someone cannot hear, be heard, see the shared screen or stay connected.", 4, Anywhere,
		cue(
			`(?:can|could) (?:you|everyone|everybody|anyone|you guys) (?:see (?:my|the shared) screen|hear (?:me|us))`,
			`(?:i|we) (?:can(?:not|'t| t)?|couldn't) hear (?:you|anything)`,
			`you(?:'re| are) (?:on mute|muted|breaking up|frozen)`,
			`(?:wrong|muted) (?:mic|microphone)`,
			`(?:my|your|the) (?:mic|microphone) (?:is|was|isn't) (?:muted|off|working|the wrong)`,
			`unmute (?:yourself|your mic)`,
			`lost (?:your|the) (?:audio|sound)`,
			`screen (?:is|has) frozen`,
		)},
	{"decisions", "Decisions", "Making a choice and explicitly agreeing which option to adopt, approve or go ahead with.", 8, Anywhere,
		cue(
			`(?:we(?:'ve| have)?|i(?:'ve| have)?) (?:decided|agreed) (?:to|on|that|we)`,
			`(?:we(?:'ll| will)|let's) (?:go|stick) with`,
			`(?:that's|that is) (?:settled|decided)`,
			`(?:the|our) decision (?:is|was) (?:to|that|we)`,
			`we(?:'re| are) going (?:to go )?with`,
			`(?:we|i) approve (?:it|that|this)`,
			`let's do (?:that|it) then`,
		)},
	{"action-items", "Action items", "Someone commits to a concrete follow-up, or assigns it to a person who will carry it out after the meeting.", 16, Anywhere,
		cue(
			`(?:i'll|i will|i'm going to|i am going to|we'll|we will) (?:also |go (?:and )?|then |just )?(?:send|email|call|book|follow up|write up|schedule|draft|update|check with|reach out|ask|contact|take care of|take (?:that|this) on|put together|get back to|report back|set up)`,
			`(?:i'll|i will) (?:take|handle|own) (?:this|that|the follow up)`,
			`(?:could|can|will) you (?:please )?(?:send|follow up with|check with|schedule|book|email|write up|take care of|reach out to)`,
			`(?:my|your) action item is`,
		)},
	{"wrap-up", "Wrapping up", "Closing the meeting with a recap, an invitation for final questions, a next meeting time or a goodbye.", 32, Closing,
		cue(
			`(?:wrap|wrapping) (?:it |this |things |the meeting )?up`,
			`(?:meeting|call)(?: is)? adjourned`,
			`(?:we're|we are) (?:out of|over) time`,
			`(?:close|end) (?:it|this|the meeting|the call)`,
			`(?:any|anything) (?:else|more) before we (?:go|finish)`,
			`(?:before we go|just to recap)`,
			`(?:thanks|thank you) (?:everyone|everybody|for joining)`,
			`(?:see|talk to) (?:you|ya|you guys) (?:all |again )?(?:next|tomorrow|soon|later)`,
			`(?:goodbye|bye bye|bye)`,
		)},
}

// Cues records which kinds of evidence a passage contains. Token boundaries
// keep "unmuted" from matching "muted" and recognise punctuation in ASR output.
func Cues(text string) uint8 {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '’':
			return '\''
		case unicode.IsLetter(r) || r == '\'':
			return unicode.ToLower(r)
		default:
			return ' '
		}
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	var flags uint8
	for _, starter := range Catalog {
		if starter.cue.MatchString(text) {
			flags |= starter.Bit
		}
	}
	return flags
}
