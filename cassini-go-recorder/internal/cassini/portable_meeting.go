package cassini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gocassini/internal/meetingtime"
	"gocassini/internal/portable"
	"gocassini/internal/transcribe"
)

type portablePackOptions struct {
	Title        string
	TitleSource  string
	CreatedAtUTC string
	// RecordedAtUTC, when set, is when the meeting started, given by whoever
	// built it (an uploaded recording's date). It overrides what the build
	// worked out, and must be RFC 3339 UTC.
	RecordedAtUTC string
	// RoomToken and RoomName name the conversation this meeting was recorded in
	// (D-622). Unlike Title they have no fallback chain: a room is either known
	// or it is not, and guessing one from a file name would invent an identity.
	//
	// The TOKEN is the input, not the published value. It is a capability for a
	// public conversation, so what lands in the manifest is a one-way derivation
	// of it (portable.RoomIDForMeeting) and the token itself stops here.
	//
	// RoomName is input only: it feeds the name-domain derivation for a meeting
	// with no token and can supply a fallback title. The mutable current room name
	// belongs in the catalog, not the immutable meeting payload.
	RoomToken string
	RoomName  string
	// JobID and AttemptNumber record which operator job and attempt produced
	// the artifact (D-640). Optional, like the room — a bundle packed outside
	// the operator has neither, and inventing one would claim a lineage that
	// does not exist.
	JobID         string
	AttemptNumber int
}

type portableMeetingSource struct {
	MeetingDir        string
	AudioPath         string
	Transcript        portableTranscriptArtifact
	DisplayTranscript map[string]any
	SummaryMarkdown   []byte
	Artifact          portableMeetingArtifact
	// AdditionalTranscripts is populated when the bundle's manifest.json
	// includes files.transcripts[]. Each entry already has its file loaded
	// off disk. It is empty for single-transcript bundles.
	AdditionalTranscripts []portableNamedTranscript
}

// portableNamedTranscript pairs a loaded transcript file with the multi-track metadata
// the producer needs (id, default, provenance).
type portableNamedTranscript struct {
	ID         string
	Default    bool
	Language   string
	Provenance *portable.ProcessingStep
	Transcript portableTranscriptArtifact
}

type portableMeetingArtifact struct {
	Processing  *portable.Processing `json:"processing,omitempty"`
	GeneratedAt string               `json:"generatedAt"`
	Source      struct {
		Basename        string `json:"basename"`
		DurationMS      int64  `json:"durationMs"`
		RecordedAtUTC   string `json:"recordedAtUtc"`
		RecordedAtLocal string `json:"recordedAtLocal"`
	} `json:"source"`
	Provenance *portable.Provenance `json:"provenance"`
	Files      struct {
		Audio             string                               `json:"audio"`
		Transcript        string                               `json:"transcript"`
		DisplayTranscript string                               `json:"displayTranscript"`
		Summary           string                               `json:"summary"`
		Transcripts       []portableMeetingTranscriptInputFile `json:"transcripts,omitempty"`
	} `json:"files"`
	SpeakerCount int `json:"speakerCount"`
	WordCount    int `json:"wordCount"`
	// Summary names the template that wrote summary.md (D-819).
	Summary *transcribe.SummaryTemplateRecord `json:"summary,omitempty"`
	// RecordingDetails carries recordingDetails.writingDown.recognitionProfile.
	RecordingDetails *portable.RecordingDetails `json:"recordingDetails,omitempty"`
}

// portableMeetingTranscriptInputFile describes one transcript file in a
// multi-transcript bundle. Present in manifest.json under `files.transcripts`.
// When this list is non-empty the packer emits one entry per element and
// ignores the singular `files.transcript`. When it is empty, the packer emits
// one synthesized raw-asr entry.
type portableMeetingTranscriptInputFile struct {
	ID         string                   `json:"id"`
	Path       string                   `json:"path"`
	Default    bool                     `json:"default,omitempty"`
	Language   string                   `json:"language,omitempty"`
	Provenance *portable.ProcessingStep `json:"provenance,omitempty"`
}

type portableTranscriptArtifact struct {
	Version  string `json:"version"`
	Language string `json:"language,omitempty"`
	Media    struct {
		Src        string `json:"src"`
		DurationMS int64  `json:"durationMs"`
		SHA256     string `json:"sha256"`
	} `json:"media"`
	Speakers []portable.Speaker          `json:"speakers"`
	Segments []portableTranscriptSegment `json:"segments"`
}

