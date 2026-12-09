package transcribe

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
)

// roundHalfAwayFromZero rounds a finite binary64 value half away from zero
// without float(x + 0.5) bias (D55, D16).
func roundHalfAwayFromZero(v float64) int64 {
	magnitude := math.Abs(v)
	whole := math.Floor(magnitude)
	placed := int64(whole)
	if magnitude-whole >= 0.5 {
		placed++
	}
	if v < 0 {
		return -placed
	}
	return placed
}

// PlacedFrame returns the session frame at rate of a track starting at ms
// (D55: IEEE binary64 ms * rate / 1000, rounded half away from zero).
func PlacedFrame(ms float64, rate int) (int64, error) {
	if rate <= 0 {
		return 0, fmt.Errorf("invalid sample rate: %d", rate)
	}
	x := ms * float64(rate) / 1000.0
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return 0, fmt.Errorf("track offset must be a finite number of milliseconds")
	}
	return roundHalfAwayFromZero(x), nil
}

// floorDiv returns floor(a / b) for positive b, matching Python's // operator.
func floorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r < 0 {
		q--
	}
	return q
}

// WordMS returns the session millisecond of the track's 16 kHz recognizer
// sample (D55): (PlacedFrame(offsetMS, 16000) + sample) * 1000 // 16000.
func WordMS(offsetMS float64, sample int64) (int64, error) {
	origin, err := PlacedFrame(offsetMS, CohereSampleRate)
	if err != nil {
		return 0, err
	}
	return floorDiv((origin+sample)*1000, CohereSampleRate), nil
}

// OwnershipWindow is a half-open [StartMS, EndMS) session-millisecond window
// during which a source owns its track. A nil EndMS means open-ended.
type OwnershipWindow struct {
	StartMS float64
	EndMS   *float64
}

// SampleRange is a half-open [Start, End) 16 kHz sample interval.
type SampleRange struct {
	Start int64
	End   int64
}

type ownershipFrameRange struct {
	start int64
	end   int64
	open  bool
}

// OwnershipFrameMask converts absolute half-open ownership windows into track
// sample intervals, matching GNOME's source_ownership.FrameMask exactly via
// exact rational arithmetic.
type OwnershipFrameMask struct {
	hasMask bool
	ranges  []ownershipFrameRange
}

func ratFromFloat(v float64) (*big.Rat, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, fmt.Errorf("non-finite ownership window bound")
	}
	// Match Python's Fraction(str(v)) using shortest decimal representation.
	r, ok := new(big.Rat).SetString(fmt.Sprintf("%g", v))
	if !ok {
		r = new(big.Rat).SetFloat64(v)
		if r == nil {
			return nil, fmt.Errorf("cannot represent %v as rational", v)
		}
	}
	return r, nil
}

func ceilRat(r *big.Rat) int64 {
	num := new(big.Int).Set(r.Num())
	den := r.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if rem.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q.Int64()
}

// NewOwnershipFrameMask builds a FrameMask from optional session-ms windows.
// offsetMS is placed_frame(trackOffsetMs, 16000) / 16.0 as in cohere_final.py.
func NewOwnershipFrameMask(windows []OwnershipWindow, rate int, offsetMS float64) (*OwnershipFrameMask, error) {
	if windows == nil {
		return &OwnershipFrameMask{hasMask: false}, nil
	}
	if len(windows) > 1001 {
		return nil, fmt.Errorf("invalid source ownership windows: too many (%d)", len(windows))
	}
	offsetRat, err := ratFromFloat(offsetMS)
	if err != nil {
		return nil, err
	}
	rateRat := big.NewRat(int64(rate), 1000)
	ranges := make([]ownershipFrameRange, 0, len(windows))
	prev := 0.0
	prevOpen := false
	for _, w := range windows {
		if prevOpen || math.IsNaN(w.StartMS) || math.IsInf(w.StartMS, 0) || w.StartMS < prev {
			return nil, fmt.Errorf("invalid source ownership window start: %v", w.StartMS)
		}
		leftRat, err := ratFromFloat(w.StartMS)
		if err != nil {
			return nil, err
		}
		diffLeft := new(big.Rat).Sub(leftRat, offsetRat)
		diffLeft.Mul(diffLeft, rateRat)
		first := ceilRat(diffLeft)

		if w.EndMS == nil {
			ranges = append(ranges, ownershipFrameRange{start: first, open: true})
			prevOpen = true
			continue
		}
		right := *w.EndMS
		if math.IsNaN(right) || math.IsInf(right, 0) || right <= w.StartMS {
			return nil, fmt.Errorf("invalid source ownership window end: %v", right)
		}
		rightRat, err := ratFromFloat(right)
		if err != nil {
			return nil, err
		}
		diffRight := new(big.Rat).Sub(rightRat, offsetRat)
		diffRight.Mul(diffRight, rateRat)
		end := ceilRat(diffRight)
		ranges = append(ranges, ownershipFrameRange{start: first, end: end})
		prev = right
	}
	return &OwnershipFrameMask{hasMask: true, ranges: ranges}, nil
}

