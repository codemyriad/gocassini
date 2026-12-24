package transcribe

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The operator-configured vocabulary ("Participant and project vocabulary")
// can bias the decoder towards spellings it would otherwise never produce.
//
// Biasing is off by default (D-867): every tier decodes with greedy search and
// no hotwords. Beam search, which hotwords require, dropped whole passages of
// speech on real meetings (D-865), and the name-recognition benefit of the
// hints was never measured, so preserving speech wins over dictionary biasing.
// CASSINI_STT_HINTS_DISABLED is the switch: unset, empty or true keeps biasing
// off; only an explicit false ("0", "false", "no", "off") turns the
// vocabulary and modified_beam_search back on, for research. Search
// spellings (the operator's search aliases) are independent of all this: they
// expand queries, never decoding.
//
// This is contextual biasing, not correction. sherpa-onnx builds a context
// graph from the terms and adds a per-token bonus while the beam search is
// running. It is still a prior: too large a bonus can overwhelm weak acoustic
// evidence and make the decoder repeat a hinted word. That is why automatic
// participant names use a smaller score than terms an operator chose.
//
// Two hard requirements come from sherpa-onnx itself
// (offline-recognizer-transducer-nemo-impl.h):
//
//  1. hotwords are read only under decoding_method=modified_beam_search. With
//     biasing re-enabled, hint-capable participant transducer passes therefore
//     use beam search whether or not a vocabulary is set: one decoder for
//     everyone, rather than a decoder that changes under the operator
//     depending on whether a text box is empty.
//  2. modeling_unit must be "bpe" AND bpe_vocab must name a real file. With
//     bpe_vocab empty the recognizer fails to construct; with modeling_unit
//     left unset the terms are tokenised as whole words, fail to encode, and
//     the biasing is silently a no-op while everything looks healthy. A model
//     bundle without bpe.vocab therefore cannot take hints at all.
//
// A build that cannot meet both records that in provenance rather than
// pretending the vocabulary was applied.
const (
	// maxVocabularyTerms bounds what an operator can configure. The operator
	// enforces the same limit on the way in; this is the recorder's own guard
	// against a hand-edited environment.
	maxVocabularyTerms = 100
	// maxVocabularyTermRunes bounds a single term.
	maxVocabularyTermRunes = 100

	// defaultHotwordsScore is the per-token bonus added along a hotword path.
	// The bonus fights the acoustic score, so it stays modest: a large boost is
	// how contextual biasing starts inventing its own vocabulary.
	defaultHotwordsScore = 2.0

	// automaticParticipantHotwordsScore caps the bonus for participant display
	// names added from the recording metadata. A score of 2 made a one-word
	// name win hundreds of low-confidence token decisions in real meetings.
	// Full-meeting comparisons found that 1 still produced repeated runs while
	// 0.5 retained the spelling nudge without making the name self-sustaining.
	automaticParticipantHotwordsScore = 0.5

	// hotwordsMaxActivePaths is the beam width used when hints are on. Beam
	// search is the price of hotwords, and a wider beam costs decode time for
	// diminishing returns.
	hotwordsMaxActivePaths = 4

	// hotwordsFileName is written into the build's working directory, next to
	// the artifacts, so a failed build leaves the exact file behind for
	// inspection.
	hotwordsFileName = "hotwords.txt"

	// envHintsDisabled is the D-867 switch. Biasing is off unless it is
	// explicitly false; see hintsEnabled.
	envHintsDisabled = "CASSINI_STT_HINTS_DISABLED"
	envHintsScore    = "CASSINI_STT_HINTS_SCORE"
)

// hintsEnabled reports whether decoder biasing, and the beam search it needs,
// is on for this build. It is off by default: only an explicit false value of
// CASSINI_STT_HINTS_DISABLED turns it on. Anything else, including an unset or
// empty variable (the compose file passes one through empty) and a value that
// is not a boolean, keeps greedy decoding.
func hintsEnabled() bool {
	switch strings.TrimSpace(strings.ToLower(os.Getenv(envHintsDisabled))) {
	case "0", "false", "no", "off":
		return true
	default:
		return false
	}
}

