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
		Meeting struct{ StartedAt string }
		X       struct {
			Cassini struct {
				Meeting struct {
					passages.Metadata
					StartedAt, StartedAtSource string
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
		var userStart string
		if x.Meeting.StartedAtSource == "user" {
			userStart = x.Meeting.StartedAt
		}
		r.Date = passageLocalStart(source, userStart, extension.Meeting.StartedAt)
		if i := strings.IndexAny(r.Date, "Tt "); i >= 0 {
			r.Date = r.Date[:i]
		}
	}
	return r, nil
}

// Preserve the wall-clock representation of the highest priority start.
// Published Cassini files can mirror the UTC instant into their DATE tag.
func passageLocalStart(source inspect.WordsSource, userStart, embeddedStart string) string {
	for _, value := range []string{userStart, embeddedStart} {
		if start := portable.ParseMeetingStart(portable.MeetingStartDATE, value); start.Known() {
			return start.Value
		}
	}
	meeting := source.Manifest.Meeting
	utc := portable.ParseMeetingStart(portable.MeetingStartRecordedAtUTC, meeting.RecordedAtUTC)
	meeting.RecordedAtUTC = ""
	// Apply the portable DATE checks, including rejection of legacy pack times.
	start := portable.MeetingStartOf(meeting, source.DateTag)
	if start.Source == portable.MeetingStartDATE && utc.Known() && start.At.Equal(utc.At) && strings.HasSuffix(strings.ToUpper(start.Value), "Z") && meeting.RecordedAtLocal != "" {
		return meeting.RecordedAtLocal
	}
	if start.Known() {
		return start.Value
	}
	return utc.Value
}
