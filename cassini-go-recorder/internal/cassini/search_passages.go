package cassini

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"gocassini/internal/inspect"
	"gocassini/internal/modelstore"
	"gocassini/internal/passages"
	"gocassini/internal/topics"
	"gocassini/internal/transcribe"
)

// Trusted backend protocol. The operator supplies current, authorized local
// materializations by recording ID. Never accept the visible map from a web
// or assistant client. Each worker serves exactly one library.
type passageRequest struct {
	Query string `json:"query"`
	passages.Filters
	Limit   int               `json:"limit"`
	Visible map[string]string `json:"visible"`
}

func runSearchPassages(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("cassini search_passages", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("cache-root", transcribe.DefaultCacheDir(), "installed model store")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		return 2
	}
	index, err := passages.NewIndex(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer index.Close()
	decoder, encoder := json.NewDecoder(in), json.NewEncoder(out)
	for {
		var req passageRequest
		err := decoder.Decode(&req)
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		hits, err := searchPassageRequest(ctx, *root, index, req)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := encoder.Encode(hits); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
}
func searchPassageRequest(ctx context.Context, root string, index *passages.Index, req passageRequest) ([]passages.Hit, error) {
	visible := make(map[string]passages.Recording, len(req.Visible))
	for id, path := range req.Visible {
		r, err := inspect.PassageRecording(path)
		if errors.Is(err, inspect.ErrNoDefaultTranscript) {
			continue
		}
		if err != nil {
			return nil, err
		}
		visible[id] = r
	}
	store := modelstore.New(root)
	m, err := store.Catalogue.Model(DefaultEmbeddingModelID, "")
	if err != nil {
		return nil, err
	}
	files, err := store.InstalledEmbedder(m)
	var tok topics.TokenCounter
	var model passages.Model
	if err == nil {
		tok, err = loadTopicsTokenizerFn(files.Tokenizer)
		if err != nil {
			return nil, err
		}
		// Yield immediately to ASR or diarization. Retain the tokenizer for lexical
		// retrieval under the same key and retry dense inference on the next query.
		if transcribe.AdmitModelProbe(ctx, m.ID, "cpu") == nil {
			lockCtx, cancel := context.WithCancel(ctx)
			unlock, err := lockModelRuntimeFn(transcribe.WithInferenceLockBusy(lockCtx, cancel), root)
			cancel()
			if err == nil {
				defer unlock()
				embedder, err := openTopicsEmbedderFn(files, topics.Options{Threads: topicsThreads(0, io.Discard, "search_passages"), Batch: true})
				if err == nil {
					defer embedder.Close()
					model = embedder
				}
			}
		}
	}
	return index.SearchPassages(ctx, req.Query, req.Filters, req.Limit, visible, m.Revision, tok, model)
}
