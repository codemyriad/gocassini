package portable

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	// Format is the published portable meeting wire format.
	Format = "org.cassini.portable-meeting/1"

	// WireVersion is the manifest version paired with Format.
	WireVersion = 1

	Profile         = "ogg-opus"
	PayloadMIME     = "application/vnd.cassini.portable-meeting+json"
	PayloadEncoding = "base64url+gzip+utf8json"

	// PayloadSchema is the published JSON Schema for a version 1 manifest. It
	// resolves: a reader that fetches it gets the schema the file was written
	// against.
	PayloadSchema           = "https://format.gocassini.com/schema/cassini-portable-meeting-manifest-v1.schema.json"
	AudioMatchPolicy        = "exact-opus-audio-v1"
	DefaultPayloadChunkSize = 4096
	Description             = "Zirmeto portable meeting file. Decode CASSINI_PAYLOAD_*: base64url -> gzip -> UTF-8 JSON."
	DecodeHint              = "Concatenate CASSINI_PAYLOAD_000..N for the manifest; for a transcript body concatenate CASSINI_TX_<ID>_PAYLOAD_000..N. Each chunk set: base64url decode, gzip decompress, parse UTF-8 JSON."

	TranscriptBodyMIMEWords    = "application/vnd.cassini.transcript-words+json"
	TranscriptBodyMIMEReadable = "application/vnd.cassini.transcript-readable+json"

	// This is an opaque id kept stable for existing single-transcript bundles.
	DefaultWordsTranscriptID = "raw-asr"
	RoleDisplay              = "display"
)

type Processing struct {
	Transcription TranscriptionStatus `json:"transcription"`
	// MeetingSummary says what the summary step did. Absent in files sealed
	// before it was recorded, where a missing summary may mean the step was
	// off, failed or never ran: absence asserts nothing.
	MeetingSummary *SummaryStatus `json:"meetingSummary,omitempty"`
}

