package inspect

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"zirmeto-nc/internal/portable"
)

// summaryAttachmentName is the attachment the pack step writes the generated
// meeting summary under (internal/zirmeto/portable_meeting.go).
const summaryAttachmentName = "summary.md"

// ExtractedMeeting is everything a consumer needs from one portable .opus,
// recovered in a single ffprobe pass: the decoded manifest (title, id, timing,
// speaker labels, summary metadata, provenance), the default words transcript,
// and the summary markdown.
//
// This is the read side of the portable format and the only one in Go —
// internal/portable is encode-only. Adapters that need meeting content (the
// `zirmeto-nc meetings` CLI, and anything wrapping it later) go through here
// rather than re-deriving the OpusTag layout.
type ExtractedMeeting struct {
	// Manifest is the decoded CASSINI_PAYLOAD_* manifest.
	Manifest portable.Manifest

	// FormatTag is CASSINI_FORMAT exactly as the file carries it.
	FormatTag string

	// DateTag is the plain DATE tag exactly as the file carries it. It can say
	// when the meeting happened when the manifest does not; see MeetingStart.
	DateTag string

	// Transcript is the default raw-words transcript: the same value
	// ExtractTranscriptWords returns.
	Transcript ExtractedTranscript

	// SummaryMarkdown is the decoded summary.md attachment, or nil when the
	// file carries none. Absence is normal, not an error: summaries are
	// LLM-gated and a deployment with no summariser configured publishes
	// transcripts without them.
	SummaryMarkdown []byte
}

// Errors ExtractMeeting wraps, for callers that treat a file without a
// usable transcript differently from one they could not read.
var (
	// ErrNotPortableMeeting: the file carries no Zirmeto meeting.
	ErrNotPortableMeeting = errors.New("not a portable meeting")
	// ErrNoDefaultTranscript: the meeting declares no default words transcript.
	ErrNoDefaultTranscript = errors.New("no default words transcript")
	// ErrTranscriptIntegrity: the transcript body does not match what its
	// manifest entry says about it (chunks, encoding, sizes or sha256).
	ErrTranscriptIntegrity = errors.New("transcript body does not match its manifest")
	// ErrUnsupportedFormat: a Zirmeto file in a shape this build does not
	// read, such as the pre-publication drafts of the portable format.
	ErrUnsupportedFormat = errors.New("unsupported portable meeting format")
)

// ExtractMeeting reads a published portable .opus back into its manifest, its
// default words transcript, and its summary markdown.
//
// It reuses the same decode path as inspect: probePortableAudio +
// decodePortableMeeting verify the payload's sha256 and byte counts. It
// deliberately does NOT verify audio integrity; callers that need that gate
// use `zirmeto-nc inspect` explicitly.
func ExtractMeeting(path string) (ExtractedMeeting, error) {
	tags, err := meetingTags(context.Background(), path)
	if err != nil {
		return ExtractedMeeting{}, err
	}
	return extractMeetingTags(path, tags)
}

func meetingTags(ctx context.Context, path string) (map[string]string, error) {
	if strings.EqualFold(filepath.Ext(path), ".json") || portable.IsTranscriptionFile(path) {
		return portable.ReadTranscriptionTags(path)
	}

	meta, err := probePortableAudio(ctx, path)
	if err != nil {
		return nil, err
	}
	stream, err := firstAudioStream(meta)
	if err != nil {
		return nil, err
	}
	// For Ogg/Opus ffmpeg reports the CASSINI_* tags as stream tags and leaves
	// the format tag map empty, so both sets must be merged before any lookup.
	return mergePortableTags(meta.Format.Tags, stream.Tags), nil
}

// WordsSource is the verified manifest and the original flat words body.
// RawManifest preserves application extensions that the portable read model
// does not project.
type WordsSource struct {
	DateTag     string
	Manifest    portable.Manifest
	RawManifest []byte
	Entry       portable.TranscriptEntry
	Body        portable.TranscriptBody
}

func ReadWordsSource(ctx context.Context, path string) (WordsSource, error) {
	tags, err := meetingTags(ctx, path)
	if err != nil {
		return WordsSource{}, err
	}
	return wordsSourceFromTags(path, tags, portable.ValidateTranscriptShape)
}

