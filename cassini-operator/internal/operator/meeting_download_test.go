package operator

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A meeting file asked for with ?download=<name> is saved by the browser
// itself (#568): attached under that name, typed as plain bytes so Firefox
// keeps the .opus, and otherwise served exactly as playback is.
func TestAMeetingFileDownloadIsNamedAndAttached(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/ogg")
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", "bytes 0-0/4")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("O"))
			return
		}
		_, _ = w.Write([]byte("Ogg!"))
	}))
	defer srv.Close()
	cfg := testExAppConfig(srv.URL)
	cfg.sharePaths.put("alice", map[string]string{"01KWBR2JG1Q61ZD5FWYDAAVQ63": "Shared/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus"})
	proxy := cfg.ncFilesProxy(log.New(&bytes.Buffer{}, "", 0), searchDeps{})

	serve := func(target, rng string) *httptest.ResponseRecorder {
		t.Helper()
		r := callerReq(http.MethodGet, target, "alice")
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		if !proxy(w, r, "meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus") {
			t.Fatalf("proxy did not handle %s", target)
		}
		return w
	}

	w := serve("/published/meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus?download=2026-12-10%20Weekly%20standup%20%28DAVQ63%29.opus", "")
	if w.Code != http.StatusOK || w.Body.String() != "Ogg!" {
		t.Fatalf("download = %d %q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Disposition"); got != `attachment; filename="2026-12-10 Weekly standup (DAVQ63).opus"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := w.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	// AppAPI's proxy caches a GET for an hour unless told not to.
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	// The viewer's check before it hands the link to the browser: one byte.
	w = serve("/published/meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus?download=x", "bytes=0-0")
	if w.Code != http.StatusPartialContent || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("probe = %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}

	// Playback is unchanged.
	w = serve("/published/meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus", "")
	if w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Type") != "audio/ogg" {
		t.Fatalf("playback headers = %v", w.Header())
	}
}

func TestADownloadNameIsMadeSafe(t *testing.T) {
	const opus = "meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.opus"
	for _, tc := range []struct{ requested, relPath, want string }{
		{"2026-12-10 Standup (DAVQ63).opus", opus, `attachment; filename="2026-12-10 Standup (DAVQ63).opus"`},
		// The file's own extension, whatever the name asked for.
		{"Standup", opus, `attachment; filename=Standup.opus`},
		{"Standup.exe", opus, `attachment; filename=Standup.exe.opus`},
		{"Standup transcript.json", "meetings/01KWBR2JG1Q61ZD5FWYDAAVQ63.json", `attachment; filename="Standup transcript.json"`},
		// No path, no header injection, no reserved characters.
		{"../../etc/passwd", opus, `attachment; filename=".. .. etc passwd.opus"`},
		{"a\r\nSet-Cookie: x=1", opus, `attachment; filename="a Set-Cookie x=1.opus"`},
		{`say "hi"?`, opus, `attachment; filename="say hi.opus"`},
		// Nothing left: the file's own name.
		{"", opus, `attachment; filename=01KWBR2JG1Q61ZD5FWYDAAVQ63.opus`},
		{" . ", opus, `attachment; filename=01KWBR2JG1Q61ZD5FWYDAAVQ63.opus`},
		// Not ASCII: RFC 2231 encoded.
		{"Riunione è finita", opus, `attachment; filename*=utf-8''Riunione%20%C3%A8%20finita.opus`},
		// A % is sent encoded, never as a plain filename Chrome may decode.
		{"Q3 100%25 done", opus, `attachment; filename*=utf-8''Q3%20100%2525%20done.opus`},
		// Invisible format characters (a right-to-left override) are dropped.
		{"abc\u202Eexe", opus, `attachment; filename="abc exe.opus"`},
	} {
		if got := meetingDownloadDisposition(tc.requested, tc.relPath); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.requested, got, tc.want)
		}
	}
	long := meetingDownloadDisposition(strings.Repeat("会", 200), opus)
	if name := strings.TrimPrefix(long, "attachment; filename*=utf-8''"); name == long || strings.Count(name, "%E4%BC%9A") != 83 {
		t.Errorf("long name not cut to 255 bytes on a character: %q", long)
	}
}
