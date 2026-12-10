package operator

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// opusTagsHeadLimit bounds how much of a recording is read to find one of its
// tags. A Cassini file writes its tags in key order, and the ones read here
// (CASSINI_MEETING_ID, CASSINI_JOB_ID) sort before the transcript payload, so
// they sit within the first few KB; only a meeting with very many marks pushes
// them further.
const opusTagsHeadLimit = 1 << 20

// errOpusTagNotFound is a file whose head holds no such tag: an older file
// that never carried it, or one whose tags run past the limit.
var errOpusTagNotFound = errors.New("tag not found in the recording's head")

// readOpusTag reads the value of one OpusTags comment from the start of an
// Ogg/Opus stream, reading at most limit bytes. Keys compare without regard
// to case, as Vorbis comments do. A stream cut off by the limit is read as
// far as it goes.
func readOpusTag(r io.Reader, key string, limit int64) (string, error) {
	tags, err := readOpusTags(r, []string{key}, limit)
	if err != nil {
		return "", err
	}
	value, ok := tags[strings.ToUpper(key)]
	if !ok {
		return "", errOpusTagNotFound
	}
	return value, nil
}

// readOpusTags is readOpusTag for several keys at once: the ones found, by
// upper-case key. A file holding none of them answers an empty map.
func readOpusTags(r io.Reader, keys []string, limit int64) (map[string]string, error) {
	tags, err := opusTagsPacketHead(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if len(tags) < 8 || string(tags[:8]) != "OpusTags" {
		return nil, fmt.Errorf("not an Ogg/Opus recording: the second packet is not OpusTags")
	}
	found := map[string]string{}
	rest := tags[8:]
	next := func() ([]byte, bool) {
		if len(rest) < 4 {
			return nil, false
		}
		n := binary.LittleEndian.Uint32(rest)
		if uint64(n) > uint64(len(rest)-4) {
			return nil, false
		}
		field := rest[4 : 4+n]
		rest = rest[4+n:]
		return field, true
	}
	if _, ok := next(); !ok { // vendor
		return found, nil
	}
	if len(rest) < 4 {
		return found, nil
	}
	count := binary.LittleEndian.Uint32(rest)
	rest = rest[4:]
	wanted := map[string]bool{}
	for _, key := range keys {
		wanted[strings.ToUpper(key)] = true
	}
	for i := uint32(0); i < count && len(found) < len(wanted); i++ {
		comment, ok := next()
		if !ok {
			break
		}
		key, value, ok := strings.Cut(string(comment), "=")
		if !ok {
			continue
		}
		key = strings.ToUpper(key)
		if _, seen := found[key]; wanted[key] && !seen {
			found[key] = value
		}
	}
	return found, nil
}

// opusTagsPacketHead is the start of the second packet of the stream's first
// logical bitstream, as much of it as r holds.
func opusTagsPacketHead(r io.Reader) ([]byte, error) {
	var (
		header  [27]byte
		serial  uint32
		started bool
		packet  int
		tags    bytes.Buffer
	)
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if packet == 1 && tags.Len() > 0 {
				return tags.Bytes(), nil
			}
			return nil, fmt.Errorf("not an Ogg/Opus recording: %w", err)
		}
		if string(header[:4]) != "OggS" {
			return nil, fmt.Errorf("not an Ogg/Opus recording: no Ogg page where one was expected")
		}
		pageSerial := binary.LittleEndian.Uint32(header[14:18])
		if !started {
			serial, started = pageSerial, true
		}
		lacing := make([]byte, header[26])
		if _, err := io.ReadFull(r, lacing); err != nil {
			return nil, fmt.Errorf("not an Ogg/Opus recording: %w", err)
		}
		for _, n := range lacing {
			segment := make([]byte, n)
			read, err := io.ReadFull(r, segment)
			if pageSerial == serial && packet == 1 {
				tags.Write(segment[:read])
			}
			if err != nil {
				if packet == 1 && tags.Len() > 0 {
					return tags.Bytes(), nil
				}
				return nil, fmt.Errorf("not an Ogg/Opus recording: %w", err)
			}
			if pageSerial == serial && n < 255 {
				if packet == 1 {
					return tags.Bytes(), nil
				}
				packet++
			}
		}
	}
}

// contentIDPattern is a recording's content id: mtg_ and the hex SHA-256 of
// its audio.
var contentIDPattern = regexp.MustCompile(`^mtg_[0-9a-f]{64}$`)

// validContentID reports whether s is a well-formed content id.
func validContentID(s string) bool { return contentIDPattern.MatchString(s) }

// readContentID is the content id a Cassini recording carries in its
// CASSINI_MEETING_ID tag.
func readContentID(r io.Reader) (string, error) {
	value, err := readOpusTag(r, "CASSINI_MEETING_ID", opusTagsHeadLimit)
	if err != nil {
		return "", err
	}
	id := strings.ToLower(strings.TrimSpace(value))
	if !validContentID(id) {
		return "", fmt.Errorf("the recording's CASSINI_MEETING_ID %q is not a content id", value)
	}
	return id, nil
}
