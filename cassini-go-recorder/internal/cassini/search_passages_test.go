package cassini

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"gocassini/internal/inspect"
	"gocassini/internal/modelstore"
	"gocassini/internal/passages"
	"gocassini/internal/portable"
	"gocassini/internal/topics"
	"gocassini/internal/transcribe"
)

func TestSearchPassagesWorker(t *testing.T) {
	requireFFMediaTools(t)
	bundle := filepath.Join(t.TempDir(), "sample.meeting")
	if err := writeReadyMeetingBundleFixture(bundle, "/tmp/source.mkv"); err != nil {
		t.Fatal(err)
	}
	path, _ := packTopicsFixture(t, bundle)
	var in, out, stderr bytes.Buffer
	enc := json.NewEncoder(&in)
	for _, visible := range []map[string]string{{"id": path}, {}} {
		if err := enc.Encode(passageRequest{Query: "team", Visible: visible}); err != nil {
			t.Fatal(err)
		}
	}
	if code := runSearchPassages(t.Context(), []string{"--cache-root", t.TempDir()}, &in, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	dec := json.NewDecoder(&out)
	var hits []passages.Hit
	if err := dec.Decode(&hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].RecordingID != "id" || hits[0].Text != "hello team" || len(hits[0].Positions) != 2 || hits[0].Turns[0] != 0 {
		t.Fatal(hits)
	}
	if err := dec.Decode(&hits); err != nil || len(hits) != 0 {
		t.Fatal(hits, err)
	}
}

func TestPassageExtensionMetadata(t *testing.T) {
	source := inspect.WordsSource{RawManifest: []byte(`{"x":{"codemyriad.io":{"namePrefixSource":"import-time","meeting":{"speakers":[{"id":"a"},{"id":"b","background":true}],"speakerMerges":[{"from":"a","into":"b"}]}}}}`)}
	source.Manifest.Meeting.RecordedAtLocal = "2026-12-01T10:00:00"
	r, err := passageRecording(source)
	if err != nil || r.Date != "" || len(r.Speakers) != 2 || !r.Speakers[1].Background || len(r.SpeakerMerges) != 1 || r.SpeakerMerges[0].Into != "b" {
		t.Fatal(r, err)
	}
}

func TestPassageInferenceYieldsToBuild(t *testing.T) {
	root := t.TempDir()
	release, err := transcribe.LockModelRuntime(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := transcribe.TryLockModelRuntime(t.Context(), root)
	release()
	if err != nil || unlock != nil {
		t.Fatal("busy runtime was acquired", err)
	}
	unlock, err = transcribe.TryLockModelRuntime(t.Context(), root)
	if err != nil || unlock == nil {
		t.Fatal("released runtime was unavailable", err)
	}
	unlock()
}

func TestSemanticSearchWithTheModel(t *testing.T) {
	dir := os.Getenv("CASSINI_TOPICS_MODEL_DIR")
	if dir == "" {
		t.Skip("requires installed model")
	}
	files := modelstore.EmbeddingFiles{Graph: filepath.Join(dir, "model_quantized.onnx"), Data: filepath.Join(dir, "model_quantized.onnx_data"), Tokenizer: filepath.Join(dir, "tokenizer.model")}
	model := passageModel{root: t.TempDir(), files: files, threads: 2}
	tok, err := topics.LoadTokenizer(files.Tokenizer)
	if err != nil {
		t.Fatal(err)
	}
	s, err := passages.NewIndex(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	visible := map[string]passages.Recording{"id": {PayloadSHA256: "fixture", Items: []portable.TranscriptItem{
		{Speaker: "A", Text: "She booked a flight to Paris."}, {Speaker: "B", Text: "We repaired the broken dishwasher."},
	}}}
	hits, err := s.SearchPassages(t.Context(), "air travel", passages.Filters{}, 0, visible, "fixture-model", tok, model)
	if err != nil || len(hits) != 2 || hits[0].Speaker != "A" {
		t.Fatal(hits, err)
	}
}