type portableTranscriptSegment struct {
	Speaker string                   `json:"speaker"`
	StartMS int64                    `json:"startMs"`
	EndMS   int64                    `json:"endMs"`
	Text    string                   `json:"text"`
	Words   []portableTranscriptWord `json:"words"`
}

type portableTranscriptWord struct {
	Text    string `json:"text"`
	StartMS int64  `json:"startMs"`
	EndMS   int64  `json:"endMs"`
	// Optional cross-track speaker-attribution evidence, carried through to
	// the packed portable transcript items. Pointer/omitempty so an
	// unmeasured word round-trips with neither key present.
	AttributionGapDB     *float64 `json:"attributionGapDb,omitempty"`
	LowConfidenceSpeaker bool     `json:"lowConfidenceSpeaker,omitempty"`
}

type portableAudioIntegrity struct {
	SampleRate  int
	Channels    int
	SampleCount int64
	DurationMS  int64
	OpusSHA256  string
}

// maxPortableMeetingIdentityPasses bounds metadata remux convergence. FFmpeg
// can normalize an Ogg Opus final granule on the first Ogg -> Ogg stream copy
// (notably after an amix/alimiter WebM input). The next copy is stable in the
// affected FFmpeg 9 path, but keep this bounded and fail closed rather than
// silently publishing a manifest for different playable audio.
const maxPortableMeetingIdentityPasses = 4

func isPortableMeetingOutput(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".opus") || strings.EqualFold(filepath.Ext(path), ".json")
}

func preparePortableMeetingOutput(path string) (string, error) {
	resolved, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve portable meeting output path: %w", err)
	}
	if info, err := os.Stat(resolved); err == nil {
		if info.IsDir() {
			return "", fmt.Errorf("portable meeting output already exists as a directory: %s", resolved)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("stat portable meeting output path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return "", fmt.Errorf("create portable meeting output directory: %w", err)
	}
	return resolved, nil
}

func createPortableWorkRoot(finalOutputPath string) (string, error) {
	workParent := filepath.Join(filepath.Dir(finalOutputPath), ".cassini-work")
	if err := os.MkdirAll(workParent, 0o755); err != nil {
		return "", fmt.Errorf("create work root: %w", err)
	}
	prefix := sanitizeWorkPrefix(strings.TrimSuffix(filepath.Base(finalOutputPath), filepath.Ext(finalOutputPath)))
	if prefix == "" {
		prefix = "meeting"
	}
	root := filepath.Join(workParent, prefix+".portable-work")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("create work directory: %w", err)
	}
	return root, nil
}

func sanitizeWorkPrefix(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}

