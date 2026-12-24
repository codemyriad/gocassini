package startertopics

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// normalizeSample exercises every rule of normalize: case, a typographic
// apostrophe, digits in a clock time, punctuation, a filler and a word
// repeated in a row.
const normalizeSample = "Um, the the CALL’s at 10:30 — it's un-muted, uh, Monday… OK ok?"

// cueSamples are sentences whose bits CueVersion records, so a change to Cues
// or normalize that the patterns do not show still changes the version. Each
// starter has one sentence that matches it once and only after normalize
// (case, a typographic apostrophe, a filler, punctuation), so matching raw
// text or asking for more than one hit changes its bits. The two other
// apostrophes, which normalize does not read as one today, and a word that
// only contains a cue ("unmuted") give no bit.
var cueSamples = []string{
	"So, WHAT we’re going to discuss today…",
	"Hmm, how WAS your weekend?",
	"Can you, uh, HEAR me?",
	"We’ve, um, decided to ship it.",
	"I’ll, uh, send the notes.",
	"OK, let’s WRAP it up.",
	"I’m OFF tomorrow.",
	"The OPEN question is, er, whether it scales.",
	"I’m a bit, um, WORRIED.",
	"I‘ll send the notes.",
	"Iʼll send the notes.",
	"It was unmuted, then the the screen went dark.",
}

// CueVersion identifies everything that decides the bits Cues gives a
// passage: each starter's key, bit and pattern, the fillers, what normalize
// makes of a sample of text, and the bits Cues gives each of cueSamples.
// The order of the catalogue does not change it.
//
// The recorder stores the bits with a meeting's passages and reads a meeting
// again only when its embed key changes. Nothing in that key follows the
// patterns by itself, so the recorder pins this value to its ChunkerVersion
// (cassini-go-recorder/internal/topics, TestStoredPassageDataFollowsTheChunkerVersion):
// after a change here that test fails until ChunkerVersion moves, and the new
// chunker version makes every server read its checked meetings again.
func CueVersion() string {
	lines := make([]string, 0, len(Catalog)+len(cueSamples)+2)
	for _, starter := range Catalog {
		lines = append(lines, fmt.Sprintf("cue %s %d %s", starter.Key, starter.Bit, starter.cue))
	}
	words := make([]string, 0, len(fillers))
	for word := range fillers {
		words = append(words, word)
	}
	slices.Sort(words)
	lines = append(lines, "fillers "+strings.Join(words, " "), "normalize "+normalize(normalizeSample))
	for _, sample := range cueSamples {
		lines = append(lines, fmt.Sprintf("cues %d %q", Cues(sample), sample))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}