// SummaryStatus is the summary step's outcome: "completed" (Model says which
// model wrote it; Reason template_fallback when the configured template could
// not run and the built-in wrote it instead), "skipped" (Reason: disabled, not_configured, no_transcript)
// or "failed" (Reason: llm_failed). The failure itself stays in the build log;
// the file only says that it happened.
//
// StartedAt and FinishedAt bracket the model call, when one was made (D-899):
// the summary is written inside the build, and these are what separate its
// time from the transcription's. Absent when the step was skipped, and in
// files written before they were recorded.
type SummaryStatus struct {
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	Model      string `json:"model,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

// Timed records when the summary's model call started and finished, in UTC
// with milliseconds: a summary can take under a second.
func (s SummaryStatus) Timed(started, finished time.Time) SummaryStatus {
	s.StartedAt = FormatStepTime(started)
	s.FinishedAt = FormatStepTime(finished)
	return s
}

// FormatStepTime is how a step's time is written in a manifest.
func FormatStepTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// The summary step's statuses and reasons, as SummaryStatus carries them.
const (
	SummaryCompleted = "completed"
	SummarySkipped   = "skipped"
	SummaryFailed    = "failed"

	SummaryReasonDisabled      = "disabled"
	SummaryReasonNotConfigured = "not_configured"
	SummaryReasonNoTranscript  = "no_transcript"
	SummaryReasonLLMFailed     = "llm_failed"
	// SummaryReasonTemplateFallback goes with completed: the built-in
	// template wrote the summary because the configured one could not run.
	// Why is in the build log.
	SummaryReasonTemplateFallback = "template_fallback"
)

type TranscriptionStatus struct {
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Model    string `json:"model,omitempty"`
	Revision string `json:"revision,omitempty"`
	// StandIn is set when Model is a retired model that transcribed in place
	// of the model replacing it, which was not ready on this device.
	StandIn *TranscriptionStandIn `json:"standIn,omitempty"`
}

// TranscriptionStandIn says which model a retired one stood in for, and why
// that model was not ready.
type TranscriptionStandIn struct {
	// For is the model that replaced the retired one and was not ready.
	For string `json:"for"`
	// Reason is one of the StandInReason values.
	Reason string `json:"reason,omitempty"`
	// Detail is the operator's description of the replacement's state.
	Detail string `json:"detail,omitempty"`
}

// Why the replacement of a retired model was not ready, as
// TranscriptionStandIn.Reason records it.
const (
	StandInReasonInstalling         = "installing"
	StandInReasonInstallFailed      = "install_failed"
	StandInReasonDownloadsDisabled  = "downloads_disabled"
	StandInReasonNotInstalled       = "not_installed"
	StandInReasonRuntimeCheckFailed = "runtime_check_failed"
)

type Manifest struct {
	// A non-object private extension has no interpretable keys. Preserve it
	// on ordinary rewrites only. Setting X to nil still strips all private data.
	opaqueX json.RawMessage
	// X preserves private metadata. TranscriptStyles is the resolved per-id view;
	// the file default is authoritative only in the private meeting.
	X                map[string]any    `json:"x,omitempty"`
	TranscriptStyles map[string]string `json:"-"`
	Processing       *Processing       `json:"processing,omitempty"`
	Kind             string            `json:"kind"`
	Version          int               `json:"version"`
	Profile          string            `json:"profile"`
	Meeting          Meeting           `json:"meeting"`
	Audio            Audio             `json:"audio"`
	Integrity        Integrity         `json:"integrity"`
	Speakers         []Speaker         `json:"speakers"`
	// Transcript bodies live in independent OpusTag chunk sets referenced by
	// these descriptors. Keeping the index separate lets one meeting carry
	// multiple word transcripts alongside their display documents.
	Transcripts         []TranscriptEntry `json:"transcripts,omitempty"`
	ReadableTranscripts []TranscriptEntry `json:"readableTranscripts,omitempty"`
	Provenance          *Provenance       `json:"provenance,omitempty"`
	// Summary holds metadata about the meeting summary artifact (model,
	// templateVersion, format). Schema is intentionally open: map[string]any
	// lets future producers add keys without breaking decoders. The actual
	// summary.md content lives in Attachments, not here.
	Summary     map[string]any   `json:"summary,omitempty"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	// Annotations is the optional tags-and-marks document (D-737). It is kept as
	// raw JSON so that no reader fails to open a recording because of it; see
	// ParseAnnotations.
	Annotations json.RawMessage `json:"annotations,omitempty"`
	// RecordingDetails carries cross-app write-down facts such as the approved
	// Cohere final transcription profile (recordingDetails.writingDown.recognitionProfile).
	RecordingDetails *RecordingDetails `json:"recordingDetails,omitempty"`
}

// RecordingDetails holds structured recording and write-down metadata shared
// across Zirmeto clients and the server transcription job.
type RecordingDetails struct {
	WritingDown *WritingDownDetails `json:"writingDown,omitempty"`
}

// WritingDownDetails records how a meeting's saved transcript was produced
// (contract/meeting.schema.json & contract/TRANSCRIPTION-PARITY.md §4.3).
type WritingDownDetails struct {
	TranscriptStyle    string                    `json:"transcriptStyle,omitempty"`
	WallDurationMS     *int64                    `json:"wallDurationMs,omitempty"`
	Resumed            *bool                     `json:"resumed,omitempty"`
	SpeechSegments     *int                      `json:"speechSegments,omitempty"`
	SpeakerSeparation  *SpeakerSeparationDetails `json:"speakerSeparation,omitempty"`
	OffsetsAssumedZero *bool                     `json:"offsetsAssumedZero,omitempty"`
	SilentTracks       []string                  `json:"silentTracks,omitempty"`
	RecognitionProfile string                    `json:"recognitionProfile,omitempty"`
}

