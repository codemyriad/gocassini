package portable

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func basePublishedManifest() Manifest {
	return Manifest{
		Meeting: Meeting{
			ID:           "mtg_" + strings.Repeat("a", 64),
			Title:        "Two-engine sync",
			CreatedAtUTC: "2026-05-12T10:00:00Z",
			DurationMS:   60000,
		},
		Audio: Audio{
			Container:   "ogg",
			Codec:       "opus",
			SampleRate:  48000,
			Channels:    1,
			SampleCount: 2_880_000,
			DurationMS:  60000,
		},
		Integrity: Integrity{
			MatchPolicy: AudioMatchPolicy,
			OpusSHA256:  strings.Repeat("b", 64),
			SampleRate:  48000,
			Channels:    1,
			SampleCount: 2_880_000,
			DurationMS:  60000,
		},
		Speakers: []Speaker{{ID: "spk_0", Label: "Alice"}},
	}
}

func sampleBody(speaker string, words ...string) TranscriptBody {
	items := make([]TranscriptItem, 0, len(words))
	for i, word := range words {
		items = append(items, TranscriptItem{
			Speaker: speaker,
			StartMS: int64(i * 400),
			EndMS:   int64(i*400 + 300),
			Text:    word,
		})
	}
	return TranscriptBody{
		Format:    "cassini.words.v1",
		Language:  "en",
		WordCount: len(words),
		Items:     items,
	}
}

func TestValidateTranscriptID(t *testing.T) {
	cases := []struct {
		id      string
		wantErr bool
	}{
		{"parakeet", false},
		{"canary", false},
		{"raw-asr", false},
		{"display-qwen", false},
		{"a", false},
		{"a1", false},
		{"a_b_c", true},                 // underscore is not in the published grammar
		{"PARAKEET", true},              // uppercase rejected
		{"-leading", true},              // must start with [a-z0-9]
		{"with space", true},            // no spaces
		{"with.dot", true},              // no dots
		{strings.Repeat("a", 33), true}, // too long
		{"", true},                      // empty
		{"payload", true},               // reserved
		{"format", true},                // reserved
		{"audio", true},                 // reserved
		{"meeting", true},               // reserved
		{"transcript", true},            // reserved
		{"provenance", true},            // reserved
	}
	for _, tc := range cases {
		err := ValidateTranscriptID(tc.id)
		if tc.wantErr && err == nil {
			t.Errorf("ValidateTranscriptID(%q): expected error, got nil", tc.id)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("ValidateTranscriptID(%q): unexpected error %v", tc.id, err)
		}
	}
}

