package transcribe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"zirmeto-nc/internal/insight"
	"zirmeto-nc/internal/modelstore"
	"zirmeto-nc/internal/portable"
)

// BuildConfig holds runtime options for the transcription pipeline.
type BuildConfig struct {
	// Empty mode preserves the internal API; CLI/operator always pass off or on.
	TranscriptionMode   string
	TranscriptionReason string
	ModelRevision       string
	Device              string  // "cpu" or "cuda"
	ModelID             ModelID // defaults to defaultModelID
	// ReplacedModelID is the retired id the configuration named when ModelID
	// stands in for it (see ResolveModel); the build log says so.
	ReplacedModelID ModelID
	// StandIn is set when ModelID is a retired model the operator asked to
	// stand in for its replacement, which is not ready (CASSINI_STT_STAND_IN_*,
	// checked by StandInFor). The manifest records it. Never part of the
	// resume fingerprint: its detail changes as a download progresses, and
	// ModelID already tells a stand-in build from one with the replacement.
	StandIn *portable.TranscriptionStandIn `json:"-"`
	// StandInIgnored is a stand-in request DefaultBuildConfig refused because
	// the model is not a retired one that model replaced; the log says so.
	StandInIgnored   ModelID    `json:"-"`
	AdditionalModels []ModelID  // run extra transcription passes; each becomes a sibling transcript file referenced from manifest.files.transcripts
	CacheDir         string     // root cache directory, e.g. ~/.cache/zirmeto
	SummaryLLM       LLMConfig  // optional; if not configured, skip summary generation
	NumThreads       int        // 0 = derive from device (CUDA=1; CPU=core count, capped)
	managedThreads   bool       // operator ceiling, not a standalone CLI override
	Quality          STTQuality // "" = balanced; picks model/device when not explicitly set
	// Vocabulary lists preferred spellings for names and project terms. It is
	// biasing evidence for the decoder itself (see hotwords.go), not a
	// post-processing rewrite. The score must stay conservative because this
	// prior can overwhelm weak acoustic evidence.
	Vocabulary []string
	// Backend selects the speech decoder ("" = CASSINI_STT_BACKEND, else the
	// bundled sherpa-onnx). See backend.go.
	Backend string
	// SkipAttribution disables the cross-track attribution stage entirely.
	SkipAttribution bool
	// DropCrosstalk removes flagged words instead of only marking them. Off by
	// default: the transcript stays canonical and the evidence travels with it.
	DropCrosstalk bool
	// AudioEncodePolicy names the mix's Opus encode policy ("" =
	// DefaultAudioEncodePolicy). A rebuild of an already published meeting
	// must name the policy it was built with, or its marks do not carry over;
	// see opus_encode.go. omitempty keeps the portable-build resume
	// fingerprint of a default build unchanged.
	AudioEncodePolicy string `json:",omitempty"`
	// RecognitionProfile selects the approved Cohere final transcription
	// profile (cohere-vad-final-v1 default, or cohere-final-v1). Persisted in
	// recordingDetails.writingDown.recognitionProfile for Cohere builds.
	RecognitionProfile string `json:",omitempty"`
	TranscriptStyle    string `json:",omitempty"`
}

var (
	buildMeetingSummaryFn = buildMeetingSummaryWith
	// ensureModelFn / ensureVADFn / buildSpeakerEnvelopesFn are seams so the
	// pipeline can be exercised end-to-end with a registered fake backend and
	// no multi-hundred-MB model download.
	ensureModelFn           = InstalledModel
	ensureVADFn             = InstalledVAD
	modelReadyFn            = ModelReady
	buildSpeakerEnvelopesFn = BuildSpeakerEnvelopes
)

// BuildMeetingArtifact transcribes an MKV recording and writes all meeting
// bundle artifacts to outputDir:
//   - meeting.webm          — mono 48 kHz Opus mix of all speakers
//   - transcript.words.v1.json
//   - captions.vtt
//   - summary.md            — V0 template format (if SummaryLLM configured)
//   - manifest.json
func BuildMeetingArtifact(ctx context.Context, mkvPath, outputDir string, cfg BuildConfig, stdout io.Writer) error {
	// --- 1. Probe MKV ---
	fmt.Fprintln(stdout, "  probing audio streams...")
	streams, srcDurationMS, recordedAtUTC, err := probeMKV(mkvPath)
	if err != nil {
		return fmt.Errorf("probe MKV: %w", err)
	}
	fmt.Fprintf(stdout, "  found %d audio stream(s), duration %d ms\n", len(streams), srcDurationMS)

	// --- 2. Mix down to meeting.webm ---
	enc, err := ChooseMeetingAudioEncode(mkvPath, streams, cfg.AudioEncodePolicy)
	if err != nil {
		return fmt.Errorf("choose audio encode: %w", err)
	}
	webmPath := filepath.Join(outputDir, "meeting.webm")
	fmt.Fprintf(stdout, "  mixing audio to meeting.webm (opus %d kb/s, cutoff %d Hz, policy %s)...\n", enc.BitrateBps/1000, enc.CutoffHz, enc.Policy)
	if err := MixDownToWebM(mkvPath, streams, webmPath, enc); err != nil {
		return fmt.Errorf("mix audio: %w", err)
	}

	// Compute SHA-256 of the decoded PCM for integrity tracking.
	sha256hex, _, err := PCMsha256FromWebM(webmPath)
	if err != nil {
		return fmt.Errorf("compute audio hash: %w", err)
	}

	audioDurationMS, err := AudioDurationMS(webmPath)
	if err != nil {
		return fmt.Errorf("get audio duration: %w", err)
	}
	// Source container duration remains provenance, but malformed container
	// metadata can vastly overstate it. The measured playable mix is a safer
	// allocation hint for per-speaker PCM; packet PTS still controls timing.
	setPCMCapacityDurationHints(streams, audioDurationMS)

	if cfg.TranscriptionMode == "off" {
		reason := cfg.TranscriptionReason
		if reason == "" {
			reason = "disabled"
		}
		// The operator says why it switched transcription off. A crash, or the
		// memory or GPU still not there at its retry ceiling, is a failure the
		// meeting has to show; switched off or no usable model is a skip.
		status := "skipped"
		if reason == "transcription_failed" || reason == "insufficient_resources" {
			status = "failed"
		}
		return writeUntranscribed(outputDir, mkvPath, recordedAtUTC, streams, srcDurationMS, audioDurationMS, sha256hex, enc, status, reason)
	}
	// A checkpoint lets the operator salvage audio after a native process crash.
	if err := os.WriteFile(filepath.Join(outputDir, ".transcription-started"), []byte("1"), 0600); err != nil {
		return err
	}
	err = transcribePrepared(ctx, mkvPath, outputDir, webmPath, recordedAtUTC, streams, srcDurationMS, audioDurationMS, sha256hex, enc, cfg, stdout)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	status, reason := "failed", "transcription_failed"
	if errors.Is(err, errModelUnavailable) {
		status, reason = "skipped", "model_unavailable"
	}
	fmt.Fprintf(stdout, "  transcription %s: %v; preserving audio\n", status, err)
	return writeUntranscribed(outputDir, mkvPath, recordedAtUTC, streams, srcDurationMS, audioDurationMS, sha256hex, enc, status, reason)
}

var errModelUnavailable = errors.New("model unavailable")

func writeUntranscribed(outputDir, mkvPath, recordedAtUTC string, streams []AudioStream, srcDurationMS, audioDurationMS int64, hash string, enc AudioEncode, status, reason string) error {
	for _, name := range []string{"captions.vtt", "summary.md"} {
		_ = os.Remove(filepath.Join(outputDir, name))
	}
	doc := buildTranscriptFile(streams, nil, audioDurationMS, hash)
	seen := map[string]bool{}
	for _, stream := range streams {
		if stream.SpeakerID != "" && !seen[stream.SpeakerID] {
			seen[stream.SpeakerID] = true
			doc.Speakers = append(doc.Speakers, speakerEntry{ID: stream.SpeakerID, Label: labelForSpeaker(stream.SpeakerID, streams)})
		}
	}
	if err := writeJSON(filepath.Join(outputDir, "transcript.words.v1.json"), doc); err != nil {
		return err
	}
	return WriteManifest(filepath.Join(outputDir, "manifest.json"), ManifestInput{
		RecordedAtUTC: recordedAtUTC,
		SrcBasename:   filepath.Base(mkvPath), SrcDurationMS: srcDurationMS, DigestDurationMS: audioDurationMS, Streams: streams,
		AudioEncode: &enc,
		// No words, so nothing for the summary step to read; saying so keeps a
		// failed transcription from reading as a failed or switched-off summary.
		Processing: &portable.Processing{
			Transcription:  portable.TranscriptionStatus{Status: status, Reason: reason},
			MeetingSummary: &portable.SummaryStatus{Status: portable.SummarySkipped, Reason: portable.SummaryReasonNoTranscript},
		},
	})
}

