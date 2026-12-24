package zirmeto

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"zirmeto-nc/internal/modelstore"
	"zirmeto-nc/internal/passages"
	"zirmeto-nc/internal/topics"
	"zirmeto-nc/internal/transcribe"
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
	fs := flag.NewFlagSet("zirmeto search_passages", flag.ContinueOnError)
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
	sources := make(passageSources)
	return servePassageRequests(ctx, in, out, stderr, func(req passageRequest) ([]passages.Hit, error) {
		return sources.search(ctx, *root, index, req, stderr)
	})
}

func servePassageRequests(ctx context.Context, in io.Reader, out, stderr io.Writer, search func(passageRequest) ([]passages.Hit, error)) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type input struct {
		request passageRequest
		err     error
	}
	requests := make(chan input)
	// An inherited stdin can block inside Read even when closed from another
	// goroutine. Keep that read independent of the worker and its index.
	go func() {
		decoder := json.NewDecoder(in)
		for ctx.Err() == nil {
			var next input
			next.err = decoder.Decode(&next.request)
			select {
			case requests <- next:
			case <-ctx.Done():
				return
			}
			if next.err != nil {
				return
			}
		}
	}()
	encoder := json.NewEncoder(out)
	for {
		var next input
		select {
		case <-ctx.Done():
			return 0
		case next = <-requests:
		}
		err := next.err
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		hits, err := search(next.request)
		if ctx.Err() != nil {
			return 0
		}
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

func (sources passageSources) search(ctx context.Context, root string, index *passages.Index, req passageRequest, stderr io.Writer) ([]passages.Hit, error) {
	visible, err := sources.refresh(ctx, req.Visible, stderr)
	if err != nil {
		return nil, err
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
		if tokenizer, loadErr := topics.LoadTokenizer(files.Tokenizer); loadErr == nil {
			tok = tokenizer
			model = passageModel{root: root, files: files, threads: topicsThreads(0, io.Discard, "search_passages")}
		}
	}
	return index.SearchPassages(ctx, req.Query, req.Filters, req.Limit, visible, m.Revision, tok, model)
}

// Each call embeds at most one bounded batch. Drop the native session and
// release the shared inference lock between batches, including on failure.
type passageModel struct {
	root    string
	files   modelstore.EmbeddingFiles
	threads int
}

func (m passageModel) EmbedTexts(ctx context.Context, prefix string, texts []string) ([]topics.Embedding, error) {
	if err := transcribe.AdmitModelProbe(ctx, DefaultEmbeddingModelID, "cpu"); err != nil {
		return nil, err
	}
	unlock, err := transcribe.TryLockModelRuntime(ctx, m.root)
	if err != nil {
		return nil, err
	}
	if unlock == nil {
		return nil, transcribe.ErrRuntimeCheckDeferred
	}
	defer unlock()
	embedder, err := topics.Open(m.files, topics.Options{Threads: m.threads, Batch: true})
	if err != nil {
		return nil, err
	}
	defer embedder.Close()
	return embedder.EmbedTexts(ctx, prefix, texts)
}