func TestTranscriptIDToTagPrefix(t *testing.T) {
	cases := map[string]string{
		"parakeet":     "CASSINI_TX_PARAKEET_PAYLOAD_",
		"canary":       "CASSINI_TX_CANARY_PAYLOAD_",
		"raw-asr":      "CASSINI_TX_RAW_ASR_PAYLOAD_",
		"display-qwen": "CASSINI_TX_DISPLAY_QWEN_PAYLOAD_",
		"a1_b":         "CASSINI_TX_A1_B_PAYLOAD_",
	}
	for id, want := range cases {
		if got := TranscriptIDToTagPrefix(id); got != want {
			t.Errorf("TranscriptIDToTagPrefix(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestEncodeTranscriptBodyRoundTrip(t *testing.T) {
	body := sampleBody("spk_0", "hello", "world")
	payload, ref, err := EncodeTranscriptBody(body, "parakeet", "", 0)
	if err != nil {
		t.Fatalf("EncodeTranscriptBody: %v", err)
	}
	if ref.Prefix != "CASSINI_TX_PARAKEET_PAYLOAD_" {
		t.Errorf("Prefix = %q", ref.Prefix)
	}
	if ref.ChunkCount != len(payload.Chunks) {
		t.Errorf("ChunkCount %d != len(Chunks) %d", ref.ChunkCount, len(payload.Chunks))
	}
	if ref.SHA256 != payload.SHA256 {
		t.Errorf("ref.SHA256 != payload.SHA256")
	}
	if ref.MIME != TranscriptBodyMIMEWords {
		t.Errorf("MIME = %q, want %q", ref.MIME, TranscriptBodyMIMEWords)
	}

	// Round-trip: reassemble chunks, base64url-decode, gzip-decompress, parse.
	encoded := strings.Join(payload.Chunks, "")
	compressed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	gzr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	raw, err := io_ReadAll(gzr)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	var decoded TranscriptBody
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}
	if decoded.WordCount != 2 || len(decoded.Items) != 2 || decoded.Items[1].Text != "world" {
		t.Errorf("decoded body wrong: %+v", decoded)
	}
}

func TestEncodeTranscriptBodyRejectsSegmentText(t *testing.T) {
	body := TranscriptBody{
		Format:    "cassini.words.v1",
		WordCount: 1,
		Items: []TranscriptItem{{
			Speaker: "spk_0", StartMS: 0, EndMS: 300, Text: "two words",
		}},
	}
	if _, _, err := EncodeTranscriptBody(body, "raw-asr", "", 0); err == nil ||
		!strings.Contains(err.Error(), "must contain exactly one word") {
		t.Fatalf("EncodeTranscriptBody error = %v, want one-word contract rejection", err)
	}
}

// Inline ReadAll to avoid pulling io into the test imports when other tests
// don't need it.
func io_ReadAll(r interface{ Read(p []byte) (int, error) }) ([]byte, error) {
	var out bytes.Buffer
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if err != nil {
			if err.Error() == "EOF" {
				return out.Bytes(), nil
			}
			return out.Bytes(), err
		}
	}
}

func TestEncodePublishedManifestEmitsExpectedShape(t *testing.T) {
	manifest := basePublishedManifest()
	transcripts := []TranscriptInput{
		{
			ID:      "parakeet",
			Default: false,
			Body:    sampleBody("spk_0", "hello", "from", "parakeet"),
			Provenance: &ProcessingStep{
				Backend: "sherpa-onnx-go",
				Engine:  "sherpa-onnx",
				Model:   "parakeet-model",
			},
		},
		{
			ID:      "canary",
			Default: true,
			Body:    sampleBody("spk_0", "hello", "from", "canary", "model"),
			Provenance: &ProcessingStep{
				Backend: "sherpa-onnx-go",
				Engine:  "sherpa-onnx",
				Model:   "canary-model",
			},
		},
	}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}
	if len(encoded.Transcripts) != 2 {
		t.Fatalf("expected 2 transcripts encoded, got %d", len(encoded.Transcripts))
	}

	// Decode the main manifest and check structure.
	compressed, err := base64.RawURLEncoding.DecodeString(strings.Join(encoded.Main.Chunks, ""))
	if err != nil {
		t.Fatalf("base64 decode main: %v", err)
	}
	gzr, _ := gzip.NewReader(bytes.NewReader(compressed))
	raw, _ := io_ReadAll(gzr)
	var wire multiTranscriptWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal main manifest: %v", err)
	}
	if wire.Version != WireVersion {
		t.Errorf("version = %d, want %d", wire.Version, WireVersion)
	}
	if wire.Kind != "cassini-portable-meeting" {
		t.Errorf("kind = %q", wire.Kind)
	}
	if len(wire.Transcripts) != 2 {
		t.Errorf("transcripts in wire = %d", len(wire.Transcripts))
	}
	// Order should mirror input order; the default flag should travel.
	if !wire.Transcripts[1].Default || wire.Transcripts[0].Default {
		t.Errorf("default flags wrong: %+v", wire.Transcripts)
	}
	// Provenance keyed by transcript id
	if wire.Provenance == nil || wire.Provenance.SpeechToText == nil {
		t.Fatalf("provenance.speechToText missing")
	}
	if wire.Provenance.SpeechToText["canary"] == nil || wire.Provenance.SpeechToText["canary"].Model != "canary-model" {
		t.Errorf("canary provenance wrong: %+v", wire.Provenance.SpeechToText["canary"])
	}
}