func transcribePrepared(ctx context.Context, mkvPath, outputDir, webmPath, recordedAtUTC string, streams []AudioStream, srcDurationMS, audioDurationMS int64, sha256hex string, enc AudioEncode, cfg BuildConfig, stdout io.Writer) error {
	// Resolve the STT execution policy for this host: an explicit device/model
	// always wins; otherwise derive both from the quality tier and detected
	// hardware (a GPU box runs fp32, a CPU box int8). CUDA uses one host thread
	// by default so GPU inference does not create unnecessary CPU/RAM pressure.
	cfg.Device = ResolveDevice(cfg.Device)
	if cfg.ModelID == "" {
		cfg.ModelID = ModelForQuality(cfg.Quality, cfg.Device)
	}
	budget, automaticThreads := cfg.threadBudget()
	// Backend errors affect transcription only; the prepared audio is retained.
	backend, err := LookupRecognizerBackend(ResolveRecognizerBackendForModel(cfg.Backend, cfg.ModelID))
	if err != nil {
		return err
	}
	var cohereProfile, style string
	if IsCohereModel(cfg.ModelID) && backend == CohereBackend {
		style = cohereStyle(cfg.TranscriptStyle)
		cohereProfile, err = NormalizeCohereProfile(cfg.RecognitionProfile)
		if err != nil {
			return err
		}
	}
	if cfg.ReplacedModelID != "" {
		fmt.Fprintf(stdout, "  STT model %s is retired; using %s, which replaces it\n", cfg.ReplacedModelID, cfg.ModelID)
	}
	if cfg.StandInIgnored != "" {
		requested := cfg.ReplacedModelID
		if requested == "" {
			requested = cfg.ModelID
		}
		fmt.Fprintf(stdout, "  STT stand-in for %s ignored: %s is not a retired model it replaced\n", cfg.StandInIgnored, requested)
	}
	if cfg.StandIn != nil {
		fmt.Fprintf(stdout, "  STT model %s stands in for %s, which is not ready (%s)\n", cfg.ModelID, cfg.StandIn.For, cfg.StandIn.Detail)
	}
	fmt.Fprintf(stdout, "  STT policy: backend=%s device=%s model=%s thread_budget=%d quality=%s\n",
		backend,
		cfg.Device, cfg.ModelID, budget, NormalizeQuality(string(cfg.Quality)))
	if cfg.CacheDir == "" {
		cfg.CacheDir = DefaultCacheDir()
	}

	unlock, err := lockModelRuntime(ctx, cfg.CacheDir)
	if err != nil {
		return err
	}
	defer unlock()
	if cfg.ModelRevision == "" {
		if m, _, e := modelstore.Shipped().Lookup(string(cfg.ModelID), ""); e == nil {
			cfg.ModelRevision = m.Revision
		}
	}
	// --- 3. Resolve already installed STT model and VAD ---
	fmt.Fprintf(stdout, "  resolving installed model %s...\n", cfg.ModelID)
	modelPaths, err := ensureModelFn(cfg.CacheDir, cfg.ModelID, cfg.ModelRevision, stdout)
	if err != nil && cfg.StandIn != nil && errors.Is(err, fs.ErrNotExist) && modelReadyFn(cfg.CacheDir, ModelID(cfg.StandIn.For), cfg.Device) {
		// The retired files were removed after the operator admitted this
		// build, by a runtime check of their replacement run outside it
		// (RemoveReplacedModels), so transcribe with the replacement instead
		// of keeping only the audio. Retired files that are there but no
		// longer intact, or a replacement that has not passed its check on
		// this device, keep only the audio: the build was not admitted for it.
		fmt.Fprintf(stdout, "  retired %s is gone (%v); using %s, which replaced it\n", cfg.ModelID, err, cfg.StandIn.For)
		cfg.ModelID, cfg.ModelRevision, cfg.StandIn = ModelID(cfg.StandIn.For), "", nil
		if m, e := modelstore.Shipped().Model(string(cfg.ModelID), ""); e == nil {
			cfg.ModelRevision = m.Revision
		}
		modelPaths, err = ensureModelFn(cfg.CacheDir, cfg.ModelID, cfg.ModelRevision, stdout)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", errModelUnavailable, err)
	}

	vadPath, err := ensureVADFn(cfg.CacheDir, cfg.ModelID, cfg.ModelRevision, stdout)
	if err != nil {
		return fmt.Errorf("%w: %v", errModelUnavailable, err)
	}

	// --- 4. Transcribe with the primary model, then any additional models.
	// The primary model writes the default transcript.words.v1.json. Each
	// additional model writes a sibling transcript file and is recorded under
	// manifest.files.transcripts for indexed portable output.
	// Whether the manifest may claim provenance.wordTimings.endsBoundedByAudio
	// is decided by the recognizers, not by this function: every pass below
	// records what its decoder declared, and the claim survives only if all of
	// them made it. See wordEndGuarantee in backend.go.
	wordEnds := &wordEndGuarantee{}
	frontendGuarantee := &nativeFrontendGuarantee{}

	// Resolve the vocabulary pool once before any pass runs. Each participant
	// track derives a decoder that omits its own name; the manifest
	// records that policy alongside the shared scores.
	vocabulary := vocabularyForBuild(cfg.Vocabulary, streams)
	decoder, hintsProv, err := resolveDecoderVocabulary(outputDir, vocabulary, modelPaths)
	if err != nil {
		return err
	}
	if cohereProfile != "" {
		if decoder == nil {
			decoder = &DecoderConfig{}
		}
		decoder.RecognitionProfile = cohereProfile
		decoder.TranscriptStyle = style
	}
	speakerDecoderMap, err := speakerDecoders(outputDir, vocabulary, streams, decoder)
	if err != nil {
		return err
	}
	if cohereProfile != "" {
		for _, sd := range speakerDecoderMap {
			if sd != nil {
				sd.RecognitionProfile = cohereProfile
				sd.TranscriptStyle = style
			}
		}
	}
	if hintsProv != nil && hintsProv.Applied && len(speakerDecoderMap) > 0 {
		hintsProv.OwnNameExcluded = true
	}
	fmt.Fprintf(stdout, "  decoder: %s\n", decoder.Method)
	if hintsProv != nil {
		if hintsProv.Applied {
			fmt.Fprintf(stdout, "  decoder hints: %d term(s), score=%.2f; %d automatic participant name(s), score=%.2f",
				hintsProv.TermCount, hintsProv.Score, hintsProv.ParticipantTermCount, hintsProv.ParticipantScore)
			if hintsProv.OwnNameExcluded {
				fmt.Fprint(stdout, ", own name omitted per participant track")
			}
			fmt.Fprintln(stdout)
		} else {
			fmt.Fprintf(stdout, "  decoder hints: %d term(s) NOT applied: %s\n",
				hintsProv.TermCount, hintsProv.Reason)
		}
	}
	pass := passConfig{
		ModelPaths:        modelPaths,
		VADPath:           vadPath,
		Backend:           backend,
		Device:            cfg.Device,
		NumThreads:        budget,
		automaticThreads:  automaticThreads,
		Decoder:           decoder,
		SpeakerDecoders:   speakerDecoderMap,
		Guarantee:         wordEnds,
		FrontendGuarantee: frontendGuarantee,
	}

	// Stage 1.4 (D56): exclude tracks with fewer than 32 non-zero 32 ms
	// source frames from recognition while keeping them in the published mixdown.
	audibleStreams, silentTracks := filterAudibleStreamsD56(ctx, mkvPath, streams, stdout)

	var segments []Segment
	var usedMerged bool
	if len(audibleStreams) > 0 {
		segments, err = transcribePass(ctx, mkvPath, audibleStreams, pass, stdout)
		if err != nil {
			return err
		}

		// Per-participant Talk recordings can carry sparse / DTX-encoded audio
		// that defeats the VAD even when the mixed timeline clearly contains
		// speech. Fall back to transcribing the audible mix under a synthetic
		// "merged" speaker so the bundle still ships usable content. Never run
		// merged fallback when every source track was D56-silent, and when some
		// tracks were D56-excluded build fallback PCM exclusively from
		// audibleStreams so excluded tracks never leak back through meeting.webm.
		streams, segments, usedMerged, err = ensureMergedFallbackFrom(ctx, webmPath, mkvPath, streams, audibleStreams, len(silentTracks) > 0, segments, pass, stdout)
		hintsProv = mergedFallbackHints(modelPaths, hintsProv, usedMerged)
		if err != nil {
			return err
		}
	}

	// --- Cross-track speaker attribution ---
	// Measure every word against the per-track energy on the shared timeline and
	// record the result as provenance. This is what makes crosstalk visible: a
	// word the decoder produced on a participant's track while somebody else was
	// decisively louder is a bleed candidate, not that participant speaking.
	// Annotate-only by default; see attribution.go for why dropping is opt-in.
	// The envelopes depend only on the audio, not on the STT model, so one
	// cache serves the primary transcript and every additional model: each
	// track is decoded for attribution once per build, not once per pass.
	envCache := &speakerEnvelopeCache{}
	attrProv := &AttributionProvenance{Mode: attributionModeForConfig(cfg)}
	if cfg.SkipAttribution {
		// Even a disabled stage leaves a trace: otherwise a build that never
		// measured anything is indistinguishable from one that ran clean.
		attrProv.Reason = "disabled by configuration (CASSINI_ATTRIBUTION_DISABLED)"
	} else {
		segments = applyAttributionReported(mkvPath, streams, segments, modelPaths.SampleRate, cfg, envCache, stdout, attrProv)
	}

	var transcriptLanguage string
	var recordingDetails *portable.RecordingDetails
	if cohereProfile != "" {
		// Label emitted words before display formatting (D47 quote
		// normalization alters punctuation tokens).
		transcriptLanguage = labelSegmentsLanguage(segments)
		segments = NormalizeSegmentQuotes(segments)
	}
	if cohereProfile != "" || len(silentTracks) > 0 {
		recordingDetails = &portable.RecordingDetails{
			WritingDown: &portable.WritingDownDetails{
				RecognitionProfile: cohereProfile,
				TranscriptStyle:    style,
				SilentTracks:       silentTracks,
			},
		}
	}

	if err := writeTranscriptWithHashAndLanguage(filepath.Join(outputDir, "transcript.words.v1.json"), "transcript.words.v1", streams, segments, audioDurationMS, sha256hex, transcriptLanguage); err != nil {
		return fmt.Errorf("write transcript: %w", err)
	}

	additionalTranscripts, err := runAdditionalTranscripts(ctx, mkvPath, outputDir, audibleStreams, audioDurationMS, sha256hex, pass, cfg, envCache, stdout)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The primary transcript is already on disk. An extra model that is
		// not installed, or fails, costs only its own transcript; returning
		// here would send the build to writeUntranscribed and replace the
		// primary with an empty one.
		fmt.Fprintf(stdout, "  additional transcripts incomplete: %v\n", err)
	}

	// --- 8. Captions ---
	// Captions come from the transcript itself. They used to be a by-product of
	// the LLM cleanup step, so a deployment with no LLM configured got none;
	// nothing about a caption file needs a model, so it is written every time.
	if err := WriteCaptionsVTT(filepath.Join(outputDir, "captions.vtt"), streams, segments); err != nil {
		return fmt.Errorf("write captions: %w", err)
	}

	// --- 9. Optional: meeting summary generation ---
	summaryInput := segments
	// The canonical transcript keeps every word; the summary does not. A reader
	// can see and overrule a word marked as probable crosstalk, but a generated
	// summary has no such reader, and a fabricated interjection there becomes a
	// decision somebody supposedly made. This is a no-op unless the meeting's own
	// distribution showed an unambiguous crosstalk population.
	if filtered, removed := WithoutLowConfidenceWords(summaryInput); removed > 0 {
		fmt.Fprintf(stdout, "  excluding %d low-confidence words from the summary input\n", removed)
		summaryInput = filtered
	}
	summaryStatus, summaryTemplate, err := writeSummaryArtifact(outputDir, streams, summaryInput, cfg, stdout)
	if err != nil {
		return err
	}

	// --- 10. Write manifest ---
	manifestPath := filepath.Join(outputDir, "manifest.json")
	srcBasename := filepath.Base(mkvPath)
	if err := WriteManifest(manifestPath, ManifestInput{
		Processing: &portable.Processing{
			Transcription:  portable.TranscriptionStatus{Status: "completed", Model: string(cfg.ModelID), Revision: cfg.ModelRevision, StandIn: cfg.StandIn},
			MeetingSummary: &summaryStatus,
		},
		SrcBasename:      srcBasename,
		RecordedAtUTC:    recordedAtUTC,
		SrcDurationMS:    srcDurationMS,
		DigestDurationMS: audioDurationMS,
		AudioEncode:      &enc,
		Streams:          streams,
		Segments:         segments,
		STTBackend:       backend,
		STTModelID:       cfg.ModelID,
		STTDevice:        cfg.Device,
		STTLanguage:      transcriptLanguage,
		Hints:            hintsProv,
		SummaryModel:     cfg.SummaryLLM.Model,
		HasSummary:       summaryStatus.Status == portable.SummaryCompleted,
		SummaryTemplate:  SummaryTemplateRecordOf(summaryTemplate),
		Additional:       additionalTranscripts,
		Attribution:      attrProv,
		WordTimings:      wordEnds.provenance(),
		NativeFrontend:   frontendGuarantee.provenance(cfg.ModelID),
		Encoder:          encoderProvenance(modelPaths.EncoderFile),
		RecordingDetails: recordingDetails,
	}); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	fmt.Fprintf(stdout, "  done: %d segments, %d words\n", len(segments), CountWords(segments))
	return nil
}

