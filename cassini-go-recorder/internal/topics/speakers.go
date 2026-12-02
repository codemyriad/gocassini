package topics

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"cassini-annotations/topicterms"
)

// SpeakerKeyEnv names the variable that carries the deployment's key for
// speaker-term hashes. cassini-operator keeps the key in its annotations
// database, beside the identities it already holds, and never in the
// disposable vectors file the hashes are stored in.
const SpeakerKeyEnv = "CASSINI_TOPICS_SPEAKER_KEY"

// SpeakerTermHashes lists a keyed hash (HMAC-SHA256) of every term in speaker
// labels, so a caller can keep people's names out of words it shows. Keyed:
// a plain hash of a first name is reversed with a list of names. A term is a
// run of at least three letters, digits or marks, lower-cased
// (topicterms.Split): the rule cassini-operator names proposals with. With no key
// it returns nothing.
func SpeakerTermHashes(key []byte, labels []string) []string {
	if len(key) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, label := range labels {
		for _, term := range speakerTerms(label) {
			mac := hmac.New(sha256.New, key)
			mac.Write([]byte(term))
			h := hex.EncodeToString(mac.Sum(nil))
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	sort.Strings(out)
	return out
}

// speakerTerms splits a speaker label into terms by the rule the operator
// names proposals with.
func speakerTerms(text string) []string { return topicterms.Split(text) }
