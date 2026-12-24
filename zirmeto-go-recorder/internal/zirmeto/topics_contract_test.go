package zirmeto

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"zirmeto-annotations/startertopics"

	"zirmeto-nc/internal/topics"
)

func starterBit(t *testing.T, key string) uint16 {
	t.Helper()
	for _, s := range startertopics.Catalog {
		if s.Key == key {
			return s.Bit
		}
	}
	t.Fatalf("no starter %q", key)
	return 0
}

// zirmeto-operator reads the passages file `zirmeto-nc topics embed` writes, and
// it is another Go module: it cannot share these types. So one output is
// pinned byte for byte in testdata/topics, and the operator's
// TestTopicsReadsThePassagesFileTheRecorderWrites reads that same file. A
// renamed field, a changed key or a new detector version changes the file
// here, and then fails there unless the operator follows.
//
// The meeting is synthetic: an opening that names an agenda, a commitment,
// and a goodbye too short to support a topic, with pauses between them.
// Regenerate with `go test ./internal/zirmeto -run Golden -update-golden`.
func TestTopicsPassagesGoldenIsTheOperatorContract(t *testing.T) {
	root := t.TempDir()
	m := fakeInstallShipped(t, root, DefaultEmbeddingModelID)
	stubTopicsEmbedder(t, &fakeEmbedder{})
	t.Setenv(topics.SpeakerKeyEnv, "")
	words := filepath.Join("testdata", "topics", "contract.words.json")
	out := filepath.Join(t.TempDir(), "passages.jsonl")
	code, stdout, stderr := runTopicsEmbedCmd(context.Background(), root, "--words", words, "--out", out)
	if code != 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, stdout, stderr)
	}
	got := readTopicsPassages(t, out)
	payload, err := os.ReadFile(words)
	if err != nil {
		t.Fatal(err)
	}
	h := got.header
	if h.EmbedKey != topics.EmbedKey(sha256Hex(payload), m.ID+"@"+m.Revision) || h.Language != "en" || h.RecordedLanguage != "en" ||
		h.DetectorVersion != topics.DetectorVersion || h.Count != 3 || len(got.lines) != 3 {
		t.Fatalf("header %+v with %d passages", h, len(got.lines))
	}
	// The cue bits, by the name the operator reads them under.
	agenda, actions := starterBit(t, "agenda"), starterBit(t, "action-items")
	if got.lines[0].StarterCues&agenda == 0 || got.lines[1].StarterCues&actions == 0 || got.lines[1].StarterCues&agenda != 0 {
		t.Fatalf("starter cues %d, %d, %d: want agenda on the first passage and action items on the second",
			got.lines[0].StarterCues, got.lines[1].StarterCues, got.lines[2].StarterCues)
	}
	if got.lines[2].WordCount >= topics.MinSupportingWords {
		t.Fatalf("the last passage has %d words; the contract wants one too short to support a topic", got.lines[2].WordCount)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`{"starterCues":`)) {
		t.Fatal(`no passage line carries "starterCues"`)
	}
	assertContextGolden(t, "topics/contract.passages.jsonl", raw)
}