// SpeakerSeparationDetails mirrors recordingDetails.writingDown.speakerSeparation
// in contract/meeting.schema.json.
type SpeakerSeparationDetails struct {
	Status        string `json:"status,omitempty"`
	ModelID       string `json:"modelId,omitempty"`
	ModelRevision string `json:"modelRevision,omitempty"`
	SpeakersFound *int   `json:"speakersFound,omitempty"`
	Reused        *bool  `json:"reused,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type RecordingProvenance struct {
	CaptureMode     string `json:"captureMode"`
	SourceRetention string `json:"sourceRetention"`
}

type Provenance struct {
	Recording         *RecordingProvenance `json:"recording,omitempty"`
	SpeechToText      *ProcessingStep      `json:"speechToText,omitempty"`
	DisplayTranscript *ProcessingStep      `json:"displayTranscript,omitempty"`
	MeetingSummary    *ProcessingStep      `json:"meetingSummary,omitempty"`
	// Attribution is meeting-level, not a per-transcript ProcessingStep: the
	// cross-track attribution stage runs once against the default raw
	// transcript. Nil for legacy files and attribution-less builds, and
	// omitted from the wire in that case.
	Attribution *AttributionProvenance `json:"attribution,omitempty"`
	// WordTimings is meeting-level for the same reason: one decode rule
	// produced every word in the file. Nil for every file built before the
	// rule changed, and for any file whose decoder never claimed to measure
	// word ends; omitted from the wire in both cases — its absence is the
	// signal.
	WordTimings *WordTimingProvenance `json:"wordTimings,omitempty"`
}

// WordTimingProvenance records how the producer decided where a word ends,
// restated field-for-field from the build artifact manifest (internal/transcribe
// writes that record; this package deliberately does not import it).
//
// It exists because the rule changed and the timings do not say which one
// produced them. Files built before D-690 ended a word at its last token
// including a trailing punctuation mark, which the ASR stamps at the *next*
// acoustic onset, so a sentence-final word could run for seconds over silence;
// consumers reasonably grew repairs that clip an over-long word back towards
// the meeting's median. Files carrying this record ended each word where the
// speaker's own audio ended, so an over-long word is now a measurement and
// clipping it corrupts correct timing.
//
// A consumer keys off presence, not value: absent means the ends may have come
// from a punctuation mark's timestamp — either an older build, or a decoder
// that never made the claim — and the legacy repair still applies.
type WordTimingProvenance struct {
	// EndsBoundedByAudio is true when each word's end was measured against its
	// speaker's own track rather than taken from its last token's timestamp.
	EndsBoundedByAudio bool `json:"endsBoundedByAudio"`
}

// AttributionProvenance is the cross-track attribution stage's record for the
// file's default raw transcript, restated field-for-field from the build
// artifact manifest (internal/transcribe writes that record; this package
// deliberately does not import it). It exists because drop mode deletes
// flagged words, and deleted words carry their per-word evidence away with
// them: once the file is published, this record is the only remaining trace
// that the words existed and why they are gone.
type AttributionProvenance struct {
	Ran bool `json:"ran"`
	// Mode is "annotate" (per-word evidence kept on the words), "drop"
	// (flagged words deleted before publication) or "disabled".
	Mode string `json:"mode"`
	// Reason says why the stage did not run; empty when Ran is true.
	Reason        string `json:"reason,omitempty"`
	WordsMeasured int    `json:"wordsMeasured"`
	WordsFlagged  int    `json:"wordsFlagged"`
	WordsDropped  int    `json:"wordsDropped"`
	// ThresholdDB is the meeting's estimated crosstalk threshold; absent when
	// the meeting showed no crosstalk population.
	ThresholdDB *float64 `json:"thresholdDb,omitempty"`
}

type ProcessingStep struct {
	Backend  string `json:"backend,omitempty"`
	Engine   string `json:"engine,omitempty"`
	Model    string `json:"model,omitempty"`
	Device   string `json:"device,omitempty"`
	Language string `json:"language,omitempty"`
	BaseURL  string `json:"baseUrl,omitempty"`
	Host     string `json:"host,omitempty"`
	Source   string `json:"source,omitempty"`
	Version  string `json:"version,omitempty"`
	// NativeFrontend, ReferenceFrontend and Encoder mirror the build
	// manifest's speech-to-text step for the same reason as Hints: a field
	// this struct does not declare is written by the build and dropped at
	// pack time. NativeFrontend names the native feature frontend a Parakeet
	// boundary-policy model ran on (sherpa 2.0.1 and later);
	// ReferenceFrontend is what recorders on the 1.13.7 runtimes wrote in its
	// place, kept so their bundles pack whole; Encoder names the ONNX export
	// that actually loaded.
	NativeFrontend    string             `json:"nativeFrontend,omitempty"`
	ReferenceFrontend *bool              `json:"referenceFrontend,omitempty"`
	Encoder           *EncoderProvenance `json:"encoder,omitempty"`
	// Hints records decoder biasing for a speech-to-text step. It mirrors the
	// build manifest's shape field for field so the packer can carry it into
	// the published file by plain JSON round-trip. Without this the record
	// would be written by the build and then silently dropped at pack time,
	// which is worse than not recording it at all.
	Hints *HintsProvenance `json:"hints,omitempty"`
	// SpeakerDiarization is set on the transcript whose speakers were split
	// into voices after someone said several people shared one device. It is
	// kept as raw JSON, like Annotations: the packer carries the producer's
	// record (counts, ids and model hashes only, never voice data) without
	// this package owning its shape.
	SpeakerDiarization json.RawMessage `json:"x-speakerDiarization,omitempty"`
	// SpeakerEdits is set on the transcript people's speaker edits changed,
	// by renaming a speaker or separating voices: which revision of the edits
	// it reflects and whether the summary was rewritten for them. Raw JSON
	// for the same reason as SpeakerDiarization.
	SpeakerEdits json.RawMessage `json:"x-speakerEdits,omitempty"`
}

// EncoderProvenance is what a speech model encoder's own ONNX metadata says
// it is: the url sherpa keys its frontend selection on and the comment where
// a Zirmeto export records its weights and toolchain.
type EncoderProvenance struct {
	URL     string `json:"url,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// HintsProvenance says what decoder biasing a speech-to-text pass actually
// applied, and when it did not, why. Absent means the pass had no vocabulary
// and ran unbiased.
type HintsProvenance struct {
	TermCount            int     `json:"termCount"`
	Score                float32 `json:"score,omitempty"`
	ParticipantTermCount int     `json:"participantTermCount,omitempty"`
	ParticipantScore     float32 `json:"participantScore,omitempty"`
	OwnNameExcluded      bool    `json:"ownNameExcluded,omitempty"`
	DecodingMethod       string  `json:"decodingMethod,omitempty"`
	Applied              bool    `json:"applied"`
	Reason               string  `json:"reason,omitempty"`
}

type Meeting struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CreatedAtUTC string `json:"createdAtUtc"`
	// RecordedAtUTC is the instant of playback position 0 of the audio, so a
	// word's wall-clock time is RecordedAtUTC + startMs. RFC 3339 UTC ending
	// in Z (see ValidRecordedAtUTC). Optional: absent when the producer does
	// not know when the recording started. Mirrored as the
	// CASSINI_RECORDED_AT_UTC tag, and DATE carries the same value.
	RecordedAtUTC string `json:"recordedAtUtc,omitempty"`
	// RecordedAtLocal is a zone-less wall-clock label, never an instant.
	// Producers write it only when they know the recording site's zone.
	RecordedAtLocal string `json:"recordedAtLocal,omitempty"`
	ProcessedAtUTC  string `json:"processedAtUtc,omitempty"`
	DurationMS      int64  `json:"durationMs"`
	// RoomID identifies the conversation the meeting was recorded in: a
	// deterministic one-way derivation of the room's identity (D-622), never
	// the Talk token itself. Optional — a meeting packed from a file, a dev
	// run, or a Talk job whose room lookup failed has no room, and an absent
	// room is not an error anywhere downstream.
	RoomID string `json:"roomId,omitempty"`
	// JobID and AttemptNumber record which operator job and which of its
	// attempts produced this artifact (D-640). Both optional: a meeting packed
	// by hand, or by any producer that is not the operator, has neither.
	//
	// JobID discloses nothing new — the operator publishes the artifact as
	// meetings/<jobID>.opus and the catalog entry's id is the same value, so
	// it is already the file's name. AttemptNumber is genuinely new: a rerun
	// produces a different attempt of the same job, and nothing else in the
	// file says which one this is.
	//
	// There is deliberately no "attempt id": an attempt's identity in the
	// operator is the composite (job id, attempt number), and inventing a
	// single string for it here would invent an identifier the operator does
	// not have. AttemptNumber is 1-based, so the omitempty zero is
	// unambiguously "unknown" rather than a legal value.
	JobID         string `json:"jobId,omitempty"`
	AttemptNumber int    `json:"attemptNumber,omitempty"`
}

