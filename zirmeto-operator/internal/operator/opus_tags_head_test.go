package operator

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// oggStream lays packets out as Ogg pages of one bitstream, at most
// segmentsPerPage lacing values a page, so a long packet spans pages. The
// CRC is left zero: the reader does not check it.
func oggStream(serial uint32, segmentsPerPage int, packets ...[]byte) []byte {
	var lacing []byte
	var body bytes.Buffer
	for _, p := range packets {
		n := len(p)
		for n >= 255 {
			lacing = append(lacing, 255)
			n -= 255
		}
		lacing = append(lacing, byte(n))
		body.Write(p)
	}
	data := body.Bytes()
	var out bytes.Buffer
	for seq := uint32(0); len(lacing) > 0; seq++ {
		take := min(segmentsPerPage, len(lacing))
		size := 0
		for _, l := range lacing[:take] {
			size += int(l)
		}
		header := make([]byte, 27)
		copy(header, "OggS")
		binary.LittleEndian.PutUint32(header[14:], serial)
		binary.LittleEndian.PutUint32(header[18:], seq)
		header[26] = byte(take)
		out.Write(header)
		out.Write(lacing[:take])
		out.Write(data[:size])
		lacing, data = lacing[take:], data[size:]
	}
	return out.Bytes()
}

func opusTagsPacket(comments ...string) []byte {
	var p bytes.Buffer
	p.WriteString("OpusTags")
	field := func(s string) {
		_ = binary.Write(&p, binary.LittleEndian, uint32(len(s)))
		p.WriteString(s)
	}
	field("Cassini")
	_ = binary.Write(&p, binary.LittleEndian, uint32(len(comments)))
	for _, c := range comments {
		field(c)
	}
	return p.Bytes()
}

const testContentID = "mtg_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestReadContentIDFromTheHeadOfARecording(t *testing.T) {
	head := []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	tags := opusTagsPacket(
		"CASSINI_ANNOTATIONS_000="+strings.Repeat("a", 2000),
		"cassini_meeting_id="+strings.ToUpper(testContentID[:4])+testContentID[4:],
		"CASSINI_PAYLOAD_000="+strings.Repeat("p", 5000),
	)
	audio := bytes.Repeat([]byte{0xfc}, 300)
	for _, perPage := range []int{1, 3, 255} {
		stream := oggStream(7, perPage, head, tags, audio)
		got, err := readContentID(bytes.NewReader(stream))
		if err != nil || got != testContentID {
			t.Fatalf("%d segments a page: readContentID = %q, %v; want %q", perPage, got, err, testContentID)
		}
	}

	// Cut off before the tag: read as far as it goes, and not found.
	stream := oggStream(7, 255, head, tags, audio)
	if _, err := readOpusTag(bytes.NewReader(stream), "CASSINI_MEETING_ID", 1500); !errors.Is(err, errOpusTagNotFound) {
		t.Fatalf("truncated head: err = %v; want errOpusTagNotFound", err)
	}
	// A recording that never carried the tag.
	plain := oggStream(7, 255, head, opusTagsPacket("TITLE=x"), audio)
	if _, err := readContentID(bytes.NewReader(plain)); !errors.Is(err, errOpusTagNotFound) {
		t.Fatalf("no tag: err = %v; want errOpusTagNotFound", err)
	}
	// A malformed value is not a content id.
	bad := oggStream(7, 255, head, opusTagsPacket("CASSINI_MEETING_ID=mtg_short"), audio)
	if _, err := readContentID(bytes.NewReader(bad)); err == nil || errors.Is(err, errOpusTagNotFound) {
		t.Fatalf("malformed tag: err = %v; want a refusal", err)
	}
	// Not Ogg at all.
	if _, err := readContentID(strings.NewReader(`{"kind":"cassini-transcription"}`)); err == nil {
		t.Fatal("JSON read as a recording")
	}
}

func TestContentIDFromATranscriptionDocument(t *testing.T) {
	doc := `{"kind":"cassini-transcription","version":1,"bodies":{},"tags":{"CASSINI_MEETING_ID":"` + testContentID + `"}}`
	got, err := contentIDFrom(strings.NewReader(doc), meetingFormatJSON)
	if err != nil || got != testContentID {
		t.Fatalf("contentIDFrom = %q, %v; want %q", got, err, testContentID)
	}
	if _, err := contentIDFrom(strings.NewReader(`{"tags":{}}`), meetingFormatJSON); !errors.Is(err, errOpusTagNotFound) {
		t.Fatalf("no tag: err = %v; want errOpusTagNotFound", err)
	}
}
