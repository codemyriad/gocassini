package zirmeto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zirmeto-nc/internal/inspect"
	"zirmeto-nc/internal/modelstore"
	"zirmeto-nc/internal/passages"
	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/topics"
	"zirmeto-nc/internal/transcribe"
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

func TestPassageWorkerSkipsDamagedRecording(t *testing.T) {
	requireFFMediaTools(t)
	dir := t.TempDir()
	bundle := filepath.Join(dir, "sample.meeting")
	if err := writeReadyMeetingBundleFixture(bundle, "/tmp/source.mkv"); err != nil {
		t.Fatal(err)
	}
	healthy, _ := packTopicsFixture(t, bundle)
	tags, err := portableMeetingTags(healthy)
	if err != nil {
		t.Fatal(err)
	}
	valid, err := portable.EncodeTranscription(tags)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "replaceable.json")
	replace := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path+".new", data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	in, send := io.Pipe()
	receive, out := io.Pipe()
	defer send.Close()
	defer receive.Close()
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		code := runSearchPassages(t.Context(), []string{"--cache-root", dir}, in, out, &stderr)
		out.Close()
		in.Close()
		done <- code
	}()
	enc, dec := json.NewEncoder(send), json.NewDecoder(receive)
	req := passageRequest{Query: "team", Visible: map[string]string{"healthy": healthy, "replaceable": path}}
	check := func(filter, want string) {
		t.Helper()
		req.Filters.RecordingID = &filter
		if err := enc.Encode(req); err != nil {
			t.Fatal(err)
		}
		var hits []passages.Hit
		if err := dec.Decode(&hits); err != nil {
			t.Fatal(err)
		}
		if want == "" && len(hits) == 0 {
			return
		}
		if len(hits) != 1 || hits[0].RecordingID != want {
			t.Fatalf("filter %q: got %v, want %q", filter, hits, want)
		}
	}
	replace(valid)
	check("replaceable", "replaceable")
	replace([]byte("{"))
	check("healthy", "healthy")
	check("replaceable", "")
	replace(valid)
	check("replaceable", "replaceable")
	send.Close()
	if code := <-done; code != 0 || !strings.Contains(stderr.String(), "skipping recording \"replaceable\"") {
		t.Fatal(code, stderr.String())
	}
}

