package portable

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// The published manifest indexes transcript bodies stored in independent
// OpusTag chunk sets. Private wire structs keep map-shaped provenance separate
// from the convenient flattened read model in Manifest.

type multiTranscriptWire struct {
	X                   json.RawMessage                `json:"x,omitempty"`
	Processing          *Processing                    `json:"processing,omitempty"`
	Kind                string                         `json:"kind"`
	Version             int                            `json:"version"`
	Profile             string                         `json:"profile"`
	Meeting             Meeting                        `json:"meeting"`
	Audio               Audio                          `json:"audio"`
	Integrity           Integrity                      `json:"integrity"`
	Speakers            []Speaker                      `json:"speakers"`
	Transcripts         []TranscriptEntry              `json:"transcripts"`
	ReadableTranscripts []TranscriptEntry              `json:"readableTranscripts,omitempty"`
	Provenance          *multiTranscriptProvenanceWire `json:"provenance,omitempty"`
	Summary             map[string]any                 `json:"summary,omitempty"`
	Attachments         []map[string]any               `json:"attachments,omitempty"`
	Annotations         json.RawMessage                `json:"annotations,omitempty"`
	RecordingDetails    *RecordingDetails              `json:"recordingDetails,omitempty"`
}

type multiTranscriptProvenanceWire struct {
	Recording         *RecordingProvenance       `json:"recording,omitempty"`
	SpeechToText      map[string]*ProcessingStep `json:"speechToText,omitempty"`
	DisplayTranscript map[string]*ProcessingStep `json:"displayTranscript,omitempty"`
	MeetingSummary    *ProcessingStep            `json:"meetingSummary,omitempty"`
	Attribution       *AttributionProvenance     `json:"attribution,omitempty"`
	WordTimings       *WordTimingProvenance      `json:"wordTimings,omitempty"`
}

// TranscriptEntry describes one transcript body embedded in a multi-transcript
// portable meeting file. The body itself lives in its own OpusTag chunk set
// referenced by PayloadRef.Prefix.
type TranscriptEntry struct {
	ID                 string     `json:"id"`
	Role               string     `json:"role,omitempty"`
	Default            bool       `json:"default,omitempty"`
	Format             string     `json:"format"`
	Language           string     `json:"language,omitempty"`
	WordCount          int        `json:"wordCount,omitempty"`
	SourceTranscriptID string     `json:"sourceTranscriptId,omitempty"`
	CreatedAtUTC       string     `json:"createdAtUtc,omitempty"`
	PayloadRef         PayloadRef `json:"payloadRef"`
}

// PayloadRef points at one per-transcript OpusTag chunk set and records the
// hashes and sizes the consumer uses for integrity verification.
type PayloadRef struct {
	Prefix     string `json:"prefix"`
	ChunkCount int    `json:"chunkCount"`
	SHA256     string `json:"sha256"`
	RawBytes   int    `json:"rawBytes"`
	GzipBytes  int    `json:"gzipBytes"`
	MIME       string `json:"mime"`
	Encoding   string `json:"encoding"`
}

// TranscriptBody is the JSON shape of a per-transcript chunk set body.
type TranscriptBody struct {
	Format    string           `json:"format"`
	Language  string           `json:"language,omitempty"`
	WordCount int              `json:"wordCount"`
	Items     []TranscriptItem `json:"items"`
}

// ValidateTranscriptShape checks the words format and its source item count.
func ValidateTranscriptShape(body TranscriptBody) error {
	if body.Format != "cassini.words.v1" {
		return fmt.Errorf("unsupported words transcript format %q", body.Format)
	}
	if body.WordCount != len(body.Items) {
		return fmt.Errorf("words transcript wordCount=%d does not match %d items", body.WordCount, len(body.Items))
	}
	return nil
}

// ValidateTranscriptBody enforces the published cassini.words.v1 body shape.
// Each timed item is one word; paragraph-sized text belongs in a display body instead.
func ValidateTranscriptBody(body TranscriptBody) error {
	if err := ValidateTranscriptShape(body); err != nil {
		return err
	}
	for index, item := range body.Items {
		text := strings.TrimSpace(item.Text)
		if text == "" || strings.IndexFunc(item.Text, unicode.IsSpace) >= 0 {
			return fmt.Errorf("words transcript item %d must contain exactly one word", index)
		}
	}
	return nil
}