// AdditionalTranscript describes one extra transcript file emitted by a
// secondary STT model. The producer turns these into manifest.files.transcripts
// entries so the portable-meeting packer can place them in separate
// CASSINI_TX_<ID>_PAYLOAD_* tag sets.
type AdditionalTranscript struct {
	TranscriptStyle string
	ID              string  // sanitised model id, suitable for tag namespace (a-z 0-9 -, max 32 chars)
	Path            string  // relative to outputDir, e.g. transcript-parakeet-tdt-06b-v2-int8.words.v1.json
	ModelID         ModelID // raw STT model id, kept for provenance
	Backend         string  // resolved STT backend id that produced this transcript
	Language        string  // offline text language label for Cohere passes, "" otherwise
	// NativeFrontend is this model's own nativeFrontend record (see
	// nativeFrontendGuarantee), "" when it does not use the boundary policy.
	NativeFrontend string
}

// ensureMergedFallback transcribes the already-mixed meeting.webm under a
// synthetic "merged" speaker when the per-participant pass is too thin.
// Talk-recorder per-participant tracks can be sparse (DTX, comfort-noise
// frames between speaking turns) in ways that defeat the VAD even though
// the same audio sums to a clearly-transcribable mix; rather than ship an
// empty or nearly empty transcript in that case, fall back to the mix. Returns the
// (possibly extended) streams + segments. Does nothing when the
// per-participant pass meets the minimum word threshold.
// minWordsBeforeMergedFallback is the per-participant word threshold below
// which we re-run transcription over the merged mix. The strict ==0 gate
// was observed to skip fallback when a single stray word survived through
// an otherwise-failing pass (CI matrix run #5: 1 word total, fallback
// skipped, e2e word-run gate failed). 10 is conservative: well under the
// passing-run baseline of ~12-14 verbatim words, well over the noise.
const minWordsBeforeMergedFallback = 10

