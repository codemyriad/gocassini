package operator

import (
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

// Store keys. Each store keys meetings by its own column, and each one still
// stores the file name. Every read and write of a key goes through the pair
// for its store, so moving a store to keying by id (#475) changes these two
// functions and its migration, and no caller.

// lifecycleKey keys meeting_lifecycle and remote_retention_operation in the
// main database.
func (r meetingRef) lifecycleKey() string { return r.fileName() }

// meetingIDFromLifecycleKey is the meeting id a meeting_lifecycle key holds,
// or "" when key is not one.
func meetingIDFromLifecycleKey(key string) string { return meetingIDFromFileName(key) }

// lifecycleKeyArgs is lifecycleKeysForID as query arguments, one per format:
// queries spell them out as "name IN (?,?)".
func lifecycleKeyArgs(id string) []any {
	keys := lifecycleKeysForID(id)
	args := make([]any, len(keys))
	for i, key := range keys {
		args[i] = key
	}
	return args
}

func validLifecycleKey(key string) bool { return meetingIDFromLifecycleKey(key) != "" }

// lifecycleKeysForID is every key a meeting with this id may have in
// meeting_lifecycle, for lookups that know the id but not the format.
func lifecycleKeysForID(id string) []string {
	return keysForID(id, meetingRef.lifecycleKey)
}

// metadataKey keys meeting_metadata and recorded_at_file_backfill in the
// meeting metadata database.
func (r meetingRef) metadataKey() string { return r.fileName() }

func meetingIDFromMetadataKey(key string) string { return meetingIDFromFileName(key) }

// meetingFormatFromMetadataKey is the format of the meeting a
// meeting_metadata key holds.
func meetingFormatFromMetadataKey(key string) (meetingFormat, bool) {
	ref, ok := meetingRefFromFileName(key)
	return ref.Format, ok
}

func metadataKeysForID(id string) []string { return keysForID(id, meetingRef.metadataKey) }

// annotationsKey keys the annotations database: marks, titles and topic
// decisions.
func (r meetingRef) annotationsKey() string { return r.fileName() }

func meetingIDFromAnnotationsKey(key string) string { return meetingIDFromFileName(key) }

// meetingFormatFromAnnotationsKey is the format of the meeting an
// annotations key holds.
func meetingFormatFromAnnotationsKey(key string) (meetingFormat, bool) {
	ref, ok := meetingRefFromFileName(key)
	return ref.Format, ok
}

func annotationsKeysForID(id string) []string { return keysForID(id, meetingRef.annotationsKey) }

// searchKey keys the search index (search.sqlite3), and topicsKey the topic
// passage store (topics.sqlite3). Both are rebuilt from the files on any
// schema change.
func (r meetingRef) searchKey() string { return r.fileName() }

func meetingIDFromSearchKey(key string) string { return meetingIDFromFileName(key) }

func (r meetingRef) topicsKey() string { return r.fileName() }

func meetingIDFromTopicsKey(key string) string { return meetingIDFromFileName(key) }

// keysForIDs is keysFor applied to each id in turn.
func keysForIDs(ids []string, keysFor func(string) []string) []string {
	keys := make([]string, 0, len(meetingFormats)*len(ids))
	for _, id := range ids {
		keys = append(keys, keysFor(id)...)
	}
	return keys
}

func keysForID(id string, key func(meetingRef) string) []string {
	refs := meetingRefsForID(id)
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		keys = append(keys, key(ref))
	}
	return keys
}

// meetingPath is the catalog field that locates a meeting's file: its
// meetingPath when it has one, its audioPath otherwise.
func meetingPath(audio, document string) string {
	if document != "" {
		return document
	}
	return audio
}
