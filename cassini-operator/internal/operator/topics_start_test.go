package operator

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The vectors can all be made again, so a file SQLite cannot read is replaced
// instead of switching topic suggestions off until someone deletes it.
func TestTopicsAnUnreadableVectorsFileIsReplaced(t *testing.T) {
	rt, _ := newTopicsTestRuntime(t)
	path := topicsVectorsPath(rt.cfg.DBPath)
	garbage := bytes.Repeat([]byte("this is not a database\n"), 400)
	if err := os.WriteFile(path, garbage, 0o644); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	s, err := openTopicsService(rt, ExAppConfig{}, log.New(&logged, "", 0))
	if err != nil || s == nil {
		t.Fatalf("an unreadable vectors file stopped topic suggestions: %v", err)
	}
	t.Cleanup(func() { s.vectors.Close() })
	if s.vectors.generation == "" {
		t.Fatal("the new vectors file has no generation")
	}
	if err := s.vectors.replaceMeeting(context.Background(), "job-a.opus", topicPassageSet{EmbedKey: "k"}); err != nil {
		t.Fatalf("the new vectors file cannot be written: %v", err)
	}
	if !strings.Contains(logged.String(), "cannot be read") {
		t.Fatalf("the log does not say the file was replaced: %q", logged.String())
	}
}

// A vectors file that cannot be reached is not SQLite refusing its content:
// nothing is deleted, and Settings names the vectors file, not the install.
func TestTopicsAVectorsFileThatCannotBeOpenedIsKeptAndNamed(t *testing.T) {
	rt, _ := newTopicsTestRuntime(t)
	path := topicsVectorsPath(rt.cfg.DBPath)
	kept := filepath.Join(path, "kept")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt.startTopics(ExAppConfig{}, log.New(ioDiscard{}, "", 0))
	if rt.topics != nil || rt.topicsOpenErr == nil {
		t.Fatalf("topics = %v, open error = %v", rt.topics, rt.topicsOpenErr)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the unreachable path was removed: %v", err)
	}
	if err := newTopicsStore(rt.annotationReads()).setTopicsPreviewUnlocked(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rt.topicsSettingsHandler(rec, httptest.NewRequest(http.MethodPut, "/settings/topics", strings.NewReader(`{"enabled":true}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "vectors file") || strings.Contains(rec.Body.String(), "Nextcloud app") {
		t.Fatalf("switching on without a vectors file: %d %s", rec.Code, rec.Body)
	}
}

// The publish worker runs before startTopics: the race detector fails this
// test if the hook reads the service without the lock startTopics writes it
// under. The hook keeps running across the start, as a publish might.
func TestStartTopicsIsOrderedWithThePublishHook(t *testing.T) {
	rt, _ := newTopicsTestRuntime(t)
	site := t.TempDir()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			rt.queuePublishedTopics(publishTask{JobID: "job-a", AttemptNumber: 1}, site)
			select {
			case <-stop:
				return
			default:
				time.Sleep(time.Millisecond)
			}
		}
	}()
	time.Sleep(5 * time.Millisecond)
	rt.startTopics(ExAppConfig{}, log.New(ioDiscard{}, "", 0))
	time.Sleep(20 * time.Millisecond)
	close(stop)
	<-done
	if rt.startedTopics() == nil {
		t.Fatal("topic suggestions did not start")
	}
}

// startTopics starts the worker loop: a meeting queued afterwards is read
// with no call from the test.
func TestStartTopicsRunsTheWorkerLoop(t *testing.T) {
	originalMemory := probeAvailableMem
	probeAvailableMem = func() int { return 1 << 20 }
	t.Cleanup(func() { probeAvailableMem = originalMemory })
	rt, cli := newTopicsTestRuntime(t)
	if err := os.MkdirAll(rt.cfg.WorkRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	rt.startTopics(ExAppConfig{}, log.New(ioDiscard{}, "", 0))
	s := rt.startedTopics()
	if s == nil {
		t.Fatal("topic suggestions did not start")
	}
	unlockTopicsPreview(t, s)
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.wakeUp()
	deadline := time.Now().Add(20 * time.Second)
	for topicRow(t, s, name).State != topicStateDone {
		if time.Now().After(deadline) {
			t.Fatalf("the worker loop did not read the meeting: %+v, CLI calls %v", topicRow(t, s, name), cli.calls())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
