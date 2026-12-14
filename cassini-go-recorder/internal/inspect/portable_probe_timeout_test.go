package inspect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An ffprobe that does not answer ends at probeTimeout instead of holding its
// caller for good.
func TestProbePortableAudioIsBounded(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "ffprobe"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	defer func(was time.Duration) { probeTimeout = was }(probeTimeout)
	probeTimeout = 200 * time.Millisecond
	started := time.Now()
	_, err := probePortableAudio(t.Context(), filepath.Join(bin, "meeting.opus"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the probe took %s", took)
	}
}
