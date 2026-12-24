package passages

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"zirmeto-nc/internal/portable"
)

// codemyriad/cassini-ux cb8422f96da0fe3aef73f1a3ac3976af9deaf954,
// vectors/semantic-search. Pin separately from the vendored checksum file.
const fixtureSHA = "a4d3b54b287b38355f01aa8a8662733005115756379835c215ca57b7fed23a70"

func TestContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != fixtureSHA {
		t.Fatal("shared vector pin mismatch")
	}
	var data struct {
		Chunking []struct {
			Name       string
			PrefixCost int
			WordCosts  map[string]int
			Items      []portable.TranscriptItem
			Expected   []struct {
				Passage
				Dense bool
			}
		}
		Vectors []struct {
			Input map[int]float32
			Codes map[int]int8
		}
		Cosines []struct {
			A, B  [][2]int
			Score float64
		}
		Keys []struct {
			Fields []string
			Digest string
		}
		Rows []struct {
			Passage
			Date           string
			Lexical, Dense *float64
			Visible        bool
		}
		Queries []struct {
			Query, Snapshot string
			Filters         Filters
			Expected        [][]json.RawMessage
		}
		Meetings map[string]map[string]Metadata
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	for _, c := range data.Chunking {
		t.Run(c.Name, func(t *testing.T) {
			count := func(text string) int {
				n := 2 + c.PrefixCost
				for _, w := range strings.Split(text, " ") {
					cost, ok := c.WordCosts[w]
					if !ok {
						cost = 1
					}
					n += cost
				}
				return n
			}
			got := Chunk("meeting", c.Items, count)
			if len(got) != len(c.Expected) {
				t.Fatalf("got %+v", got)
			}
			for i, p := range got {
				want := c.Expected[i]
				want.Ordinal = i
				want.RecordingID = "meeting"
				if !reflect.DeepEqual(p, want.Passage) || (count(p.Text) <= 512) != want.Dense {
					t.Fatalf("got %+v, want %+v", p, want)
				}
			}
		})
	}
	for _, v := range data.Vectors {
		row := make([]float32, 768)
		for i, x := range v.Input {
			row[i] = x
		}
		codes := Quantize(row)
		if (codes == nil) != (v.Codes == nil) {
			t.Fatalf("quantization %v", codes)
		}
		if codes != nil {
			for i, x := range codes {
				if x != v.Codes[i] {
					t.Fatalf("code %d: %d", i, x)
				}
			}
		}
	}
	for _, c := range data.Cosines {
		expand := func(runs [][2]int) *Codes {
			var codes []int8
			for _, r := range runs {
				codes = append(codes, slices.Repeat([]int8{int8(r[0])}, r[1])...)
			}
			return (*Codes)(codes)
		}
		if got := cosine(expand(c.A), expand(c.B)); math.Abs(got-c.Score) > 1e-12 || math.IsNaN(got) {
			t.Fatalf("cosine %g, want %g", got, c.Score)
		}
	}
	for _, c := range data.Keys {
		f := c.Fields
		if got := embedKey(f[0], f[1], f[2], f[3]); got != c.Digest {
			t.Fatal(got)
		}
	}
	for i, q := range data.Queries {
		t.Run("query-"+strconv.Itoa(i), func(t *testing.T) {
			snapshot := q.Snapshot
			if snapshot == "" {
				snapshot = "current"
			}
			var rows []*candidate
			for _, r := range data.Rows {
				if strings.Trim(q.Query, asciiSpace) == "" || !r.Visible || !q.Filters.includes(r.RecordingID, r.Date) {
					continue
				}
				c := data.Meetings[snapshot][r.RecordingID].speakers().candidate(r.Passage, q.Filters.Speaker)
				if c != nil {
					c.lexical, c.dense = r.Lexical, r.Dense
					rows = append(rows, c)
				}
			}
			hits := fuse(rows, 0)
			if len(hits) != len(q.Expected) {
				t.Fatalf("hits %+v", hits)
			}
			for j, h := range hits {
				w := q.Expected[j]
				var id, frac string
				var ordinal int
				for k, dst := range []any{&id, &ordinal, &frac} {
					if err := json.Unmarshal(w[k], dst); err != nil {
						t.Fatal(err)
					}
				}
				rat, ok := new(big.Rat).SetString(frac)
				if !ok {
					t.Fatal(frac)
				}
				score, _ := rat.Float64()
				if h.RecordingID != id || h.Ordinal != ordinal || h.Score != score {
					t.Fatalf("hit %+v, want %s/%d %s", h, id, ordinal, frac)
				}
			}
		})
	}
}
