package operator

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"cassini-annotations/startertopics"
)

// recorderPassagesGolden is a passages file `cassini topics embed` wrote. The
// recorder's TestTopicsPassagesGoldenIsTheOperatorContract pins it byte for
// byte to what the CLI writes today, so reading it here is reading the real
// CLI's output without building the CLI or loading the model.
const recorderPassagesGolden = "../../../cassini-go-recorder/internal/cassini/testdata/topics/contract.passages.jsonl"

func recorderPassagesGoldenPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(recorderPassagesGolden)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, "..", "..", "..", "..", "..", "go.mod")); err != nil {
		t.Skipf("cassini-go-recorder is not checked out beside this module: %v", err)
	}
	return path
}

func starterCueBit(t *testing.T, key string) uint16 {
	t.Helper()
	for _, s := range startertopics.Catalog {
		if s.Key == key {
			return s.Bit
		}
	}
	t.Fatalf("no starter %q", key)
	return 0
}

// embedKey is a copy of the recorder's topics.EmbedKey. Both sides pin the
// key of the same four fixed values (TestEmbedKeyFormulaIsPinned in
// cassini-go-recorder/internal/topics), so the formula cannot change on one
// side alone, whatever the current versions are.
func TestTopicsEmbedKeyIsTheRecordersFormula(t *testing.T) {
	const golden = "5d24aa81e113afc2bc8697490f6030125ed50b9a6141eec5d84c1d33f106632d"
	versions := topicVersions{ModelRevision: "m@r", ChunkerVersion: "c", RecipeVersion: "r", DetectorVersion: "d"}
	if got := versions.embedKey("p"); got != golden {
		t.Fatalf("embedKey = %s, want %s: the recorder's topics.EmbedKey and its golden must change with it", got, golden)
	}
}

// The two modules agree on the file between them: its field names, the embed
// key and the language detector. Each of these has a copy on both sides that
// no compiler compares.
func TestTopicsReadsThePassagesFileTheRecorderWrites(t *testing.T) {
	set, header, err := readTopicPassages(recorderPassagesGoldenPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if header.Dimensions != 768 || header.Count != 3 || len(set.Passages) != 3 {
		t.Fatalf("header %+v with %d passages", header, len(set.Passages))
	}
	// The key the reconciler computes from stored values is the key the CLI
	// wrote: were they to differ, every pass would queue every meeting again.
	versions := topicVersions{ModelRevision: header.ModelRevision, ChunkerVersion: header.ChunkerVersion, RecipeVersion: header.RecipeVersion}
	if got := versions.embedKey(header.PayloadSHA256); got != header.EmbedKey || set.EmbedKey != header.EmbedKey {
		t.Errorf("embedKey computes %s; the CLI wrote %s", got, header.EmbedKey)
	}
	// The detector the CLI names is the one the scorer was validated with:
	// any other and every meeting would read as language unknown.
	if header.DetectorVersion != topicsExpectedDetectorVersion || !topicsLanguageValidated(set.Language, set.DetectorVersion) {
		t.Errorf("the CLI detects with %q and found %q; the scorer expects %q and a validated language",
			header.DetectorVersion, set.Language, topicsExpectedDetectorVersion)
	}
	// The cue bits arrive under the name the CLI writes them with.
	agenda, actions := starterCueBit(t, "agenda"), starterCueBit(t, "action-items")
	first, second, last := set.Passages[0], set.Passages[1], set.Passages[2]
	if first.StarterCues&agenda == 0 || second.StarterCues&actions == 0 || second.StarterCues&agenda != 0 {
		t.Errorf("starter cues %d, %d, %d: want agenda on the first passage and action items on the second",
			first.StarterCues, second.StarterCues, last.StarterCues)
	}
	if first.Ordinal != 0 || first.StartMS != 0 || first.EndMS != 9550 || first.WordCount != 32 || first.TokenCount == 0 || first.Boundary != "pause" ||
		last.Ordinal != 2 || last.Boundary != "end" || last.WordCount >= topicScorerDefaults.MinSupportWords {
		t.Errorf("passages %+v ... %+v", first, last)
	}
	if len(first.Vector) != header.Dimensions || first.Vector[0] != 1 || second.Vector[1] != 1 {
		t.Errorf("vectors do not arrive as written")
	}
}

// What the worker stores from that file is what scoring reads back, cue bits
// included: a starter topic is found by them and by nothing else.
func TestTopicsVectorStoreKeepsWhatTheRecorderWrote(t *testing.T) {
	set, _, err := readTopicPassages(recorderPassagesGoldenPath(t))
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := openTopicsVectorStore(filepath.Join(t.TempDir(), topicsVectorsFilename), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vectors.Close() })
	ctx := context.Background()
	const name = "contract.opus"
	if err := vectors.replaceMeeting(ctx, name, set); err != nil {
		t.Fatal(err)
	}
	got, ok, err := vectors.meeting(ctx, name)
	if err != nil || !ok {
		t.Fatalf("meeting: ok %t, %v", ok, err)
	}
	if got.Passages[0].StarterCues == 0 || got.Passages[1].StarterCues == 0 {
		t.Fatalf("the stored passages lost their starter cues: %d, %d", got.Passages[0].StarterCues, got.Passages[1].StarterCues)
	}
	// An empty list of speaker terms is stored and read back as no list.
	if len(set.SpeakerTermHashes) == 0 {
		set.SpeakerTermHashes, got.SpeakerTermHashes = nil, nil
	}
	if !reflect.DeepEqual(got, set) {
		t.Fatalf("stored\n%+v\nread back\n%+v", set, got)
	}
}