type Audio struct {
	Container   string `json:"container"`
	Codec       string `json:"codec"`
	SampleRate  int    `json:"sampleRate"`
	Channels    int    `json:"channels"`
	SampleCount int64  `json:"sampleCount"`
	DurationMS  int64  `json:"durationMs"`
}

type Integrity struct {
	MatchPolicy string `json:"matchPolicy"`
	OpusSHA256  string `json:"opusAudioSha256"`
	SampleRate  int    `json:"sampleRate"`
	Channels    int    `json:"channels"`
	SampleCount int64  `json:"sampleCount"`
	DurationMS  int64  `json:"durationMs"`
}

type Speaker struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// SeparatedInto is set on a participant whose device several people
	// shared, once their voices were separated: it lists the voices that
	// stand for this participant in the default transcript. The participant
	// stays in the list because the original transcript kept beside the
	// separated one still credits it, and a reader must find every speaker a
	// transcript names here. A hint: a reader that knows it counts and lists
	// the voices instead of the participant; one that does not shows the
	// participant as one more speaker, which is all an older reader loses.
	SeparatedInto []string `json:"x-separatedInto,omitempty"`
}

// People returns the speakers who are people in the default transcript:
// every speaker but a participant separated into voices, whose voices are
// listed in its place.
func People(speakers []Speaker) []Speaker {
	out := make([]Speaker, 0, len(speakers))
	for _, speaker := range speakers {
		if len(speaker.SeparatedInto) == 0 {
			out = append(out, speaker)
		}
	}
	return out
}