// hintsOffReason is the provenance reason of a vocabulary that was not
// applied because biasing is off, naming how it was turned off. It offers the
// research switch only for a model that could apply the vocabulary with it: a
// CTC model cannot beam-search for hotwords, and a bundle without bpe.vocab
// cannot encode the terms.
func hintsOffReason(paths ModelPaths) string {
	if strings.TrimSpace(os.Getenv(envHintsDisabled)) != "" {
		return "disabled by configuration (" + envHintsDisabled + ")"
	}
	reason := "decoder hints are off by default (" + envHintsDisabled + " unset): greedy decoding keeps speech that beam search can drop"
	if paths.EncoderFile == "" || paths.BpeVocabFile == "" {
		return reason + "; this model cannot apply them"
	}
	return reason + "; set " + envHintsDisabled + "=0 to apply the vocabulary with modified_beam_search"
}

// DecoderConfig is the resolved decoder setup for one recognizer: which search
// to run, and the hotword biasing to run it with. A nil *DecoderConfig leaves
// sherpa on its own default, which is greedy search.
type DecoderConfig struct {
	// Method is the sherpa decoding_method. Every pass uses greedy search by
	// default. With biasing re-enabled, hint-capable participant models use
	// beam search; CTC, tokenizer-less INT8 and the merged fallback stay greedy.
	Method string
	// MaxActivePaths is the beam width, meaningful only under beam search.
	MaxActivePaths int

	// HotwordsFile is the path to the hotwords file, empty when this pass is
	// unbiased. The remaining three fields are only meaningful alongside it.
	HotwordsFile string
	// Score is the per-token bonus.
	Score float32
	// TermCount is how many terms HotwordsFile holds, for provenance.
	TermCount int
	// ParticipantTermCount is how many trailing terms came automatically from
	// participant metadata rather than the operator's configured vocabulary.
	ParticipantTermCount int
	// ParticipantScore is their effective per-token bonus. The hotwords file
	// carries it as a per-phrase override of Score.
	ParticipantScore float32
	// BpeVocabFile is the vocabulary the terms are encoded with. Held here
	// rather than read back off ModelPaths so the recognizer uses the
	// vocabulary these hints were actually resolved against.
	BpeVocabFile string
	// RecognitionProfile selects the Cohere final transcription profile
	// (cohere-vad-final-v1 default, or cohere-final-v1). Ignored by sherpa.
	RecognitionProfile string
	TranscriptStyle    string
}

// Biased reports whether this pass carries hotwords.
func (d *DecoderConfig) Biased() bool { return d != nil && d.HotwordsFile != "" }

// ParseVocabulary reads the JSON array the operator passes in
// CASSINI_TRANSCRIPTION_TERMS and returns bounded, de-duplicated terms.
// Anything unparseable yields no vocabulary: a malformed setting must leave
// transcription exactly as it was, not fail the build.
func ParseVocabulary(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var terms []string
	if err := json.Unmarshal([]byte(raw), &terms); err != nil {
		return nil
	}
	return NormalizeVocabulary(terms)
}