// The merged pass has no participant attribution, so it must recover more
// than a token or two before replacing words that still identify a speaker.
// Require at least two additional words and at least a 20% coverage gain. The
// zero-word failure mode remains special: any non-empty mix is an improvement.
const (
	mergedFallbackMinExtraWords          = 2
	mergedFallbackMinRelativeGainPercent = 20
)

// shouldFireMergedFallback decides whether the merged-mix fallback pass
// is worth running. Extracted so the trigger threshold has a dedicated
// regression test without needing a sherpa-onnx model + audio fixture.
func shouldFireMergedFallback(segments []Segment) bool {
	return CountWords(segments) < minWordsBeforeMergedFallback
}

// passConfig is everything one transcription pass needs to build a recognizer.
// These six values were threaded through five functions individually; grouping
// them keeps a new decoder setting from having to be added in five places, and
// makes it impossible to build a recognizer for a pass while forgetting the
// hints or the word-end guarantee that belong to it.
type passConfig struct {
	ModelPaths       ModelPaths
	VADPath          string
	Backend          string
	Device           string
	NumThreads       int
	automaticThreads bool
	// Decoder selects the search and any hotword biasing for this pass.
	Decoder *DecoderConfig
	// SpeakerDecoders overrides Decoder for participant streams whose own
	// label was removed. Mixed fallback has no speaker to exclude and selects
	// its decoder separately through mergedFallbackDecoder.
	SpeakerDecoders   map[int]*DecoderConfig
	Guarantee         *wordEndGuarantee
	FrontendGuarantee *nativeFrontendGuarantee
}

// withThreads returns a copy running on a different thread budget, for the
// parallel path where each worker gets a share.
func (p passConfig) withThreads(n int) passConfig {
	p.NumThreads = n
	return p
}

// The operator passes its CPU allowance after reserving capacity for Talk.
// A standalone user can still explicitly choose a specific thread count.
func (cfg BuildConfig) threadBudget() (int, bool) {
	if cfg.NumThreads < 1 {
		return DefaultNumThreadsForDevice(cfg.Device), true
	}
	return cfg.NumThreads, cfg.managedThreads
}

func (p passConfig) recognizerThreads() int {
	return p.recognizerThreadsFor(runtime.GOARCH)
}

// Limit the threads sharing one Nano decoder after dividing the job budget
// across streams. Its small matrix operations wait at a barrier between
// tokens. Extra workers can spend more time waiting than doing arithmetic.
// Keep the full budget for independent speakers and honor explicit tuning.
// The thread sweep covered x86-64. Leave other processors unchanged.
func (p passConfig) recognizerThreadsFor(arch string) int {
	if arch == "amd64" && p.automaticThreads && p.Backend == CohereBackend && p.Device == "cpu" {
		return min(p.NumThreads, 4)
	}
	return p.NumThreads
}

func (p passConfig) newRecognizer() (SpeechRecognizer, error) {
	return newRecognizerForPass(p.Backend, p.ModelPaths, p.VADPath, p.Device, p.recognizerThreads(), p.Decoder, p.Guarantee, p.FrontendGuarantee)
}

func (p passConfig) decoderForStream(stream AudioStream) *DecoderConfig {
	if decoder, ok := p.SpeakerDecoders[stream.Index]; ok {
		return decoder
	}
	return p.Decoder
}

func (p passConfig) withDecoder(decoder *DecoderConfig) passConfig {
	p.Decoder = decoder
	return p
}

func sameDecoderConfig(a, b *DecoderConfig) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// recognizerForDecoder creates the context graph together with the recognizer.
// sherpa-onnx's transducer implementations build that graph in their
// constructors; its public SetConfig only updates a base-class copy and cannot
// replace the graph used by an existing recognizer. Reconstruct whenever the
// decoder changes so the participant-specific hotword file is the one that is
// actually decoded.
func recognizerForDecoder(rec SpeechRecognizer, current, desired *DecoderConfig, pass passConfig) (SpeechRecognizer, *DecoderConfig, error) {
	if rec != nil && sameDecoderConfig(current, desired) {
		return rec, current, nil
	}
	if rec != nil {
		rec.Close()
	}
	next, err := pass.withDecoder(desired).newRecognizer()
	if err != nil {
		return nil, nil, err
	}
	return next, desired, nil
}

func ensureMergedFallback(ctx context.Context, webmPath string, streams []AudioStream, segments []Segment, pass passConfig, stdout io.Writer) ([]AudioStream, []Segment, bool, error) {
	return ensureMergedFallbackFrom(ctx, webmPath, "", streams, streams, false, segments, pass, stdout)
}

func mixAudibleStreamsFloats(mkvPath string, audibleStreams []AudioStream) ([]float32, error) {
	var mix []float32
	for _, s := range audibleStreams {
		var err error
		mix, err = AddSpeakerFloats(mkvPath, s, mix)
		if err != nil {
			return nil, err
		}
	}
	if len(audibleStreams) > 1 {
		for i, v := range mix {
			if v > 1.0 {
				mix[i] = 1.0
			} else if v < -1.0 {
				mix[i] = -1.0
			}
		}
	}
	return mix, nil
}

func ensureMergedFallbackFrom(ctx context.Context, webmPath, mkvPath string, streams, audibleStreams []AudioStream, excludeSilent bool, segments []Segment, pass passConfig, stdout io.Writer) ([]AudioStream, []Segment, bool, error) {
	if !shouldFireMergedFallback(segments) {
		return streams, segments, false, nil
	}
	fmt.Fprintf(stdout, "  per-participant transcription thin (%d words); transcribing mixed track as fallback...\n", CountWords(segments))

	mergedStream := AudioStream{
		Index:        -1,
		SpeakerID:    "merged",
		SpeakerLabel: "Everyone",
		Channels:     1,
		StartTimeMS:  0,
	}

	rec, err := pass.withDecoder(mergedFallbackDecoder(pass.ModelPaths, pass.Decoder)).newRecognizer()
	if err != nil {
		return streams, segments, false, fmt.Errorf("create recognizer for merged fallback: %w", err)
	}
	defer rec.Close()

	select {
	case <-ctx.Done():
		return streams, segments, false, ctx.Err()
	default:
	}

	var samples []float32
	if excludeSilent && mkvPath != "" {
		samples, err = mixAudibleStreamsFloats(mkvPath, audibleStreams)
		if err != nil {
			return streams, segments, false, fmt.Errorf("extract audible fallback audio: %w", err)
		}
	} else {
		samples, err = ExtractMixedFloats(webmPath)
		if err != nil {
			return streams, segments, false, fmt.Errorf("extract mixed audio: %w", err)
		}
	}
	// useVAD=false: the merged mix is dense by construction (the rotator
	// keeps the mix continuously audible). Silero with default threshold
	// rejects this audio ~17-33% of runs in CI; the entire purpose of the
	// fallback is to recover when VAD-gated transcription fails, so it
	// must not itself depend on VAD. Transcribe(useVAD=false) decodes this
	// ~75s mix in short overlapping windows (see transcribeNonVADChunked) so
	// no single low-confidence int8 span can zero the whole transcript.
	words, err := rec.Transcribe(samples, pass.ModelPaths.SampleRate, false /*useVAD*/)
	if err != nil {
		return streams, segments, false, fmt.Errorf("transcribe merged fallback: %w", err)
	}
	fmt.Fprintf(stdout, "    merged: %d words\n", len(words))
	if len(words) == 0 {
		return streams, segments, false, nil
	}

	mergedSegs := AssembleSegments(mergedStream.SpeakerID, words, 0, 0)
	chosenSegments, useMerged := chooseMergedFallback(segments, mergedSegs)
	if !useMerged {
		fmt.Fprintf(stdout, "    merged fallback did not clear attribution-preserving margin (need at least %d words vs %d attributed); keeping participant pass\n",
			minimumMergedFallbackWords(CountWords(segments)), CountWords(segments))
		return streams, chosenSegments, false, nil
	}

	// The mixed pass covers the same meeting timeline as the participant pass.
	// Treat these as alternative hypotheses, never additive sources: appending
	// both duplicated every word that survived the thin participant pass. Only
	// a mixed hypothesis that clears the attribution-preserving margin reaches
	// the transcript.
	extendedStreams := append(append([]AudioStream(nil), streams...), mergedStream)
	return extendedStreams, chosenSegments, true, nil
}

