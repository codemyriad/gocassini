package zirmeto

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindRepoRootFrom(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	start := filepath.Join(root, "zirmeto-go-recorder", "internal", "zirmeto")
	if err := os.MkdirAll(filepath.Join(root, "zirmeto-go-recorder"), 0o755); err != nil {
		t.Fatalf("mkdir zirmeto-go-recorder: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "zirmeto-viewer"), 0o755); err != nil {
		t.Fatalf("mkdir viewer: %v", err)
	}
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatalf("mkdir start dir: %v", err)
	}

	got, err := findRepoRootFrom(start)
	if err != nil {
		t.Fatalf("findRepoRootFrom: %v", err)
	}
	if got != root {
		t.Fatalf("unexpected repo root: got=%q want=%q", got, root)
	}
}