func TestEncodePublishedManifestUsesCompressedOpusIntegrity(t *testing.T) {
	manifest := basePublishedManifest()
	transcripts := []TranscriptInput{{
		ID: "parakeet", Default: true,
		Body: sampleBody("spk_0", "compressed", "identity"),
	}}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}

	var wire multiTranscriptWire
	if err := json.Unmarshal(encoded.Main.JSON, &wire); err != nil {
		t.Fatalf("decode published wire: %v", err)
	}
	if wire.Version != WireVersion {
		t.Errorf("version = %d, want %d", wire.Version, WireVersion)
	}
	if wire.Integrity.MatchPolicy != AudioMatchPolicy {
		t.Errorf("matchPolicy = %q, want %q", wire.Integrity.MatchPolicy, AudioMatchPolicy)
	}
	if wire.Integrity.OpusSHA256 != strings.Repeat("b", 64) {
		t.Errorf("opusAudioSha256 = %q", wire.Integrity.OpusSHA256)
	}
	tags := BuildPublishedOpusTags(manifest, encoded, "parakeet")
	if tags["CASSINI_FORMAT"] != Format {
		t.Errorf("CASSINI_FORMAT = %q, want %q", tags["CASSINI_FORMAT"], Format)
	}
	if tags["CASSINI_AUDIO_OPUS_SHA256"] != strings.Repeat("b", 64) {
		t.Errorf("CASSINI_AUDIO_OPUS_SHA256 = %q", tags["CASSINI_AUDIO_OPUS_SHA256"])
	}
}

func TestEncodePublishedManifestRequiresCompressedDigest(t *testing.T) {
	manifest := basePublishedManifest()
	manifest.Integrity.OpusSHA256 = ""
	_, err := EncodePublishedManifest(manifest, []TranscriptInput{{
		ID: "parakeet", Default: true, Body: sampleBody("spk_0", "x"),
	}}, 0)
	if err == nil || !strings.Contains(err.Error(), "opusAudioSha256") {
		t.Fatalf("error = %v, want missing opusAudioSha256", err)
	}
}

func TestEncodePublishedManifestRejectsBadInputs(t *testing.T) {
	manifest := basePublishedManifest()
	body := sampleBody("spk_0", "x")

	cases := []struct {
		name        string
		transcripts []TranscriptInput
		expectMsg   string
	}{
		{
			name:        "empty list",
			transcripts: nil,
			expectMsg:   "at least one transcript",
		},
		{
			name: "reserved id",
			transcripts: []TranscriptInput{
				{ID: "payload", Body: body},
			},
			expectMsg: "reserved",
		},
		{
			name: "bad id pattern",
			transcripts: []TranscriptInput{
				{ID: "Parakeet", Body: body},
			},
			expectMsg: "does not match",
		},
		{
			name: "duplicate id",
			transcripts: []TranscriptInput{
				{ID: "parakeet", Body: body, Default: true},
				{ID: "parakeet", Body: body},
			},
			expectMsg: "duplicate",
		},
		{
			name: "two default words transcripts",
			transcripts: []TranscriptInput{
				{ID: "parakeet", Body: body, Default: true},
				{ID: "canary", Body: body, Default: true},
			},
			expectMsg: "more than one default words transcript",
		},
		{
			name: "display without source",
			transcripts: []TranscriptInput{
				{ID: "qwen", Role: RoleDisplay, Body: body},
			},
			expectMsg: "sourceTranscriptId",
		},
		{
			name: "unknown source id",
			transcripts: []TranscriptInput{
				{ID: "parakeet", Body: body, Default: true},
				{ID: "qwen", Role: RoleDisplay, Body: body, SourceTranscriptID: "nonexistent"},
			},
			expectMsg: "not in this file",
		},
		{
			name: "unknown role",
			transcripts: []TranscriptInput{
				{ID: "weird", Role: "alien", Body: body},
			},
			expectMsg: "unknown role",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := EncodePublishedManifest(manifest, tc.transcripts, 0)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.expectMsg)
			}
			if !strings.Contains(err.Error(), tc.expectMsg) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.expectMsg)
			}
		})
	}
}

