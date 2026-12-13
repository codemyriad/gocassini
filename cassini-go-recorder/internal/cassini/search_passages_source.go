package cassini

import (
	"encoding/json"
	"fmt"
	"strings"

	"gocassini/internal/inspect"
	"gocassini/internal/passages"
	"gocassini/internal/portable"
)

// Read both the original word positions and current meeting flags from the
// same verified snapshot, including the private Library v2 extension.
func passageRecording(source inspect.WordsSource) (passages.Recording, error) {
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
	if err := json.Unmarshal(source.RawManifest, &extension); err != nil {
		return passages.Recording{}, fmt.Errorf("read passage metadata: %w", err)
	}
	x := extension.X.Cassini
	r := passages.Recording{Items: source.Body.Items, PayloadSHA256: source.Entry.PayloadRef.SHA256, Metadata: x.Meeting.Metadata}
	if r.Speakers == nil {
		for _, s := range source.Manifest.Speakers {
			r.Speakers = append(r.Speakers, passages.Speaker{ID: s.ID})
		}
	}
	r.Date = ""
	if x.NamePrefixSource != "import-time" || x.Meeting.StartedAtSource == "user" {
		start := portable.MeetingStartOf(source.Manifest.Meeting, source.DateTag)
		r.Date = start.Value
		if i := strings.IndexAny(r.Date, "Tt "); i >= 0 {
			r.Date = r.Date[:i]
		}
	}
	return r, nil
}