type TranscriptItem struct {
	Speaker string `json:"speaker"`
	StartMS int64  `json:"startMs"`
	EndMS   int64  `json:"endMs"`
	Text    string `json:"text"`
	// AttributionGapDB and LowConfidenceSpeaker mirror the per-word
	// cross-track speaker-attribution evidence of transcript.words.v1.json
	// (see internal/transcribe wordEntry). AttributionGapDB is present
	// exactly on the words the attribution stage measured;
	// LowConfidenceSpeaker is emitted only when true. Unmeasured words carry
	// neither key, so a file packed without the stage is byte-identical to
	// one packed before these fields existed.
	AttributionGapDB     *float64 `json:"attributionGapDb,omitempty"`
	LowConfidenceSpeaker bool     `json:"lowConfidenceSpeaker,omitempty"`
}

type EncodedPayload struct {
	JSON            []byte
	GZIP            []byte
	Base64URL       string
	SHA256          string
	RawBytes        int
	CompressedBytes int
	Chunks          []string
}

// NormalizePublishedManifest fills in the published wire format: the
// multi-transcript layout whose recording identity is the canonical
// compressed Opus audio essence.
func NormalizePublishedManifest(manifest Manifest) Manifest {
	manifest.Kind = "cassini-portable-meeting"
	manifest.Version = WireVersion
	manifest.Profile = Profile
	manifest.Audio.Container = "ogg"
	manifest.Audio.Codec = "opus"
	manifest.Integrity.MatchPolicy = AudioMatchPolicy
	manifest.Integrity.OpusSHA256 = strings.ToLower(strings.TrimSpace(manifest.Integrity.OpusSHA256))
	return manifest
}

