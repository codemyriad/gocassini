package localtitle

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTitleAnchor(t *testing.T) {
	for _, n := range []int{600, 50000, 100000} {
		text := strings.Repeat("語", n) + "middle" + strings.Repeat("è", n)
		if got := anchor(text); got != strings.Repeat("語", 600)+"\n"+strings.Repeat("è", 600) {
			t.Fatal("wrong Unicode anchor")
		}
	}
}
func TestGroundedTitle(t *testing.T) {
	for _, tc := range []struct{ out, want string }{
		{`{"candidates":["Team meeting","Solar panels","Solar panels rollout"],"best_title":"Team meeting"}`, "Solar panels rollout"},
		{`{"candidates":["光伏发电","会议纪要","未提及"],"best_title":"会议纪要"}`, "光伏发电"},
		{`{"candidates":["Team meeting","Solar panels invented","Solar solar"]}`, ""},
		{`{"candidates":["Solar panels rollout","Solar panels","Team meeting"],"best_title":"Solar panels"}`, "Solar panels"},
		{"Team meeting\nSolar panels\nInvented budget", "Solar panels"},
		{`{"candidates":["Solar panels",`, ""},
		{`{"candidates":["Solar\npanels","<think>",""]}`, ""},
	} {
		got, err := best(tc.out, "Team meeting about solar panels rollout 光伏发电 会议纪要")
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q %v", tc.out, got, err)
		}
	}
}

func TestCondensedTitles(t *testing.T) {
	for _, tc := range []struct {
		title, evidence string
		valid           bool
	}{
		{"太陽光パネル導入計画", "太陽光パネルの導入計画", true},
		{"光伏发电安装计划", "讨论光伏发电系统的安装和实施计划", true},
		{"光伏发电投资计划", "讨论光伏发电系统的安装和实施计划", false},
		{"Solar Panel Installation", "solar panels installation", true},
		{"Solar Panel 2026", "solar panels 2025", false},
	} {
		got, err := best(tc.title+"\nTeam meeting\nTeam meeting", tc.evidence)
		if (err == nil) != tc.valid || tc.valid && got != tc.title {
			t.Errorf("%s: %q %v", tc.title, got, err)
		}
	}
}

func TestWrapperLeavesOutputOpen(t *testing.T) {
	cmd := command(t.Context(), "sh", "-c", "sleep 15 & exit 0")
	_, err := cmd.Output()
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("expected bounded pipe wait, got %v", err)
	}
}

func TestProbeTimeout(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "llama-cli"), []byte("#!/bin/sh\nexec sleep 15\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if _, err := Probe(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "--version timed out") {
		t.Fatal(err)
	}
}
