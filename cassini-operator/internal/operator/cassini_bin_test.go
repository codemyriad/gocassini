package operator

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// testCassiniBin is the recorder CLI the test runtime runs, built once per
// test process. bin/cassini, the wrapper developers use, runs `go build -o`
// on every call, which re-links the whole binary: on a CI runner busy with
// the -race suite one call took longer than the operator's 15 s deadline
// for listing templates, and the settings tests failed now and then. When
// the build fails the tests fall back to the wrapper, as before.
var (
	testCassiniOnce sync.Once
	testCassiniDir  string
	testCassiniPath string
)

func testCassiniBin(repoRoot string) string {
	testCassiniOnce.Do(func() {
		module, err := filepath.Abs(filepath.Join(repoRoot, "cassini-go-recorder"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "test cassini binary: %v; using bin/cassini\n", err)
			return
		}
		dir, err := os.MkdirTemp("", "cassini-operator-test-bin-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "test cassini binary: %v; using bin/cassini\n", err)
			return
		}
		out := filepath.Join(dir, "cassini")
		if msg, err := exec.Command("go", "-C", module, "build", "-o", out, "./cmd/cassini").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "test cassini binary: build failed (%v): %s; using bin/cassini\n", err, msg)
			_ = os.RemoveAll(dir)
			return
		}
		testCassiniDir, testCassiniPath = dir, out
	})
	if testCassiniPath == "" {
		return filepath.Join(repoRoot, "bin", "cassini")
	}
	return testCassiniPath
}

func TestMain(m *testing.M) {
	code := m.Run()
	if testCassiniDir != "" {
		_ = os.RemoveAll(testCassiniDir)
	}
	os.Exit(code)
}
