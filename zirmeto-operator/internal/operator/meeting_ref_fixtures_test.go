package operator

import "fmt"

// fileRef is the meeting a fixture's file name, <id>.<ext>, stands for. A
// fixture that names a bare id stands for a recording.
func fileRef(name string) meetingRef {
	if ref, ok := meetingRefFromFileName(name); ok {
		return ref
	}
	if !validMeetingID(name) {
		panic(fmt.Sprintf("fixture %q is neither a meeting file name nor an id", name))
	}
	return meetingRef{ID: name, Format: meetingFormatOpus}
}

// fileFormat is the format of a fixture's meeting file name.
func fileFormat(name string) meetingFormat { return fileRef(name).Format }

// fixtureKey is the store key of the meeting a fixture names: the id of a
// file name, <id>.<ext>, or the fixture itself when it already is an id.
func fixtureKey(name string) string {
	if ref, ok := meetingRefFromFileName(name); ok {
		return ref.ID
	}
	return name
}