func TestBuildPublishedOpusTagsEmitsPerTranscriptDescriptorsAndChunks(t *testing.T) {
	manifest := basePublishedManifest()
	manifest.Meeting.RecordedAtLocal = "2026-05-12T12:00:00"
	transcripts := []TranscriptInput{
		{
			ID: "parakeet", Default: false,
			Body: sampleBody("spk_0", "alpha", "bravo"),
		},
		{
			ID: "canary", Default: true,
			Body: sampleBody("spk_0", "alpha", "bravo", "charlie"),
		},
		{
			ID: "display-qwen", Role: RoleDisplay, Default: true,
			SourceTranscriptID: "canary",
			Body: TranscriptBody{
				Format: "cassini.readable.v1", WordCount: 2,
				Items: []TranscriptItem{{Speaker: "spk_0", StartMS: 0, EndMS: 800, Text: "Alpha bravo charlie."}},
			},
		},
	}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}
	tags := BuildPublishedOpusTags(manifest, encoded, "canary")

	mustHave := []string{
		"CASSINI_FORMAT",
		"CASSINI_PAYLOAD_CHUNK_COUNT",
		"CASSINI_PAYLOAD_SHA256",
		"CASSINI_TRANSCRIPT_IDS",
		"CASSINI_TRANSCRIPT_DEFAULT",
		"CASSINI_TX_PARAKEET_PAYLOAD_CHUNK_COUNT",
		"CASSINI_TX_PARAKEET_PAYLOAD_SHA256",
		"CASSINI_TX_PARAKEET_PAYLOAD_MIME",
		"CASSINI_TX_PARAKEET_PAYLOAD_ENCODING",
		"CASSINI_TX_CANARY_PAYLOAD_CHUNK_COUNT",
		"CASSINI_TX_CANARY_PAYLOAD_MIME",
		"CASSINI_TX_DISPLAY_QWEN_PAYLOAD_CHUNK_COUNT",
		"CASSINI_TX_DISPLAY_QWEN_PAYLOAD_MIME",
		"CASSINI_RECORDED_AT_LOCAL",
		"CASSINI_DECODE_HINT",
	}
	for _, key := range mustHave {
		if _, ok := tags[key]; !ok {
			t.Errorf("missing tag %q", key)
		}
	}
	if got := tags["CASSINI_FORMAT"]; got != Format {
		t.Errorf("CASSINI_FORMAT = %q, want %q", got, Format)
	}
	if got := tags["CASSINI_TRANSCRIPT_DEFAULT"]; got != "canary" {
		t.Errorf("CASSINI_TRANSCRIPT_DEFAULT = %q", got)
	}
	if got := tags["CASSINI_TRANSCRIPT_IDS"]; got != "canary,display-qwen,parakeet" {
		t.Errorf("CASSINI_TRANSCRIPT_IDS = %q", got)
	}
	if got := tags["CASSINI_TX_PARAKEET_PAYLOAD_MIME"]; got != TranscriptBodyMIMEWords {
		t.Errorf("parakeet MIME = %q", got)
	}
	if got := tags["CASSINI_TX_DISPLAY_QWEN_PAYLOAD_MIME"]; got != TranscriptBodyMIMEReadable {
		t.Errorf("derived MIME = %q", got)
	}

	// Per-transcript chunk presence: chunk 0 must exist for each.
	for _, prefix := range []string{"CASSINI_TX_PARAKEET_PAYLOAD_", "CASSINI_TX_CANARY_PAYLOAD_", "CASSINI_TX_DISPLAY_QWEN_PAYLOAD_"} {
		if _, ok := tags[prefix+"000"]; !ok {
			t.Errorf("missing first chunk for %q", prefix)
		}
	}
}

