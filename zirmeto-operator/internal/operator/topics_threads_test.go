package operator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setTopicThreads(s *topicsService, n int) {
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Threads = n
	s.rt.setSettings(settings)
}

// An embed with no thread count set uses at most four threads within the
// CPU budget a transcription gets, so it leaves the reserve free too.
func TestTopicsEmbedThreadsLeaveTheCPUReserve(t *testing.T) {
	s, _ := newTopicsTestService(t)
	orig := probeOnlineCPUs
	t.Cleanup(func() { probeOnlineCPUs = orig })
	cases := []struct {
		name          string
		cpus, setting int
		reserve, env  string
		want          int
	}{
		{"one core", 1, 0, "", "", 1},
		{"two cores keep one free", 2, 0, "", "", 1},
		{"four cores keep one free", 4, 0, "", "", 3},
		{"eight cores keep two free and stop at four", 8, 0, "", "", 4},
		{"a larger reserve", 8, 0, "6", "", 2},
		{"no reserve", 4, 0, "0", "", 4},
		{"the administrator's count is used as it is", 4, 4, "", "", 4},
		{"the administrator's count may exceed four", 16, 12, "", "", 12},
		{"the setting comes before the environment", 4, 2, "", "8", 2},
		{"the CLI reads its own environment variable", 4, 0, "", "8", 0},
		{"cores that cannot be counted leave the CLI its default", 0, 0, "", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			probeOnlineCPUs = func() int { return c.cpus }
			t.Setenv("CASSINI_BUILD_CPU_RESERVE", c.reserve)
			t.Setenv(envTopicsThreads, c.env)
			setTopicThreads(s, c.setting)
			if got := s.embedThreads(); got != c.want {
				t.Fatalf("embedThreads = %d, want %d", got, c.want)
			}
		})
	}
}

// Both commands that load the model are told the count: the meeting embed
// and the embed of the definitions.
func TestTopicsCLIIsToldItsThreads(t *testing.T) {
	s, cli := newTopicsTestService(t)
	orig := probeOnlineCPUs
	t.Cleanup(func() { probeOnlineCPUs = orig })
	probeOnlineCPUs = func() int { return 4 }
	t.Setenv("CASSINI_BUILD_CPU_RESERVE", "")
	t.Setenv(envTopicsThreads, "")
	// Record each command line, then run the usual stand-in.
	wrapper := filepath.Join(t.TempDir(), "cassini")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> \"$FAKE_TOPICS_DIR/args\"\nexec %q \"$@\"\n", s.rt.cfg.CassiniBin)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.rt.cfg.CassiniBin = wrapper
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	if !s.runOnce(context.Background()) {
		t.Fatal("nothing ran")
	}
	raw, err := os.ReadFile(filepath.Join(cli.dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "topics" || (fields[1] != "embed" && fields[1] != "embed-texts") {
			continue
		}
		seen[fields[1]] = true
		if !strings.Contains(line+" ", " --threads 3 ") {
			t.Errorf("%s ran without --threads 3 on four cores: %s", fields[1], line)
		}
	}
	if !seen["embed"] || !seen["embed-texts"] {
		t.Fatalf("commands run: %v\n%s", seen, raw)
	}
}
