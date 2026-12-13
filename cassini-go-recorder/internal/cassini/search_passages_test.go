package cassini

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"gocassini/internal/passages"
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