func TestBuildPublishedOpusTagsAndWireCarryTheRoomID(t *testing.T) {
	manifest := basePublishedManifest()
	manifest.Meeting.RoomID = "a7bc3k9x"
	transcripts := []TranscriptInput{
		{ID: "canary", Default: true, Body: sampleBody("spk_0", "alpha")},
	}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}

	tags := BuildPublishedOpusTags(manifest, encoded, "canary")
	if got := tags["CASSINI_ROOM_ID"]; got != "a7bc3k9x" {
		t.Errorf("CASSINI_ROOM_ID = %q, want %q", got, "a7bc3k9x")
	}

	// the published format the operator actually emits, so the room has to survive
	// into the wire manifest too — the plain tags are a convenience, not the
	// contract the viewer and the exporter read.
	var wire struct {
		Meeting struct {
			RoomID string `json:"roomId"`
		} `json:"meeting"`
	}
	if err := json.Unmarshal(encoded.Main.JSON, &wire); err != nil {
		t.Fatalf("decode published wire manifest: %v", err)
	}
	if wire.Meeting.RoomID != "a7bc3k9x" {
		t.Errorf("wire meeting room id = %q, want %q", wire.Meeting.RoomID, "a7bc3k9x")
	}

	// No room: no tags, and no empty keys in the wire manifest either.
	plainTags := BuildPublishedOpusTags(basePublishedManifest(), encoded, "canary")
	for _, key := range []string{"CASSINI_ROOM_ID"} {
		if _, ok := plainTags[key]; ok {
			t.Errorf("%s is present on a meeting with no room, want absent", key)
		}
	}
}

func TestBuildPublishedOpusTagsAndWireCarryTheProvenance(t *testing.T) {
	manifest := basePublishedManifest()
	manifest.Meeting.JobID = "01K3Q7W8ZC9F0MJXQ2NB8V4RTD"
	manifest.Meeting.AttemptNumber = 2
	transcripts := []TranscriptInput{
		{ID: "canary", Default: true, Body: sampleBody("spk_0", "alpha")},
	}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}

	tags := BuildPublishedOpusTags(manifest, encoded, "canary")
	if got := tags["CASSINI_JOB_ID"]; got != "01K3Q7W8ZC9F0MJXQ2NB8V4RTD" {
		t.Errorf("CASSINI_JOB_ID = %q, want the job id", got)
	}
	if got := tags["CASSINI_ATTEMPT_NUMBER"]; got != "2" {
		t.Errorf("CASSINI_ATTEMPT_NUMBER = %q, want %q", got, "2")
	}

	// the published format the operator emits, so — as with the room — the plain
	// tags are the convenience and the wire manifest is the contract.
	var wire struct {
		Meeting struct {
			JobID         string `json:"jobId"`
			AttemptNumber int    `json:"attemptNumber"`
		} `json:"meeting"`
	}
	if err := json.Unmarshal(encoded.Main.JSON, &wire); err != nil {
		t.Fatalf("decode published wire manifest: %v", err)
	}
	if wire.Meeting.JobID != "01K3Q7W8ZC9F0MJXQ2NB8V4RTD" || wire.Meeting.AttemptNumber != 2 {
		t.Errorf("wire meeting provenance = %q/%d, want the job id and attempt 2",
			wire.Meeting.JobID, wire.Meeting.AttemptNumber)
	}

	plainTags := BuildPublishedOpusTags(basePublishedManifest(), encoded, "canary")
	for _, key := range []string{"CASSINI_JOB_ID", "CASSINI_ATTEMPT_NUMBER"} {
		if _, ok := plainTags[key]; ok {
			t.Errorf("%s is present on a meeting with no operator lineage, want absent", key)
		}
	}
}

