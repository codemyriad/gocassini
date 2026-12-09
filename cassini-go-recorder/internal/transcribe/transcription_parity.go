package transcribe

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Stage 1.4 (D56) silent-track detection constants.
const (
	D56FrameMS   = 32
	D56MinFrames = 32
)

// D56TrackSpan is one physical file span at its stored/decoded sample rate
// and channel layout (measured before downmix and before resampling).
type D56TrackSpan struct {
	Rate     int
	Channels int
	Samples  []float64
}

// D56FrameSamples returns floor(rate * 32 / 1000), the sample frame length
// of one 32 ms D56 frame at rate.
func D56FrameSamples(rate int) (int, error) {
	if rate <= 0 {
		return 0, fmt.Errorf("invalid sample rate for D56: %d", rate)
	}
	samples := rate * D56FrameMS / 1000
	if samples <= 0 {
		return 0, fmt.Errorf("sample rate too low for D56 32 ms frame: %d", rate)
	}
	return samples, nil
}

// CountNonZeroD56Frames counts complete non-overlapping 32 ms frames containing
// at least one non-zero sample on any channel, stopping once limit is reached.
// Trailing partial frames (< floor(rate * 32 / 1000) sample frames) are ignored.
func CountNonZeroD56Frames(interleaved []float64, rate, channels, limit int) (int, error) {
	if channels <= 0 {
		return 0, fmt.Errorf("invalid channel count for D56: %d", channels)
	}
	if limit <= 0 {
		return 0, fmt.Errorf("invalid limit for D56: %d", limit)
	}
	frameSamples, err := D56FrameSamples(rate)
	if err != nil {
		return 0, err
	}
	frameLen := frameSamples * channels
	wholeFrames := len(interleaved) / frameLen
	found := 0
	for idx := 0; idx < wholeFrames; idx++ {
		base := idx * frameLen
		for _, s := range interleaved[base : base+frameLen] {
			if s != 0 {
				found++
				if found >= limit {
					return found, nil
				}
				break
			}
		}
	}
	return found, nil
}

// IsTrackSilentD56 reports whether a track entry has fewer than minFrames (32)
// non-zero 32 ms source frames summed across its physical span files (D56).
func IsTrackSilentD56(spans []D56TrackSpan, minFrames int) (bool, error) {
	if minFrames <= 0 {
		minFrames = D56MinFrames
	}
	found := 0
	for _, span := range spans {
		n, err := CountNonZeroD56Frames(span.Samples, span.Rate, span.Channels, minFrames-found)
		if err != nil {
			return false, err
		}
		found += n
		if found >= minFrames {
			return false, nil
		}
	}
	return true, nil
}

// SelectCohereProfile resolves rawProfile to an approved Cohere profile,
// defaulting to cohere-vad-final-v1 when empty or unknown.
func SelectCohereProfile(rawProfile string) string {
	if ValidCohereProfile(rawProfile) {
		return rawProfile
	}
	return CohereProfileVADFinal
}

// ParakeetToken is one raw SentencePiece token with float32 seconds timing.
type ParakeetToken struct {
	Token string
	TS    float32
	Dur   float32
}

// ParakeetWordItem is a placed word item matching cassini.words.v1.
type ParakeetWordItem struct {
	StartMS int64  `json:"startMs"`
	EndMS   int64  `json:"endMs"`
	Text    string `json:"text"`
	Speaker string `json:"speaker"`
}

