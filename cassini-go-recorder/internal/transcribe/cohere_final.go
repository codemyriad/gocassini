package transcribe

import (
	"fmt"
	"math"
	"sort"
)

// Cohere final transcription profile identifiers and sample-exact bounds
// pinned to cassini-gnome docs/cohere-final.md (c555771345984cd1cd4d2a4b66906658ea5324e9).
const (
	CohereProfileVADFinal     = "cohere-vad-final-v1"
	CohereProfileContextFinal = "cohere-final-v1"

	CohereSampleRate       = 16000
	CohereShortSpanSamples = 64000  // 4.0 s inclusive
	CohereMaxGapSamples    = 24000  // 1.5 s inclusive
	CohereMaxGroupSamples  = 384000 // 24.0 s inclusive
	CohereContextReason    = "cohereContextV1"

	CohereNanoWeightSHA256 = "96685bb54510d43e6cd7c729d02931a232466721cc4de3cec5d5d4f3438bcf81"
	CohereSileroVADSHA256  = "f6f4407b41e05e277e7f5cfd9b9ae957b1dfe763c6076a934734c0b448e09b31"
)

// ValidCohereProfile reports whether profile is an approved Cohere final
// transcription profile.
func ValidCohereProfile(profile string) bool {
	return profile == CohereProfileVADFinal || profile == CohereProfileContextFinal
}

// NormalizeCohereProfile resolves an empty profile to the default
// cohere-vad-final-v1 and rejects unknown values.
func NormalizeCohereProfile(profile string) (string, error) {
	if profile == "" {
		return CohereProfileVADFinal, nil
	}
	if !ValidCohereProfile(profile) {
		return "", fmt.Errorf("unknown Cohere final transcription profile %q", profile)
	}
	return profile, nil
}

// SpeechSpan is a half-open [StartSample, EndSample) 16 kHz speech range
// emitted by SpeechGate or formed by a context join.
type SpeechSpan struct {
	StartSample int64
	EndSample   int64
	Reason      string
}

// PhysicalSpan describes one physical source span of a mapped track.
type PhysicalSpan struct {
	OwnershipWindows []OwnershipWindow
}

// CohereTrackMeta carries per-track boundary metadata used by context joining,
// word placement, and presence filtering.
type CohereTrackMeta struct {
	MultiFile        bool
	PhysicalSpans    []PhysicalSpan
	OwnershipWindows []OwnershipWindow
	// Presence holds merged, sorted half-open 16 kHz [Start, End) intervals.
	// Nil means presence is not constrained (unplaced / continuous track).
	Presence   []SampleRange
	OffsetMS   float64
	AudioEndMS *int64
}

// RawCohereWord is one word record returned by transcribe.cpp before placement.
type RawCohereWord struct {
	StartMS int64
	EndMS   int64
	Text    string
}

// RawCohereResult is the pure recognition output for one float32 PCM slice.
type RawCohereResult struct {
	Text     string          `json:"text"`
	Language string          `json:"language"`
	Words    []RawCohereWord `json:"words"`
}

// GroupCohereSpans partitions one track's existing VAD ranges according to
// step 2 of docs/cohere-final.md. It never widens a singleton.
func GroupCohereSpans(spans []SpeechSpan, meta CohereTrackMeta) ([][]SpeechSpan, error) {
	origin, err := PlacedFrame(meta.OffsetMS, CohereSampleRate)
	if err != nil {
		return nil, err
	}
	mask, err := NewOwnershipFrameMask(meta.OwnershipWindows, CohereSampleRate, float64(origin)/16.0)
	if err != nil {
		return nil, err
	}

	discontinuousSource := meta.MultiFile || len(meta.PhysicalSpans) > 1
	if !discontinuousSource {
		for _, p := range meta.PhysicalSpans {
			if p.OwnershipWindows != nil {
				discontinuousSource = true
				break
			}
		}
	}

	var result [][]SpeechSpan
	var group []SpeechSpan
	for _, span := range spans {
		a, b := span.StartSample, span.EndSample
		if len(group) > 0 {
			first := group[0].StartSample
			prev := group[len(group)-1]
			gap := a - prev.EndSample
			prevLen := prev.EndSample - prev.StartSample
			curLen := b - a
			shorter := prevLen
			if curLen < shorter {
				shorter = curLen
			}

			presenceBroken := false
			if meta.Presence != nil {
				i := sort.Search(len(meta.Presence), func(idx int) bool {
					return meta.Presence[idx].Start > first
				}) - 1
				if i < 0 || meta.Presence[i].End < b {
					presenceBroken = true
				}
			}

			if discontinuousSource ||
				gap < 0 || gap > CohereMaxGapSamples ||
				b-first > CohereMaxGroupSamples ||
				shorter > CohereShortSpanSamples ||
				presenceBroken ||
				!mask.CoversWhole(first, b-first) {
				result = append(result, group)
				group = nil
			}
		}
		group = append(group, span)
	}
	if len(group) > 0 {
		result = append(result, group)
	}
	return result, nil
}