// TestMultiTranscriptWireCarriesAttributionProvenance guards the carry from
// Manifest.Provenance.Attribution into the published wire. It matters most for
// drop mode: the flagged words are already deleted from every transcript body,
// so this record is the only trace the publication keeps of them.
func TestMultiTranscriptWireCarriesAttributionProvenance(t *testing.T) {
	threshold := 14.5
	manifest := basePublishedManifest()
	manifest.Provenance = &Provenance{
		Attribution: &AttributionProvenance{
			Ran:           true,
			Mode:          "drop",
			WordsMeasured: 120,
			WordsFlagged:  7,
			WordsDropped:  7,
			ThresholdDB:   &threshold,
		},
	}
	transcripts := []TranscriptInput{{
		ID: "parakeet", Default: true,
		Body: sampleBody("spk_0", "what", "survived"),
	}}
	encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest: %v", err)
	}

	var wire multiTranscriptWire
	if err := json.Unmarshal(encoded.Main.JSON, &wire); err != nil {
		t.Fatalf("decode published wire manifest: %v", err)
	}
	// No transcript input carries a step and there is no summary step, so
	// attribution alone must keep the provenance object alive — before the
	// carry existed, this wire had provenance == nil.
	if wire.Provenance == nil || wire.Provenance.Attribution == nil {
		t.Fatalf("wire provenance.attribution missing: %+v", wire.Provenance)
	}
	got := wire.Provenance.Attribution
	if !got.Ran || got.Mode != "drop" || got.Reason != "" {
		t.Errorf("attribution ran/mode/reason = %v/%q/%q, want true/drop/empty", got.Ran, got.Mode, got.Reason)
	}
	if got.WordsMeasured != 120 || got.WordsFlagged != 7 || got.WordsDropped != 7 {
		t.Errorf("attribution counts = %d/%d/%d, want 120/7/7", got.WordsMeasured, got.WordsFlagged, got.WordsDropped)
	}
	if got.ThresholdDB == nil || *got.ThresholdDB != 14.5 {
		t.Errorf("attribution thresholdDb = %v, want 14.5", got.ThresholdDB)
	}

	// An attribution-less manifest must keep omitting provenance entirely.
	plain, err := EncodePublishedManifest(basePublishedManifest(), transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest (plain): %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(plain.Main.JSON, &raw); err != nil {
		t.Fatalf("decode plain wire manifest: %v", err)
	}
	if _, ok := raw["provenance"]; ok {
		t.Errorf("attribution-less manifest emits a provenance key: %s", raw["provenance"])
	}
}

