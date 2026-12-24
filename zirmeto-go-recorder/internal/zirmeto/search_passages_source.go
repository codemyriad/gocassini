package zirmeto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"zirmeto-nc/internal/inspect"
	"zirmeto-nc/internal/passages"
	"zirmeto-nc/internal/portable"
)

// A worker owns these snapshots and refreshes them serially. A nil recording
// remembers a verified source without a default words transcript.
type passageSources map[string]passageSnapshot

type passageSnapshot struct {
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

func (sources passageSources) refresh(ctx context.Context, paths map[string]string, stderr io.Writer) (map[string]passages.Recording, error) {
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
		entry, err := sources[id].refresh(ctx, path)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			delete(sources, id)
			fmt.Fprintf(stderr, "skipping recording %q (%q): %v\n", id, path, err)
			continue
		}
		sources[id] = entry
		if entry.recording != nil {
			visible[id] = *entry.recording
		}
	}
	return visible, nil
}

// A repack may replace the file during the probe, even when the probe fails.
// Retry once against the new version. Any failure is retried on the next request.
func (cached passageSnapshot) refresh(ctx context.Context, path string) (passageSnapshot, error) {
	version, err := passageVersion(path)
	if err != nil {
		return passageSnapshot{}, err
	}
	if cached.path == path && cached.version == version {
		return cached, nil
	}
	for range 2 {
		source, readErr := inspect.ReadWordsSource(ctx, path)
		if err := ctx.Err(); err != nil {
			return passageSnapshot{}, err
		}
		after, err := passageVersion(path)
		if err != nil {
			return passageSnapshot{}, err
		}
		if after != version {
			version = after
			continue
		}
		entry := passageSnapshot{path: path, version: version}
		if errors.Is(readErr, inspect.ErrNoDefaultTranscript) {
			return entry, nil
		}
		if readErr != nil {
			return passageSnapshot{}, readErr
		}
		r, err := passageRecording(source)
		if err != nil {
			return passageSnapshot{}, err
		}
		entry.recording = &r
		return entry, nil
	}
	return passageSnapshot{}, fmt.Errorf("source changed during both reads")
}

// Read both the original word positions and current meeting flags from the
// same verified snapshot, including the private Library v2 extension.
func passageRecording(source inspect.WordsSource) (passages.Recording, error) {
	var extension struct {
		Meeting struct{ StartedAt string }
		X       struct {
			Zirmeto struct {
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
	x := extension.X.Zirmeto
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
// Published Zirmeto files can mirror the UTC instant into their DATE tag.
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
