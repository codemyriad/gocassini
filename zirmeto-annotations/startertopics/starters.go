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

// LibraryVersion counts catalogue releases. Raise it when a starter is added
// (set its Added to the new value) or a definition is reworded (list the old
// text in Earlier): each server applies a version once.
const LibraryVersion = 2

// Cue bits are part of the recorder's passage format. Keep their values stable.
type Starter struct {
	Key, Label, Definition string
	Bit                    uint16
	Position               Position
	// Added is the library version that first installed this starter. A
	// server that already has an older library receives only the newer ones.
	Added int
	// Similarity is the lowest similarity between a cued passage and the
	// definition, where the labelled passages asked for more than the
	// scorer's default. Zero keeps the default.
	Similarity float64
	// Earlier lists the definitions this starter shipped with before. A
	// library topic still on one of them was never edited by a person: it
	// keeps the cue rules and is moved to Definition.
	Earlier []string
	cue     *regexp.Regexp
}

func cue(patterns ...string) *regexp.Regexp {
	return regexp.MustCompile(`\b(?:` + strings.Join(patterns, "|") + `)\b`)
}

// Fragments several cues share: days, clock hours in words or digits,
// near-future times, the speaker committing to something, and the adverbs
// that may follow.
const (
	weekday = `(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)`
	hour    = `(?:one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|noon|midday|\d\d?(?: \d\d)?(?: ?(?:am|pm))?)`
	soon    = `(?:today|tomorrow|tonight|later|` + weekday + `|next week|next ` + weekday + `|this (?:afternoon|evening|morning|week)|on ` + weekday + `|after (?:lunch|the (?:call|meeting|standup)|this call|this meeting|that)|before lunch|in the (?:afternoon|morning|evening))`
	willDo  = `(?:i'll|i will|we'll|we will)`
	adverbs = `(?:(?:also|then|just|probably|definitely|maybe|go and|try to|try and|make sure to|quickly|first) )*`
)