func packMeetingBundle(ctx context.Context, meetingDir string, outPath string, opts portablePackOptions) error {
	if strings.EqualFold(filepath.Ext(outPath), ".json") {
		resolved, err := preparePortableMeetingOutput(outPath)
		if err != nil {
			return err
		}
		dir, err := os.MkdirTemp(filepath.Dir(resolved), ".transcription-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		audio := filepath.Join(dir, strings.TrimSuffix(filepath.Base(resolved), ".json")+".opus")
		if err := packMeetingBundle(ctx, meetingDir, audio, opts); err != nil {
			return err
		}
		tags, err := portableMeetingTags(audio)
		if err != nil {
			return err
		}
		raw, err := portable.EncodeTranscription(tags)
		if err != nil {
			return err
		}
		stage := filepath.Join(dir, "meeting.json")
		if err := os.WriteFile(stage, raw, 0600); err != nil {
			return err
		}
		return commitPortableMeetingOutput(stage, resolved)
	}

	resolvedOut, err := preparePortableMeetingOutput(outPath)
	if err != nil {
		return err
	}

	bundle, _, err := LoadMeetingBundle(meetingDir)
	if err != nil {
		return err
	}
	meta := bundle.Manifest
	opts.Title = strings.TrimSpace(opts.Title)
	if opts.Title != "" {
		opts.TitleSource = "user"
	} else {
		opts.Title, opts.TitleSource = strings.TrimSpace(meta.Title), meta.TitleSource
		if meta.TitleSource == "automatic" && meta.TitleDate != "" && meta.Title == meta.TitleDate {
			if room := strings.Join(strings.Fields(opts.RoomName), " "); room != "" {
				opts.Title = room + " · " + meta.TitleDate
			}
		}
		if opts.Title == "" {
			opts.Title, opts.TitleSource = opts.RoomName, ""
		}
	}
	source, err := loadPortableMeetingSource(meetingDir)
	if err != nil {
		return err
	}
	stagedAudioPath, err := createPortableStagePath(resolvedOut)
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(stagedAudioPath)
	}()
	if err := writePortableMeetingFile(ctx, source.AudioPath, stagedAudioPath, nil); err != nil {
		return fmt.Errorf("stage portable meeting audio: %w", err)
	}

	// Build tags from the identity of the file that feeds the metadata remux,
	// then confirm the output has that same identity. FFmpeg normally preserves
	// it on the first pass. For end-trim-sensitive mixed WebM, FFmpeg 9 can
	// normalize the first Ogg final granule by a few samples on the next remux.
	// When that happens, treat the remuxed file as the normalized input, rebuild
	// the manifest/meeting ID, and try again. This preserves end-trim binding in
	// exact-opus-audio-v1 instead of weakening the digest to ignore the change.
	currentAudioPath := stagedAudioPath
	for pass := 1; pass <= maxPortableMeetingIdentityPasses; pass++ {
		audio, err := computePortableAudioIntegrity(currentAudioPath)
		if err != nil {
			return err
		}
		manifest, err := buildPortableMeetingManifest(source, audio, resolvedOut, opts)
		if err != nil {
			return err
		}
		opusTags, err := buildPortableMeetingTagsFromSource(manifest, source)
		if err != nil {
			return err
		}

		candidatePath, err := createPortableStagePath(resolvedOut)
		if err != nil {
			return err
		}
		defer func(path string) {
			_ = os.Remove(path)
		}(candidatePath)
		if err := writePortableMeetingFile(ctx, currentAudioPath, candidatePath, opusTags); err != nil {
			return err
		}
		candidateAudio, err := computePortableAudioIntegrity(candidatePath)
		if err != nil {
			return err
		}
		if portableAudioIntegrityEqual(audio, candidateAudio) {
			if err := verifyPortableOpusIntegrity(candidateAudio, manifest.Integrity); err != nil {
				return err
			}
			return commitPortableMeetingOutput(candidatePath, resolvedOut)
		}
		if pass == maxPortableMeetingIdentityPasses {
			return fmt.Errorf(
				"portable Opus identity did not stabilize after %d metadata remuxes: before sha256=%s samples=%d duration_ms=%d; after sha256=%s samples=%d duration_ms=%d",
				pass,
				audio.OpusSHA256, audio.SampleCount, audio.DurationMS,
				candidateAudio.OpusSHA256, candidateAudio.SampleCount, candidateAudio.DurationMS,
			)
		}
		_ = os.Remove(currentAudioPath)
		currentAudioPath = candidatePath
	}
	return fmt.Errorf("portable Opus identity stabilization exhausted unexpectedly")
}

func portableAudioIntegrityEqual(left, right portableAudioIntegrity) bool {
	return left.OpusSHA256 == right.OpusSHA256 &&
		left.SampleRate == right.SampleRate &&
		left.Channels == right.Channels &&
		left.SampleCount == right.SampleCount &&
		left.DurationMS == right.DurationMS
}

// commitPortableMeetingOutput publishes the verified stage file as the portable
// meeting output.
//
// One rename, and nothing before it. rename(2) replaces an existing regular
// file atomically: a reader either sees the whole previous `.opus` or the whole
// new one, never neither. The output used to be removed first, which bought
// nothing and cost the only copy — a crash or an I/O error in that gap left the
// meeting with no portable artifact at all, and the operator now treats that
// artifact as a publish precondition (D-583).
//
// The rename is always same-filesystem: createPortableStagePath puts the stage
// file in the output's own directory. The one destination shape rename cannot
// replace is a directory, which preparePortableMeetingOutput already rejects.
func commitPortableMeetingOutput(stagePath, outPath string) error {
	if err := os.Rename(stagePath, outPath); err != nil {
		return fmt.Errorf("move portable meeting output into place: %w", err)
	}
	return nil
}