// chooseMergedFallback keeps the two transcription hypotheses mutually
// exclusive. Attribution is more valuable than a marginal coverage increase,
// so the synthetic mixed pass replaces the participant pass only when it clears
// the documented absolute and relative recovery margin above.
func chooseMergedFallback(participantSegments, mergedSegments []Segment) ([]Segment, bool) {
	if CountWords(mergedSegments) < minimumMergedFallbackWords(CountWords(participantSegments)) {
		return participantSegments, false
	}
	return MergeAndSortSegments([][]Segment{mergedSegments}), true
}

func minimumMergedFallbackWords(participantWords int) int {
	if participantWords == 0 {
		return 1
	}
	relativeGain := (participantWords*mergedFallbackMinRelativeGainPercent + 99) / 100
	if relativeGain < mergedFallbackMinExtraWords {
		relativeGain = mergedFallbackMinExtraWords
	}
	return participantWords + relativeGain
}

// transcribePass runs one full transcription pass over every speaker stream
// using the given recognizer config. Returns merged + sorted segments.
func transcribePass(ctx context.Context, mkvPath string, streams []AudioStream, pass passConfig, stdout io.Writer) ([]Segment, error) {
	conc := resolveStreamConcurrency(len(streams), pass.NumThreads, pass.Device)
	if conc <= 1 {
		return transcribeStreamsSequential(ctx, mkvPath, streams, pass, stdout)
	}
	return transcribeStreamsParallel(ctx, mkvPath, streams, pass, conc, stdout)
}

// transcribeStreamsSequential transcribes each speaker stream one at a time.
// Participant-specific context graphs are constructor state in sherpa-onnx, so
// the recognizer is reconstructed when the desired decoder changes.
func transcribeStreamsSequential(ctx context.Context, mkvPath string, streams []AudioStream, pass passConfig, stdout io.Writer) ([]Segment, error) {
	fmt.Fprintf(stdout, "  loading recognizer (device=%s, threads=%d)...\n", pass.Device, pass.recognizerThreads())
	var rec SpeechRecognizer
	var currentDecoder *DecoderConfig
	defer func() {
		if rec != nil {
			rec.Close()
		}
	}()

	perSpeakerSegs := make([][]Segment, len(streams))
	for i, stream := range streams {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		var err error
		rec, currentDecoder, err = recognizerForDecoder(rec, currentDecoder, pass.decoderForStream(stream), pass)
		if err != nil {
			return nil, fmt.Errorf("create recognizer for %s: %w", stream.SpeakerLabel, err)
		}
		fmt.Fprintf(stdout, "  transcribing %s (stream index %d)...\n", stream.SpeakerLabel, stream.Index)
		samples, err := ExtractSpeakerFloats(mkvPath, stream)
		if err != nil {
			return nil, fmt.Errorf("extract audio for %s: %w", stream.SpeakerLabel, err)
		}
		words, err := rec.Transcribe(samples, pass.ModelPaths.SampleRate, true /*useVAD*/)
		if err != nil {
			return nil, fmt.Errorf("transcribe %s: %w", stream.SpeakerLabel, err)
		}
		fmt.Fprintf(stdout, "    %s: %d words\n", stream.SpeakerLabel, len(words))
		perSpeakerSegs[i] = AssembleSegments(stream.SpeakerID, words, 0, 0)
	}
	return MergeAndSortSegments(perSpeakerSegs), nil
}

// transcribeStreamsParallel transcribes speaker streams concurrently across
// `conc` workers, each owning its OWN recognizer (no shared sherpa state, so no
// thread-safety question) with an even share of the intra-op thread budget.
// Concurrency is already bounded by core count and free RAM (see
// resolveStreamConcurrency), so this never oversubscribes or OOMs the host.
// Per-speaker results are written by index, so the merged output is independent
// of completion order. The first error cancels the rest.
func transcribeStreamsParallel(ctx context.Context, mkvPath string, streams []AudioStream, pass passConfig, conc int, stdout io.Writer) ([]Segment, error) {
	threadsPer := pass.NumThreads / conc
	if threadsPer < 1 {
		threadsPer = 1
	}
	workerPass := pass.withThreads(threadsPer)
	fmt.Fprintf(stdout, "  transcribing %d streams, concurrency=%d (%d threads each, device=%s)...\n", len(streams), conc, workerPass.recognizerThreads(), pass.Device)

	perSpeakerSegs := make([][]Segment, len(streams))
	type streamJob struct {
		idx    int
		stream AudioStream
	}
	jobs := make(chan streamJob)

	gctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	fail := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
		cancel()
	}
	logLine := func(format string, a ...any) {
		mu.Lock()
		fmt.Fprintf(stdout, format, a...)
		mu.Unlock()
	}

	worker := func() {
		defer wg.Done()
		var rec SpeechRecognizer
		var currentDecoder *DecoderConfig
		defer func() {
			if rec != nil {
				rec.Close()
			}
		}()
		for j := range jobs {
			if gctx.Err() != nil {
				return
			}
			var err error
			rec, currentDecoder, err = recognizerForDecoder(rec, currentDecoder, pass.decoderForStream(j.stream), workerPass)
			if err != nil {
				fail(fmt.Errorf("create recognizer for %s: %w", j.stream.SpeakerLabel, err))
				return
			}
			logLine("  transcribing %s (stream index %d)...\n", j.stream.SpeakerLabel, j.stream.Index)
			samples, err := ExtractSpeakerFloats(mkvPath, j.stream)
			if err != nil {
				fail(fmt.Errorf("extract audio for %s: %w", j.stream.SpeakerLabel, err))
				return
			}
			words, err := rec.Transcribe(samples, pass.ModelPaths.SampleRate, true /*useVAD*/)
			if err != nil {
				fail(fmt.Errorf("transcribe %s: %w", j.stream.SpeakerLabel, err))
				return
			}
			logLine("    %s: %d words\n", j.stream.SpeakerLabel, len(words))
			perSpeakerSegs[j.idx] = AssembleSegments(j.stream.SpeakerID, words, 0, 0)
		}
	}

	wg.Add(conc)
	for i := 0; i < conc; i++ {
		go worker()
	}

