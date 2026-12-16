package cassini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gocassini/internal/transcribe"
)

func fakeTitleCLI(t *testing.T, action string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CASSINI_CACHE_ROOT", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("LLAMA_ARG_MODEL_URL", "must-not-inherit")
	t.Setenv("CASSINI_LLM_BASE_URL", "https://invalid.invalid")
	script := `#!/bin/sh
set -eu
case "$1" in
 --version) echo 'version: 1.1.1-dev (build 13099, commit abc)'; exit;;
 --help) echo '--offline --no-mmproj --reasoning off --reasoning-budget N --chat-template-kwargs --single-turn --json-schema --no-display-prompt --no-show-timings'; exit;;
esac
test -z "${LLAMA_ARG_MODEL_URL:-}"
case "$*" in *solar*) exit 7;; esac
case "$*" in
 *'--model local.gguf --offline --no-mmproj --gpu-layers 0 --reasoning off --reasoning-budget 0 --chat-template-kwargs {"enable_thinking":false}'*) ;;
 *) exit 8;;
esac
for prompt do :; done
grep -q 'solar panels' "$prompt"
cd "$(dirname "$0")"
` + action + `
echo 'banner'
echo '{"candidates":["Team meeting","Solar panels","Lunar budget"],"best_title":"Lunar budget"}'
echo 'Exiting...'
`
	if err := os.WriteFile(filepath.Join(dir, "llama-cli"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	old, mem := verifiedTitleModel, titleMemory
	t.Cleanup(func() { verifiedTitleModel, titleMemory = old, mem })
	titleMemory = func() int { return 4096 }
	verifiedTitleModel = func(context.Context, string) (string, error) { return "local.gguf", nil }
	return dir
}

func TestStandaloneTitle(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		success      bool
	}{
		{"standalone", "", true},
		{"untitled", "", true},
		{"cancelled", "", false},
		{"user", "", false},
		{"rename", `echo '{"kind":"meeting","titleSource":"user","title":"Custom"}' > cassini.json`, false},
		{"clear", `echo '{"kind":"meeting"}' > cassini.json`, false},
		{"stale", `echo '{"version":"transcript.words.v1","segments":[]}' > transcript.words.v1.json`, false},
		{"failed", "exit 1", false},
		{"busy", "", false},
		{"missing", "", false},
		{"pressure", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeTitleCLI(t, tc.action)
			path := filepath.Join(dir, "cassini.json")
			original := `{"kind":"meeting","state":"ready","title":"Draft","titleSource":"automatic","titleDate":"2026-12-15","future":42}`
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc.name {
			case "cancelled":
				cancel()
			case "user":
				original = `{"kind":"meeting","titleSource":"user","title":"My title","titleGeneration":"instant"}`
			case "untitled":
				original = `{"kind":"meeting","state":"ready","future":42}`
			}
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, speakersDefaultTranscript), []byte(`{"version":"transcript.words.v1","segments":[{"text":"solar panels for the team meeting"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "busy":
				unlock, err := transcribe.LockModelRuntime(t.Context(), dir)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			case "missing":
				verifiedTitleModel = func(context.Context, string) (string, error) { return "", os.ErrNotExist }
			case "pressure":
				titleMemory = func() int { return 0 }
			}
			var stderr bytes.Buffer
			code := Run(ctx, []string{"meetings", "refine-title", dir}, io.Discard, &stderr)
			if (code == 0) != tc.success || (tc.name == "cancelled" && code != 130) {
				t.Fatalf("code %d: %s", code, stderr.String())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err = json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "standalone", "untitled":
				bundle, ok, err := LoadMeetingBundle(dir)
				if err != nil || !ok || bundle.Manifest.Title != "Solar panels" || m["titleSource"] != "automatic" || m["titleGeneration"] != "refined" || m["titleDate"] != nil || m["future"] != float64(42) {
					t.Fatal(string(raw))
				}
			case "rename":
				if m["titleSource"] != "user" || m["title"] != "Custom" {
					t.Fatal(string(raw))
				}
			case "clear":
				if m["title"] != nil {
					t.Fatal(string(raw))
				}
			default:
				if string(raw) != original {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func TestProtectedTitle(t *testing.T) {
	for _, fields := range []string{`"titleSource":"user","titleGeneration":"instant"`, `"title":"Original"`, `"automaticTitle":"Capture"`, `"title":"Old","titleSource":"meeting-window"`, `"state":"building"`} {
		if eligibleTitle([]byte(`{"kind":"meeting",` + fields + `}`)) {
			t.Fatal(fields)
		}
	}
}

func TestTitleInstallGates(t *testing.T) {
	dir := fakeTitleCLI(t, "exit 1")
	t.Setenv("CASSINI_CACHE_ROOT", filepath.Join(dir, "llama-cli")) // never permit a download in this test
	titleMemory = func() int { return 1 }
	var stderr bytes.Buffer
	run := func() int {
		stderr.Reset()
		return Run(t.Context(), []string{"models", "install-title"}, io.Discard, &stderr)
	}
	if run() == 0 || !strings.Contains(stderr.String(), "RAM") {
		t.Fatal(stderr.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-cli"), []byte("#!/bin/sh\necho 'version: 1234'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if run() == 0 || !strings.Contains(stderr.String(), "12847") {
		t.Fatal(stderr.String())
	}
}

func TestInterruptTitleGeneration(t *testing.T) {
	for _, reason := range []string{"cancel", "deadline", "transcription"} {
		t.Run(reason, func(t *testing.T) {
			dir := fakeTitleCLI(t, `sh -c 'sleep 15 & echo "$!" > started; wait'`)
			timeout := 8 * time.Second
			if reason == "deadline" {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := inferLocalTitle(ctx, "solar panels")
				result <- err
			}()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
					break
				}
				select {
				case err := <-result:
					t.Fatalf("exited before generation: %v", err)
				case <-ctx.Done():
					t.Fatal("generation did not start")
				case <-tick.C:
				}
			}
			waitCtx, stop := context.WithTimeout(t.Context(), 4*time.Second)
			defer stop()
			switch reason {
			case "cancel":
				cancel()
			case "transcription":
				release, err := transcribe.LockModelRuntime(waitCtx, dir)
				if err != nil {
					t.Fatal(err)
				}
				release()
			}
			select {
			case err := <-result:
				switch reason {
				case "cancel":
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				case "deadline":
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
				case "transcription":
					if err == nil || !strings.Contains(err.Error(), "yielding") {
						t.Fatal(err)
					}
				}
			case <-waitCtx.Done():
				t.Fatal("wrapper held the runtime after interruption")
			}
			release, err := transcribe.TryLockModelRuntime(waitCtx, dir)
			if err != nil || release == nil {
				t.Fatalf("runtime still locked: %v", err)
			}
			release()
		})
	}
}

func TestTitleInstallDownloadPolicy(t *testing.T) {
	fakeTitleCLI(t, "exit 1")
	t.Setenv("CASSINI_DISALLOW_MODEL_DOWNLOAD", "1")
	t.Setenv("CASSINI_MODEL_MIRROR", "http://127.0.0.1:1")
	var stderr bytes.Buffer
	if code := Run(t.Context(), []string{"models", "install-title"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "downloads are disabled") {
		t.Fatalf("code %d: %s", code, stderr.String())
	}
}
