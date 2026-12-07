package operator

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// topicsCommandInstall is an install's data directory as the topic commands
// see it from a shell: the preview unlocked or not, and settings.json holding
// settings ("" writes none).
func topicsCommandInstall(t *testing.T, unlocked bool, settings string) *Runtime {
	t.Helper()
	rt := &Runtime{cfg: Config{DBPath: filepath.Join(t.TempDir(), "jobs.sqlite3")}}
	annotations, err := openAnnotationStore(sidecarPath(rt.cfg.DBPath, annotationsStoreFilename), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := newTopicsStore(annotations).setTopicsPreviewUnlocked(context.Background(), unlocked); err != nil {
		t.Fatal(err)
	}
	annotations.Close()
	if settings != "" {
		if err := os.WriteFile(settingsPath(rt.cfg), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rt
}

func topicsCommandQueued(t *testing.T, rt *Runtime) int {
	t.Helper()
	annotations, err := openAnnotationStore(sidecarPath(rt.cfg.DBPath, annotationsStoreFilename), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer annotations.Close()
	var n int
	if err := annotations.db.QueryRow(`SELECT COUNT(*) FROM topic_meeting`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Like the Settings button, the command queues nothing while suggestions are
// switched off: the work would wait unseen and start all at once on the day
// someone switches them on.
func TestBackfillTopicsRefusesWhileSwitchedOff(t *testing.T) {
	for name, tc := range map[string]struct {
		settings string
		refusal  string
	}{
		"no settings saved":       {"", "switched off in Settings"},
		"switched off":            {`{"topic_suggestions":{"enabled":false}}`, "switched off in Settings"},
		"settings cannot be read": {`{not json`, "read settings"},
		// Switched on, the command goes on to the archive, which is not
		// reachable here.
		"switched on": {`{"topic_suggestions":{"enabled":true}}`, "read owner recording inventory"},
	} {
		t.Run(name, func(t *testing.T) {
			rt := topicsCommandInstall(t, true, tc.settings)
			t.Setenv(envNextcloudURL, "http://127.0.0.1:9")
			t.Setenv(envAppSecret, "secret")
			t.Setenv(envAppID, "gocassini")
			t.Setenv(envAppPersistentStorage, "")
			t.Setenv("CASSINI_OPERATOR_DB_PATH", rt.cfg.DBPath)
			t.Setenv("CASSINI_BIN", topicsPreviewCassiniBin(t, rt))
			var stdout, stderr bytes.Buffer
			code := runBackfillTopics(context.Background(), nil, &stdout, &stderr)
			if code != 3 || !strings.Contains(stderr.String(), tc.refusal) || !strings.Contains(stderr.String(), "nothing was queued") {
				t.Fatalf("%d %q %q", code, stdout.String(), stderr.String())
			}
			if n := topicsCommandQueued(t, rt); n != 0 {
				t.Fatalf("queued %d meetings", n)
			}
		})
	}
}

// settings.json only chooses the closing sentence of on and off: when it
// cannot be read, the lock still changes and the command says it did.
func TestTopicsPreviewCommandWithUnreadableSettings(t *testing.T) {
	rt := topicsCommandInstall(t, false, `{not json`)
	code, out, errOut := topicsPreviewCLI(t, rt, "on")
	if code != 0 || !strings.HasPrefix(out, "Unlocked.") || !strings.Contains(errOut, "read settings") {
		t.Fatalf("on: %d %q %q", code, out, errOut)
	}
	if code, out, _ := topicsPreviewCLI(t, rt, "status"); code != 1 || out != "" {
		t.Fatalf("status with unreadable settings: %d %q", code, out)
	}
	annotations, err := openAnnotationStore(sidecarPath(rt.cfg.DBPath, annotationsStoreFilename), nil)
	if err != nil {
		t.Fatal(err)
	}
	unlocked, err := annotations.topicsPreviewUnlocked(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	annotations.Close()
	if !unlocked {
		t.Fatal("not unlocked")
	}
	code, out, errOut = topicsPreviewCLI(t, rt, "off")
	if code != 0 || !strings.HasPrefix(out, "Locked.") || !strings.Contains(errOut, "read settings") {
		t.Fatalf("off: %d %q %q", code, out, errOut)
	}
}