feed:
	for i, s := range streams {
		select {
		case <-gctx.Done():
			break feed
		case jobs <- streamJob{idx: i, stream: s}:
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	return MergeAndSortSegments(perSpeakerSegs), nil
}

// runAdditionalTranscripts re-transcribes the same audio with each model in
// cfg.AdditionalModels and writes a sibling transcript file per model.
// primary is the primary pass's configuration: each additional model reuses its
// backend, device, thread budget and word-end guarantee, and swaps in its own
// model paths. envCache carries the per-track attribution envelopes so extra
// models reuse the primary pass's decode instead of re-running ffmpeg over
// every track.
//
// The decoder is deliberately NOT inherited. The hotwords file is encoded with
// the primary model's BPE vocabulary, and handing it to a different model would
// either be rejected or, worse, silently encode the terms wrongly; a different
// model may also not support beam search at all. Each additional model resolves
// its own. On error it still returns the transcripts it has already written.
func runAdditionalTranscripts(ctx context.Context, mkvPath, outputDir string, streams []AudioStream, audioDurationMS int64, sha256hex string, primary passConfig, cfg BuildConfig, envCache *speakerEnvelopeCache, stdout io.Writer) ([]AdditionalTranscript, error) {
	if len(cfg.AdditionalModels) == 0 {
		return nil, nil
	}
	out := make([]AdditionalTranscript, 0, len(cfg.AdditionalModels))
	seen := map[string]bool{sanitizeTranscriptID(string(cfg.ModelID)): true}
	for _, modelID := range cfg.AdditionalModels {
		if modelID == "" || modelID == cfg.ModelID {
			continue
		}
		id := sanitizeTranscriptID(string(modelID))
		if seen[id] {
			continue
		}
		seen[id] = true

		fmt.Fprintf(stdout, "  ensuring additional model %s is cached...\n", modelID)
		modelPaths, err := ensureModelFn(cfg.CacheDir, modelID, "", stdout)
		if err != nil {
			return out, fmt.Errorf("ensure additional model %s: %w", modelID, err)
		}
		vadPath, err := ensureVADFn(cfg.CacheDir, modelID, "", stdout)
		if err != nil {
			return out, fmt.Errorf("ensure VAD for additional model %s: %w", modelID, err)
		}
		extraBackend, err := LookupRecognizerBackend(ResolveRecognizerBackendForModel(cfg.Backend, modelID))
		if err != nil {
			return out, fmt.Errorf("resolve backend for additional model %s: %w", modelID, err)
		}
		var extraCohereProfile, extraStyle string
		if IsCohereModel(modelID) && extraBackend == CohereBackend {
			extraStyle = cohereStyle(cfg.TranscriptStyle)
			extraCohereProfile, err = NormalizeCohereProfile(cfg.RecognitionProfile)
			if err != nil {
				return out, fmt.Errorf("resolve Cohere profile for additional model %s: %w", modelID, err)
			}
		}
		extra := primary
		extra.Backend = extraBackend
		extra.ModelPaths = modelPaths
		// The frontend is this model's own record: sharing the primary's
		// would let a model without the boundary policy clear the primary
		// transcript's nativeFrontend.
		extra.FrontendGuarantee = &nativeFrontendGuarantee{}
		extra.VADPath = vadPath
		vocabulary := vocabularyForBuild(cfg.Vocabulary, streams)
		extra.Decoder, _, err = resolveDecoderVocabulary(outputDir, vocabulary, modelPaths)
		if err != nil {
			return out, err
		}
		if extraCohereProfile != "" {
			if extra.Decoder == nil {
				extra.Decoder = &DecoderConfig{}
			}
			extra.Decoder.RecognitionProfile = extraCohereProfile
			extra.Decoder.TranscriptStyle = extraStyle
		}
		extra.SpeakerDecoders, err = speakerDecoders(outputDir, vocabulary, streams, extra.Decoder)
		if err != nil {
			return out, err
		}
		if extraCohereProfile != "" {
			for _, sd := range extra.SpeakerDecoders {
				if sd != nil {
					sd.RecognitionProfile = extraCohereProfile
					sd.TranscriptStyle = extraStyle
				}
			}
		}
		segs, err := transcribePass(ctx, mkvPath, streams, extra, stdout)
		if err != nil {
			return out, fmt.Errorf("additional transcribe %s: %w", modelID, err)
		}
		// Every transcript this build emits carries the same attribution
		// contract, or switching models would silently change whether a word
		// has provenance.
		if !cfg.SkipAttribution {
			segs = applyAttributionCached(mkvPath, streams, segs, modelPaths.SampleRate, cfg, envCache, stdout)
		}
		var extraLanguage string
		if extraCohereProfile != "" {
			extraLanguage = labelSegmentsLanguage(segs)
			segs = NormalizeSegmentQuotes(segs)
		}
		path := fmt.Sprintf("transcript-%s.words.v1.json", id)
		if err := writeTranscriptWithHashAndLanguage(filepath.Join(outputDir, path), "transcript.words.v1", streams, segs, audioDurationMS, sha256hex, extraLanguage); err != nil {
			return out, fmt.Errorf("write additional transcript %s: %w", id, err)
		}
		out = append(out, AdditionalTranscript{
			ID:              id,
			Path:            path,
			ModelID:         modelID,
			Backend:         extraBackend,
			Language:        extraLanguage,
			TranscriptStyle: extraStyle,
			NativeFrontend:  extra.FrontendGuarantee.provenance(modelID),
		})
	}
	return out, nil
}

// sanitizeTranscriptID maps a model id to the published transcript-id regex
// ^[a-z0-9][a-z0-9-]{0,31}$. Dots and other unsupported runes become hyphens
// and the result is truncated to 32 runes.
func sanitizeTranscriptID(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "-")
	}
	return out
}

// sharedLLMConfig resolves the deploy-wide endpoint every LLM step starts from:
// the shared trio and the shared request bounds, as a host that runs the
// recorder by hand configures them. A step then layers its own endpoint over it
// with applyStepEndpoint.
func sharedLLMConfig() LLMConfig {
	cfg := DefaultLLMConfig()
	cfg.APIKey = os.Getenv("OPENROUTER_API_KEY")
	cfg.BaseURL = os.Getenv("OPENROUTER_BASE_URL")
	if cfg.BaseURL == "" {
		cfg.BaseURL = os.Getenv("LLM_BASE_URL")
	}
	if cfg.BaseURL == "" && cfg.APIKey != "" {
		cfg.BaseURL = "https://openrouter.ai/api/v1"
	}
	if model := os.Getenv("LLM_MODEL"); model != "" {
		cfg.Model = model
	}
	if sec := envInt("CASSINI_LLM_TIMEOUT_SEC"); sec > 0 {
		cfg.TimeoutSec = sec
	}
	if n := envInt("CASSINI_LLM_MAX_TOKENS"); n > 0 {
		cfg.MaxTokens = n
	}
	return cfg
}

// DefaultInsightLLMConfig resolves the endpoint an ad-hoc insight run uses:
// the shared endpoint, then the summary step's, then the insight step's. The
// summary layer is the fallback that matters — a deployment which only ever
// configured a summary endpoint must not lose the ability to ask a question of
// its meetings — and INSIGHT_* on top is how an insight gets a larger model
// than the one that writes each meeting's summary (D-719).
//
// CASSINI_SUMMARY_DISABLED is deliberately not read here. It says "publish
// meetings without a summary", not "refuse a document someone asked for by
// name"; turning insights off is removing the endpoint.
func DefaultInsightLLMConfig() LLMConfig {
	cfg := sharedLLMConfig()
	applyStepEndpoint(&cfg, "SUMMARY")
	applyStepEndpoint(&cfg, "INSIGHT")
	return cfg
}

// The operator sets these for one build, when it admits a retired model to
// transcribe in place of its replacement: the replacement, and why it is not
// ready (a portable.StandInReason* value and a description). They are not
// configuration.
const (
	envSTTStandInFor    = "CASSINI_STT_STAND_IN_FOR"
	envSTTStandInReason = "CASSINI_STT_STAND_IN_REASON"
	envSTTStandInDetail = "CASSINI_STT_STAND_IN_DETAIL"
)

