package inspect

import (
	"encoding/json"
	"fmt"
	"gocassini/internal/passages"
	"strings"
)

// PassageRecording reads the original (untrimmed) item sequence and current
// Library metadata from the same verified tag snapshot.
func PassageRecording(path string) (passages.Recording, error) {
	tags, err := meetingTags(path)
	if err != nil {
		return passages.Recording{}, err
	}
	payload, manifest, err := decodePortableMeeting(tags)
	if err != nil {
		return passages.Recording{}, err
	}
	entry, _, ok := defaultWordsTranscriptEntry(tags, manifest)
	if !ok {
		return passages.Recording{}, ErrNoDefaultTranscript
	}
	body, _, err := decodeTranscriptBody(tags, entry)
	if err != nil {
		return passages.Recording{}, err
	}
	var extension struct {
		X struct {
			Cassini struct {
				Meeting struct {
					passages.Metadata
					StartedAtSource string
				}
				NamePrefixSource string
			} `json:"codemyriad.io"`
		} `json:"x"`
	}
	if err := json.Unmarshal(payload.JSON, &extension); err != nil {
		return passages.Recording{}, fmt.Errorf("read passage metadata: %w", err)
	}
	x := extension.X.Cassini
	r := passages.Recording{Items: body.Items, PayloadSHA256: entry.PayloadRef.SHA256, Metadata: x.Meeting.Metadata}
	if r.Speakers == nil {
		for _, s := range manifest.Speakers {
			r.Speakers = append(r.Speakers, passages.Speaker{ID: s.ID})
		}
	}
	r.Date = ""
	if x.NamePrefixSource != "import-time" || x.Meeting.StartedAtSource == "user" {
		r.Date, _, _ = strings.Cut(manifest.Meeting.RecordedAtLocal, "T")
	}
	return r, nil
}