// The catalogue was chosen on labelled passages from recorded meetings
// (docs/proposals/automatic-tagging/evaluation.md, "Starter topics, second
// round"). A cue stays only if the passages it matched were mostly the topic;
// wide patterns such as a bare "we should" or "the problem is" were measured
// and left out. Patterns match normalized text, see normalize.
var Catalog = []Starter{
	{Key: "agenda", Label: "Agenda", Bit: 1, Position: Opening, Added: 1,
		Definition: "Starting the meeting: saying what it is for, listing what will be covered, or agreeing who or what goes first.",
		Earlier:    []string{"Setting out the purpose of this meeting, listing the topics to cover or agreeing what to discuss first."},
		cue: cue(
			`on (?:our|the|today's|my) agenda`,
			`today's agenda`,
			`agenda (?:for (?:today|this)|item|items|is)`,
			`what (?:we|i)(?:'re going to|'re gonna|'m going to|'m gonna|'ll| will| need to| want to| wanted to| should|'d like to| would like to) (?:cover|discuss|talk about|go over|go through) (?:today|first|on this call|in this call|in this meeting|now)`,
			`(?:today|in this (?:call|meeting|session|talk)) (?:we|i)(?:'ll| will| are going to|'re going to|'re gonna|'m going to|'m gonna| want to| wanted to|'d like to| would like to| need to) (?:talk about|discuss|cover|go over|go through|look at|focus on|show|present|review)`,
			`(?:i'm going to|i'm gonna|i'll|i will|i want to|i'd like to|i would like to|we're going to|we're gonna|we'll) (?:talk|speak|tell you|give (?:you )?(?:a|an) (?:talk|overview|introduction)) (?:to you )?(?:about|on)`,
			`(?:purpose|goal|point|aim|objective) of (?:this|the|today's|our) (?:meeting|call|session|talk|presentation)`,
			`(?:plan|goal|topic|topics) for (?:today|this (?:call|meeting|session))`,
			`(?:a few|a couple of|two|three|four|five|several|some) (?:things|items|topics|points) (?:to|i want to|i wanted to|i'd like to|we need to|we want to|we should|i need to) (?:cover|discuss|go over|go through|talk about|bring up|raise)`,
			`(?:item|items|point|points|topic|topics) on (?:the|my|our) (?:agenda|list)`,
			`(?:okay|ok|alright|all right|right|so|yeah|yes|good|cool|well) (?:let's|shall we|should we|we can) (?:get )?(?:start|started|begin|kick off)`,
			`(?:let's|shall we|should we|can we) (?:get started|kick off|kick it off|get going)`,
			`(?:who|who's|anyone|anybody|someone) (?:wants to|would like to|is going to|going to|gonna|can|will|should) (?:start|go first|begin|kick off|kick us off)`,
			`who (?:starts|goes first|begins)`,
			`(?:do you|you) (?:want to|wanna) (?:start|go first|kick off|kick us off)`,
			`(?:i can|i'll|i will|shall i|should i|let me|want me to) (?:go first|kick off|kick us off|start first|start then)`,
			`(?:are )?we (?:still )?waiting (?:for|on)`,
			`(?:let's|shall we|should we) wait (?:for|a|another|one|two|until)`,
			`is (?:everyone|everybody) here`,
			`is \w+ (?:joining|coming|going to join|gonna join)`,
		)},
	{Key: "small-talk", Label: "Chitchat", Bit: 2, Position: Opening, Added: 1,
		Definition: "Friendly small talk before the meeting starts: how people are, their weekend, holidays, health or the weather.",
		Earlier:    []string{"Greeting each other and catching up about life outside work, such as the weekend, holidays or the weather, before the meeting gets underway."},
		cue: cue(
			`how (?:was|is|were) (?:your|the) (?:weekend|holiday|holidays|vacation|trip|flight|evening|day off|break|summer|birthday|party|concert|wedding|journey)`,
			`how (?:are you(?: doing| guys| all| today)?|have you been|are things|you doing|is everyone|is everybody)`,
			`how(?:'s| is) (?:it going|the weather|everyone|everybody|life|your (?:day|week|morning)|the (?:family|baby|kids))`,
			`good (?:morning|afternoon|evening) (?:everyone|everybody|all|guys|folks|team)`,
			`(?:nice|good|great|lovely) to see you`,
			`long time no see`,
			`welcome back`,
			`did you have a (?:good|nice|great) (?:weekend|holiday|vacation|trip|time|break)`,
			`(?:had|have|was) a (?:good|nice|great|fun|long|busy|relaxing|quiet|lovely) (?:weekend|holiday|vacation)`,
			`(?:what|anything) (?:did you do|are you doing|you up to|planned|fun) (?:on|at|over|this|for|last) (?:the )?weekend`,
			`plans for the (?:weekend|holidays|summer|evening)`,
			`(?:cold|hot|warm|sunny|rainy|snowing|raining|freezing|windy|humid|cloudy|foggy) (?:here|today|outside|out there|this morning|this week)`,
			`(?:very|really|so|quite|pretty|super) (?:cold|hot|warm|sunny|rainy|windy|humid)`,
			`(?:the )?weather (?:here|today|is|was|has been)`,
			`what(?:'s| is) the weather`,
			`heat ?wave`,
			`(?:it's|it is|it was|it's been|it has been) (?:raining|snowing|pouring|freezing|boiling|sunny)`,
			`happy (?:birthday|new year|holidays|easter|christmas|anniversary)`,
			`merry christmas`,
			`(?:are you|you) feeling (?:any )?(?:better|well|okay|ok)`,
			`(?:got|have|had|caught) (?:a|the) (?:cold|flu|fever|cough)`,
			`jet ?lag`,
		)},
	{Key: "tech-check", Label: "Tech check", Bit: 4, Position: Anywhere, Added: 1,
		Definition: "Sorting out the call itself: checking that everyone can hear and be heard, fixing a muted or wrong microphone, a frozen video or a bad connection.",
		Earlier:    []string{"Checking or fixing the live call when someone cannot hear, be heard, see the shared screen or stay connected."},
		cue: cue(
			`(?:can|could|do|did) (?:you|everyone|everybody|anyone|anybody|you guys|you all|we|they) (?:all |guys |both |still |now |actually )?(?:hear|see) (?:me|us|my screen|the shared screen|the screen|my (?:window|browser|terminal|slides|tab))`,
			`(?:am i|are you|is he|is she|are we) (?:audible|frozen|muted|on mute|still there|still here|coming through)`,
			`(?:i|we|he|she|they) (?:can(?:not|'t| t| not)?|couldn't|could not|don't|didn't) (?:really |quite |actually )?hear (?:you|him|her|them|anything|anyone|a thing|me|us|that|what)`,
			`(?:i|we) (?:can(?:not|'t| not)|couldn't|don't) see (?:your|the|his|her) (?:screen|shared screen|slides|window|video|camera)`,
			`(?:you|he|she|they|i)(?:'re| are|'s| is| were| was|'m| am) (?:still |now |probably |maybe )?(?:on mute|muted|breaking up|frozen|cutting out|cutting off|very quiet|too quiet|echoing|choppy|robotic|freezing|glitching)`,
			`you (?:froze|cut out|broke up|cut off|went silent|went quiet)`,
			`i was (?:on mute|muted)`,
			`(?:forgot to|need to|have to|can you|please|could you) unmute`,
			`(?:wrong|muted) (?:mic|microphone)`,
			`(?:my|your|his|her) (?:mic|microphone|headphones|headset|earphones|airpods|webcam|camera) (?:is|was|isn't|wasn't|are|aren't|keeps|kept|doesn't|didn't|died|stopped|seems|is not|not|won't)`,
			`(?:my|your|the) (?:mic|microphone) (?:is|was|isn't) (?:muted|off|working|the wrong)`,
			`unmute (?:yourself|your mic|your microphone|myself)`,
			`(?:turn|switch) (?:on|off) (?:my|your|the) (?:camera|video|mic|microphone)`,
			`(?:my|your) (?:audio|sound|connection|internet|wifi|wi fi|video|signal) (?:is|was|isn't|wasn't|keeps|kept|doesn't|didn't|died|dropped|cut|broke|stopped|seems|is not|not|sounds|sounded|went)`,
			`(?:lost|losing|lose) (?:your|the|my) (?:audio|sound|connection|video|signal)`,
			`(?:lost|losing) you`,
			`(?:screen|video|picture|image|call) (?:is|has|was|just|got) (?:frozen|froze|freezing)`,
			`(?:bad|poor|terrible|unstable|weak|flaky|spotty) (?:connection|internet|signal|reception)`,
			`connection (?:dropped|is bad|issues|problems|is unstable|is terrible|died|is poor|is not)`,
			`(?:there's|there is|i hear|hearing|i have|you have|getting|i'm getting|we have|a lot of|some|an|bit of) (?:echo|background noise)`,
			`(?:is it|is that|is this|sounds?) better now`,
			`hear me now`,
			`(?:does|did) (?:it|that|this) work now`,
			`(?:okay|ok|yes|yeah|oh) (?:now )?i (?:can )?hear you`,
			`(?:can|i) hear you (?:now|well|fine|loud|clearly|perfectly|okay|ok|better)`,
			`hear you (?:loud and clear|fine|well)`,
			`(?:can|do) you hear`,
		)},
	{Key: "decisions", Label: "Decisions", Bit: 8, Position: Anywhere, Added: 1,
		Definition: "Making a choice and explicitly agreeing which option to adopt, approve or go ahead with.",
		cue: cue(
			`(?:we|i)(?:'ve| have| had|'d)? (?:already |just |finally |also |all |both |kind of |sort of |basically |actually )?(?:decided|agreed|settled|concluded|chose|opted) (?:to|on|that|we|not to|against|for)`,
			`as (?:we )?(?:agreed|decided)`,
			`like we (?:agreed|decided)`,
			`what we (?:agreed|decided)`,
			`(?:made|took|reached|came to) (?:a|the|that|this|our|my|an executive|a final) (?:decision|conclusion|call)`,
			`(?:the|our|that) decision (?:is|was) (?:to|that|we)`,
			`(?:the|our) (?:conclusion|consensus) (?:is|was)`,
			`(?:we(?:'ll| will)|let's) (?:just )?(?:go|stick) with`,
			`we(?:'re| are) (?:going|gonna) (?:to )?(?:go )?with`,
			`(?:we|i) (?:went|ended up going) with`,
			`(?:that's|that is|it's|it is) (?:settled|decided)`,
			`(?:we|i) approve (?:it|that|this)`,
			`let's do (?:that|it) then`,
			`(?:rule|ruled) (?:it|that|this|them) out`,
			`(?:shelved|scrapped|ditched|abandoned) (?:it|that|this|the idea|the plan)`,
		)},
	{Key: "action-items", Label: "Action items", Bit: 16, Position: Anywhere, Added: 1,
		Definition: "Someone commits to a concrete follow-up, or assigns it to a person who will carry it out after the meeting.",
		cue: cue(
			willDo+` `+adverbs+`(?:send|email|mail|call|message|text|ping|write to|reach out|ask|contact|talk to|talk with|speak to|speak with|chat with|get back to|get in touch|let (?:you|him|her|them|everyone|everybody|the team) know|report back|follow up|check with|check in with|sync with|catch up with|reply|respond|notify|inform|invite|forward|post|announce|share)`,
			willDo+` `+adverbs+`(?:write|write up|write down|draft|prepare|put together|create|open|file|submit|set up|book|schedule|reschedule|organize|organise|arrange|document|add (?:it|that|this|a|an|the|some|those|these|them))`,
			willDo+` `+adverbs+`(?:check|look into|have a look|take a look|investigate|find out|double check|verify|confirm|review|take care of|sort (?:it|that|this) out)`,
			`(?:i'm going to|i'm gonna|i am going to) (?:send|email|call|ping|ask|contact|follow up|check with|reach out|write up|book|schedule|report back|get back to)`,
			`(?:i'll|i will|i can) (?:take|handle|own|pick up|do) (?:this|that|it|the follow up|care of)`,
			`i volunteer`,
			`(?:could|can) you (?:please |maybe |also |just )*(?:send|follow up|check|schedule|book|email|write|take care of|reach out|share|look into|have a look|take a look|review|open|create|update|add|post|forward|set up|confirm|verify|prepare|invite|let (?:me|us|him|her|them) know)`,
			`(?:let me know|let us know|keep me posted|keep us posted|get back to me|ping me|send me|remind me) (?:if|when|what|how|once|whether|as soon as|after|about|tomorrow|later|today)`,
			`(?:my|your|an|one|another|as an) action (?:item|point)`,
			`action (?:items|points) (?:are|for|from)`,
			`(?:assign|assigned) (?:it|that|this|them) to`,
		)},
	{Key: "wrap-up", Label: "Wrapping up", Bit: 32, Position: Closing, Added: 1, Similarity: 0.64,
		Definition: "Closing the meeting: asking for anything else, thanking everyone, saying goodbye and when people will talk next.",
		Earlier:    []string{"Closing the meeting with a recap, an invitation for final questions, a next meeting time or a goodbye."},
		cue: cue(
			`(?:wrap|wrapping) (?:it |this |things |the meeting )up`,
			`wrapping up`,
			`(?:meeting|call)(?: is)? adjourned`,
			`(?:we're|we are) (?:out of|over|at|past) time`,
			`(?:close|end) (?:the meeting|the call)`,
			`call it a day`,
			`(?:before we go|just to recap)`,
			`(?:any|anything) (?:else|more)(?: before we (?:go|finish|close|end|wrap up))?`,
			`(?:any|no) (?:other|more|further|last|final) (?:questions|business|topics|points|comments|thoughts|things)`,
			`(?:last|final) (?:questions|comments|thoughts|words)`,
			`(?:thanks|thank you) (?:everyone|everybody|all|guys|for joining|for coming|for your time|for listening|for your attention)`,
			`(?:see|talk to|speak to|catch) (?:you|ya|you guys|you all|everyone|everybody)`,
			`(?:talk|speak|chat) (?:tomorrow|later|soon|next week|on `+weekday+`)`,
			`(?:till|until) (?:tomorrow|next (?:time|week)|`+weekday+`)`,
			`(?:goodbye|good bye|bye|ciao|cheers|take care)`,
			`have a (?:good|nice|great|lovely|wonderful) (?:day|weekend|evening|afternoon|night|one|rest|holiday|vacation|week|lunch|trip)`,
			`enjoy (?:your|the) (?:day|weekend|evening|lunch|holiday|vacation|rest|afternoon)`,
			`happy weekend`,
			`(?:i|we) (?:have to|need to|gotta|got to|must) (?:run|drop|leave|jump|hop off|head out|get going|log off|go now)`,
			`(?:i|we) (?:have to|need to|gotta|got to) go$`,
			`let you go`,
		)},
	{Key: "scheduling", Label: "Scheduling", Bit: 64, Position: Anywhere, Added: 2, Similarity: 0.66,
		Definition: "Arranging when to meet or talk next, and saying when someone will be away, on holiday, late or unavailable.",
		cue: cue(
			`(?:day|days|week|weeks|afternoon|morning|`+weekday+`|tomorrow|today) off`,
			`(?:off|away|offline|unavailable|on leave|traveling|travelling|flying) (?:tomorrow|today|next week|on `+weekday+`|this (?:afternoon|week|morning|evening|`+weekday+`)|for the rest|for (?:a|the|two|three|one|a couple of|a few|\d+) (?:day|days|week|weeks|hour|hours)|until|till|all (?:day|week|afternoon|morning)|next `+weekday+`)`,
			`on (?:vacation|holiday|holidays|leave|pto) (?:next|from|until|till|this|tomorrow|on|for|starting|the week)`,
			`(?:back|coming back) from (?:vacation|holiday|holidays|leave)`,
			`out of (?:the )?office`,
			`(?:public|bank|national) holiday`,
			`(?:won't|will not|not going to|not gonna|can't|cannot|not able to|may not|might not|won't be able to|probably won't) (?:be (?:here|there|around|available|able to (?:join|make it|attend|come)|online|joining|on the call|attending|working)|make it|join|attend)`,
			`(?:i'll|i will|i'm going to be|i'm gonna be|i'll be|i will be|i'm|i am|he's|she's|he'll be|she'll be|they'll be|we'll be|i might be|i may be) (?:away|absent|unavailable|traveling|travelling|out|late|offline|back|off|leaving early|joining late|a bit late|out of town|not working|not available|not here|not around|available|online) (?:on|from|until|till|for|next|this|tomorrow|today|in the|all|after|starting|only)`,
			`(?:skip|skipping|miss|missing|cancel|cancelling|canceling|cancelled|canceled) (?:the|our|this|tomorrow's|today's|next|`+weekday+`'s) (?:meeting|call|standup|stand up|sync|session|daily)`,
			`(?:let's|can we|could we|shall we|should we|we can|we could|we should|we'll|i'd like to|do you want to|maybe we can|maybe we could|we might) (?:all |both |just |maybe |also |then |quickly |briefly )*(?:meet|have (?:a|another|the|our) (?:call|meeting|chat|session|sync|catch up)|schedule|reschedule|set up (?:a|another) (?:call|meeting|chat|session)|sync|catch up|talk|chat|speak|do (?:it|this|that|the call|the meeting)|hop on a call|jump on a call|get together|pair|sit down|reconvene|regroup) (?:(?:again|with \w+|for (?:a|an|half an|one|ten|fifteen|thirty|five|\d+) (?:hour|minutes|minute|bit)|briefly|quickly) )*(?:`+soon+`|at `+hour+`|around `+hour+`|sometime|at some point|early next|later this)`,
			`(?:does|would|will|is) (?:that|this|it|`+weekday+`|tomorrow|today|the afternoon|the morning|`+hour+`|next week|that time) (?:still )?(?:work|ok|okay|fine|good|suit) (?:for|with) (?:you|everyone|everybody|me|us|him|her|them|all|you guys|you all|both)`,
			`(?:works|work|fine|good|ok|okay|perfect|better|best) (?:for me|with me|for us|for you|for everyone|for everybody) (?:too |as well )?(?:`+soon+`|at|on|in the|after|before|around|any ?time)`,
			`what time`,
			`which day`,
			`what day`,
			`(?:are|is|will|would) (?:you|everyone|everybody|he|she|they|anyone|you guys|you all|you both) (?:be )?(?:free|available|around|able to (?:join|meet|make it)) (?:`+soon+`|at|on|after|before|around|for a|then)`,
			`(?:i'm|i am|i'll be|we're|i will be|we are|we'll be) (?:free|available|busy|booked|in meetings|in a meeting|flexible) (?:`+soon+`|at|on|after|before|around|until|till|from|all|the whole|any ?time|most of|between)`,
			`(?:send|sent|sending|create|created|set up|forward|forwarded) (?:an|a|the|you (?:an|a|the)|him (?:an|a)|her (?:an|a)|them (?:an|a)|out (?:an|a|the)) (?:invite|calendar invite|invitation|calendar event|meeting invite)`,
			`(?:next|the next|our next|tomorrow's|`+weekday+`'s) (?:meeting|call|session|standup|stand up|sync|catch up|one on one) (?:is|will be|on|at|would be|should be)`,
			`(?:reschedule|rescheduling|rescheduled)`,
			`same time (?:tomorrow|next week)`,
			`(?:at|around|by|until|till|from|before|after) `+hour+` (?:cet|cest|utc|your time|my time|our time)`,
		)},
	{Key: "open-questions", Label: "Open questions", Bit: 128, Position: Anywhere, Added: 2,
		Definition: "Something left unresolved: a question nobody can answer yet, a choice still to be made, or a subject put off to a later conversation.",
		cue: cue(
			`(?:open|unanswered|unresolved|outstanding|big|main|real|key|only|remaining|important|hard|tricky|bigger|biggest) question (?:is|was|here|for|remains|about|to|that|would be|now|then|still)`,
			`(?:the|my|our) question (?:is|was|remains|here is|would be|then is|now is|still is) (?:whether|if|how|what|who|when|where|why|which|do|does|should|can|could|is|are|will)`,
			`(?:question|questions) (?:remains|remain|still stands|is still open|are still open)`,
			`(?:open|unresolved|outstanding|unanswered) (?:issue|point|decision|question)`,
			`we(?:'ll| will)? (?:still |also |really |just |first |probably |definitely )*(?:need|have|should) (?:to )?(?:decide|figure out|find out|work out|clarify|agree on|settle|resolve|answer|make a decision)`,
			`remains to be seen`,
			`we still don't know`,
			`(?:haven't|have not|hasn't|has not|didn't|still haven't|we haven't|not yet) (?:yet )?(?:decided|figured (?:it |that |this )?out|agreed|settled|concluded|resolved|made (?:a|the|any|that) (?:decision|call)|finalized|finalised)`,
			`(?:no|not a|don't have a|there's no|there is no|still no) (?:clear |final |good |definite |real )?(?:answer|decision|conclusion|agreement|consensus) (?:yet|on|for|so far|here|to that|to this|about)`,
			`up for (?:discussion|debate)`,
			`(?:still|is|it's|that's|remains|are) (?:undecided|unclear|up in the air|an open point|a question mark|unresolved)`,
			`we (?:still |really |honestly |just )?don't (?:really |actually |quite )?know yet`,
			`i don't know whether we`,
			`(?:let's|we can|we should|we could|we'll|we will|can we|could we|shall we|should we|maybe we can|maybe we should|i'd like to|we need to) (?:just |maybe |probably |rather |also |then )*(?:discuss|talk about|chat about|have a conversation about|revisit|come back to|get back to|return to|pick (?:it|this|that) up|go into|dig into|go deeper) (?:(?:it|this|that|them|those|these|the \w+|this \w+|that \w+|more|further|in detail|the details) )*(?:later|after|afterwards|offline|tomorrow|next time|next week|another time|separately|in a separate|in another|some other time|on `+weekday+`|outside (?:of )?(?:this|the) (?:call|meeting|standup))`,
			`(?:take|taking|park|parking|leave|leaving|keep|save) (?:it|this|that|the discussion|this discussion|that discussion) (?:offline|for later|for another|for a separate|for after)`,
			`(?:separate|another|dedicated|follow up) (?:call|meeting|session|conversation|discussion) (?:for|about|on) (?:it|this|that|the)`,
		)},
	{Key: "concerns", Label: "Concerns", Bit: 256, Position: Anywhere, Added: 2, Similarity: 0.64,
		Definition: "Someone voices a worry, risk or objection about a plan: what could go wrong, why they hesitate or what makes them uneasy.",
		cue: cue(
			`(?:i'm|i am|we're|we are|a bit|little|bit|quite|really|very|still|kind of|kinda|slightly|more|so) (?:worried|afraid|nervous|skeptical|sceptical|uneasy|anxious|scared|wary|hesitant|suspicious|paranoid)`,
			`(?:i'm|i am|we're|we are|a bit|little|bit|quite|really|very|still|more) concerned (?:about|that|with|by)`,
			`(?:what|one thing that|the thing that|the only thing that) (?:worries|concerns|scares|bothers) (?:me|us)`,
			`(?:be|being|more|very|really|so) (?:careful|cautious) (?:about|with|because|of|not to|to|here)`,
			`(?:my|the|our|one|a|main|biggest|big|only|another|real|major|some|potential|possible) (?:worry|worries|risk|risks|danger|dangers|fear|fears|downside|downsides|drawback|drawbacks|objection|objections|red flag|red flags)`,
			`(?:my|main|biggest|only|one|potential|some|another) (?:concern|concerns)`,
			`(?:bite us|backfire|blow up in|come back to (?:bite|haunt))`,
		)},
}

// fillers are hesitation sounds speech recognition writes down. They fall
// between the words of a cue ("I'll, uh, send it"), so they are dropped.
var fillers = map[string]bool{"uh": true, "um": true, "uhm": true, "umm": true, "er": true, "erm": true, "hmm": true, "hm": true, "mm": true, "mhm": true, "eh": true, "ah": true}

// normalize lowercases text, keeps only letters, digits and apostrophes,
// drops fillers and collapses a word repeated in a row ("I I I will" is
// "i will"). A clock time keeps its digits: "10:30" is "10 30". Token
// boundaries keep "unmuted" from matching "muted".
func normalize(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '’':
			return '\''
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'':
			return unicode.ToLower(r)
		default:
			return ' '
		}
	}, text)
	words := strings.Fields(text)
	kept := words[:0]
	for _, word := range words {
		if fillers[word] || len(kept) > 0 && kept[len(kept)-1] == word {
			continue
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " ")
}

// Cues records which kinds of evidence a passage contains.
func Cues(text string) uint16 {
	text = normalize(text)
	var flags uint16
	for _, starter := range Catalog {
		if starter.cue.MatchString(text) {
			flags |= starter.Bit
		}
	}
	return flags
}