func hasLetterOrNumber(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// AssembleParakeetWordsD16 implements the exact D16 Parakeet SentencePiece
// token-to-word assembly and D55 placement contract (TRANSCRIPTION-PARITY.md §3.2).
func AssembleParakeetWordsD16(tokens []ParakeetToken, segmentStartSample int64, offsetMS float64, speaker string, audioEndMS *int64) ([]ParakeetWordItem, error) {
	type piece struct {
		text string
		ts   float64
		dur  float64
	}
	var rawWords [][]piece
	for _, tok := range tokens {
		if tok.Token == "" {
			continue
		}
		r, size := utf8.DecodeRuneInString(tok.Token)
		startsWord := r == '\u2581' || r == ' '
		pieceText := tok.Token
		if startsWord {
			pieceText = tok.Token[size:]
		}
		if pieceText == "" && !startsWord {
			continue
		}
		p := piece{
			text: pieceText,
			ts:   float64(tok.TS),
			dur:  float64(tok.Dur),
		}
		if startsWord || len(rawWords) == 0 {
			rawWords = append(rawWords, []piece{p})
		} else {
			last := len(rawWords) - 1
			rawWords[last] = append(rawWords[last], p)
		}
	}

	segStartMS, err := WordMS(offsetMS, segmentStartSample)
	if err != nil {
		return nil, err
	}
	floorMS := segStartMS
	if floorMS < 0 {
		floorMS = 0
	}

	out := make([]ParakeetWordItem, 0, len(rawWords))
	for _, pieces := range rawWords {
		var b strings.Builder
		for _, p := range pieces {
			b.WriteString(p.text)
		}
		joined := strings.TrimSpace(b.String())
		if joined == "" {
			continue
		}
		relStart := roundHalfAwayFromZero(pieces[0].ts * 1000.0)
		var relEnd int64
		hasAlnum := false
		for _, p := range pieces {
			if hasLetterOrNumber(p.text) {
				end := roundHalfAwayFromZero((p.ts + p.dur) * 1000.0)
				if !hasAlnum || end > relEnd {
					relEnd = end
					hasAlnum = true
				}
			}
		}
		if !hasAlnum {
			for i, p := range pieces {
				end := roundHalfAwayFromZero((p.ts + p.dur) * 1000.0)
				if i == 0 || end > relEnd {
					relEnd = end
				}
			}
		}
		if relEnd < relStart {
			relEnd = relStart
		}
		startMS := segStartMS + relStart
		endMS := segStartMS + relEnd
		if startMS < floorMS {
			startMS = floorMS
		}
		if audioEndMS != nil {
			if startMS > *audioEndMS {
				startMS = *audioEndMS
			}
			if endMS > *audioEndMS {
				endMS = *audioEndMS
			}
		}
		if endMS < startMS {
			endMS = startMS
		}
		out = append(out, ParakeetWordItem{
			StartMS: startMS,
			EndMS:   endMS,
			Text:    joined,
			Speaker: speaker,
		})
	}
	return out, nil
}

// ParakeetWindow is one incremental decode window for DedupeParakeetWindows.
type ParakeetWindow struct {
	OverlapStartMS int64              `json:"overlapStartMs"`
	OverlapEndMS   int64              `json:"overlapEndMs"`
	Words          []ParakeetWordItem `json:"words"`
}

func normDedupToken(text string) string {
	var b strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func wordsTemporallyAligned(a, b ParakeetWordItem, seamToleranceMS int64) bool {
	aMid := floorDiv(a.StartMS+a.EndMS, 2)
	bMid := floorDiv(b.StartMS+b.EndMS, 2)
	diff := aMid - bMid
	if diff < 0 {
		diff = -diff
	}
	if diff > seamToleranceMS {
		return false
	}
	if a.EndMS > a.StartMS && b.EndMS > b.StartMS {
		return min(a.EndMS, b.EndMS) > max(a.StartMS, b.StartMS)
	}
	if a.EndMS == a.StartMS && b.EndMS == b.StartMS {
		return a.StartMS == b.StartMS
	}
	if a.EndMS == a.StartMS {
		return b.StartMS <= a.StartMS && a.StartMS <= b.EndMS
	}
	return a.StartMS <= b.StartMS && b.StartMS <= a.EndMS
}

// DedupeParakeetWindows merges consecutive overlapping Parakeet windows in
// O(N) seam-bounded time per TRANSCRIPTION-PARITY.md §3.2.
func DedupeParakeetWindows(windows []ParakeetWindow, seamToleranceMS int64) []ParakeetWordItem {
	var merged []ParakeetWordItem
	for _, win := range windows {
		if len(win.Words) == 0 {
			continue
		}
		if len(merged) == 0 {
			merged = append(merged, win.Words...)
			continue
		}
		cutoff := win.OverlapStartMS - seamToleranceMS
		seamBegin := len(merged)
		for seamBegin > 0 && merged[seamBegin-1].EndMS >= cutoff {
			seamBegin--
		}
		prevSeam := merged[seamBegin:]

		prevIdx := 0
		var retainedNew []ParakeetWordItem
		for _, w := range win.Words {
			mid := floorDiv(w.StartMS+w.EndMS, 2)
			if mid < win.OverlapStartMS {
				continue
			}
			if mid <= win.OverlapEndMS {
				norm := normDedupToken(w.Text)
				matched := false
				if norm != "" {
					for scan := prevIdx; scan < len(prevSeam); scan++ {
						p := prevSeam[scan]
						if normDedupToken(p.Text) == norm && wordsTemporallyAligned(p, w, seamToleranceMS) {
							matched = true
							prevIdx = scan + 1
							break
						}
					}
				}
				if matched {
					continue
				}
			}
			retainedNew = append(retainedNew, w)
		}
		if len(retainedNew) > 0 {
			seamCombined := make([]ParakeetWordItem, 0, len(prevSeam)+len(retainedNew))
			seamCombined = append(seamCombined, prevSeam...)
			seamCombined = append(seamCombined, retainedNew...)
			sort.SliceStable(seamCombined, func(i, j int) bool {
				if seamCombined[i].StartMS != seamCombined[j].StartMS {
					return seamCombined[i].StartMS < seamCombined[j].StartMS
				}
				return seamCombined[i].EndMS < seamCombined[j].EndMS
			})
			merged = append(merged[:seamBegin], seamCombined...)
		}
	}
	return merged
}

// TokenizeForLID applies Stage 5 lid.176.ftz word tokenization rules
// (split on Unicode whitespace; drop > 128 scalars, "</s>", and "__label__*").
func TokenizeForLID(words []Word) []string {
	tokens := make([]string, 0, len(words))
	for _, w := range words {
		for _, tok := range strings.Fields(w.Text) {
			if utf8.RuneCountInString(tok) > cohereLanguageMaxRunes || tok == "</s>" || strings.HasPrefix(tok, "__label__") {
				continue
			}
			tokens = append(tokens, tok)
		}
	}
	return tokens
}

// ChunkLIDBlocks partitions per-track tokens into disjoint 32-token blocks
// plus a final remainder of >= 4 tokens.
func ChunkLIDBlocks(tokens []string) [][]string {
	var blocks [][]string
	for i := 0; i < len(tokens); i += cohereLanguageBlockSize {
		end := i + cohereLanguageBlockSize
		if end > len(tokens) {
			end = len(tokens)
		}
		blk := tokens[i:end]
		if len(blk) >= cohereLanguageMinTokens {
			blocks = append(blocks, blk)
		}
	}
	return blocks
}

// LIDBlockPrediction is one scored block prediction for AggregateLIDVotes.
type LIDBlockPrediction struct {
	Label       string  `json:"label"`
	Probability float64 `json:"probability"`
}

// AggregateLIDVotes combines per-track block predictions into the sole
// confident language label or "und", degrading to "und" on missing/corrupt asset.
func AggregateLIDVotes(trackBlockPredictions [][]LIDBlockPrediction, assetAvailable bool, assetSHA256 string) string {
	if !assetAvailable || assetSHA256 != CohereLanguageModelSHA256 {
		return "und"
	}
	confident := make(map[string]struct{}, 2)
	for _, blocks := range trackBlockPredictions {
		for _, pred := range blocks {
			if pred.Label != "" && pred.Probability >= cohereLanguageThreshold {
				confident[pred.Label] = struct{}{}
				if len(confident) >= 2 {
					return "und"
				}
			}
		}
	}
	if len(confident) == 1 {
		for code := range confident {
			return code
		}
	}
	return "und"
}

// ParityTurnSummary is a consecutive same-speaker turn summary for Stage 6 checks.
type ParityTurnSummary struct {
	Speaker   string `json:"speaker"`
	StartMS   int64  `json:"startMs"`
	EndMS     int64  `json:"endMs"`
	WordCount int    `json:"wordCount"`
	Text      string `json:"text"`
}

// GroupConsecutiveTurns groups consecutive same-speaker items into summary turns.
func GroupConsecutiveTurns(items []ParakeetWordItem) []ParityTurnSummary {
	var turns []ParityTurnSummary
	for _, item := range items {
		if len(turns) > 0 && turns[len(turns)-1].Speaker == item.Speaker {
			last := &turns[len(turns)-1]
			if item.EndMS > last.EndMS {
				last.EndMS = item.EndMS
			}
			last.WordCount++
			last.Text += " " + item.Text
		} else {
			turns = append(turns, ParityTurnSummary{
				Speaker:   item.Speaker,
				StartMS:   item.StartMS,
				EndMS:     item.EndMS,
				WordCount: 1,
				Text:      item.Text,
			})
		}
	}
	return turns
}

// StageTrace captures all 6 pipeline stages for automated divergence tracing.
type StageTrace struct {
	PCM                []float64          `json:"pcm"`
	VADSpans           []SpeechSpan       `json:"vadSpans"`
	RawWords           []RawCohereWord    `json:"rawWords"`
	PlacedWords        []ParakeetWordItem `json:"placedWords"`
	Language           string             `json:"language"`
	FormattedWords     []ParakeetWordItem `json:"formattedWords"`
	RecognitionProfile string             `json:"recognitionProfile"`
}

// StageDiffResult reports the first diverging stage across Stages 1..6.
type StageDiffResult struct {
	Status              string   `json:"status"`
	FirstDivergentStage *string  `json:"firstDivergentStage"`
	Detail              *string  `json:"detail"`
	Warnings            []string `json:"warnings"`
}

const (
	parityPCMTolerance      = 1e-6
	parityCrossArchRawMSTol = 10
)

// DiffTranscriptionStages compares two pipeline traces across Stages 1..6
// (PCM -> VAD -> rawDecode -> placement -> label -> formatting) per
// contract/TRANSCRIPTION-PARITY.md §6.
func DiffTranscriptionStages(refRun, candRun StageTrace, crossArch bool) StageDiffResult {
	warnings := []string{}
	diverge := func(stage, detail string) StageDiffResult {
		return StageDiffResult{
			Status:              "diverged",
			FirstDivergentStage: &stage,
			Detail:              &detail,
			Warnings:            warnings,
		}
	}

	// Stage 1: PCM
	if len(refRun.PCM) != len(candRun.PCM) {
		return diverge("pcm", fmt.Sprintf("PCM length mismatch: %d != %d", len(refRun.PCM), len(candRun.PCM)))
	}
	for i := range refRun.PCM {
		diff := math.Abs(refRun.PCM[i] - candRun.PCM[i])
		if diff > parityPCMTolerance {
			return diverge("pcm", fmt.Sprintf("PCM sample[%d] diff %.9g > %g", i, diff, parityPCMTolerance))
		}
	}

	// Stage 2: VAD spans
	if len(refRun.VADSpans) != len(candRun.VADSpans) {
		return diverge("vad", fmt.Sprintf("VAD span count mismatch: %d != %d", len(refRun.VADSpans), len(candRun.VADSpans)))
	}
	for i := range refRun.VADSpans {
		rs, cs := refRun.VADSpans[i], candRun.VADSpans[i]
		if rs == cs {
			continue
		}
		startDiff := rs.StartSample - cs.StartSample
		if startDiff < 0 {
			startDiff = -startDiff
		}
		endDiff := rs.EndSample - cs.EndSample
		if endDiff < 0 {
			endDiff = -endDiff
		}
		if crossArch && rs.Reason == cs.Reason && startDiff <= cohereVADFrameSize && endDiff <= cohereVADFrameSize {
			warnings = append(warnings, fmt.Sprintf("vad[%d]: cross-arch 1-frame shift", i))
			continue
		}
		return diverge("vad", fmt.Sprintf("VAD span[%d] mismatch: %+v != %+v", i, rs, cs))
	}

	// Stage 3: Raw decode
	if len(refRun.RawWords) != len(candRun.RawWords) {
		return diverge("rawDecode", fmt.Sprintf("Raw word count mismatch: %d != %d", len(refRun.RawWords), len(candRun.RawWords)))
	}
	for i := range refRun.RawWords {
		rw, cw := refRun.RawWords[i], candRun.RawWords[i]
		if rw.Text != cw.Text {
			return diverge("rawDecode", fmt.Sprintf("Raw word[%d] text mismatch: %q != %q", i, rw.Text, cw.Text))
		}
		startDiff := rw.StartMS - cw.StartMS
		if startDiff < 0 {
			startDiff = -startDiff
		}
		endDiff := rw.EndMS - cw.EndMS
		if endDiff < 0 {
			endDiff = -endDiff
		}
		if startDiff == 0 && endDiff == 0 {
			continue
		}
		if crossArch && startDiff <= parityCrossArchRawMSTol && endDiff <= parityCrossArchRawMSTol {
			warnings = append(warnings, fmt.Sprintf("rawDecode[%d]: cross-arch timestamp delta (%dms, %dms)", i, startDiff, endDiff))
			continue
		}
		return diverge("rawDecode", fmt.Sprintf("Raw word[%d] timing mismatch: %+v != %+v", i, rw, cw))
	}

	// Stage 4: Placement
	if len(refRun.PlacedWords) != len(candRun.PlacedWords) {
		return diverge("placement", "Placed words mismatch")
	}
	for i := range refRun.PlacedWords {
		if refRun.PlacedWords[i] != candRun.PlacedWords[i] {
			return diverge("placement", "Placed words mismatch")
		}
	}

	// Stage 5: Language label
	if refRun.Language != candRun.Language {
		return diverge("label", fmt.Sprintf("Language mismatch: %q != %q", refRun.Language, candRun.Language))
	}

	// Stage 6: Formatting & metadata
	if refRun.RecognitionProfile != candRun.RecognitionProfile || len(refRun.FormattedWords) != len(candRun.FormattedWords) {
		return diverge("formatting", "Formatted transcript or recognitionProfile mismatch")
	}
	for i := range refRun.FormattedWords {
		if refRun.FormattedWords[i] != candRun.FormattedWords[i] {
			return diverge("formatting", "Formatted transcript or recognitionProfile mismatch")
		}
	}

	return StageDiffResult{
		Status:   "ok",
		Warnings: warnings,
	}
}