// NamedEncodedPayload is one transcript body, already encoded, paired with
// the OpusTag prefix its chunks will be written under.
type NamedEncodedPayload struct {
	ID      string
	Prefix  string
	Payload EncodedPayload
}

// EncodedMultiTranscriptManifest is the result of encoding a multi-transcript
// manifest: a main payload (index + provenance + speakers + meeting) plus one
// chunk set per transcript.
type EncodedMultiTranscriptManifest struct {
	Main                EncodedPayload
	Transcripts         []NamedEncodedPayload
	ReadableTranscripts []NamedEncodedPayload
}

// TranscriptInput is what producers pass to the encoders: the body plus
// the descriptor metadata for one transcript. The producer also passes one
// optional ProcessingStep that lands in provenance.<group>.<id>.
type TranscriptInput struct {
	ID string
	// Explicit decoder style for replacement or intentional re-encoding.
	// A pointer to "" clears it even when the new words are byte-identical.
	// A nil pointer carries a prior style only for an unchanged body.
	TranscriptStyle    *string
	Role               string // empty for words; RoleDisplay for a display document
	Default            bool
	Format             string
	Language           string
	WordCount          int
	CreatedAtUTC       string
	SourceTranscriptID string // required for the display role
	// Body is the JSON document stored in this transcript's independent chunk
	// set. Words use TranscriptBody; display documents retain their native
	// version/blocks shape.
	Body       any
	Provenance *ProcessingStep
}