func TestPublishedManifestRoundTripsRecordingDetails(t *testing.T) {
	transcripts := []TranscriptInput{{
		ID: "cohere", Default: true, Language: "it",
		Body: sampleBody("source", "Buongiorno", "a", "tutti."),
	}}

	for _, profile := range []string{"cohere-vad-final-v1", "cohere-final-v1"} {
		t.Run(profile, func(t *testing.T) {
			manifest := basePublishedManifest()
			manifest.RecordingDetails = &RecordingDetails{
				WritingDown: &WritingDownDetails{
					RecognitionProfile: profile,
				},
			}
			encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
			if err != nil {
				t.Fatalf("EncodePublishedManifest: %v", err)
			}
			decoded, err := DecodePublishedManifest(encoded.Main.JSON)
			if err != nil {
				t.Fatalf("DecodePublishedManifest: %v", err)
			}
			if decoded.RecordingDetails == nil || decoded.RecordingDetails.WritingDown == nil {
				t.Fatalf("decoded manifest lost recordingDetails: %s", encoded.Main.JSON)
			}
			if got := decoded.RecordingDetails.WritingDown.RecognitionProfile; got != profile {
				t.Fatalf("recognitionProfile = %q, want %q", got, profile)
			}
		})
	}

	// Cross-app writingDown fields (contract/meeting.schema.json) round-trip losslessly.
	t.Run("full-writingDown", func(t *testing.T) {
		wallMS := int64(4200)
		resumed := false
		segs := 7
		assumedZero := true
		found := 2
		reused := true
		manifest := basePublishedManifest()
		manifest.RecordingDetails = &RecordingDetails{
			WritingDown: &WritingDownDetails{
				WallDurationMS:     &wallMS,
				Resumed:            &resumed,
				SpeechSegments:     &segs,
				OffsetsAssumedZero: &assumedZero,
				SilentTracks:       []string{"track-silent-1"},
				RecognitionProfile: "cohere-final-v1",
				SpeakerSeparation: &SpeakerSeparationDetails{
					Status:        "completed",
					ModelID:       "nemotron-3-diarization-int8",
					ModelRevision: strings.Repeat("a", 64),
					SpeakersFound: &found,
					Reused:        &reused,
					Reason:        "notApplicable",
				},
			},
		}
		encoded, err := EncodePublishedManifest(manifest, transcripts, 0)
		if err != nil {
			t.Fatalf("EncodePublishedManifest: %v", err)
		}
		decoded, err := DecodePublishedManifest(encoded.Main.JSON)
		if err != nil {
			t.Fatalf("DecodePublishedManifest: %v", err)
		}
		if !reflect.DeepEqual(decoded.RecordingDetails, manifest.RecordingDetails) {
			t.Fatalf("full writingDown round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded.RecordingDetails, manifest.RecordingDetails)
		}
	})

	// Absent recordingDetails stays omitted from the wire JSON.
	plain, err := EncodePublishedManifest(basePublishedManifest(), transcripts, 0)
	if err != nil {
		t.Fatalf("EncodePublishedManifest (plain): %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(plain.Main.JSON, &raw); err != nil {
		t.Fatalf("unmarshal plain wire: %v", err)
	}
	if _, ok := raw["recordingDetails"]; ok {
		t.Fatalf("plain manifest emitted recordingDetails: %s", raw["recordingDetails"])
	}
}

func TestPortableStyleVectors(t *testing.T) {
	raw, err := os.ReadFile("../transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		PortableCases []struct {
			ID, DefaultID                 string
			WritingDown, TranscriptStyles map[string]any
			Expected                      map[string]string
		}
	}
	if err = json.Unmarshal(raw, &vectors); err != nil || len(vectors.PortableCases) != 5 {
		t.Fatal(err)
	}
	for _, tc := range vectors.PortableCases {
		t.Run(tc.ID, func(t *testing.T) {
			m := basePublishedManifest()
			var inputs []TranscriptInput
			for id := range tc.Expected {
				inputs = append(inputs, TranscriptInput{ID: id, Default: id == tc.DefaultID, Body: sampleBody("spk_0", id)})
			}
			enc, err := EncodePublishedManifest(m, inputs, 0)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err = json.Unmarshal(enc.Main.JSON, &doc); err != nil {
				t.Fatal(err)
			}
			doc["x"] = map[string]any{"codemyriad.io": map[string]any{
				"schema":           1,
				"meeting":          map[string]any{"recordingDetails": map[string]any{"writingDown": tc.WritingDown}},
				"transcriptStyles": tc.TranscriptStyles, "other": "preserve",
			}}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			m, err = DecodePublishedManifest(raw)
			if err != nil {
				t.Fatal(err)
			}
			for next := range tc.Expected {
				for i := range inputs {
					inputs[i].Default = inputs[i].ID == next
				}
				enc, err = EncodePublishedManifest(m, inputs, 0)
				if err != nil {
					t.Fatal(err)
				}
				exported, err := EncodeTranscription(BuildPublishedOpusTags(m, enc, next))
				if err != nil {
					t.Fatal(err)
				}
				tags, err := DecodeTranscription(exported)
				if err != nil {
					t.Fatal(err)
				}
				raw, err = payloadJSON(tags, "CASSINI_PAYLOAD_")
				if err != nil {
					t.Fatal(err)
				}
				m, err = DecodePublishedManifest(raw)
				if err != nil {
					t.Fatal(err)
				}
				ext := object(m.X, "codemyriad.io")
				if ext["other"] != "preserve" {
					t.Fatal(ext)
				}
				for id, want := range tc.Expected {
					if got := m.TranscriptStyles[id]; got != want {
						t.Fatalf("default %s: %s = %q, want %q", next, id, got, want)
					}
					if _, ok := object(ext, "transcriptStyles")[id]; ok != (want != "" && len(inputs) > 1) {
						t.Fatal(ext)
					}
				}
				if _, ok := ext["transcriptStyles"]; ok && len(object(ext, "transcriptStyles")) == 0 {
					t.Fatal("empty style map")
				}
			}
		})
	}
}
