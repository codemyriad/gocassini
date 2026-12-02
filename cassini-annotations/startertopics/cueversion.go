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

// CueVersion identifies everything that decides the bits Cues gives a
// passage: each starter's key, bit and pattern, the fillers, and what
// normalize makes of a sample of text. The order of the catalogue does not
// change it.
//
// The recorder stores the bits with a meeting's passages and reads a meeting
// again only when its embed key changes. Nothing in that key follows the
// patterns by itself, so the recorder pins this value to its ChunkerVersion
// (cassini-go-recorder/internal/topics, TestStoredPassageDataFollowsTheChunkerVersion):
// after a change here that test fails until ChunkerVersion moves, and the new
// chunker version makes every server read its checked meetings again.
func CueVersion() string {
	lines := make([]string, 0, len(Catalog)+2)
	for _, starter := range Catalog {
		lines = append(lines, fmt.Sprintf("cue %s %d %s", starter.Key, starter.Bit, starter.cue))
	}
	words := make([]string, 0, len(fillers))
	for word := range fillers {
		words = append(words, word)
	}
	slices.Sort(words)
	lines = append(lines, "fillers "+strings.Join(words, " "), "normalize "+normalize(normalizeSample))
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}