// DecodePublishedManifest parses the published index shape into the convenient
// read model. Per-transcript provenance is keyed by transcript id on the wire;
// Manifest exposes the steps belonging to each default transcript so callers
// that read a meeting do not need to understand that indexing detail.
func DecodePublishedManifest(rawJSON []byte) (Manifest, error) {
	var wire multiTranscriptWire
	// Word origin fields are unknown metadata, even when they are not strings.
	// Decode the two arrays separately so only display entries read those fields.
	fields := struct {
		*multiTranscriptWire
		Transcripts         []json.RawMessage `json:"transcripts"`
		ReadableTranscripts []json.RawMessage `json:"readableTranscripts"`
	}{multiTranscriptWire: &wire}
	if err := json.Unmarshal(rawJSON, &fields); err != nil {
		return Manifest{}, fmt.Errorf("parse portable meeting manifest: %w", err)
	}
	// Private extensions may contain integers outside the exact float64 range.
	var private map[string]any
	var opaque json.RawMessage
	if raw := bytes.TrimSpace(wire.X); len(raw) != 0 && raw[0] != '{' {
		// Treat malformed or future shapes as opaque. An explicit nil X
		// remains distinguishable from a preserved extension.
		private = map[string]any{}
		opaque = wire.X
	} else if len(raw) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&private); err != nil {
			return Manifest{}, fmt.Errorf("parse private meeting metadata: %w", err)
		}
	}
	for _, raw := range fields.Transcripts {
		var entry TranscriptEntry
		words := struct {
			*TranscriptEntry
			Role               json.RawMessage `json:"role"`
			SourceTranscriptID json.RawMessage `json:"sourceTranscriptId"`
		}{TranscriptEntry: &entry}
		if err := json.Unmarshal(raw, &words); err != nil {
			return Manifest{}, fmt.Errorf("parse word transcript entry: %w", err)
		}
		wire.Transcripts = append(wire.Transcripts, entry)
	}
	for _, raw := range fields.ReadableTranscripts {
		var kind struct {
			Role json.RawMessage `json:"role"`
		}
		if err := json.Unmarshal(raw, &kind); err != nil {
			return Manifest{}, fmt.Errorf("parse readable transcript entry: %w", err)
		}
		var role string
		if json.Unmarshal(kind.Role, &role) != nil || role != RoleDisplay {
			continue
		}
		var entry TranscriptEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			return Manifest{}, fmt.Errorf("parse display transcript entry: %w", err)
		}
		wire.ReadableTranscripts = append(wire.ReadableTranscripts, entry)
	}
	manifest := Manifest{
		Processing: wire.Processing,
		Kind:       wire.Kind, Version: wire.Version, Profile: wire.Profile,
		Meeting: wire.Meeting, Audio: wire.Audio, Integrity: wire.Integrity,
		Speakers: wire.Speakers, Transcripts: wire.Transcripts,
		ReadableTranscripts: wire.ReadableTranscripts,
		Summary:             wire.Summary, Attachments: wire.Attachments,
		Annotations:      wire.Annotations,
		RecordingDetails: wire.RecordingDetails, X: private, opaqueX: opaque,
	}
	// Older indexes omit zero counts. Until a timed body proves otherwise,
	// an index with no reported words needs the stricter completion check.
	manifest.readStyles(!hasIndexedWords(manifest.Transcripts))
	if wire.Provenance != nil {
		manifest.Provenance = &Provenance{
			Recording:         wire.Provenance.Recording,
			SpeechToText:      defaultProcessingStep(wire.Provenance.SpeechToText, wire.Transcripts, ""),
			DisplayTranscript: defaultProcessingStep(wire.Provenance.DisplayTranscript, wire.ReadableTranscripts, RoleDisplay),
			MeetingSummary:    wire.Provenance.MeetingSummary,
			Attribution:       wire.Provenance.Attribution,
			WordTimings:       wire.Provenance.WordTimings,
		}
		if manifest.Provenance.Recording == nil && manifest.Provenance.SpeechToText == nil &&
			manifest.Provenance.DisplayTranscript == nil && manifest.Provenance.MeetingSummary == nil &&
			manifest.Provenance.Attribution == nil && manifest.Provenance.WordTimings == nil {
			manifest.Provenance = nil
		}
	}
	if err := ValidatePublishedManifest(manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func defaultProcessingStep(steps map[string]*ProcessingStep, entries []TranscriptEntry, role string) *ProcessingStep {
	if len(steps) == 0 {
		return nil
	}
	for _, entry := range entries {
		if entry.Default && (role == "" || entry.Role == role) {
			if step := steps[entry.ID]; step != nil {
				return step
			}
		}
	}
	for _, entry := range entries {
		if role == "" || entry.Role == role {
			if step := steps[entry.ID]; step != nil {
				return step
			}
		}
	}
	return nil
}

var (
	transcriptIDRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	sha256HexRE           = regexp.MustCompile(`^[0-9a-f]{64}$`)
	payloadPrefixRE       = regexp.MustCompile(`^CASSINI_TX_[A-Z0-9_]+_PAYLOAD_$`)
	reservedTranscriptIDs = map[string]struct{}{
		"payload":     {},
		"format":      {},
		"audio":       {},
		"meeting":     {},
		"integrity":   {},
		"transcript":  {},
		"provenance":  {},
		"summary":     {},
		"attachments": {},
		"speakers":    {},
	}
)

// ValidateTranscriptID checks the id against the spec pattern and reserved
// list. Returns nil on success.
func ValidateTranscriptID(id string) error {
	if !transcriptIDRE.MatchString(id) {
		return fmt.Errorf("transcript id %q does not match ^[a-z0-9][a-z0-9-]{0,31}$", id)
	}
	if _, reserved := reservedTranscriptIDs[id]; reserved {
		return fmt.Errorf("transcript id %q is reserved (collides with the descriptor tag namespace)", id)
	}
	return nil
}

// TranscriptIDToTagSuffix converts a kebab/lowercase id into the UPPER_SNAKE
// suffix used inside CASSINI_TX_<UPPER>_PAYLOAD_* tag names.
func TranscriptIDToTagSuffix(id string) string {
	return strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
}

// TranscriptIDToTagPrefix returns the full prefix CASSINI_TX_<UPPER>_PAYLOAD_.
func TranscriptIDToTagPrefix(id string) string {
	return "CASSINI_TX_" + TranscriptIDToTagSuffix(id) + "_PAYLOAD_"
}

// EncodeTranscriptBody compresses and encodes one transcript body and returns
// an EncodedPayload plus a PayloadRef ready to embed in a manifest index.
func EncodeTranscriptBody(body any, id string, role string, chunkSize int) (EncodedPayload, PayloadRef, error) {
	if role != RoleDisplay {
		switch typed := body.(type) {
		case TranscriptBody:
			if err := ValidateTranscriptBody(typed); err != nil {
				return EncodedPayload{}, PayloadRef{}, fmt.Errorf("transcript %q: %w", id, err)
			}
		case *TranscriptBody:
			if typed != nil {
				if err := ValidateTranscriptBody(*typed); err != nil {
					return EncodedPayload{}, PayloadRef{}, fmt.Errorf("transcript %q: %w", id, err)
				}
			}
		}
	}
	if chunkSize <= 0 {
		chunkSize = DefaultPayloadChunkSize
	}
	rawJSON, err := json.Marshal(body)
	if err != nil {
		return EncodedPayload{}, PayloadRef{}, fmt.Errorf("marshal transcript body %q: %w", id, err)
	}
	var compressed bytes.Buffer
	gzw := gzip.NewWriter(&compressed)
	if _, err := gzw.Write(rawJSON); err != nil {
		return EncodedPayload{}, PayloadRef{}, fmt.Errorf("gzip transcript body %q: %w", id, err)
	}
	if err := gzw.Close(); err != nil {
		return EncodedPayload{}, PayloadRef{}, fmt.Errorf("close gzip transcript body %q: %w", id, err)
	}

	sum := sha256.Sum256(rawJSON)
	encoded := base64.RawURLEncoding.EncodeToString(compressed.Bytes())
	chunks := ChunkString(encoded, chunkSize)
	prefix := TranscriptIDToTagPrefix(id)
	mime := TranscriptBodyMIMEWords
	if role == RoleDisplay {
		mime = TranscriptBodyMIMEReadable
	}
	return EncodedPayload{
			JSON:            rawJSON,
			GZIP:            compressed.Bytes(),
			Base64URL:       encoded,
			SHA256:          hex.EncodeToString(sum[:]),
			RawBytes:        len(rawJSON),
			CompressedBytes: compressed.Len(),
			Chunks:          chunks,
		}, PayloadRef{
			Prefix:     prefix,
			ChunkCount: len(chunks),
			SHA256:     hex.EncodeToString(sum[:]),
			RawBytes:   len(rawJSON),
			GzipBytes:  compressed.Len(),
			MIME:       mime,
			Encoding:   PayloadEncoding,
		}, nil
}

// EncodePublishedManifest encodes the published wire format: the
// multi-transcript layout, with the audio identity contract a
// decoder-independent compressed Opus digest. This is what producers call.
func EncodePublishedManifest(manifest Manifest, transcripts []TranscriptInput, chunkSize int) (EncodedMultiTranscriptManifest, error) {
	manifest = NormalizePublishedManifest(manifest)
	if !sha256HexRE.MatchString(manifest.Integrity.OpusSHA256) {
		return EncodedMultiTranscriptManifest{}, fmt.Errorf("published manifest needs integrity.opusAudioSha256 as 64 lowercase hex characters")
	}
	return encodeMultiTranscriptManifest(manifest, transcripts, chunkSize)
}

func encodeMultiTranscriptManifest(manifest Manifest, transcripts []TranscriptInput, chunkSize int) (EncodedMultiTranscriptManifest, error) {
	if chunkSize <= 0 {
		chunkSize = DefaultPayloadChunkSize
	}
	if len(transcripts) == 0 {
		return EncodedMultiTranscriptManifest{}, fmt.Errorf("portable meeting manifest needs at least one transcript")
	}

	if err := validateTranscriptInputs(transcripts); err != nil {
		return EncodedMultiTranscriptManifest{}, err
	}

	rawEntries := make([]TranscriptEntry, 0, len(transcripts))
	readableEntries := make([]TranscriptEntry, 0)
	rawEncoded := make([]NamedEncodedPayload, 0, len(transcripts))
	readableEncoded := make([]NamedEncodedPayload, 0)

	provenance := &multiTranscriptProvenanceWire{}
	if manifest.Provenance != nil {
		provenance.Recording = manifest.Provenance.Recording
		provenance.MeetingSummary = manifest.Provenance.MeetingSummary
		// Meeting-level, not keyed by transcript id: the attribution stage
		// runs once against the default raw transcript. In drop mode this
		// record is the only remaining trace of the deleted words, so a wire
		// that sheds it publishes a file with no audit trail at all.
		provenance.Attribution = manifest.Provenance.Attribution
		// Meeting-level for the same reason: one word-end rule produced every
		// word in the file, and its absence is what tells a consumer the ends
		// came from a punctuation mark's timestamp. A wire that sheds it
		// publishes a file consumers must treat as legacy, and the legacy
		// repair clips correct timings back to a guess.
		provenance.WordTimings = manifest.Provenance.WordTimings
	}

	for _, input := range transcripts {
		format, wordCount := transcriptInputDescriptor(input)
		payload, ref, err := EncodeTranscriptBody(input.Body, input.ID, input.Role, chunkSize)
		if err != nil {
			return EncodedMultiTranscriptManifest{}, err
		}
		entry := TranscriptEntry{
			ID:           input.ID,
			Default:      input.Default,
			Format:       format,
			Language:     input.Language,
			WordCount:    wordCount,
			CreatedAtUTC: input.CreatedAtUTC,
			PayloadRef:   ref,
		}
		named := NamedEncodedPayload{ID: input.ID, Prefix: ref.Prefix, Payload: payload}
		switch input.Role {
		case RoleDisplay:
			entry.Role = RoleDisplay
			entry.SourceTranscriptID = input.SourceTranscriptID
			readableEntries = append(readableEntries, entry)
			readableEncoded = append(readableEncoded, named)
			if input.Provenance != nil {
				if provenance.DisplayTranscript == nil {
					provenance.DisplayTranscript = map[string]*ProcessingStep{}
				}
				provenance.DisplayTranscript[input.ID] = input.Provenance
			}
		default:
			rawEntries = append(rawEntries, entry)
			rawEncoded = append(rawEncoded, named)
			if input.Provenance != nil {
				if provenance.SpeechToText == nil {
					provenance.SpeechToText = map[string]*ProcessingStep{}
				}
				provenance.SpeechToText[input.ID] = input.Provenance
			}
		}
	}

	if !hasAnyProvenance(provenance) {
		provenance = nil
	}

	manifest.writeStyles(rawEntries, transcripts)
	wire := multiTranscriptWire{
		Processing:          manifest.Processing,
		Kind:                "cassini-portable-meeting",
		Version:             WireVersion,
		Profile:             Profile,
		Meeting:             manifest.Meeting,
		Audio:               manifest.Audio,
		Integrity:           manifest.Integrity,
		Speakers:            manifest.Speakers,
		Transcripts:         rawEntries,
		ReadableTranscripts: readableEntries,
		Provenance:          provenance,
		Summary:             manifest.Summary,
		Attachments:         manifest.Attachments,
		Annotations:         manifest.Annotations,
		RecordingDetails:    manifest.RecordingDetails,
	}

	if len(manifest.X) > 0 {
		private, err := json.Marshal(manifest.X)
		if err != nil {
			return EncodedMultiTranscriptManifest{}, fmt.Errorf("marshal private meeting metadata: %w", err)
		}
		wire.X = private
	} else if manifest.X != nil {
		wire.X = manifest.opaqueX
	}
	rawJSON, err := json.Marshal(wire)
	if err != nil {
		return EncodedMultiTranscriptManifest{}, fmt.Errorf("marshal portable meeting manifest: %w", err)
	}
	var compressed bytes.Buffer
	gzw := gzip.NewWriter(&compressed)
	if _, err := gzw.Write(rawJSON); err != nil {
		return EncodedMultiTranscriptManifest{}, fmt.Errorf("gzip portable meeting manifest: %w", err)
	}
	if err := gzw.Close(); err != nil {
		return EncodedMultiTranscriptManifest{}, fmt.Errorf("close gzip portable meeting manifest: %w", err)
	}
	sum := sha256.Sum256(rawJSON)
	encoded := base64.RawURLEncoding.EncodeToString(compressed.Bytes())
	mainPayload := EncodedPayload{
		JSON:            rawJSON,
		GZIP:            compressed.Bytes(),
		Base64URL:       encoded,
		SHA256:          hex.EncodeToString(sum[:]),
		RawBytes:        len(rawJSON),
		CompressedBytes: compressed.Len(),
		Chunks:          ChunkString(encoded, chunkSize),
	}

	return EncodedMultiTranscriptManifest{
		Main:                mainPayload,
		Transcripts:         rawEncoded,
		ReadableTranscripts: readableEncoded,
	}, nil
}

func hasAnyProvenance(p *multiTranscriptProvenanceWire) bool {
	if p == nil {
		return false
	}
	return len(p.SpeechToText) > 0 || len(p.DisplayTranscript) > 0 ||
		p.Recording != nil || p.MeetingSummary != nil || p.Attribution != nil || p.WordTimings != nil
}

func validateTranscriptInputs(transcripts []TranscriptInput) error {
	seenID := map[string]struct{}{}
	wordIDs := map[string]struct{}{}
	wordsDefaults := 0
	displayDefaults := 0
	for _, input := range transcripts {
		if input.Body == nil {
			return fmt.Errorf("transcript %q has no body", input.ID)
		}
		if err := ValidateTranscriptID(input.ID); err != nil {
			return err
		}
		if _, dup := seenID[input.ID]; dup {
			return fmt.Errorf("duplicate transcript id %q", input.ID)
		}
		seenID[input.ID] = struct{}{}
		format, wordCount := transcriptInputDescriptor(input)
		if strings.TrimSpace(format) == "" {
			return fmt.Errorf("transcript %q has an empty format", input.ID)
		}
		if wordCount < 0 {
			return fmt.Errorf("transcript %q has a negative word count", input.ID)
		}

		switch input.Role {
		case "":
			wordIDs[input.ID] = struct{}{}
			if input.Default {
				wordsDefaults++
			}
		case RoleDisplay:
			if strings.TrimSpace(input.SourceTranscriptID) == "" {
				return fmt.Errorf("transcript %q (role display) requires sourceTranscriptId", input.ID)
			}
			if input.Default {
				displayDefaults++
			}
		default:
			return fmt.Errorf("transcript %q has unknown role %q", input.ID, input.Role)
		}
	}
	if wordsDefaults > 1 {
		return fmt.Errorf("more than one default words transcript declared")
	}
	if displayDefaults > 1 {
		return fmt.Errorf("more than one default display transcript declared")
	}

	// Every derived transcript names a words transcript in this file.
	for _, input := range transcripts {
		if input.Role != RoleDisplay {
			continue
		}
		if _, ok := wordIDs[input.SourceTranscriptID]; !ok {
			return fmt.Errorf("transcript %q has sourceTranscriptId %q that is not in this file's words transcript index", input.ID, input.SourceTranscriptID)
		}
	}

	return nil
}

func transcriptInputDescriptor(input TranscriptInput) (string, int) {
	format := strings.TrimSpace(input.Format)
	wordCount := input.WordCount
	switch body := input.Body.(type) {
	case TranscriptBody:
		if format == "" {
			format = strings.TrimSpace(body.Format)
		}
		if wordCount == 0 {
			wordCount = body.WordCount
		}
	case *TranscriptBody:
		if body != nil {
			if format == "" {
				format = strings.TrimSpace(body.Format)
			}
			if wordCount == 0 {
				wordCount = body.WordCount
			}
		}
	case map[string]any:
		if format == "" {
			if value, ok := body["format"].(string); ok {
				format = strings.TrimSpace(value)
			} else if value, ok := body["version"].(string); ok {
				format = strings.TrimSpace(value)
			}
		}
	}
	return format, wordCount
}

// BuildPublishedOpusTags emits the OpusTags map of a published portable
// meeting file: format tag org.cassini.portable-meeting/1 and the schema URL
// that resolves.
func BuildPublishedOpusTags(manifest Manifest, encoded EncodedMultiTranscriptManifest, defaultWordsID string) map[string]string {
	manifest = NormalizePublishedManifest(manifest)
	return buildMultiTranscriptOpusTags(manifest, encoded, defaultWordsID)
}

func buildMultiTranscriptOpusTags(manifest Manifest, encoded EncodedMultiTranscriptManifest, defaultWordsID string) map[string]string {
	tags := map[string]string{
		"TITLE":                       manifest.Meeting.Title,
		"DATE":                        MeetingDateTag(manifest.Meeting),
		"DESCRIPTION":                 Description,
		"ENCODER":                     "Cassini",
		"CASSINI_FORMAT":              Format,
		"CASSINI_PROFILE":             Profile,
		"CASSINI_PAYLOAD_MIME":        PayloadMIME,
		"CASSINI_PAYLOAD_ENCODING":    PayloadEncoding,
		"CASSINI_PAYLOAD_SCHEMA":      PayloadSchema,
		"CASSINI_PAYLOAD_CHUNK_COUNT": fmt.Sprintf("%d", len(encoded.Main.Chunks)),
		"CASSINI_PAYLOAD_SHA256":      encoded.Main.SHA256,
		"CASSINI_PAYLOAD_RAW_BYTES":   fmt.Sprintf("%d", encoded.Main.RawBytes),
		"CASSINI_PAYLOAD_GZIP_BYTES":  fmt.Sprintf("%d", encoded.Main.CompressedBytes),
		"CASSINI_AUDIO_SAMPLE_RATE":   fmt.Sprintf("%d", manifest.Audio.SampleRate),
		"CASSINI_AUDIO_CHANNELS":      fmt.Sprintf("%d", manifest.Audio.Channels),
		"CASSINI_AUDIO_SAMPLE_COUNT":  fmt.Sprintf("%d", manifest.Audio.SampleCount),
		"CASSINI_AUDIO_DURATION_MS":   fmt.Sprintf("%d", manifest.Audio.DurationMS),
		"CASSINI_DECODE_HINT":         DecodeHint,
		"CASSINI_MEETING_ID":          manifest.Meeting.ID,
		"CASSINI_CREATED_AT":          manifest.Meeting.CreatedAtUTC,
		"CASSINI_SPEAKER_COUNT":       fmt.Sprintf("%d", len(People(manifest.Speakers))),
	}
	applyAudioIntegrityTags(tags, manifest.Integrity)
	if manifest.Meeting.RecordedAtUTC != "" {
		tags["CASSINI_RECORDED_AT_UTC"] = manifest.Meeting.RecordedAtUTC
	}
	if manifest.Meeting.RecordedAtLocal != "" {
		tags["CASSINI_RECORDED_AT_LOCAL"] = manifest.Meeting.RecordedAtLocal
	}
	if manifest.Meeting.ProcessedAtUTC != "" {
		tags["CASSINI_PROCESSED_AT"] = manifest.Meeting.ProcessedAtUTC
	}
	applyRoomTags(tags, manifest.Meeting)
	applyProvenanceTags(tags, manifest.Meeting)
	if manifest.Provenance != nil {
		applyProcessingStepTags(tags, "CASSINI_STT", manifest.Provenance.SpeechToText)
		applyAttributionProvenanceTags(tags, manifest.Provenance.Attribution)
	}

	// Main payload chunks
	for idx, chunk := range encoded.Main.Chunks {
		tags[fmt.Sprintf("CASSINI_PAYLOAD_%03d", idx)] = chunk
	}

	// Per-transcript chunk sets, sorted for deterministic output
	allEncoded := append([]NamedEncodedPayload{}, encoded.Transcripts...)
	allEncoded = append(allEncoded, encoded.ReadableTranscripts...)
	sort.Slice(allEncoded, func(i, j int) bool { return allEncoded[i].ID < allEncoded[j].ID })
	for _, named := range allEncoded {
		suffix := TranscriptIDToTagSuffix(named.ID)
		descriptorBase := "CASSINI_TX_" + suffix + "_PAYLOAD_"
		tags[descriptorBase+"MIME"] = transcriptMIMEFor(named.ID, encoded)
		tags[descriptorBase+"ENCODING"] = PayloadEncoding
		tags[descriptorBase+"CHUNK_COUNT"] = fmt.Sprintf("%d", len(named.Payload.Chunks))
		tags[descriptorBase+"SHA256"] = named.Payload.SHA256
		tags[descriptorBase+"RAW_BYTES"] = fmt.Sprintf("%d", named.Payload.RawBytes)
		tags[descriptorBase+"GZIP_BYTES"] = fmt.Sprintf("%d", named.Payload.CompressedBytes)
		for idx, chunk := range named.Payload.Chunks {
			tags[fmt.Sprintf("%s%03d", descriptorBase, idx)] = chunk
		}
	}

	// Discoverable summary list
	ids := make([]string, 0, len(allEncoded))
	for _, named := range allEncoded {
		ids = append(ids, named.ID)
	}
	tags["CASSINI_TRANSCRIPT_IDS"] = strings.Join(ids, ",")
	if defaultWordsID != "" {
		tags["CASSINI_TRANSCRIPT_DEFAULT"] = defaultWordsID
	}

	return tags
}

// transcriptMIMEFor uses the readable MIME for display bodies and the words
// MIME for word transcripts.
func transcriptMIMEFor(id string, encoded EncodedMultiTranscriptManifest) string {
	for _, named := range encoded.ReadableTranscripts {
		if named.ID == id {
			return TranscriptBodyMIMEReadable
		}
	}
	return TranscriptBodyMIMEWords
}