// DefaultBuildConfig returns a BuildConfig populated from standard environment
// variables. The caller should override Device and CacheDir as needed.
func DefaultBuildConfig() BuildConfig {
	// Summarisation is the only remaining LLM step in the pipeline.
	summaryLLM := sharedLLMConfig()
	applyStepEndpoint(&summaryLLM, "SUMMARY")
	summaryLLM.Disabled = envBool("CASSINI_SUMMARY_DISABLED")

	// Leave an unset model empty: BuildMeetingArtifact derives it from the
	// quality tier and the resolved device (GPU -> fp32, CPU -> int8). An
	// explicit CASSINI_STT_MODEL still wins.
	// A retired id (Parakeet v3) resolves to the model that replaced it,
	// unless the operator asks for it to stand in for that model, which is
	// not ready yet (CASSINI_STT_STAND_IN_FOR, set for one build only).
	primary, revision, replaced := ModelID(""), os.Getenv("CASSINI_STT_REVISION"), ModelID("")
	var standIn *portable.TranscriptionStandIn
	var standInIgnored ModelID
	if explicit := strings.TrimSpace(os.Getenv("CASSINI_STT_MODEL")); explicit != "" {
		standInFor := ModelID(strings.TrimSpace(os.Getenv(envSTTStandInFor)))
		if standInFor != "" && StandInFor(ModelID(explicit), standInFor) {
			primary = ModelID(explicit)
			standIn = &portable.TranscriptionStandIn{
				For:    string(standInFor),
				Reason: strings.TrimSpace(os.Getenv(envSTTStandInReason)),
				Detail: strings.TrimSpace(os.Getenv(envSTTStandInDetail)),
			}
		} else {
			resolved := ResolveModel(explicit, revision, "", "")
			primary, revision, replaced = resolved.ID, resolved.Revision, resolved.Replaces
			standInIgnored = standInFor
		}
	}

	var additional []ModelID
	if raw := strings.TrimSpace(os.Getenv("CASSINI_STT_ADDITIONAL_MODELS")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, _ := ReplacementModelID(ModelID(part))
			additional = append(additional, id)
		}
	}

	mode := strings.ToLower(strings.TrimSpace(os.Getenv("CASSINI_TRANSCRIPTION")))
	if mode != "on" {
		mode = "off"
	}
	return BuildConfig{
		TranscriptionMode:   mode,
		TranscriptionReason: os.Getenv("CASSINI_TRANSCRIPTION_REASON"),
		ModelRevision:       revision,
		Device:              defaultDevice(),
		ModelID:             primary,
		ReplacedModelID:     replaced,
		StandIn:             standIn,
		StandInIgnored:      standInIgnored,
		AdditionalModels:    additional,
		SummaryLLM:          summaryLLM,
		NumThreads:          envInt("CASSINI_STT_NUM_THREADS"),
		managedThreads:      envBool("CASSINI_STT_THREADS_MANAGED"),
		Quality:             NormalizeQuality(os.Getenv("CASSINI_STT_QUALITY")),
		Backend:             strings.TrimSpace(strings.ToLower(os.Getenv("CASSINI_STT_BACKEND"))),
		SkipAttribution:     envBool("CASSINI_ATTRIBUTION_DISABLED"),
		DropCrosstalk:       envBool("CASSINI_ATTRIBUTION_DROP"),
		Vocabulary:          ParseVocabulary(os.Getenv("CASSINI_TRANSCRIPTION_TERMS")),
		TranscriptStyle:     cohereStyle(os.Getenv("CASSINI_TRANSCRIPT_STYLE")),
		RecognitionProfile:  strings.TrimSpace(os.Getenv("CASSINI_COHERE_FINAL_PROFILE")),
	}
}

// applyStepEndpoint layers a step's own endpoint over the shared LLM config:
// {STEP}_BASE_URL, {STEP}_API_KEY, {STEP}_MODEL and the request bounds
// {STEP}_TIMEOUT_SEC / {STEP}_MAX_TOKENS. An endpoint override brings its own
// key — the shared key is never sent to a different host — while a model or a
// bound alone keeps the shared endpoint. The operator emits these from its
// persisted settings.
//
// The bounds are per step because two steps can sit on two endpoints, and they
// describe the host: a CPU-bound local model needs a far longer leash than a
// hosted API, so the shared CASSINI_LLM_TIMEOUT_SEC cannot speak for both
// (D-719).
func applyStepEndpoint(cfg *LLMConfig, step string) {
	if base := strings.TrimSpace(os.Getenv(step + "_BASE_URL")); base != "" {
		cfg.BaseURL = base
		cfg.APIKey = os.Getenv(step + "_API_KEY")
	}
	if model := strings.TrimSpace(os.Getenv(step + "_MODEL")); model != "" {
		cfg.Model = model
	}
	if sec := envInt(step + "_TIMEOUT_SEC"); sec > 0 {
		cfg.TimeoutSec = sec
	}
	if n := envInt(step + "_MAX_TOKENS"); n > 0 {
		cfg.MaxTokens = n
	}
}

// envInt parses a positive integer env var, returning 0 when unset or invalid.
func envInt(key string) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// defaultDevice returns the device requested via CASSINI_STT_DEVICE
// (cpu / cuda / auto), or "auto" when unset so the device is auto-detected
// (GPU when present) in BuildMeetingArtifact.
func defaultDevice() string {
	if v := strings.TrimSpace(os.Getenv("CASSINI_STT_DEVICE")); v != "" {
		return v
	}
	return "auto"
}

// writeSummaryArtifact runs the summary step and says what it did, so the
// manifest can tell a summary that was switched off from one that failed: both
// leave no summary.md behind. A failed model call is still not a build error.
func writeSummaryArtifact(outputDir string, streams []AudioStream, segments []Segment, cfg BuildConfig, stdout io.Writer) (portable.SummaryStatus, insight.WorkflowRef, error) {
	switch {
	case cfg.SummaryLLM.Disabled:
		return portable.SummaryStatus{Status: portable.SummarySkipped, Reason: portable.SummaryReasonDisabled}, insight.WorkflowRef{}, nil
	case !cfg.SummaryLLM.IsConfigured():
		return portable.SummaryStatus{Status: portable.SummarySkipped, Reason: portable.SummaryReasonNotConfigured}, insight.WorkflowRef{}, nil
	case len(segments) == 0:
		return portable.SummaryStatus{Status: portable.SummarySkipped, Reason: portable.SummaryReasonNoTranscript}, insight.WorkflowRef{}, nil
	}

	fmt.Fprintln(stdout, "  generating meeting summary...")
	// A configured template that cannot run is not a reason to go without a
	// summary: the built-in writes it, this log says why, and the step's
	// reason tells the Operator it happened.
	workflow, fallback := resolveSummaryWorkflow()
	if fallback != "" {
		fmt.Fprintf(stdout, "  warn: %s\n", fallback)
	}
	started := time.Now()
	body, err := buildMeetingSummaryFn(cfg.SummaryLLM, workflow, streams, segments)
	finished := time.Now()
	if err != nil {
		fmt.Fprintf(stdout, "  warn: summary generation failed: %v — skipping summary\n", err)
		return portable.SummaryStatus{Status: portable.SummaryFailed, Reason: portable.SummaryReasonLLMFailed}.Timed(started, finished), insight.WorkflowRef{}, nil
	}

	summaryPath := filepath.Join(outputDir, "summary.md")
	if err := os.WriteFile(summaryPath, []byte(body), 0o644); err != nil {
		return portable.SummaryStatus{}, insight.WorkflowRef{}, fmt.Errorf("write summary: %w", err)
	}
	status := portable.SummaryStatus{Status: portable.SummaryCompleted, Model: cfg.SummaryLLM.Model}.Timed(started, finished)
	if fallback != "" {
		status.Reason = portable.SummaryReasonTemplateFallback
	}
	return status, workflow.Ref(), nil
}

// imageDefaultCacheRoot is the CASSINI_CACHE_ROOT the operator images bake.
// It names a directory in the image layer, not on the AppAPI volume.
const imageDefaultCacheRoot = "/var/lib/zirmeto-operator/models"

// DefaultCacheDir is the model root a CLI command uses when it is given none.
// Under an AppAPI deploy (APP_PERSISTENT_STORAGE set) with CASSINI_CACHE_ROOT
// unset or still at the image default, it is the operator's own root on the
// volume, so a `docker exec … zirmeto-nc models …` reads and writes what the
// operator uses. Otherwise CASSINI_CACHE_ROOT, then ~/.cache/zirmeto. The
// operator always hands its children an explicit root.
func DefaultCacheDir() string {
	env := strings.TrimSpace(os.Getenv("CASSINI_CACHE_ROOT"))
	if persist := strings.TrimSpace(os.Getenv("APP_PERSISTENT_STORAGE")); persist != "" && (env == "" || env == imageDefaultCacheRoot) {
		return filepath.Join(persist, "operator", "models")
	}
	if env != "" {
		return env
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "zirmeto")
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return filepath.Join(u.HomeDir, ".cache", "zirmeto")
	}
	return filepath.Join(".", ".cache", "zirmeto")
}

