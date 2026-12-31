package modelstore

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// mirrorServer serves the fixture's files under /cache/<key>, recording every
// path it was asked for. tamper replaces each body with the same number of
// different bytes.
func mirrorServer(t *testing.T, data map[string][]byte, tamper bool) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		body, ok := data[strings.TrimPrefix(r.URL.Path, "/cache/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if tamper {
			body = bytes.Repeat([]byte{'x'}, len(body))
		}
		w.Header().Set("ETag", `"fixture"`)
		http.ServeContent(w, r, "model", timeZero, bytes.NewReader(body))
	}))
	t.Cleanup(server.Close)
	return server, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), paths...) }
}

func TestMirrorEnvFetchesFromMirror(t *testing.T) {
	// fixture's New must see the variable, so a server is needed first; its
	// data is filled in once fixture has built the catalogue.
	data := map[string][]byte{}
	server, paths := mirrorServer(t, data, false)
	t.Setenv(mirrorEnv, server.URL+"/cache/")
	s, m, encoded := fixture(t)
	for k, v := range encoded {
		data[k] = v
	}
	if s.URL == nil {
		t.Fatal("New did not install the mirror URL hook")
	}
	if err := s.Acquire(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(m); err != nil {
		t.Fatalf("model not installed from the mirror: %v", err)
	}
	got := paths()
	if len(got) == 0 {
		t.Fatal("mirror received no requests")
	}
	for _, p := range got {
		if !strings.HasPrefix(p, "/cache/models/files/") {
			t.Errorf("request %q is not under the mirror's /cache/models/files/", p)
		}
	}
}

// The mirror is trusted for availability only: bytes that do not match the
// catalogue's sha256 must never be installed.
func TestMirrorEnvRejectsTamperedFiles(t *testing.T) {
	data := map[string][]byte{}
	server, _ := mirrorServer(t, data, true)
	t.Setenv(mirrorEnv, server.URL+"/cache")
	s, m, encoded := fixture(t)
	for k, v := range encoded {
		data[k] = v
	}
	if err := s.Acquire(context.Background(), m); err == nil {
		t.Fatal("Acquire accepted files whose sha256 does not match the catalogue")
	}
	if err := s.Complete(m); err == nil {
		t.Fatal("a tampered model was installed")
	}
}

func TestMirrorEnvInvalidIsIgnored(t *testing.T) {
	t.Setenv(mirrorEnv, "172.17.0.1:28480")
	if s := New(t.TempDir()); s.URL != nil {
		t.Fatal("an invalid mirror installed a URL hook")
	}
}

func TestMirrorBase(t *testing.T) {
	valid := map[string]string{
		"http://172.17.0.1:28480":      "http://172.17.0.1:28480",
		" http://172.17.0.1:28480/ ":   "http://172.17.0.1:28480",
		"https://mirror.example/dist/": "https://mirror.example/dist",
	}
	for in, want := range valid {
		got, err := mirrorBase(in)
		if err != nil || got != want {
			t.Errorf("mirrorBase(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"172.17.0.1:28480",
		"ftp://mirror.example",
		"http://",
		"http://user:pass@mirror.example",
		"http://mirror.example/?a=1",
		"http://mirror.example/#x",
	} {
		if got, err := mirrorBase(in); err == nil {
			t.Errorf("mirrorBase(%q) = %q, want an error", in, got)
		}
	}
}
