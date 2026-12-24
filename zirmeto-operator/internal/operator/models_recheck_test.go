package operator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readyEmbeddingModelJob installs the topics model's inventory entry and a
// job for it that is ready, as after an earlier start.
func readyEmbeddingModelJob(t *testing.T, rt *Runtime) modelJob {
	t.Helper()
	supported := true
	m := modelInfo{ID: defaultEmbeddingModel, Kind: modelKindEmbedding, Revision: strings.Repeat("e", 64), Installed: true, Ready: true, Device: deviceCPU, RuntimeSupported: &supported}
	raw, _ := json.Marshal([]modelInfo{m})
	if err := os.WriteFile(filepath.Join(rt.cfg.ModelCacheRoot, "inventory.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	job, err := rt.enqueueModel(context.Background(), m, deviceCPU)
	if err != nil {
		t.Fatal(err)
	}
	job.State = "ready"
	if err := rt.updateModelJob(job); err != nil {
		t.Fatal(err)
	}
	return job
}

func queuedRecheck(t *testing.T, rt *Runtime) modelJob {
	t.Helper()
	rt.recheckEmbeddingModel()
	jobs, err := rt.modelJobs(context.Background())
	if err != nil || len(jobs) != 1 || jobs[0].State != "queued" {
		t.Fatalf("the recheck was not queued: %+v %v", jobs, err)
	}
	return jobs[0]
}

// runRecheck runs the job with a bound, so a check that waits fails the test
// instead of hanging it.
func runRecheck(t *testing.T, rt *Runtime, job modelJob) bool {
	t.Helper()
	result := make(chan bool, 1)
	go func() { result <- rt.runModelJob(job) }()
	select {
	case deferred := <-result:
		return deferred
	case <-time.After(3 * time.Second):
		rt.cancel()
		<-result
		t.Fatal("the recheck waited")
		return false
	}
}

// The startup recheck of a ready topics model does not wait for memory or
// hold the build gate while it waits, and leaves no error on a ready model.
func TestEmbeddingModelRecheckGivesWayAndStaysReady(t *testing.T) {
	t.Setenv("CASSINI_BUILD_MEM_WAIT_SECS", "1")
	rt := modelTestRuntime(t)
	readyEmbeddingModelJob(t, rt)

	probeAvailableMem = func() int { return 100 }
	if !runRecheck(t, rt, queuedRecheck(t, rt)) {
		t.Fatal("a recheck short of memory was not put off")
	}
	assertReadyModelJob(t, rt, "short of memory")
	if !rt.buildExecutionMu.TryLock() {
		t.Fatal("the build gate is still held")
	}

	// A build holds the gate: the recheck does not queue behind it.
	probeAvailableMem = func() int { return 1 << 20 }
	if !runRecheck(t, rt, queuedRecheck(t, rt)) {
		t.Fatal("a recheck behind a build was not put off")
	}
	rt.buildExecutionMu.Unlock()
	assertReadyModelJob(t, rt, "behind a build")

	// With room, the recheck runs the check.
	if runRecheck(t, rt, queuedRecheck(t, rt)) {
		t.Fatal("a recheck with room was put off")
	}
	assertReadyModelJob(t, rt, "after the check")
}

// An install, unlike a recheck, still waits for memory and reports it.
func TestModelInstallStillWaitsForMemory(t *testing.T) {
	t.Setenv("CASSINI_BUILD_MEM_WAIT_SECS", "1")
	rt := modelTestRuntime(t)
	job := readyEmbeddingModelJob(t, rt)
	job.State = "queued"
	if err := rt.updateModelJob(job); err != nil {
		t.Fatal(err)
	}
	probeAvailableMem = func() int { return 100 }
	if rt.runModelJob(job) {
		t.Fatal("an install was put off as a recheck")
	}
	if failed := awaitModelState(t, rt, "failed"); !strings.Contains(failed.Error, "memory") {
		t.Fatalf("error: %+v", failed)
	}
}

func assertReadyModelJob(t *testing.T, rt *Runtime, when string) {
	t.Helper()
	jobs, err := rt.modelJobs(context.Background())
	if err != nil || len(jobs) != 1 || jobs[0].State != "ready" || jobs[0].Error != "" {
		t.Fatalf("%s: %+v %v", when, jobs, err)
	}
}