// NormalizeVocabulary collapses whitespace, drops empty and over-long entries,
// removes case-insensitive duplicates keeping the first spelling, and caps the
// list. The first spelling wins so an operator who lists both "Nextcloud" and
// "nextcloud" gets the one they wrote first rather than an arbitrary choice.
func NormalizeVocabulary(terms []string) []string {
	out := make([]string, 0, min(len(terms), maxVocabularyTerms))
	seen := make(map[string]struct{}, len(terms))
	for _, term := range terms {
		term = strings.Join(strings.Fields(term), " ")
		if term == "" || len([]rune(term)) > maxVocabularyTermRunes {
			continue
		}
		// sherpa reads a trailing whitespace-separated token beginning with ":"
		// as a per-phrase boost, so "Alice :100000" would silently override the
		// score this build recorded, and a bare ":2" would contribute no phrase
		// at all while still being counted. Neither is a spelling, so drop the
		// term rather than letting glossary text steer the decoder's grammar.
		if fields := strings.Fields(term); strings.HasPrefix(fields[len(fields)-1], ":") {
			continue
		}
		key := strings.ToLower(term)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, term)
		if len(out) == maxVocabularyTerms {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// vocabularyForBuild combines the operator's terms with the participant display
// names this recording actually carries. Names are the terms most likely to be
// mangled and the ones an operator should not have to retype, but they are
// appended after the configured list so an explicit spelling always wins the
// de-duplication.
type decoderVocabulary struct {
	Terms                []string
	ParticipantTermCount int
}

// withoutParticipant returns the vocabulary for one participant's track. A
// participant label is useful on everybody else's track, but is a poor prior
// on its owner's: people rarely say their own name, and weak audio can
// otherwise turn that short name into a repeated decoder path. A matching term
// is omitted even when the operator also entered that spelling; it still keeps
// its configured score on every other participant's track.
func (v decoderVocabulary) withoutParticipant(label string) decoderVocabulary {
	participantStart := len(v.Terms) - v.ParticipantTermCount
	if participantStart < 0 || participantStart > len(v.Terms) {
		return v
	}
	out := decoderVocabulary{Terms: make([]string, 0, len(v.Terms))}
	for i, term := range v.Terms {
		if strings.EqualFold(term, label) {
			continue
		}
		out.Terms = append(out.Terms, term)
		if i >= participantStart {
			out.ParticipantTermCount++
		}
	}
	return out
}

func vocabularyForBuild(configured []string, streams []AudioStream) decoderVocabulary {
	configured = NormalizeVocabulary(configured)
	combined := make([]string, 0, len(configured)+len(streams))
	combined = append(combined, configured...)
	for _, stream := range streams {
		combined = append(combined, stream.SpeakerLabel)
	}
	terms := NormalizeVocabulary(combined)
	return decoderVocabulary{
		Terms:                terms,
		ParticipantTermCount: len(terms) - len(configured),
	}
}

// writeHotwordsFile writes one term per line in the format sherpa-onnx expects.
// Terms are written verbatim: the models we ship emit cased, punctuated text,
// so the spelling an operator wants to see is the spelling to bias towards.
func writeHotwordsFile(dir string, vocabulary decoderVocabulary, participantScore float32) (string, error) {
	return writeHotwordsFileNamed(dir, hotwordsFileName, vocabulary, participantScore)
}

func writeHotwordsFileNamed(dir, name string, vocabulary decoderVocabulary, participantScore float32) (string, error) {
	if len(vocabulary.Terms) == 0 {
		return "", nil
	}
	path := filepath.Join(dir, name)
	var sb strings.Builder
	participantStart := len(vocabulary.Terms) - vocabulary.ParticipantTermCount
	for i, term := range vocabulary.Terms {
		sb.WriteString(term)
		if i >= participantStart {
			fmt.Fprintf(&sb, " :%g", participantScore)
		}
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		return "", fmt.Errorf("write hotwords file: %w", err)
	}
	return path, nil
}

// speakerDecoders derives the hotword configuration for each participant
// stream while keeping the all-participant decoder for merged fallback audio.
// The map is empty when none of the resolved terms matches a participant.
func speakerDecoders(workDir string, vocabulary decoderVocabulary, streams []AudioStream, base *DecoderConfig) (map[int]*DecoderConfig, error) {
	if base == nil || !base.Biased() {
		return nil, nil
	}
	decoders := make(map[int]*DecoderConfig, len(streams))
	for ordinal, stream := range streams {
		filtered := vocabulary.withoutParticipant(stream.SpeakerLabel)
		if len(filtered.Terms) == len(vocabulary.Terms) {
			continue
		}
		path, err := writeHotwordsFileNamed(
			workDir,
			fmt.Sprintf("hotwords-participant-%03d.txt", ordinal+1),
			filtered,
			base.ParticipantScore,
		)
		if err != nil {
			return nil, err
		}
		cfg := *base
		cfg.HotwordsFile = path
		cfg.TermCount = len(filtered.Terms)
		cfg.ParticipantTermCount = filtered.ParticipantTermCount
		decoders[stream.Index] = &cfg
	}
	return decoders, nil
}

// resolveHints turns a configured vocabulary into either a usable DecoderHints
// or a provenance record explaining why the vocabulary could not be applied.
//
// It never returns an error for an unusable model: a vocabulary the decoder
// cannot take is an operator-visible fact, not a build failure. Only a genuine
// I/O failure writing the file is an error.
func resolveDecoder(workDir string, terms []string, paths ModelPaths) (*DecoderConfig, *HintsProvenance, error) {
	return resolveDecoderVocabulary(workDir, decoderVocabulary{Terms: terms}, paths)
}

func resolveDecoderVocabulary(workDir string, vocabulary decoderVocabulary, paths ModelPaths) (*DecoderConfig, *HintsProvenance, error) {
	terms := vocabulary.Terms
	if !hintsEnabled() {
		// The default (D-867): greedy search on every model and no hotwords.
		// A vocabulary that was there to apply is recorded as not applied,
		// with the decoder that ran, so the transcript cannot read as biased.
		cfg := &DecoderConfig{Method: decodingGreedySearch}
		if len(terms) == 0 {
			return cfg, nil, nil
		}
		return cfg, &HintsProvenance{
			TermCount:            len(terms),
			ParticipantTermCount: vocabulary.ParticipantTermCount,
			DecodingMethod:       cfg.Method,
			Applied:              false,
			Reason:               hintsOffReason(paths),
		}, nil
	}

	// Biasing re-enabled for research. A CTC model cannot beam-search for
	// hotwords in sherpa, so it keeps greedy search. If a vocabulary is
	// configured, say plainly that this tier cannot use it.
	if paths.EncoderFile == "" {
		cfg := &DecoderConfig{Method: decodingGreedySearch}
		if len(terms) == 0 {
			return cfg, nil, nil
		}
		return cfg, &HintsProvenance{
			TermCount:            len(terms),
			ParticipantTermCount: vocabulary.ParticipantTermCount,
			Applied:              false,
			Reason:               "this quality tier uses a CTC model, which cannot take decoder hints; choose balanced or best",
		}, nil
	}

	// Hint-capable participant transducers then use beam search, vocabulary or
	// not. One code path is the point: the decoder does not change under the
	// operator depending on whether a text box happens to be empty.
	cfg := &DecoderConfig{Method: decodingModifiedBeamSearch, MaxActivePaths: hotwordsMaxActivePaths}
	// The int8 bundle is published without the vocabulary hints need, and on
	// it the unbiased beam decoder omits more speech than greedy in recorded
	// tests. Keep greedy for it; a hint-capable bundle retains beam search.
	if knownModels[paths.ModelID].GreedyWithoutBpeVocab && paths.BpeVocabFile == "" {
		cfg = &DecoderConfig{Method: decodingGreedySearch}
	}

	if len(terms) == 0 {
		return cfg, nil, nil
	}
	if paths.BpeVocabFile == "" {
		// The loud half of the silent-no-op guard. Without bpe.vocab the terms
		// cannot be encoded; without modeling_unit=bpe alongside it they encode
		// wrongly and bias nothing while the recognizer looks healthy. Refusing
		// to claim the hints is what keeps that failure visible.
		return cfg, &HintsProvenance{
			TermCount:            len(terms),
			ParticipantTermCount: vocabulary.ParticipantTermCount,
			DecodingMethod:       cfg.Method,
			Applied:              false,
			Reason: "this model bundle ships no bpe.vocab, which the decoder needs to encode the terms; " +
				"rebuild the bundle with upstream scripts/nemo/generate_bpe_vocab.py",
		}, nil
	}

	score := hintsScore()
	var participantScore float32
	if vocabulary.ParticipantTermCount > 0 {
		participantScore = min(score, float32(automaticParticipantHotwordsScore))
	}
	path, err := writeHotwordsFile(workDir, vocabulary, participantScore)
	if err != nil {
		return nil, nil, err
	}
	cfg.HotwordsFile = path
	cfg.Score = score
	cfg.TermCount = len(terms)
	cfg.ParticipantTermCount = vocabulary.ParticipantTermCount
	cfg.ParticipantScore = participantScore
	cfg.BpeVocabFile = paths.BpeVocabFile
	return cfg, &HintsProvenance{
		TermCount:            len(terms),
		Score:                cfg.Score,
		ParticipantTermCount: cfg.ParticipantTermCount,
		ParticipantScore:     cfg.ParticipantScore,
		DecodingMethod:       cfg.Method,
		Applied:              true,
	}, nil
}

// hintsScore reads the operator override, falling back to the default. A score
// at or below zero would disable the bonus while still paying for beam search,
// so it is rejected in favour of the default.
func hintsScore() float32 {
	raw := strings.TrimSpace(os.Getenv(envHintsScore))
	if raw == "" {
		return defaultHotwordsScore
	}
	var v float32
	if _, err := fmt.Sscanf(raw, "%f", &v); err != nil || v <= 0 {
		return defaultHotwordsScore
	}
	return v
}
