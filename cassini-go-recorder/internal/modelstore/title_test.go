package modelstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

type titleTransport func(*http.Request) (*http.Response, error)

func (f titleTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestTitleDownload(t *testing.T) {
	oldClient, oldDelay, oldWeights := newDownloadClient, downloadRetryDelay, titleWeights
	defer func() { newDownloadClient, downloadRetryDelay, titleWeights = oldClient, oldDelay, oldWeights }()
	downloadRetryDelay = func(int) time.Duration { return 0 }
	raw := []byte("GGUF tiny fixture")
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	compressed := enc.EncodeAll(raw, nil)
	for _, name := range []string{"success", "resume", "disabled", "partial", "truncated", "wrong length", "compressed hash", "decoded hash", "decoded length", "cancel", "space"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := titlePath(dir)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("prior"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := Artifact{URL: titleWeights.URL, Size: int64(len(compressed)), UncompressedSize: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(compressed)), UncompressedSHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
			switch name {
			case "compressed hash":
				a.SHA256 = "bad"
			case "decoded hash":
				a.UncompressedSHA256 = "bad"
			case "decoded length":
				a.UncompressedSize++
			case "space":
				a.Size = 1 << 60
			}
			titleWeights = a
			calls := 0
			client := &http.Client{Transport: titleTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if name == "disabled" || name == "space" || req.URL.Host != "dist.gocassini.com" {
					t.Fatal("unexpected download")
				}
				resp := &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(compressed))}
				switch name {
				case "resume":
					resp.Header = http.Header{"Etag": {`"v1"`}}
					if calls == 1 {
						resp.Body = io.NopCloser(bytes.NewReader(compressed[:5]))
					} else {
						if req.Header.Get("Range") != "bytes=5-" || req.Header.Get("If-Range") != `"v1"` {
							t.Fatal(req.Header)
						}
						resp.StatusCode = 206
						resp.Header.Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", a.Size-1, a.Size))
						resp.Body = io.NopCloser(bytes.NewReader(compressed[5:]))
					}
				case "partial":
					resp.StatusCode = 206
				case "wrong length":
					resp.ContentLength = a.Size + 1
				case "truncated":
					resp.Body = io.NopCloser(bytes.NewReader(compressed[1:]))
				case "cancel":
					cancel()
				}
				return resp, nil
			})}
			newDownloadClient = func() *http.Client { return client }
			var downloaded int64
			store := &Store{Root: dir, NoDownload: name == "disabled", Progress: func(p Progress) {
				if p.Phase == "downloading" {
					downloaded = p.Completed
				}
			}}
			err := store.InstallTitleModel(ctx)
			if name == "disabled" && (err == nil || !strings.Contains(err.Error(), "disabled")) {
				t.Fatal(err)
			}
			if name == "resume" && (calls != 2 || downloaded != a.Size) {
				t.Fatalf("calls=%d progress=%d", calls, downloaded)
			}
			success := name == "success" || name == "resume"
			want := []byte("prior")
			if success {
				want = raw
			}
			if (err == nil) != success {
				t.Fatalf("download: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %q %v", got, err)
			}
			if !success && name != "compressed hash" {
				return
			}
			if success {
				for _, suffix := range []string{".part", ".part.json", ".tmp"} {
					if err := os.WriteFile(path+suffix, []byte("stale"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				store.NoDownload = true
				if err := store.InstallTitleModel(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
				t.Fatalf("staging leaked: %v %v", files, err)
			}
		})
	}
}
