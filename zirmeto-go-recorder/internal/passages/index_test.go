package passages

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/topics"
)

type testTokenizer struct{}

func (testTokenizer) Encode(prefix, text string) []int64 {
	return make([]int64, len(prefix)+len(text)+2)
}

type testModel struct {
	batches int
	fail    bool
}

func (m *testModel) EmbedTexts(ctx context.Context, prefix string, texts []string) ([]topics.Embedding, error) {
	if prefix == topics.PassagePrefix {
		m.batches++
		if m.fail {
			return nil, errors.New("suspended")
		}
	}
	out := make([]topics.Embedding, len(texts))
	for i, s := range texts {
		v := make([]float32, 768)
		v[0] = 1
		if strings.Contains(s, "opposite") {
			v[0] = -1
		}
		out[i].Vector = v
	}
	return out, nil
}
func TestGenerationAndVisibility(t *testing.T) {
	ctx := t.Context()
	s, err := NewIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := &testModel{}
	r := Recording{PayloadSHA256: "first", Items: []portable.TranscriptItem{{Text: "needle", Speaker: "a"}, {Text: "opposite", Speaker: "b"}}}
	visible := map[string]Recording{"one": r}
	search := func(q string, model Model) []Hit {
		t.Helper()
		hits, err := s.SearchPassages(ctx, q, Filters{}, 0, visible, "model", testTokenizer{}, model)
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	if got := search("needle", m); len(got) != 1 || got[0].Text != "needle" {
		t.Fatal(got)
	}
	s.WaitForInference()
	if got := search("needle", m); len(got) != 2 || got[0].Text != "needle" || got[1].Text != "opposite" {
		t.Fatal(got)
	}
	r.Speakers = []Speaker{{ID: "a", Background: true}, {ID: "b"}}
	visible["one"] = r
	if got := search("needle", m); len(got) != 1 || got[0].Text != "opposite" || m.batches != 1 {
		t.Fatal(got, m.batches)
	}
	r.Items = []portable.TranscriptItem{{Text: "replacement", Speaker: "b"}}
	r.PayloadSHA256 = "second"
	visible["one"] = r
	visible["two"] = r
	m.fail = true
	before := m.batches
	got := search("replacement", m)
	s.WaitForInference()
	if len(got) != 2 || m.batches-before != 1 {
		t.Fatalf("dense failure returned %d lexical hits after %d passage batches", len(got), m.batches-before)
	}
	delete(visible, "two")
	if got := search("needle", m); len(got) != 0 {
		t.Fatal(got)
	}
	if got := search("replacement", nil); len(got) != 1 {
		t.Fatal(got)
	}
	s.WaitForInference()
	m.fail = false
	search("unrelated", m)
	s.WaitForInference()
	if got := search("unrelated", m); len(got) != 1 || got[0].Text != "replacement" {
		t.Fatal(got)
	}
	if got := search(strings.Repeat("x", 513), m); len(got) != 0 {
		t.Fatal(got)
	}
	delete(visible, "one")
	if got := search("replacement", m); len(got) != 0 || len(s.generations) != 0 {
		t.Fatal(got)
	}
}
func TestNonFiniteTail(t *testing.T) {
	v := make([]float32, 768)
	v[0] = 1
	v[767] = float32(math.NaN())
	if Quantize(v) != nil {
		t.Fatal("accepted NaN")
	}
}
func TestLongTranscript(t *testing.T) {
	// Bound total tokenizer calls per input word, independent of CPU speed.
	const n = 100000
	items := make([]portable.TranscriptItem, n)
	for i := range items {
		items[i].Text = "word"
		if i%89 == 0 {
			items[i].Text = "end."
		}
	}
	calls := 0
	rows := Chunk("long", items, func(s string) int { calls++; return len(s)/5 + 10 })
	total := 0
	for _, p := range rows {
		total += len(p.Positions)
		if len(p.Positions) > 120 {
			t.Fatal(p.Ordinal)
		}
	}
	if total != n || calls > 3*n {
		t.Fatal(total, calls)
	}
}

type pausedModel struct {
	testModel
	started, resume chan struct{}
}

func (m *pausedModel) EmbedTexts(ctx context.Context, prefix string, texts []string) ([]topics.Embedding, error) {
	if prefix == topics.PassagePrefix && m.batches == 0 {
		close(m.started)
		<-m.resume
	}
	return m.testModel.EmbedTexts(ctx, prefix, texts)
}
func TestReplaceWhileEmbedding(t *testing.T) {
	ctx := t.Context()
	s, err := NewIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := &pausedModel{started: make(chan struct{}), resume: make(chan struct{})}
	oldItems := make([]portable.TranscriptItem, 2*topics.MaxBatchRows+1)
	for i := range oldItems {
		oldItems[i] = portable.TranscriptItem{Speaker: []string{"A", "B"}[i%2], Text: "old"}
	}
	visible := map[string]Recording{"id": {PayloadSHA256: "old", Items: oldItems}}
	search := func(word string) ([]Hit, error) {
		return s.SearchPassages(ctx, word, Filters{}, 1, visible, "model", testTokenizer{}, m)
	}
	hits, err := search("old")
	if err != nil || len(hits) != 1 {
		close(m.resume)
		t.Fatal(hits, err)
	}
	<-m.started
	old := s.generations["id"]
	visible["id"] = Recording{PayloadSHA256: "new", Items: []portable.TranscriptItem{{Text: "new"}}}
	hits, err = search("new")
	close(m.resume)
	s.WaitForInference()
	if err != nil || len(hits) != 1 || hits[0].Text != "new" || old.vectors != nil || s.generations["id"].vectors != nil {
		t.Fatal(hits, err)
	}
	if m.batches != 1 {
		t.Fatalf("obsolete generation ran %d batches, want 1", m.batches)
	}
	if _, err := search("unrelated"); err != nil {
		t.Fatal(err)
	}
	s.WaitForInference()
	hits, err = search("unrelated")
	if err != nil || len(hits) != 1 || hits[0].Text != "new" || m.batches != 2 {
		t.Fatalf("replacement dense search: hits %v, error %v, passage batches %d", hits, err, m.batches)
	}
}

func TestLexicalAccents(t *testing.T) {
	ctx := t.Context()
	index, err := NewIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	visible := map[string]Recording{
		"target": {Items: []portable.TranscriptItem{{Text: "naïve"}}},
		"other":  {Items: []portable.TranscriptItem{{Text: "nai ve"}}},
	}
	for _, query := range []string{"naïve", "nai\u0308ve"} {
		hits, err := index.SearchPassages(ctx, query, Filters{}, 0, visible, "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 1 || hits[0].RecordingID != "target" {
			t.Errorf("query %+q returned %v, want only target", query, hits)
		}
	}
}
