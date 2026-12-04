package operator

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
)

// lockedBuffer collects a logger's output from several goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureTopicsLog(s *topicsService) *lockedBuffer {
	out := &lockedBuffer{}
	s.logger = log.New(out, "", 0)
	return out
}

// The operator log goes into support bundles, which an administrator
// downloads. It says that a meeting was read, not how many topics it matched.
func TestTopicsLogHoldsNoSuggestionCountPerMeeting(t *testing.T) {
	s, _ := newTopicsTestService(t)
	out := captureTopicsLog(s)
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	if !s.runOnce(context.Background()) {
		t.Fatal("nothing ran")
	}
	logged := out.String()
	if !strings.Contains(logged, "job-a.opus done") {
		t.Fatalf("the log does not say the meeting was read:\n%s", logged)
	}
	for _, word := range []string{"qualifying", "topics=", "suggest"} {
		if strings.Contains(logged, word) {
			t.Fatalf("the log carries %q:\n%s", word, logged)
		}
	}
}

// A refitted gate is logged without how many verdicts it rests on or how
// well it did on them.
func TestTopicsGateLogHoldsNoVerdictCounts(t *testing.T) {
	f := newGateFixture(t)
	out := captureTopicsLog(f.s)
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", true)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "review", true)
	}
	if err := f.s.fitGates(context.Background(), f.v); err != nil {
		t.Fatal(err)
	}
	logged := out.String()
	if !strings.Contains(logged, "topic tag_x: gate") {
		t.Fatalf("the refit is not logged:\n%s", logged)
	}
	for _, word := range []string{"verdict", "held out", "global"} {
		if strings.Contains(logged, word) {
			t.Fatalf("the log carries %q:\n%s", word, logged)
		}
	}
}