func envBool(name string) bool {
	switch strings.TrimSpace(strings.ToLower(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// labelSegmentsLanguage computes the offline fastText language label over
// emitted segments grouped per speaker track.
func labelSegmentsLanguage(segments []Segment) string {
	evidence := NewCohereLanguageEvidence()
	trackIndex := make(map[string]int)
	for _, seg := range segments {
		idx, ok := trackIndex[seg.SpeakerID]
		if !ok {
			idx = len(trackIndex)
			trackIndex[seg.SpeakerID] = idx
		}
		evidence.Add(idx, seg.Words)
	}
	return evidence.Finish()
}

// writeTranscriptWithHash writes a transcript JSON file, embedding the audio
// SHA-256 and the caller-specified transcript version.
func writeTranscriptWithHash(path string, version string, streams []AudioStream, segments []Segment, audioDurationMS int64, sha256hex string) error {
	return writeTranscriptWithHashAndLanguage(path, version, streams, segments, audioDurationMS, sha256hex, "")
}

func writeTranscriptWithHashAndLanguage(path string, version string, streams []AudioStream, segments []Segment, audioDurationMS int64, sha256hex, language string) error {
	if err := ValidateSegments(segments); err != nil {
		return err
	}

	switch version {
	case transcriptWordsVersion:
		return writeJSON(path, buildTranscriptFileWithLanguage(streams, segments, audioDurationMS, sha256hex, language))
	default:
		return fmt.Errorf("unsupported transcript version %q", version)
	}
}

// speakerEnvelopeCache memoises the per-track attribution envelopes for one
// build. Envelopes depend only on the audio and the analysis sample rate,
// never on the STT model, so the primary transcript and every additional
// model share one ffmpeg decode per track instead of re-decoding the whole
// meeting once per transcription pass.
type speakerEnvelopeCache struct {
	mu           sync.Mutex
	bySampleRate map[int][]*SpeakerEnvelope
}

// envelopes returns the cached envelopes for sampleRate, building them on the
// first call. A nil receiver builds directly, uncached.
func (c *speakerEnvelopeCache) envelopes(mkvPath string, streams []AudioStream, sampleRate int, progress io.Writer) ([]*SpeakerEnvelope, error) {
	if c == nil {
		return buildSpeakerEnvelopesFn(mkvPath, streams, sampleRate, progress)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if envs, ok := c.bySampleRate[sampleRate]; ok {
		return envs, nil
	}
	envs, err := buildSpeakerEnvelopesFn(mkvPath, streams, sampleRate, progress)
	if err != nil {
		return nil, err
	}
	if c.bySampleRate == nil {
		c.bySampleRate = make(map[int][]*SpeakerEnvelope, 1)
	}
	c.bySampleRate[sampleRate] = envs
	return envs, nil
}

// segmentsBelongToAnyStream reports whether at least one segment is attributed
// to one of the given participant streams.
func segmentsBelongToAnyStream(segments []Segment, streams []AudioStream) bool {
	ids := make(map[string]bool, len(streams))
	for _, s := range streams {
		ids[s.SpeakerID] = true
	}
	for _, seg := range segments {
		if ids[seg.SpeakerID] {
			return true
		}
	}
	return false
}

// applyAttribution annotates words with cross-track attribution evidence.
//
// It is deliberately non-fatal: attribution is provenance, and failing to
// measure it must never cost the operator a transcript that decoded fine. On
// any error the segments are returned untouched and the reason is reported.
func applyAttribution(mkvPath string, streams []AudioStream, segments []Segment, sampleRate int, cfg BuildConfig, stdout io.Writer) []Segment {
	return applyAttributionCached(mkvPath, streams, segments, sampleRate, cfg, nil, stdout)
}

// attributionModeForConfig names how the attribution stage was configured for
// this build: "disabled", "drop", or the default "annotate".
func attributionModeForConfig(cfg BuildConfig) string {
	switch {
	case cfg.SkipAttribution:
		return "disabled"
	case cfg.DropCrosstalk:
		return "drop"
	default:
		return "annotate"
	}
}

// applyAttributionCached is applyAttribution with a per-build envelope cache;
// a nil cache builds the envelopes directly.
func applyAttributionCached(mkvPath string, streams []AudioStream, segments []Segment, sampleRate int, cfg BuildConfig, cache *speakerEnvelopeCache, stdout io.Writer) []Segment {
	return applyAttributionReported(mkvPath, streams, segments, sampleRate, cfg, cache, stdout, nil)
}

// applyAttributionReported additionally records what the stage did — or why
// it did nothing — into report, for the manifest's provenance. In drop mode
// the deleted words carry their evidence away with them, so this record is
// the only trace the deletion leaves; without it, rebuilding the same
// recording without CASSINI_ATTRIBUTION_DROP yields a different transcript
// with byte-identical provenance. A nil report skips the bookkeeping.
func applyAttributionReported(mkvPath string, streams []AudioStream, segments []Segment, sampleRate int, cfg BuildConfig, cache *speakerEnvelopeCache, stdout io.Writer, report *AttributionProvenance) []Segment {
	realStreams := make([]AudioStream, 0, len(streams))
	for _, s := range streams {
		// The merged-fallback speaker is a synthetic mix of everyone, so it has
		// no track of its own to compare against and must not become a rival.
		if s.Index < 0 {
			continue
		}
		realStreams = append(realStreams, s)
	}
	if len(realStreams) < 2 {
		// Attribution compares tracks against each other; with one participant
		// there is nothing for a word to be misattributed away from.
		if report != nil {
			report.Reason = "single participant track; no rival track to measure against"
		}
		return segments
	}
	// After the merged fallback replaces the transcript, every word belongs to
	// the synthetic "merged" speaker: no envelope can ever match it, so
	// decoding every participant track would measure nothing at real cost.
	if !segmentsBelongToAnyStream(segments, realStreams) {
		fmt.Fprintln(stdout, "  attribution skipped: no transcript words belong to a participant track; nothing to measure")
		if report != nil {
			report.Reason = "no transcript words belong to a participant track (merged fallback)"
		}
		return segments
	}

	fmt.Fprintln(stdout, "  measuring cross-track speaker attribution...")
	envelopes, err := cache.envelopes(mkvPath, realStreams, sampleRate, nil)
	if err != nil {
		fmt.Fprintf(stdout, "  warn: attribution skipped: %v\n", err)
		if report != nil {
			report.Reason = fmt.Sprintf("failed: %v", err)
		}
		return segments
	}
	annotated, res := AnnotateAttribution(segments, envelopes, cfg.DropCrosstalk)
	if report != nil {
		report.Ran = true
		report.WordsMeasured = res.WordsMeasured
		report.WordsFlagged = res.Flagged
		report.WordsDropped = res.Dropped
		if res.ThresholdFound {
			threshold := res.ThresholdDB
			report.ThresholdDB = &threshold
		}
	}
	switch {
	case res.WordsMeasured == 0:
		fmt.Fprintln(stdout, "    no words could be measured; transcript unchanged")
	case !res.ThresholdFound:
		fmt.Fprintf(stdout, "    %d words measured; no crosstalk population in this meeting\n",
			res.WordsMeasured)
	case cfg.DropCrosstalk:
		fmt.Fprintf(stdout, "    %d words measured; threshold %.1f dB; %d dropped as crosstalk\n",
			res.WordsMeasured, res.ThresholdDB, res.Dropped)
	default:
		fmt.Fprintf(stdout, "    %d words measured; threshold %.1f dB; %d flagged low-confidence\n",
			res.WordsMeasured, res.ThresholdDB, res.Flagged)
	}
	return annotated
}

// Mixed recovery has different acoustics from isolated participant tracks.
// Keep its validated unbiased decoder without mutating participant settings.
func mergedFallbackDecoder(paths ModelPaths, base *DecoderConfig) *DecoderConfig {
	if usesParakeetBoundaryPolicy(paths.ModelID) {
		return &DecoderConfig{Method: decodingGreedySearch}
	}
	return base
}

// mergedFallbackHints is the hints record of a build whose words came from the
// merged-audio fallback, which decodes greedily without hints. A vocabulary
// that was never applied keeps its own reason (hints off by default, or a
// bundle that cannot take them), which names what would change it; only the
// decoder it records changes to the one the fallback ran.
func mergedFallbackHints(paths ModelPaths, original *HintsProvenance, accepted bool) *HintsProvenance {
	if original == nil || !accepted || !usesParakeetBoundaryPolicy(paths.ModelID) {
		return original
	}
	result := *original
	if !original.Applied {
		if result.DecodingMethod != "" {
			result.DecodingMethod = decodingGreedySearch
		}
		return &result
	}
	result.Applied = false
	result.DecodingMethod = decodingGreedySearch
	result.Score = 0
	result.ParticipantScore = 0
	result.OwnNameExcluded = false
	result.Reason = "merged-audio fallback uses unbiased greedy decoding; vocabulary and participant hints are not applied"
	return &result
}
