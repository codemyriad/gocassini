package cassini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"gocassini/internal/inspect"
	"gocassini/internal/passages"
	"gocassini/internal/portable"
)

// A worker owns these snapshots and refreshes them serially. A nil recording
// remembers a verified source without a default words transcript.
type passageSources map[string]struct {
	path      string
	version   passageFileVersion
	recording *passages.Recording
}

type passageFileVersion struct {
	device, inode uint64
	size          int64
	mtime, ctime  unix.Timespec
}

func passageVersion(path string) (passageFileVersion, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return passageFileVersion{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return passageFileVersion{uint64(st.Dev), uint64(st.Ino), st.Size, st.Mtim, st.Ctim}, nil
}

func (sources passageSources) refresh(ctx context.Context, paths map[string]string) (map[string]passages.Recording, error) {
	for id := range sources {
		if _, ok := paths[id]; !ok {
			delete(sources, id)
		}
	}
	visible := make(map[string]passages.Recording, len(paths))
	for id, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		version, err := passageVersion(path)
		if err != nil {
			return nil, err
		}
		entry, ok := sources[id]
		if !ok || entry.path != path || entry.version != version {
			source, err := inspect.ReadWordsSource(ctx, path)
			entry.recording = nil
			switch {
			case err == nil:
				r, err := passageRecording(source)
				if err != nil {
					return nil, err
				}
				entry.recording = &r
			case !errors.Is(err, inspect.ErrNoDefaultTranscript):
				return nil, err
			}
			// A repack during the probe must not bind its result to a different file.
			after, err := passageVersion(path)
			if err != nil {
				return nil, err
			}
			if after != version {
				return nil, fmt.Errorf("passage source changed while reading %s", path)
			}
			entry.path, entry.version = path, version
			sources[id] = entry
		}
		if entry.recording != nil {
			visible[id] = *entry.recording
		}
	}
	return visible, nil
}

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
