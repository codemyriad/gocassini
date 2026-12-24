package passages

import (
	"cmp"
	"math/bits"
	"slices"
	"strings"
)

type Speaker struct {
	ID         string `json:"id"`
	Background bool   `json:"background"`
}
type Merge struct{ From, Into string }
type Metadata struct {
	Speakers      []Speaker `json:"speakers"`
	SpeakerMerges []Merge   `json:"speakerMerges"`
	Date          string    `json:"date"`
}
type SpeakerFilter struct {
	RecordingID string `json:"recording_id"`
	ID          string `json:"id"`
}
type Filters struct {
	RecordingID *string        `json:"recording_id,omitempty"`
	Speaker     *SpeakerFilter `json:"speaker,omitempty"`
	DateFrom    *string        `json:"date_from,omitempty"`
	DateTo      *string        `json:"date_to,omitempty"`
}

type speakerView struct {
	resolved   map[string]string
	background map[string]bool
}

func (m Metadata) speakers() speakerView {
	v := speakerView{map[string]string{}, map[string]bool{}}
	for _, s := range m.Speakers {
		v.resolved[s.ID] = s.ID
		v.background[s.ID] = s.Background
	}
	root := func(id string) string {
		for v.resolved[id] != id {
			v.resolved[id] = v.resolved[v.resolved[id]]
			id = v.resolved[id]
		}
		return id
	}
	for _, merge := range m.SpeakerMerges {
		from, ok := v.resolved[merge.From]
		_, known := v.resolved[merge.Into]
		if ok && known && from == merge.From {
			v.resolved[from] = root(merge.Into)
		}
	}
	for id := range v.resolved {
		v.resolved[id] = root(id)
	}
	return v
}
func (f Filters) includes(id, date string) bool {
	return (f.RecordingID == nil || *f.RecordingID == id) && (f.Speaker == nil || f.Speaker.RecordingID == id) &&
		(f.DateFrom == nil || date != "" && date >= *f.DateFrom) && (f.DateTo == nil || date != "" && date <= *f.DateTo)
}

func (v speakerView) candidate(p Passage, filter *SpeakerFilter) *candidate {
	speaker, ok := v.resolved[p.Speaker]
	if !ok {
		speaker = p.Speaker
	}
	if v.background[speaker] || filter != nil && speaker != filter.ID {
		return nil
	}
	return &candidate{hit: Hit{Passage: p, ResolvedSpeaker: speaker}}
}

type Hit struct {
	Passage
	ResolvedSpeaker string  `json:"resolved_speaker"`
	Score           float64 `json:"score"`
}
type candidate struct {
	hit                    Hit
	lexical, dense         *float64
	numerator, denominator uint64
}

func identity(a, b *candidate) int {
	if c := strings.Compare(a.hit.RecordingID, b.hit.RecordingID); c != 0 {
		return c
	}
	return cmp.Compare(a.hit.Ordinal, b.hit.Ordinal)
}

// Compare the exact fractions. Even identical sums with different rank
// pairs can round differently if two floating point reciprocals are added.
func fractionOrder(a, b *candidate) int {
	ah, al := bits.Mul64(a.numerator, b.denominator)
	bh, bl := bits.Mul64(b.numerator, a.denominator)
	if c := cmp.Compare(bh, ah); c != 0 {
		return c
	}
	return cmp.Compare(bl, al)
}
func fuse(rows []*candidate, limit int) []Hit {
	for _, channel := range []func(*candidate) *float64{func(r *candidate) *float64 { return r.lexical }, func(r *candidate) *float64 { return r.dense }} {
		ranked := make([]*candidate, 0, len(rows))
		for _, r := range rows {
			if channel(r) != nil {
				ranked = append(ranked, r)
			}
		}
		slices.SortFunc(ranked, func(a, b *candidate) int {
			if c := cmp.Compare(*channel(b), *channel(a)); c != 0 {
				return c
			}
			return identity(a, b)
		})
		for i, r := range ranked {
			d := uint64(61 + i)
			if r.denominator == 0 {
				r.numerator, r.denominator = 1, d
			} else {
				r.numerator = d + r.denominator
				r.denominator *= d
			}
		}
	}
	rows = slices.DeleteFunc(rows, func(r *candidate) bool { return r.denominator == 0 })
	slices.SortFunc(rows, func(a, b *candidate) int {
		if c := fractionOrder(a, b); c != 0 {
			return c
		}
		return identity(a, b)
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	hits := make([]Hit, len(rows))
	for i, r := range rows {
		hits[i] = r.hit
		hits[i].Turns = slices.Clone(r.hit.Turns)
		hits[i].Positions = slices.Clone(r.hit.Positions)
		hits[i].Score = float64(r.numerator) / float64(r.denominator)
	}
	return hits
}
