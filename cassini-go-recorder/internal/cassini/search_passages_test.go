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

func TestSearchPassagesWorkerDateFilters(t *testing.T) {
	requireFFMediaTools(t)
	dir := t.TempDir()
	bundle := filepath.Join(dir, "sample.meeting")
	if err := writeReadyMeetingBundleFixture(bundle, "/tmp/source.mkv"); err != nil {
		t.Fatal(err)
	}
	packed, _ := packTopicsFixture(t, bundle)
	recorded := filepath.Join(dir, "recorded.opus")
	runRetagJSON(t, packed, "--out", recorded, "--recorded-at-utc", "2026-03-10T12:00:00Z")

	tags, err := portableMeetingTags(packed)
	if err != nil {
		t.Fatal(err)
	}
	setTagPreservingCase(tags, "DATE", "2026-03-11t23:30:00-03:00")
	data, err := portable.EncodeTranscription(tags)
	if err != nil {
		t.Fatal(err)
	}
	tagged := filepath.Join(dir, "tagged.json")
	if err := os.WriteFile(tagged, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ day, want string }{
		{"2026-03-10", "recorded"},
		{"2026-03-11", "tagged"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			var in, out, stderr bytes.Buffer
			req := passageRequest{Query: "team", Visible: map[string]string{"recorded": recorded, "tagged": tagged},
				Filters: passages.Filters{DateFrom: &tc.day, DateTo: &tc.day}}
			if err := json.NewEncoder(&in).Encode(req); err != nil {
				t.Fatal(err)
			}
			if code := runSearchPassages(t.Context(), []string{"--cache-root", t.TempDir()}, &in, &out, &stderr); code != 0 {
				t.Fatal(code, stderr.String())
			}
			var hits []passages.Hit
			if err := json.NewDecoder(&out).Decode(&hits); err != nil || len(hits) != 1 || hits[0].RecordingID != tc.want {
				t.Fatalf("date %s: hits %v, error %v", tc.day, hits, err)
			}
		})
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
