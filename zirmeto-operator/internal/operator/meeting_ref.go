package operator

import (
	"fmt"
	"path"
	"strings"
)

// A meeting in the archive is identified by its id, minted by Cassini: the
// job id of a recording, or the import id of an imported meeting. Its file
// has a format, a portable Opus recording or a portable JSON transcript.
//
// The id used to be written as a file name, <id>.opus or <id>.json, which was
// both the meeting's key in every store and the name of its file in
// Nextcloud. #475 separates the two: the file gets a name people can read,
// and each store moves to keying meetings by id. meetingRef is the one place
// that turns an id into a file name and back; nothing else builds or parses
// "<id>.<ext>".
type meetingRef struct {
	ID     string
	Format meetingFormat
}

type meetingFormat string

const (
	meetingFormatOpus meetingFormat = "opus"
	meetingFormatJSON meetingFormat = "json"
)

// meetingFormats lists every format, in the order lookups try them: most
// meetings are recordings.
var meetingFormats = []meetingFormat{meetingFormatOpus, meetingFormatJSON}

func (f meetingFormat) extension() string { return "." + string(f) }

func (f meetingFormat) contentType() string {
	if f == meetingFormatJSON {
		return "application/json"
	}
	return ncRecordingsContentType
}

// meetingFormatOf is the format of a meeting file, read from the extension of
// its path. A file's extension states its format; it never identifies the
// meeting.
func meetingFormatOf(p string) (meetingFormat, bool) {
	switch {
	case strings.HasSuffix(p, ".opus"):
		return meetingFormatOpus, true
	case strings.HasSuffix(p, ".json"):
		return meetingFormatJSON, true
	}
	return "", false
}

// isMeetingFile reports whether p names a file in a meeting format.
func isMeetingFile(p string) bool {
	_, ok := meetingFormatOf(p)
	return ok
}

// meetingContentType is the content type a meeting file is uploaded with.
func meetingContentType(p string) string {
	format, _ := meetingFormatOf(p)
	return format.contentType()
}

// meetingExtension is the extension of a meeting file's path, used only to
// give a local working copy the same format.
func meetingExtension(p string) string { return path.Ext(p) }

// meetingRefFromFileName reads a meeting from a file name of the form
// <id>.<ext>: one path segment, a meeting format, a non-empty id.
func meetingRefFromFileName(name string) (meetingRef, bool) {
	if name == "" || path.Base(name) != name {
		return meetingRef{}, false
	}
	format, ok := meetingFormatOf(name)
	if !ok {
		return meetingRef{}, false
	}
	id := strings.TrimSuffix(name, format.extension())
	if id == "" {
		return meetingRef{}, false
	}
	return meetingRef{ID: id, Format: format}, true
}

// meetingIDFromFileName is the id of the meeting a file name of the form
// <id>.<ext> stands for, or "" when name is not one.
func meetingIDFromFileName(name string) string {
	ref, ok := meetingRefFromFileName(name)
	if !ok {
		return ""
	}
	return ref.ID
}

// fileName is the meeting's file written as <id>.<ext>.
func (r meetingRef) fileName() string { return r.ID + r.Format.extension() }

// legacyArchivePath is where the owner's archive has kept a meeting's file,
// CassiniRecordings/meetings/<id>.<ext>. Once files get readable names (#475)
// the path is looked up through the file's Nextcloud id instead, and every
// caller of this goes.
func (r meetingRef) legacyArchivePath() string {
	return ncRecordingsRoot + "/meetings/" + r.fileName()
}

// meetingRefsForID is the meeting with this id in every format: a lookup that
// knows the id but not the format tries each one.
func meetingRefsForID(id string) []meetingRef {
	refs := make([]meetingRef, 0, len(meetingFormats))
	for _, format := range meetingFormats {
		refs = append(refs, meetingRef{ID: id, Format: format})
	}
	return refs
}

// Every store keys a meeting by its id (#475): the job and lifecycle tables
// in the main database (migration 0032), the meeting metadata database
// (version 3), the annotations database (schema 10), and the search and
// topic passage indexes, which rebuild. A file name is never a key: where a
// store needs the file, it keeps the format, or the file's Nextcloud id and
// path, beside the key.

// checkMeetingID refuses a store write keyed by anything but a meeting id,
// a file name above all.
func checkMeetingID(id string) error {
	if !validMeetingID(id) {
		return fmt.Errorf("%q is not a meeting id", id)
	}
	return nil
}

// validMeetingID reports whether id can be a meeting id: one path segment,
// as every id Cassini mints is, and not a file name.
func validMeetingID(id string) bool {
	return id != "" && id != "." && id != ".." && path.Base(id) == id && !strings.ContainsAny(id, "\\\x00") && !isMeetingFile(id)
}

// meetingPath is the catalog field that locates a meeting's file: its
// meetingPath when it has one, its audioPath otherwise.
func meetingPath(audio, document string) string {
	if document != "" {
		return document
	}
	return audio
}