// Sections returns the owned sub-intervals relative to [first, first+count).
func (m *OwnershipFrameMask) Sections(first, count int64) []SampleRange {
	if m == nil || !m.hasMask {
		return []SampleRange{{Start: 0, End: count}}
	}
	idx := sort.Search(len(m.ranges), func(i int) bool {
		if m.ranges[i].open {
			return true
		}
		return m.ranges[i].end > first
	})
	var result []SampleRange
	for i := idx; i < len(m.ranges); i++ {
		r := m.ranges[i]
		if r.start >= first+count {
			break
		}
		left := first
		if r.start > left {
			left = r.start
		}
		right := first + count
		if !r.open && r.end < right {
			right = r.end
		}
		if right > left {
			result = append(result, SampleRange{Start: left - first, End: right - first})
		}
	}
	return result
}

// CoversWhole reports whether the mask continuously covers [first, first+count).
func (m *OwnershipFrameMask) CoversWhole(first, count int64) bool {
	sections := m.Sections(first, count)
	return len(sections) == 1 && sections[0].Start == 0 && sections[0].End == count
}

// ContainsSample reports whether sample falls within an owned track sample range.
func (m *OwnershipFrameMask) ContainsSample(sample int64) bool {
	if m == nil || !m.hasMask {
		return true
	}
	idx := sort.Search(len(m.ranges), func(i int) bool {
		if m.ranges[i].open {
			return true
		}
		return m.ranges[i].end > sample
	})
	if idx >= len(m.ranges) {
		return false
	}
	r := m.ranges[idx]
	return r.start <= sample && (r.open || sample < r.end)
}

// NormalizeQuoteItems applies D47 quote pairing over consecutive speaker runs.
// Straight double quotes are paired into curly opening/closing quotes in
// reading order; a final unmatched straight quote is dropped.
func NormalizeQuoteItems(texts []string) []string {
	remaining := 0
	for _, value := range texts {
		remaining += strings.Count(value, "\"")
	}
	opening := true
	result := make([]string, len(texts))
	for i, value := range texts {
		if !strings.ContainsRune(value, '"') {
			result[i] = value
			continue
		}
		var b strings.Builder
		for _, ch := range value {
			if ch == '"' {
				if remaining > 1 || !opening {
					if opening {
						b.WriteRune('“')
					} else {
						b.WriteRune('”')
					}
					opening = !opening
				}
				remaining--
			} else {
				b.WriteRune(ch)
			}
		}
		result[i] = strings.TrimSpace(b.String())
	}
	return result
}

// NormalizeSegmentQuotes applies D47 quote normalization per consecutive
// speaker run across segments. Words left empty after removing an orphan
// straight quote are dropped (never emitted as empty-text items), segment
// bounds are updated to match surviving words, and segments left with zero
// words are omitted.
func NormalizeSegmentQuotes(segments []Segment) []Segment {
	if len(segments) == 0 {
		return segments
	}
	first := 0
	for end := 1; end <= len(segments); end++ {
		if end == len(segments) || segments[end].SpeakerID != segments[first].SpeakerID {
			var texts []string
			for s := first; s < end; s++ {
				for _, w := range segments[s].Words {
					texts = append(texts, w.Text)
				}
			}
			norm := NormalizeQuoteItems(texts)
			idx := 0
			for s := first; s < end; s++ {
				if len(segments[s].Words) == 0 {
					continue
				}
				kept := make([]Word, 0, len(segments[s].Words))
				segTexts := make([]string, 0, len(segments[s].Words))
				for _, word := range segments[s].Words {
					nt := norm[idx]
					idx++
					if nt == "" {
						continue
					}
					word.Text = nt
					kept = append(kept, word)
					segTexts = append(segTexts, nt)
				}
				segments[s].Words = kept
				segments[s].Text = strings.Join(segTexts, " ")
				if len(kept) > 0 {
					startMS, endMS := kept[0].StartMS, kept[0].EndMS
					for _, w := range kept[1:] {
						if w.StartMS < startMS {
							startMS = w.StartMS
						}
						if w.EndMS > endMS {
							endMS = w.EndMS
						}
					}
					segments[s].StartMS = startMS
					segments[s].EndMS = endMS
				}
			}
			first = end
		}
	}
	out := make([]Segment, 0, len(segments))
	for _, seg := range segments {
		if len(seg.Words) == 0 && strings.TrimSpace(seg.Text) == "" {
			continue
		}
		out = append(out, seg)
	}
	return out
}