// errPortableTranscriptMissing: a meeting bundle has no file where its words
// transcript should be. Other missing files (the audio, a transcript or
// display transcript the manifest names) wrap fs.ErrNotExist without it.
var errPortableTranscriptMissing = errors.New("the bundle has no words transcript")

func loadPortableMeetingSource(meetingDir string) (portableMeetingSource, error) {
	rootDir, err := filepath.Abs(meetingDir)
	if err != nil {
		return portableMeetingSource{}, fmt.Errorf("resolve meeting bundle path: %w", err)
	}

	artifactPath := filepath.Join(rootDir, "manifest.json")
	artifact := portableMeetingArtifact{}
	if raw, err := os.ReadFile(artifactPath); err == nil {
		if err := json.Unmarshal(raw, &artifact); err != nil {
			return portableMeetingSource{}, fmt.Errorf("parse meeting artifact manifest: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return portableMeetingSource{}, fmt.Errorf("read meeting artifact manifest: %w", err)
	}

	audioName := strings.TrimSpace(artifact.Files.Audio)
	if audioName == "" {
		audioName = "meeting.webm"
	}
	audioPath := filepath.Join(rootDir, audioName)
	if _, err := os.Stat(audioPath); err != nil {
		return portableMeetingSource{}, fmt.Errorf("meeting audio missing: %s: %w", audioPath, err)
	}

	transcriptName := strings.TrimSpace(artifact.Files.Transcript)
	if transcriptName == "" {
		transcriptName = "transcript.words.v1.json"
	}
	transcriptPath := filepath.Join(rootDir, transcriptName)
	rawTranscript, err := os.ReadFile(transcriptPath)
	if os.IsNotExist(err) {
		return portableMeetingSource{}, fmt.Errorf("read transcript artifact: %w: %w", errPortableTranscriptMissing, err)
	}
	if err != nil {
		return portableMeetingSource{}, fmt.Errorf("read transcript artifact: %w", err)
	}

	var transcript portableTranscriptArtifact
	if err := json.Unmarshal(rawTranscript, &transcript); err != nil {
		return portableMeetingSource{}, fmt.Errorf("parse transcript artifact: %w", err)
	}

	if err != nil {
		return portableMeetingSource{}, err
	}
	displayTranscript, err := loadPortableJSONArtifact(rootDir, artifact.Files.DisplayTranscript, "transcript.display.v1.json", "display transcript")
	if err != nil {
		return portableMeetingSource{}, err
	}
	summaryMarkdown, err := loadPortableSummaryMarkdown(rootDir, artifact.Files.Summary)
	if err != nil {
		return portableMeetingSource{}, err
	}

	additional, err := loadPortableAdditionalTranscripts(rootDir, artifact.Files.Transcripts)
	if err != nil {
		return portableMeetingSource{}, err
	}

	return portableMeetingSource{
		MeetingDir:            rootDir,
		AudioPath:             audioPath,
		Transcript:            transcript,
		DisplayTranscript:     displayTranscript,
		SummaryMarkdown:       summaryMarkdown,
		Artifact:              artifact,
		AdditionalTranscripts: additional,
	}, nil
}

func loadPortableAdditionalTranscripts(rootDir string, entries []portableMeetingTranscriptInputFile) ([]portableNamedTranscript, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	loaded := make([]portableNamedTranscript, 0, len(entries))
	for _, entry := range entries {
		path := strings.TrimSpace(entry.Path)
		if path == "" {
			return nil, fmt.Errorf("multi-transcript entry %q has empty path", entry.ID)
		}
		raw, err := os.ReadFile(filepath.Join(rootDir, path))
		if err != nil {
			return nil, fmt.Errorf("read transcript file %s: %w", path, err)
		}
		var transcript portableTranscriptArtifact
		if err := json.Unmarshal(raw, &transcript); err != nil {
			return nil, fmt.Errorf("parse transcript file %s: %w", path, err)
		}
		loaded = append(loaded, portableNamedTranscript{
			ID:         entry.ID,
			Default:    entry.Default,
			Language:   entry.Language,
			Provenance: entry.Provenance,
			Transcript: transcript,
		})
	}
	return loaded, nil
}

func loadPortableJSONArtifact(rootDir, artifactPath, defaultName, label string) (map[string]any, error) {
	name := strings.TrimSpace(artifactPath)
	if name == "" {
		if _, err := os.Stat(filepath.Join(rootDir, defaultName)); err == nil {
			name = defaultName
		} else if os.IsNotExist(err) {
			return nil, nil
		} else {
			return nil, fmt.Errorf("stat %s artifact: %w", label, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(rootDir, name))
	if err != nil {
		return nil, fmt.Errorf("read %s artifact: %w", label, err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse %s artifact: %w", label, err)
	}
	return document, nil
}

func loadPortableSummaryMarkdown(rootDir string, artifactPath string) ([]byte, error) {
	name := strings.TrimSpace(artifactPath)
	if name == "" {
		// No summary listed in manifest.json. Don't fall back to a default
		// path: absence of the manifest entry is the signal that the artifact
		// directory was built without summaries.
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(rootDir, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read summary artifact: %w", err)
	}
	return raw, nil
}

func computePortableAudioIntegrity(audioPath string) (portableAudioIntegrity, error) {
	file, err := os.Open(audioPath)
	if err != nil {
		return portableAudioIntegrity{}, fmt.Errorf("open portable Opus audio: %w", err)
	}
	defer file.Close()

	integrity, err := portable.ComputeOpusAudioIntegrity(file)
	if err != nil {
		return portableAudioIntegrity{}, fmt.Errorf("hash portable Opus audio: %w", err)
	}
	return portableAudioIntegrity{
		SampleRate:  integrity.SampleRate,
		Channels:    integrity.Channels,
		SampleCount: integrity.SampleCount,
		DurationMS:  integrity.DurationMS,
		OpusSHA256:  integrity.SHA256,
	}, nil
}

func buildPortableMeetingManifest(source portableMeetingSource, audio portableAudioIntegrity, outPath string, opts portablePackOptions) (portable.Manifest, error) {
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		opts.TitleSource = ""
		title = titleFromOutputPath(outPath)
	}
	if title == "" {
		title = titleFromSourceName(source.Artifact.Source.Basename)
	}
	if title == "" {
		title = "Cassini Meeting"
	}

	createdAt := strings.TrimSpace(opts.CreatedAtUTC)
	if createdAt == "" {
		createdAt = strings.TrimSpace(source.Artifact.GeneratedAt)
	}
	if createdAt == "" {
		if info, err := os.Stat(source.AudioPath); err == nil {
			createdAt = info.ModTime().UTC().Format(time.RFC3339)
		}
	}
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339)
	}
	recordedAtLocal := strings.TrimSpace(source.Artifact.Source.RecordedAtLocal)
	if recordedAtLocal == "" {
		recordedAtLocal = meetingtime.InferRecordedAtLocal(source.Artifact.Source.Basename)
	}
	processedAtUTC := strings.TrimSpace(source.Artifact.GeneratedAt)
	// The build validated this; a bundle edited by hand is refused rather
	// than sealed with a value no reader can trust.
	recordedAtUTC := strings.TrimSpace(source.Artifact.Source.RecordedAtUTC)
	if given := strings.TrimSpace(opts.RecordedAtUTC); given != "" {
		if !portable.ValidRecordedAtUTC(given) {
			return portable.Manifest{}, fmt.Errorf("recorded-at %q is not RFC 3339 UTC", given)
		}
		recordedAtUTC = given
	}
	if recordedAtUTC != "" && !portable.ValidRecordedAtUTC(recordedAtUTC) {
		return portable.Manifest{}, fmt.Errorf("meeting bundle source.recordedAtUtc %q is not RFC 3339 UTC", recordedAtUTC)
	}

	manifest := portable.NormalizePublishedManifest(portable.Manifest{
		Processing:       source.Artifact.Processing,
		RecordingDetails: source.Artifact.RecordingDetails,
		Meeting: portable.Meeting{
			ID:              portable.MeetingIDFromAudioHash(audio.OpusSHA256),
			Title:           title,
			TitleSource:     opts.TitleSource,
			CreatedAtUTC:    createdAt,
			RecordedAtUTC:   recordedAtUTC,
			RecordedAtLocal: recordedAtLocal,
			ProcessedAtUTC:  processedAtUTC,
			DurationMS:      audio.DurationMS,
			// Derived here and nowhere else on this path: the raw token must
			// not reach the manifest, the OpusTags or anything that reads them.
			RoomID: portable.RoomIDForMeeting(portable.RoomIDPepperFromEnv(), opts.RoomToken, opts.RoomName),
			// RoomName is deliberately NOT set (D-640). The current name belongs in the
			// catalog, where changing it does not mean rewriting a sealed file.
			JobID:         strings.TrimSpace(opts.JobID),
			AttemptNumber: opts.AttemptNumber,
		},
		Audio: portable.Audio{
			Container:   "ogg",
			Codec:       "opus",
			SampleRate:  audio.SampleRate,
			Channels:    audio.Channels,
			SampleCount: audio.SampleCount,
			DurationMS:  audio.DurationMS,
		},
		Integrity: portable.Integrity{
			MatchPolicy: portable.AudioMatchPolicy,
			OpusSHA256:  audio.OpusSHA256,
			SampleRate:  audio.SampleRate,
			Channels:    audio.Channels,
			SampleCount: audio.SampleCount,
			DurationMS:  audio.DurationMS,
		},
		Speakers:   withSeparatedDevices(source.Transcript.Speakers, source.AdditionalTranscripts),
		Provenance: source.Artifact.Provenance,
	})
	if len(source.SummaryMarkdown) > 0 {
		manifest.Summary = buildPortableSummaryMetadata(source.Artifact.Provenance, source.Artifact.Summary)
		manifest.Attachments = append(manifest.Attachments, map[string]any{
			"name":          "summary.md",
			"mime":          "text/markdown",
			"contentBase64": base64.StdEncoding.EncodeToString(source.SummaryMarkdown),
		})
	}
	return manifest, nil
}

func buildPortableSummaryMetadata(prov *portable.Provenance, template *transcribe.SummaryTemplateRecord) map[string]any {
	meta := summaryTemplateMetadata(template)
	if prov != nil && prov.MeetingSummary != nil {
		if model := strings.TrimSpace(prov.MeetingSummary.Model); model != "" {
			meta["model"] = model
		}
	}
	return meta
}

// summaryTemplateMetadata is the portable file's summary block as far as the
// template goes (D-819). A summary written since the summary step recorded its
// template names it in the bundle manifest (or hands it straight here, for a
// backfill), and the block says exactly that; a bundle built before then says
// the shipped version, which is approximate for a meeting summarised before a
// template change.
func summaryTemplateMetadata(template *transcribe.SummaryTemplateRecord) map[string]any {
	meta := map[string]any{
		"format":          "markdown",
		"templateVersion": transcribe.SummaryWorkflowVersion,
	}
	if template != nil && template.TemplateID != "" {
		meta["templateId"] = template.TemplateID
		meta["templateVersion"] = template.TemplateVersion
		if template.TemplateSHA256 != "" {
			meta["templateSha256"] = template.TemplateSHA256
		}
	}
	return meta
}

func flattenPortableTranscriptItems(transcript portableTranscriptArtifact) ([]portable.TranscriptItem, error) {
	items := make([]portable.TranscriptItem, 0)
	for segmentIndex, segment := range transcript.Segments {
		if len(segment.Words) == 0 && strings.TrimSpace(segment.Text) != "" {
			return nil, fmt.Errorf("segment %d has text but no word timings", segmentIndex)
		}
		for _, word := range segment.Words {
			if strings.TrimSpace(word.Text) == "" {
				continue
			}
			items = append(items, portable.TranscriptItem{
				Speaker:              segment.Speaker,
				StartMS:              word.StartMS,
				EndMS:                word.EndMS,
				Text:                 word.Text,
				AttributionGapDB:     word.AttributionGapDB,
				LowConfidenceSpeaker: word.LowConfidenceSpeaker,
			})
		}
	}
	return items, nil
}

func titleFromOutputPath(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return strings.TrimSpace(base)
}

func titleFromSourceName(path string) string {
	base := strings.TrimSpace(path)
	if base == "" {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(filepath.Base(base), filepath.Ext(base)))
}

func writePortableMeetingFile(ctx context.Context, audioPath string, outPath string, tags map[string]string) error {
	if strings.EqualFold(filepath.Ext(outPath), ".json") || portable.IsTranscriptionFile(audioPath) {
		raw, err := portable.EncodeTranscription(tags)
		if err != nil {
			return err
		}
		return os.WriteFile(outPath, raw, 0600)
	}

	args := []string{
		"-y",
		"-v", "error",
		"-i", audioPath,
		"-map_metadata", "-1",
		"-map", "0:a:0",
		"-c:a", "copy",
	}

	keys := make([]string, 0, len(tags))
	for key, value := range tags {
		if strings.TrimSpace(value) == "" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "-metadata", key+"="+tags[key])
	}
	args = append(args, outPath)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("write portable meeting file: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func createPortableStagePath(outPath string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(outPath), ".cassini-stage-*"+filepath.Ext(outPath))
	if err != nil {
		return "", fmt.Errorf("create staged portable meeting path: %w", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close staged portable meeting path: %w", err)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("prepare staged portable meeting path: %w", err)
	}
	return path, nil
}

func verifyPortableMeetingFile(path string, manifest portable.Manifest) error {
	if strings.EqualFold(filepath.Ext(path), ".json") || portable.IsTranscriptionFile(path) {
		_, err := portable.ReadTranscriptionTags(path)
		return err
	}

	policy := strings.ToLower(strings.TrimSpace(manifest.Integrity.MatchPolicy))
	if policy != portable.AudioMatchPolicy {
		return fmt.Errorf("verify portable meeting file: unsupported audio match policy %q", policy)
	}

	audio, err := computePortableAudioIntegrity(path)
	if err != nil {
		return fmt.Errorf("verify portable meeting file: %w", err)
	}
	return verifyPortableOpusIntegrity(audio, manifest.Integrity)
}

func verifyPortableOpusIntegrity(audio portableAudioIntegrity, integrity portable.Integrity) error {
	if audio.OpusSHA256 != integrity.OpusSHA256 {
		return fmt.Errorf(
			"verify portable meeting file: compressed Opus sha256 mismatch: manifest=%s actual=%s manifest_samples=%d actual_samples=%d manifest_duration_ms=%d actual_duration_ms=%d",
			integrity.OpusSHA256,
			audio.OpusSHA256,
			integrity.SampleCount,
			audio.SampleCount,
			integrity.DurationMS,
			audio.DurationMS,
		)
	}
	if audio.SampleRate != integrity.SampleRate {
		return fmt.Errorf("verify portable meeting file: sample rate mismatch")
	}
	if audio.Channels != integrity.Channels {
		return fmt.Errorf("verify portable meeting file: channel mismatch")
	}
	if audio.SampleCount != integrity.SampleCount {
		return fmt.Errorf("verify portable meeting file: sample count mismatch")
	}
	if audio.DurationMS != integrity.DurationMS {
		return fmt.Errorf("verify portable meeting file: duration mismatch")
	}
	return nil
}

// withSeparatedDevices keeps, in the roster of the default transcript, each
// participant whose voices were separated ("<device>~n" ids), just before its
// first voice, marked with the voices that replace it (x-separatedInto). The
// other transcripts in the bundle (the original one) still credit the
// participant, and every reader looks a transcript's speakers up in this one
// list: one that finds an id missing refuses the transcript. The label is the
// one those transcripts give it; failing that, the one its voices' default
// labels carry ("<label> · Speaker n"), else its id.
func withSeparatedDevices(roster []portable.Speaker, others []portableNamedTranscript) []portable.Speaker {
	listed := map[string]bool{}
	voicesOf := map[string][]string{}
	for _, speaker := range roster {
		listed[speaker.ID] = true
		if parent := transcribe.VoiceParent(speaker.ID); parent != "" {
			voicesOf[parent] = append(voicesOf[parent], speaker.ID)
		}
	}
	if len(voicesOf) == 0 {
		return roster
	}
	labels := map[string]string{}
	for _, other := range others {
		for _, speaker := range other.Transcript.Speakers {
			if _, ok := labels[speaker.ID]; !ok && strings.TrimSpace(speaker.Label) != "" {
				labels[speaker.ID] = speaker.Label
			}
		}
	}
	out := make([]portable.Speaker, 0, len(roster)+len(voicesOf))
	for _, speaker := range roster {
		parent := transcribe.VoiceParent(speaker.ID)
		if parent != "" && !listed[parent] {
			listed[parent] = true
			label := labels[parent]
			if label == "" {
				label = transcribe.DeviceLabelFromVoiceLabel(speaker.Label)
			}
			if label == "" {
				label = parent
			}
			out = append(out, portable.Speaker{ID: parent, Label: label, SeparatedInto: voicesOf[parent]})
		}
		out = append(out, speaker)
	}
	return out
}
