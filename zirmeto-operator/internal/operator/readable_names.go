package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Readable file names (#475, part 2). A meeting's file in the archive, and
// so in everyone's Files and share notifications, is called
//
//	YYYY-MM-DD Title (SHORTID).opus
//
// after the day it happened, its title and the end of its id. The name is for
// people: no code reads a meeting from it (part 1b). The short id keeps two
// meetings with one title on one day apart; when even that clashes, it grows
// until the whole id is used.

// readableTitleMax bounds the title part of a name, in characters, and
// readableTitleMaxBytes in UTF-8 bytes: Nextcloud refuses a name over 255
// bytes, and the day, the id end and the extension take up to 45 more.
const (
	readableTitleMax      = 80
	readableTitleMaxBytes = 160
)

// readableNameDayKey, in an entry, fixes the day a name carries. A file
// renamed after its meeting's title keeps the day it was first named with:
// an entry's dates can arrive or change after the first delivery, and a name
// must not move each time they do.
const readableNameDayKey = "cassiniNameDay"

// readableShortIDLengths are the lengths of id end tried in turn.
var readableShortIDLengths = []int{6, 8, 12}

var isoDatePrefix = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// readableMeetingName is the file name a meeting gets with an id end of
// shortLen characters (the whole id when it is shorter, or shortLen is 0).
func readableMeetingName(entry json.RawMessage, ref meetingRef, shortLen int) string {
	var fields struct {
		Title           string `json:"title"`
		DateLabel       string `json:"dateLabel"`
		RecordedAtLocal string `json:"recordedAtLocal"`
		RecordedAtUTC   string `json:"recordedAtUtc"`
		CreatedAtUTC    string `json:"createdAtUtc"`
		NameDay         string `json:"cassiniNameDay"`
	}
	_ = json.Unmarshal(entry, &fields)
	day := ""
	for _, candidate := range []string{fields.NameDay, fields.RecordedAtLocal, fields.DateLabel, fields.RecordedAtUTC, fields.CreatedAtUTC} {
		if m := isoDatePrefix.FindString(strings.TrimSpace(candidate)); m != "" {
			day = m
			break
		}
	}
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	title := fileNameTitle(fields.Title)
	if title == "" {
		title = "Meeting"
	}
	short := ref.ID
	if shortLen > 0 && len(short) > shortLen {
		short = short[len(short)-shortLen:]
	}
	return fmt.Sprintf("%s %s (%s)%s", day, title, short, ref.Format.extension())
}

// fileNameTitle is a title made safe for a file name everywhere Nextcloud
// syncs it: no path separators, no characters Windows refuses, no control
// characters, no characters outside the Basic Multilingual Plane (emoji:
// Nextcloud on MySQL without utf8mb4 refuses them in names), single spaces,
// at most readableTitleMax characters and readableTitleMaxBytes bytes, cut on
// a character, and no trailing dot or space.
func fileNameTitle(title string) string {
	var b strings.Builder
	space := false
	for _, r := range title {
		switch {
		case r == utf8.RuneError || r > 0xFFFF || unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r):
			r = ' '
		}
		if unicode.IsSpace(r) {
			if !space && b.Len() > 0 {
				b.WriteRune(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > readableTitleMax {
		out = string([]rune(out)[:readableTitleMax])
	}
	for len(out) > readableTitleMaxBytes {
		_, size := utf8.DecodeLastRuneInString(out)
		out = out[:len(out)-size]
	}
	return strings.TrimRight(out, ". ")
}

// readableMeetingRemote chooses where a meeting's file goes the first time it
// is delivered: a readable name nobody else's file has. A file already at
// a candidate that is this meeting's own (ours says so from its tags: an
// earlier run that stopped after uploading) is reused, not doubled.
func (c ExAppConfig) readableMeetingRemote(ctx context.Context, client *http.Client, entry json.RawMessage, ref meetingRef, ours func(contentID, jobID string) bool) (string, error) {
	for _, n := range append(append([]int(nil), readableShortIDLengths...), 0) {
		remote := ncRecordingsRoot + "/meetings/" + readableMeetingName(entry, ref, n)
		state, err := c.davPropfindLeafState(ctx, client, ncRecordingsOwner, remote)
		if err != nil {
			return "", fmt.Errorf("check the name %s: %w", remote, err)
		}
		if !state.Exists {
			return remote, nil
		}
		if mine, err := c.remoteFileIsOurs(ctx, client, remote, ref.Format, ours); err != nil {
			return "", err
		} else if mine {
			return remote, nil
		}
	}
	return "", fmt.Errorf("no free name for meeting %s: even %s is taken", ref.ID, readableMeetingName(entry, ref, 0))
}

func (c ExAppConfig) remoteFileIsOurs(ctx context.Context, client *http.Client, remote string, format meetingFormat, ours func(contentID, jobID string) bool) (bool, error) {
	resp, err := c.davGet(ctx, client, ncRecordingsOwner, remote)
	if err != nil {
		return false, fmt.Errorf("read %s to see whose it is: %w", remote, err)
	}
	defer drainClose(resp.Body)
	contentID, jobID, err := meetingTagsFrom(io.LimitReader(resp.Body, maxTranscriptionContentRead+1), format)
	if err != nil {
		// Not a meeting file Cassini can read: someone else's.
		return false, nil
	}
	return ours(contentID, jobID), nil
}

// firstDeliveryRemote is where a meeting delivered for the first time goes:
// its file from before readable names when there is one (the one-off rename
// pass renames it), or else a readable name.
func (c ExAppConfig) firstDeliveryRemote(ctx context.Context, client *http.Client, entry json.RawMessage, ref meetingRef, ours func(contentID, jobID string) bool) (string, error) {
	legacy := ref.legacyArchivePath()
	state, err := c.davPropfindLeafState(ctx, client, ncRecordingsOwner, legacy)
	if err != nil {
		return "", fmt.Errorf("inspect delivered recording: %w", err)
	}
	if state.Exists {
		return legacy, nil
	}
	return c.readableMeetingRemote(ctx, client, entry, ref, ours)
}
