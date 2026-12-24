package operator

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

// The files `zirmeto-nc topics embed` and `zirmeto-nc topics embed-texts` write:
// a JSON header line, then one JSON line per passage or text. The worker and
// the topics-eval command read them with the same parsers.
const (
	topicPassagesFormat    = "cassini.topic-passages.v1"
	topicTextVectorsFormat = "cassini.topic-text-vectors.v1"
)

// topicPassagesHeader is the first line of a `zirmeto-nc topics embed` output.
type topicPassagesHeader struct {
	Format             string   `json:"format"`
	EmbedKey           string   `json:"embedKey"`
	PayloadSHA256      string   `json:"payloadSha256"`
	ModelRevision      string   `json:"modelRevision"`
	ChunkerVersion     string   `json:"chunkerVersion"`
	RecipeVersion      string   `json:"recipeVersion"`
	Dimensions         int      `json:"dimensions"`
	Count              int      `json:"count"`
	Language           string   `json:"language"`
	LanguageConfidence float64  `json:"languageConfidence"`
	DetectorVersion    string   `json:"detectorVersion"`
	SpeakerTermHashes  []string `json:"speakerTermHashes"`
}

// readTopicPassages reads a `zirmeto-nc topics embed` output: every passage
// with its vector, and the header's versions, language and speaker terms.
// It refuses a vector whose size is not the header's, and a passage count
// that is not the header's.
func readTopicPassages(path string) (topicPassageSet, topicPassagesHeader, error) {
	var set topicPassageSet
	var header topicPassagesHeader
	f, err := os.Open(path)
	if err != nil {
		return set, header, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for i := 0; scanner.Scan(); i++ {
		if i == 0 {
			if err := json.Unmarshal(scanner.Bytes(), &header); err != nil || header.Format != topicPassagesFormat {
				return set, header, fmt.Errorf("%s is not a %s file", path, topicPassagesFormat)
			}
			continue
		}
		var line struct {
			Ordinal     int       `json:"ordinal"`
			StartMS     int64     `json:"startMs"`
			EndMS       int64     `json:"endMs"`
			WordCount   int       `json:"wordCount"`
			TokenCount  int       `json:"tokenCount"`
			Boundary    string    `json:"boundary"`
			StarterCues uint16    `json:"starterCues"`
			Vector      []float32 `json:"vector"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			return set, header, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		if len(line.Vector) != header.Dimensions {
			return set, header, fmt.Errorf("%s line %d: %d dimensions, the header says %d", path, i+1, len(line.Vector), header.Dimensions)
		}
		set.Passages = append(set.Passages, topicStoredPassage{
			topicPassage: topicPassage{StartMS: line.StartMS, EndMS: line.EndMS, WordCount: line.WordCount, Vector: line.Vector, StarterCues: line.StarterCues},
			Ordinal:      line.Ordinal, TokenCount: line.TokenCount, Boundary: line.Boundary,
		})
	}
	if err := scanner.Err(); err != nil {
		return set, header, err
	}
	if len(set.Passages) != header.Count {
		return set, header, fmt.Errorf("%s has %d passages, the header says %d", path, len(set.Passages), header.Count)
	}
	set.EmbedKey, set.ModelRevision, set.ChunkerVersion, set.RecipeVersion = header.EmbedKey, header.ModelRevision, header.ChunkerVersion, header.RecipeVersion
	set.PayloadSHA256, set.Language, set.LanguageConfidence, set.DetectorVersion = header.PayloadSHA256, header.Language, header.LanguageConfidence, header.DetectorVersion
	set.SpeakerTermHashes = header.SpeakerTermHashes
	return set, header, nil
}

// readTopicTextVectors reads a `zirmeto-nc topics embed-texts` output: each
// text's vector by its id, and the model revision and recipe that made them.
func readTopicTextVectors(path string) (vectors map[string][]float32, revision, recipe string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	var header struct {
		Format        string `json:"format"`
		ModelRevision string `json:"modelRevision"`
		RecipeVersion string `json:"recipeVersion"`
	}
	vectors = map[string][]float32{}
	for i := 0; scanner.Scan(); i++ {
		if i == 0 {
			if err := json.Unmarshal(scanner.Bytes(), &header); err != nil || header.Format != topicTextVectorsFormat {
				return nil, "", "", fmt.Errorf("%s is not a %s file", path, topicTextVectorsFormat)
			}
			continue
		}
		var line struct {
			ID     string    `json:"id"`
			Vector []float32 `json:"vector"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			return nil, "", "", fmt.Errorf("%s line %d: %v", path, i+1, err)
		}
		vectors[line.ID] = line.Vector
	}
	return vectors, header.ModelRevision, header.RecipeVersion, scanner.Err()
}