// ValidatePublishedManifest rejects payloads outside the single portable
// meeting contract understood by this build. Callers should run this after
// decoding and before acting on any manifest field.
func ValidatePublishedManifest(manifest Manifest) error {
	if manifest.Kind != "cassini-portable-meeting" {
		return fmt.Errorf("unexpected payload kind %q", manifest.Kind)
	}
	if manifest.Version != WireVersion {
		return fmt.Errorf("unsupported payload version %d", manifest.Version)
	}
	if manifest.Profile != Profile {
		return fmt.Errorf("unsupported payload profile %q", manifest.Profile)
	}
	if len(manifest.Transcripts) == 0 {
		return fmt.Errorf("invalid portable meeting manifest: transcripts must contain at least one entry")
	}
	if policy := strings.ToLower(strings.TrimSpace(manifest.Integrity.MatchPolicy)); policy != AudioMatchPolicy {
		return fmt.Errorf("unsupported audio integrity matchPolicy %q", policy)
	}
	if !sha256HexRE.MatchString(manifest.Integrity.OpusSHA256) {
		return fmt.Errorf("invalid integrity.opusAudioSha256: expected 64 lowercase hex characters")
	}

	seen := make(map[string]struct{}, len(manifest.Transcripts)+len(manifest.ReadableTranscripts))
	wordIDs := make(map[string]struct{}, len(manifest.Transcripts))
	for _, entry := range manifest.Transcripts {
		if err := validatePublishedTranscriptEntry(entry, false); err != nil {
			return err
		}
		if _, exists := seen[entry.ID]; exists {
			return fmt.Errorf("duplicate transcript id %q", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		wordIDs[entry.ID] = struct{}{}
	}
	for _, entry := range manifest.ReadableTranscripts {
		// Unknown readable roles, including withdrawn cleanup bodies, do not
		// affect the words or audio in this file.
		if entry.Role != RoleDisplay {
			continue
		}
		if err := validatePublishedTranscriptEntry(entry, true); err != nil {
			return err
		}
		if _, exists := seen[entry.ID]; exists {
			return fmt.Errorf("duplicate transcript id %q", entry.ID)
		}
		if _, exists := wordIDs[entry.SourceTranscriptID]; !exists {
			return fmt.Errorf("transcript %q has unknown sourceTranscriptId %q", entry.ID, entry.SourceTranscriptID)
		}
		seen[entry.ID] = struct{}{}
	}
	return nil
}

func validatePublishedTranscriptEntry(entry TranscriptEntry, readable bool) error {
	if err := ValidateTranscriptID(entry.ID); err != nil {
		return err
	}
	if strings.TrimSpace(entry.Format) == "" {
		return fmt.Errorf("transcript %q has an empty format", entry.ID)
	}
	if readable {
		if entry.Role != RoleDisplay {
			return fmt.Errorf("transcript %q has unsupported readable role %q", entry.ID, entry.Role)
		}
		if strings.TrimSpace(entry.SourceTranscriptID) == "" {
			return fmt.Errorf("transcript %q requires sourceTranscriptId", entry.ID)
		}
	}
	if !payloadPrefixRE.MatchString(entry.PayloadRef.Prefix) || entry.PayloadRef.ChunkCount < 1 {
		return fmt.Errorf("transcript %q has invalid payloadRef", entry.ID)
	}
	if entry.PayloadRef.Encoding != PayloadEncoding {
		return fmt.Errorf("transcript %q has unsupported payload encoding %q", entry.ID, entry.PayloadRef.Encoding)
	}
	if !sha256HexRE.MatchString(entry.PayloadRef.SHA256) {
		return fmt.Errorf("transcript %q has invalid payload sha256", entry.ID)
	}
	if strings.TrimSpace(entry.PayloadRef.MIME) == "" || entry.PayloadRef.RawBytes < 0 || entry.PayloadRef.GzipBytes < 0 {
		return fmt.Errorf("transcript %q has invalid payload metadata", entry.ID)
	}
	return nil
}

// EncodePayloadBytes runs already-serialised manifest JSON through the payload
// pipeline: gzip, base64url, chunk, and the digest and byte counts the tags
// declare.
//
// Split out of the typed encoder for editors rather than producers.
// `zirmeto-nc retag` rewrites one field of an existing file's manifest and must
// re-emit everything else exactly as it found it, so it edits the JSON document
// and hands the bytes here. Marshalling a portable.Manifest instead would
// silently drop any extension field the struct does not model.
func EncodePayloadBytes(rawJSON []byte, chunkSize int) (EncodedPayload, error) {
	var compressed bytes.Buffer
	gzw := gzip.NewWriter(&compressed)
	if _, err := gzw.Write(rawJSON); err != nil {
		return EncodedPayload{}, fmt.Errorf("gzip portable meeting manifest: %w", err)
	}
	if err := gzw.Close(); err != nil {
		return EncodedPayload{}, fmt.Errorf("close gzip portable meeting manifest: %w", err)
	}

	sum := sha256.Sum256(rawJSON)
	encoded := base64.RawURLEncoding.EncodeToString(compressed.Bytes())
	if chunkSize <= 0 {
		chunkSize = DefaultPayloadChunkSize
	}

	return EncodedPayload{
		JSON:            rawJSON,
		GZIP:            compressed.Bytes(),
		Base64URL:       encoded,
		SHA256:          hex.EncodeToString(sum[:]),
		RawBytes:        len(rawJSON),
		CompressedBytes: compressed.Len(),
		Chunks:          ChunkString(encoded, chunkSize),
	}, nil
}

func ChunkString(value string, size int) []string {
	if len(value) == 0 {
		return nil
	}
	if size <= 0 {
		size = DefaultPayloadChunkSize
	}
	chunks := make([]string, 0, (len(value)+size-1)/size)
	for len(value) > 0 {
		if len(value) <= size {
			chunks = append(chunks, value)
			break
		}
		chunks = append(chunks, value[:size])
		value = value[size:]
	}
	return chunks
}

// MeetingIDFromAudioHash derives the stable meeting identity from the
// canonical compressed Opus digest.
func MeetingIDFromAudioHash(hash string) string {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		return ""
	}
	return "mtg_" + hash
}

func applyAudioIntegrityTags(tags map[string]string, integrity Integrity) {
	policy := integrity.MatchPolicy
	if policy == "" {
		policy = AudioMatchPolicy
	}
	if policy != "" {
		tags["CASSINI_AUDIO_MATCH_POLICY"] = policy
	}
	if integrity.OpusSHA256 != "" {
		tags["CASSINI_AUDIO_OPUS_SHA256"] = integrity.OpusSHA256
	}
}

// applyRoomTags mirrors the meeting's room onto plain OpusTags, and only when
// there is one to mirror.
//
// The room is already in the gzipped CASSINI_PAYLOAD_* manifest, so these tags
// are strictly redundant for a Go or Node reader. They exist for the readers
// that are neither: reading the room out of the payload means concatenating N
// chunks, base64url-decoding, gunzipping and parsing JSON, which is a program
// — while these tags fall out of one `ffprobe -show_entries format_tags` call.
// The catalog backfill (D-622) is a shell script for exactly that reason, and
// so is anything an operator writes at a terminal.
//
// Absent rather than empty when unknown: an empty CASSINI_ROOM_ID would read as
// "this meeting has a room whose id is the empty string", and a consumer
// checking presence would have to know to also check emptiness.
func applyRoomTags(tags map[string]string, meeting Meeting) {
	if meeting.RoomID != "" {
		tags["CASSINI_ROOM_ID"] = meeting.RoomID
	}
}

// applyProvenanceTags mirrors which job and attempt produced the file, for the
// same reason applyRoomTags exists: one `ffprobe -show_entries format_tags`
// call, no program required.
//
// Both are absent rather than empty when unknown. CASSINI_ATTEMPT_NUMBER is
// omitted for any non-positive value — attempts are 1-based, so a zero is
// "nobody told us" and writing it would assert an attempt that cannot exist.
func applyProvenanceTags(tags map[string]string, meeting Meeting) {
	if meeting.JobID != "" {
		tags["CASSINI_JOB_ID"] = meeting.JobID
	}
	if meeting.AttemptNumber > 0 {
		tags["CASSINI_ATTEMPT_NUMBER"] = fmt.Sprintf("%d", meeting.AttemptNumber)
	}
}

// applyAttributionProvenanceTags mirrors the attribution stage's record onto
// plain OpusTags, following the same convention as the CASSINI_STT_* and
// CASSINI_READABLE_* mirrors above it: the payload manifest's
// provenance.attribution is the record, these tags are the one-ffprobe-call
// convenience. In drop mode that record is the only remaining trace of the
// deleted words, so the mirror matters more here, not less.
func applyAttributionProvenanceTags(tags map[string]string, attribution *AttributionProvenance) {
	if attribution == nil {
		return
	}
	tags["CASSINI_ATTRIBUTION_RAN"] = fmt.Sprintf("%t", attribution.Ran)
	if attribution.Mode != "" {
		tags["CASSINI_ATTRIBUTION_MODE"] = attribution.Mode
	}
	if attribution.Reason != "" {
		tags["CASSINI_ATTRIBUTION_REASON"] = attribution.Reason
	}
	tags["CASSINI_ATTRIBUTION_WORDS_MEASURED"] = fmt.Sprintf("%d", attribution.WordsMeasured)
	tags["CASSINI_ATTRIBUTION_WORDS_FLAGGED"] = fmt.Sprintf("%d", attribution.WordsFlagged)
	tags["CASSINI_ATTRIBUTION_WORDS_DROPPED"] = fmt.Sprintf("%d", attribution.WordsDropped)
	if attribution.ThresholdDB != nil {
		tags["CASSINI_ATTRIBUTION_THRESHOLD_DB"] = fmt.Sprintf("%g", *attribution.ThresholdDB)
	}
}

func applyProcessingStepTags(tags map[string]string, prefix string, step *ProcessingStep) {
	if step == nil {
		return
	}
	if value := firstNonEmpty(step.Backend); value != "" {
		tags[prefix+"_BACKEND"] = value
	}
	if value := firstNonEmpty(step.Engine); value != "" {
		tags[prefix+"_ENGINE"] = value
	}
	if value := firstNonEmpty(step.Model); value != "" {
		tags[prefix+"_MODEL"] = value
	}
	if value := firstNonEmpty(step.Device); value != "" {
		tags[prefix+"_DEVICE"] = value
	}
	if value := firstNonEmpty(step.Language); value != "" {
		tags[prefix+"_LANGUAGE"] = value
	}
	if value := firstNonEmpty(step.Host); value != "" {
		tags[prefix+"_HOST"] = value
	}
	if value := firstNonEmpty(step.Source); value != "" {
		tags[prefix+"_SOURCE"] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