func TestPassageWorkerWhitespace(t *testing.T) {
	// Carry the D119 whitespace case through the verified transcription reader.
	body := json.RawMessage(`{"format":"cassini.words.v1","wordCount":3,"items":[{"speaker":"A","text":" "},{"speaker":"A","text":" Later "},{"speaker":"A","text":"first"}]}`)
	input := portable.TranscriptInput{ID: "words", Default: true, Format: "cassini.words.v1", WordCount: 3, Body: body}
	manifest := portable.Manifest{Integrity: portable.Integrity{OpusSHA256: strings.Repeat("a", 64)}}
	encoded, err := portable.EncodePublishedManifest(manifest, []portable.TranscriptInput{input}, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := portable.EncodeTranscription(portable.BuildPublishedOpusTags(manifest, encoded, input.ID))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "words.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	var in, out, stderr bytes.Buffer
	if err := json.NewEncoder(&in).Encode(passageRequest{Query: "later", Visible: map[string]string{"id": path}}); err != nil {
		t.Fatal(err)
	}
	if code := runSearchPassages(t.Context(), []string{"--cache-root", t.TempDir()}, &in, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	var hits []passages.Hit
	if err := json.NewDecoder(&out).Decode(&hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Text != "Later first" || !slices.Equal(hits[0].Positions, []int{1, 2}) || !slices.Equal(hits[0].Turns, []int{0}) {
		t.Fatalf("unexpected whitespace passage: %+v", hits)
	}
}

func TestPassageRequestCancelDuringSourceProbe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "meeting.opus")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(dir, "started")
	if err := exec.Command("mkfifo", started).Run(); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(started, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	script := `#!/bin/sh
printf x > "$PROBE_STARTED"
exec sleep 600
`
	if err := os.WriteFile(filepath.Join(dir, "ffprobe"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROBE_STARTED", started)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	index, err := passages.NewIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	ready := make(chan error, 1)
	go func() {
		var signal [1]byte
		_, err := io.ReadFull(gate, signal[:])
		ready <- err
	}()
	done := make(chan error, 1)
	go func() {
		req := passageRequest{Query: "team", Visible: map[string]string{"id": path}}
		_, err := make(passageSources).search(ctx, dir, index, req, io.Discard)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("request finished before ffprobe started: %v", err)
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("source probe returned %v, want context.Canceled", err)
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
	batch, err := transcribe.TryLockModelRuntime(t.Context(), root)
	if err != nil || batch == nil {
		t.Fatal("first embedding batch was unavailable", err)
	}
	// Pause a build at its first unsuccessful runtime acquisition. It stays
	// queued between batches even if it hasn't polled the runtime lock again.
	queued, resume := make(chan struct{}), make(chan struct{})
	ctx := transcribe.WithInferenceLockBusy(t.Context(), func() {
		close(queued)
		<-resume
	})
	type result struct {
		release func()
		err     error
	}
	build := make(chan result, 1)
	go func() {
		release, err := transcribe.LockModelRuntime(ctx, root)
		build <- result{release, err}
	}()
	<-queued
	batch()
	next, err := transcribe.TryLockModelRuntime(t.Context(), root)
	if next != nil {
		next()
	}
	close(resume)
	active := <-build
	if active.err != nil {
		t.Fatal(active.err)
	}
	if err != nil || next != nil {
		active.release()
		t.Fatal("next embedding batch overtook queued build", err)
	}
	next, err = transcribe.TryLockModelRuntime(t.Context(), root)
	active.release()
	if err != nil || next != nil {
		t.Fatal("busy runtime was acquired", err)
	}
	next, err = transcribe.TryLockModelRuntime(t.Context(), root)
	if err != nil || next == nil {
		t.Fatal("released runtime was unavailable", err)
	}
	next()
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
	if _, err := s.SearchPassages(t.Context(), "air travel", passages.Filters{}, 0, visible, "fixture-model", tok, model); err != nil {
		t.Fatal(err)
	}
	s.WaitForInference()
	hits, err := s.SearchPassages(t.Context(), "air travel", passages.Filters{}, 0, visible, "fixture-model", tok, model)
	if err != nil || len(hits) != 2 || hits[0].Speaker != "A" {
		t.Fatal(hits, err)
	}
}

type gatedPassageModel struct{ started chan struct{} }

func (m gatedPassageModel) EmbedTexts(ctx context.Context, _ string, _ []string) ([]topics.Embedding, error) {
	close(m.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

type passageTestTokenizer struct{}

func (passageTestTokenizer) Encode(_, _ string) []int64 { return []int64{1} }

func TestPassageWorkerDuringRebuild(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	index, err := passages.NewIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	model := gatedPassageModel{started: make(chan struct{})}
	visible := map[string]passages.Recording{"id": {PayloadSHA256: "first", Items: []portable.TranscriptItem{{Text: "needle"}}}}
	in, send := io.Pipe()
	receive, out := io.Pipe()
	defer send.Close()
	defer receive.Close()
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		done <- servePassageRequests(ctx, in, out, &stderr, func(req passageRequest) ([]passages.Hit, error) {
			return index.SearchPassages(ctx, req.Query, req.Filters, req.Limit, visible, "fixture", passageTestTokenizer{}, model)
		})
	}()
	encoder, decoder := json.NewEncoder(send), json.NewDecoder(receive)
	for range 2 {
		if err := encoder.Encode(passageRequest{Query: "needle", Limit: 1}); err != nil {
			t.Fatal(err)
		}
		<-model.started
		var hits []passages.Hit
		if err := decoder.Decode(&hits); err != nil || len(hits) != 1 || hits[0].Text != "needle" {
			t.Fatal(hits, err)
		}
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatal(code, stderr.String())
	}
}

func TestPassageLocalRecordedDate(t *testing.T) {
	const utc = "2026-12-01T23:30:00Z"
	for _, tc := range []struct{ name, raw, tag, want string }{
		{"local", "{}", "", "2026-12-02"},
		{"utc mirror", "{}", utc, "2026-12-02"},
		{"offset tag", "{}", "2026-12-03T00:30:00+01:00", "2026-12-03"},
		{"embedded start", `{"meeting":{"startedAt":"2026-12-04T00:30:00+01:00"}}`, utc, "2026-12-04"},
		{"user start", `{"meeting":{"startedAt":"2026-12-04T00:30:00+01:00"},"x":{"codemyriad.io":{"namePrefixSource":"import-time","meeting":{"startedAt":"2026-12-05T00:30:00+01:00","startedAtSource":"user"}}}}`, utc, "2026-12-05"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := inspect.WordsSource{RawManifest: []byte(tc.raw), DateTag: tc.tag}
			source.Manifest.Meeting.RecordedAtUTC = utc
			source.Manifest.Meeting.RecordedAtLocal = "2026-12-02T00:30:00"
			r, err := passageRecording(source)
			if err != nil || r.Date != tc.want {
				t.Fatal(r.Date, err)
			}
		})
	}
}

func TestPassageSourceCache(t *testing.T) {
	requireFFMediaTools(t)
	dir := t.TempDir()
	bundle := filepath.Join(dir, "sample.meeting")
	if err := writeReadyMeetingBundleFixture(bundle, "/tmp/source.mkv"); err != nil {
		t.Fatal(err)
	}
	packed, _ := packTopicsFixture(t, bundle)
	path := filepath.Join(dir, "current.opus")
	next := filepath.Join(dir, "next.opus")
	runRetagJSON(t, packed, "--out", path, "--recorded-at-utc", "2026-03-10T12:00:00Z")
	runRetagJSON(t, packed, "--out", next, "--recorded-at-utc", "2026-03-11T12:00:00Z")

	// Retagging can change the compressed manifest length. Pad the Opus
	// fixtures after their final Ogg page so size cannot distinguish them.
	first, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, next} {
		if err := os.Truncate(file, max(first.Size(), second.Size())); err != nil {
			t.Fatal(err)
		}
	}

	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "probes")
	t.Setenv("REAL_PROBE", probe)
	t.Setenv("PROBE_LOG", log)
	if err := os.WriteFile(filepath.Join(dir, "ffprobe"), []byte("#!/bin/sh\nprintf x >> \"$PROBE_LOG\"\nexec \"$REAL_PROBE\" \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	index, err := passages.NewIndex(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	sources := make(passageSources)
	req := passageRequest{Query: "team", Visible: map[string]string{"id": path, "other": packed}}
	id := "id"
	req.Filters.RecordingID = &id
	check := func(day string, wantHits, wantProbes int) {
		t.Helper()
		req.Filters.DateFrom, req.Filters.DateTo = &day, &day
		hits, err := sources.search(t.Context(), dir, index, req, io.Discard)
		if err != nil || len(hits) != wantHits {
			t.Fatalf("search on %s: hits %v, error %v", day, hits, err)
		}
		calls, err := os.ReadFile(log)
		if err != nil || len(calls) != wantProbes {
			t.Fatalf("got %d ffprobe calls, want %d (error %v)", len(calls), wantProbes, err)
		}
	}
	check("2026-03-10", 1, 2)
	check("2026-03-10", 1, 2)

	// Edit in place and restore mtime, as a materialization tool might.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	check("2026-03-10", 0, 3)
	check("2026-03-11", 1, 3)
	delete(req.Visible, id)
	check("2026-03-11", 0, 3)
	req.Visible[id] = path
	check("2026-03-11", 1, 4)
}