// PlaceCohereWords maps segment-relative raw word times to session ms and
// clamps them to the segment's PCM bounds (D55/G11).
func PlaceCohereWords(raw []RawCohereWord, seg SpeechSpan, sampleCount int64, offsetMS float64, audioEndMS *int64) ([]Word, error) {
	base, err := WordMS(offsetMS, seg.StartSample)
	if err != nil {
		return nil, err
	}
	lastSample := seg.EndSample
	if seg.StartSample+sampleCount < lastSample {
		lastSample = seg.StartSample + sampleCount
	}
	end := base + floorDiv((lastSample-seg.StartSample)*1000, CohereSampleRate)
	if audioEndMS != nil && *audioEndMS < end {
		end = *audioEndMS
	}

	words := make([]Word, 0, len(raw))
	for _, rw := range raw {
		start := base + rw.StartMS
		if start < base {
			start = base
		}
		if start > end {
			start = end
		}
		wEnd := base + rw.EndMS
		if wEnd > end {
			wEnd = end
		}
		if wEnd < start {
			wEnd = start
		}
		words = append(words, Word{
			Text:    rw.Text,
			StartMS: start,
			EndMS:   wEnd,
		})
	}
	return words, nil
}

// FilterPresentWords keeps words whose 16 kHz session midpoint
// 8 * (startMs + endMs) lies in one of the track's presence ranges (D63 #3).
// A nil presence keeps every word.
func FilterPresentWords(words []Word, presence []SampleRange) []Word {
	if presence == nil {
		return words
	}
	kept := make([]Word, 0, len(words))
	for _, w := range words {
		middle := 8 * (w.StartMS + w.EndMS)
		idx := sort.Search(len(presence), func(i int) bool {
			return presence[i].Start > middle
		}) - 1
		if idx >= 0 && middle < presence[idx].End {
			kept = append(kept, w)
		}
	}
	return kept
}

// AcceptCohereCandidate checks step 4 of docs/cohere-final.md on a joined
// candidate's placed and presence-filtered words.
func AcceptCohereCandidate(words []Word, parts []SpeechSpan, offsetMS float64) (bool, error) {
	if len(parts) == 0 {
		return false, nil
	}
	duration := parts[len(parts)-1].EndSample - parts[0].StartSample
	if len(words) == 0 || int64(len(words))*CohereSampleRate > 8*duration {
		return false, nil
	}
	origin, err := PlacedFrame(offsetMS, CohereSampleRate)
	if err != nil {
		return false, err
	}

	type gapRange struct {
		start int64
		end   int64
	}
	gaps := make([]gapRange, 0, len(parts)-1)
	for i := 0; i+1 < len(parts); i++ {
		gaps = append(gaps, gapRange{start: parts[i].EndSample, end: parts[i+1].StartSample})
	}

	tokens := make([]string, len(words))
	for i, w := range words {
		mid := 8*(w.StartMS+w.EndMS) - origin
		for _, g := range gaps {
			if g.start <= mid && mid < g.end {
				return false, nil
			}
		}
		tokens[i] = w.Text
	}

	for width := 1; width <= 4; width++ {
		limit := 4 * width
		if limit < 8 {
			limit = 8
		}
		run := width
		for i := width; i < len(tokens); i++ {
			if tokens[i] == tokens[i-width] {
				run++
			} else {
				run = width
			}
			if run >= limit {
				return false, nil
			}
		}
	}
	return true, nil
}

// roundHalfToEvenInt64 rounds a finite float64 using IEEE 754 round-to-even,
// matching Python's round().
func roundHalfToEvenInt64(v float64) int64 {
	return int64(math.RoundToEven(v))
}
