package operator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// talkProbeFailingFor answers like Talk during a slow Nextcloud start: the
// first `failures` checks are rejected, every later one passes. It also clears
// the coalescing window, which the real schedule's delays are far above.
func talkProbeFailingFor(rt *Runtime, failures int32, calls *atomic.Int32) func(context.Context, string) ([]readinessCheck, error) {
	return func(ctx context.Context, room string) ([]readinessCheck, error) {
		n := calls.Add(1)
		rt.recordingSetup.mu.Lock()
		rt.recordingSetup.probedAt = nil
		rt.recordingSetup.mu.Unlock()
		if failures < 0 || n <= failures {
			return []readinessCheck{{ID: "talk.discovery", State: "needs_action", Code: "recording_auth_rejected", Message: "rejected"}}, nil
		}
		return []readinessCheck{{ID: "talk.discovery", State: "passed", Code: "recording_authenticated", Message: "connected"}}, nil
	}
}

func shortTalkRetries(t *testing.T, delays ...time.Duration) {
	t.Helper()
	saved := startupTalkRetryDelays
	startupTalkRetryDelays = delays
	t.Cleanup(func() { startupTalkRetryDelays = saved })
}

func talkDiscoveryState(t *testing.T, rt *Runtime) string {
	t.Helper()
	for _, c := range rt.readiness(context.Background()).Checks {
		if c.ID == "talk.discovery" {
			return c.State
		}
	}
	t.Fatal("no talk.discovery row")
	return ""
}

func startupScope() readinessScope {
	scope := allReadinessScopes()
	scope.storage = false
	scope.keepTestRoom = true
	return scope
}

func TestStartupTalkCheckRetriesUntilNextcloudAnswers(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, 2, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	if got := talkDiscoveryState(t, rt); got != "needs_action" {
		t.Fatalf("boot check state = %q, want needs_action", got)
	}
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())

	if got := calls.Load(); got != 3 {
		t.Fatalf("probes = %d, want 3 (boot, one failed retry, one passing retry, then stop)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "passed" {
		t.Fatalf("state after retries = %q, want passed", got)
	}
}

func TestStartupTalkRetriesStopAndKeepAGenuineFailure(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, -1, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())

	if got := calls.Load(); got != 4 {
		t.Fatalf("probes = %d, want 4 (boot plus one per scheduled retry)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "needs_action" {
		t.Fatalf("state = %q, want needs_action to stand", got)
	}
}

func TestStartupTalkRetriesDoNotRunWhenTheBootCheckPassed(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, 0, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 1 {
		t.Fatalf("probes = %d, want only the boot check", got)
	}
}

func TestAdministratorCheckEndsStartupTalkRetries(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, 200*time.Millisecond, 200*time.Millisecond, 200*time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, -1, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	}()
	// Check again, pressed while the loop waits for its first retry. Its
	// result is newer than anything the loop would produce, so it stands.
	time.Sleep(20 * time.Millisecond)
	rt.checkRecordingReadiness(context.Background())
	<-done
	if got := calls.Load(); got != 2 {
		t.Fatalf("probes = %d, want 2 (boot and the administrator's)", got)
	}
}

func TestStartupTalkRetriesEndWithTheOperator(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Hour)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, -1, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.retryTalkReadinessAfterStartup(ctx, startupScope())
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retry loop outlived its context")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("probes = %d, want only the boot check", got)
	}
}
