// Package topicterms splits text into the terms topic suggestions compare.
// Both binaries use it: the recorder hashes the terms of speaker names with
// it, and the operator splits proposal names and passages with it and keeps
// out every term whose hash matches. One copy of the rule keeps the two in
// step, so a speaker's name can never pass the check because the two sides
// cut it differently.
package topicterms

import (
	"strings"
	"unicode"
)

// MinRunes is the shortest term.
const MinRunes = 3

// Split splits text into terms: runs of letters, digits and marks (Indic
// vowel signs are marks) of at least MinRunes runes, lower-cased, in order,
// repeats kept.
func Split(text string) []string {
	var out []string
	var b strings.Builder
	runes := 0
	flush := func() {
		if runes >= MinRunes {
			out = append(out, strings.ToLower(b.String()))
		}
		b.Reset()
		runes = 0
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			b.WriteRune(r)
			runes++
			continue
		}
		flush()
	}
	flush()
	return out
}
