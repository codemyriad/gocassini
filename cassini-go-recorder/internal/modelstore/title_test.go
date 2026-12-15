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
	"testing"

	"github.com/klauspost/compress/zstd"
)

type titleTransport func(*http.Request) (*http.Response, error)

func (f titleTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type noEOF struct{ *bytes.Reader }

func (r noEOF) Read(buf []byte) (int, error) {
	if r.Len() == 0 {
		panic("read past pinned length")
	}
	return r.Reader.Read(buf)
}

func TestTitleDownload(t *testing.T) {
	raw := []byte("GGUF tiny fixture")
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	compressed := enc.EncodeAll(raw, nil)
	for _, name := range []string{"success", "partial", "truncated", "wrong length", "compressed hash", "decoded hash", "decoded length", "cancel", "space"} {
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
			client := &http.Client{Transport: titleTransport(func(req *http.Request) (*http.Response, error) {
				if name == "space" || req.URL.Host != "dist.gocassini.com" {
					t.Fatal("unexpected download")
				}
				resp := &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(noEOF{bytes.NewReader(compressed)})}
				switch name {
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
			err := downloadTitle(ctx, client, a, path)
			want := []byte("prior")
			if name == "success" {
				want = raw
			}
			if (err == nil) != (name == "success") {
				t.Fatalf("download: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %q %v", got, err)
			}
			if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
				t.Fatalf("staging leaked: %v %v", files, err)
			}
		})
	}
}