func wordsSourceFromTags(path string, tags map[string]string, validate func(portable.TranscriptBody) error) (WordsSource, error) {
	formatTag := metadataTag(tags, "CASSINI_FORMAT")
	if formatTag == "" {
		return WordsSource{}, fmt.Errorf("%s carries no CASSINI_FORMAT metadata (%w)", path, ErrNotPortableMeeting)
	}
	if !isPublishedPortableFormat(formatTag) {
		return WordsSource{}, fmt.Errorf("unsupported CASSINI_FORMAT=%s: %w", formatTag, ErrUnsupportedFormat)
	}
	payload, manifest, err := decodePortableMeeting(tags)
	if err != nil {
		return WordsSource{}, err
	}
	entry, _, ok := defaultWordsTranscriptEntry(tags, manifest)
	if !ok {
		return WordsSource{}, fmt.Errorf("portable meeting %s declares %w", path, ErrNoDefaultTranscript)
	}
	body, _, err := decodeVerifiedTranscriptBody(tags, entry)
	if err != nil {
		return WordsSource{}, fmt.Errorf("decode transcript %q body: %w", entry.ID, err)
	}
	if err := validate(body); err != nil {
		return WordsSource{}, fmt.Errorf("decode transcript %q body: invalid published transcript body: %w", entry.ID, err)
	}
	return WordsSource{DateTag: strings.TrimSpace(metadataTag(tags, "DATE")), Manifest: manifest, RawManifest: payload.JSON, Entry: entry, Body: body}, nil
}

func extractMeetingTags(path string, tags map[string]string) (ExtractedMeeting, error) {
	source, err := wordsSourceFromTags(path, tags, portable.ValidateTranscriptBody)
	if err != nil {
		return ExtractedMeeting{}, err
	}
	extracted := ExtractedMeeting{Manifest: source.Manifest, FormatTag: metadataTag(tags, "CASSINI_FORMAT"), DateTag: source.DateTag, SummaryMarkdown: summaryMarkdownFromAttachments(source.Manifest.Attachments)}
	entry, body := source.Entry, source.Body
	transcript := extractedFromTranscriptBody(entry.ID, body.Format, body.Language, body.WordCount, body.Items)
	if transcript.Language == "" {
		transcript.Language = entry.Language
	}
	if transcript.Format == "" {
		transcript.Format = entry.Format
	}
	transcript.PayloadSHA256 = entry.PayloadRef.SHA256
	extracted.Transcript = transcript
	return extracted, nil
}

// MeetingStart is when the meeting happened, by the format's rule: the
// manifest's recordedAtUtc, else a DATE with an offset that is not the build
// time, else the recordedAtLocal label.
func (m ExtractedMeeting) MeetingStart() portable.MeetingStart {
	return portable.MeetingStartOf(m.Manifest.Meeting, m.DateTag)
}

// summaryMarkdownFromAttachments returns the decoded summary.md attachment, or
// nil when the file carries none.
//
// The encoding here is base64.StdEncoding, matching the writer in
// internal/zirmeto/portable_meeting.go — NOT the base64.RawURLEncoding every
// CASSINI_PAYLOAD_* chunk uses. Decoding one with the other silently yields
// garbage, so writer and reader are kept symmetric on purpose.
func summaryMarkdownFromAttachments(attachments []map[string]any) []byte {
	for _, attachment := range attachments {
		name, _ := attachment["name"].(string)
		if !strings.EqualFold(strings.TrimSpace(name), summaryAttachmentName) {
			continue
		}
		encoded, ok := attachment["contentBase64"].(string)
		if !ok {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			continue
		}
		return raw
	}
	return nil
}

// SummaryFormat reports the summary artifact's declared format (currently
// always "markdown") from the manifest's summary metadata, which is metadata
// only — the summary text itself lives in the attachments, not here.
func (m ExtractedMeeting) SummaryFormat() string {
	return summaryMetadataString(m.Manifest.Summary, "format")
}

// SummaryModel reports the model credited with generating the summary, or ""
// when the manifest does not name one.
func (m ExtractedMeeting) SummaryModel() string {
	if model := summaryMetadataString(m.Manifest.Summary, "model"); model != "" {
		return model
	}
	if m.Manifest.Provenance != nil && m.Manifest.Provenance.MeetingSummary != nil {
		return strings.TrimSpace(m.Manifest.Provenance.MeetingSummary.Model)
	}
	return ""
}

// summaryMetadataString reads one string key out of the open-schema summary
// metadata map, tolerating a non-string value rather than panicking.
func summaryMetadataString(summary map[string]any, key string) string {
	value, ok := summary[key]
	if !ok {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

// SpeakerLabels maps speaker id to display label from the manifest. Ids with no
// declared label are absent from the map; callers fall back to the raw id.
func (m ExtractedMeeting) SpeakerLabels() map[string]string {
	labels := make(map[string]string, len(m.Manifest.Speakers))
	for _, speaker := range m.Manifest.Speakers {
		id := strings.TrimSpace(speaker.ID)
		label := strings.TrimSpace(speaker.Label)
		if id == "" || label == "" {
			continue
		}
		labels[id] = label
	}
	return labels
}
