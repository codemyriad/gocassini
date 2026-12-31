package operator

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// talkProbeFailingFor answers like Talk during a slow Nextcloud start: the
// first `failures` checks are rejected, every later one passes. It also clears
// the coalescing window, which the real schedule's delays are far above.
func talkProbeFailingFor(rt *Runtime, failures int32, calls *atomic.Int32) func(context.Context, string) ([]readinessCheck, error) {
	return talkProbeFailingWith(rt, failures, "recording_auth_rejected", calls)
}

// talkProbeFailingWith is talkProbeFailingFor with the failing row's code
// chosen: warn for the nextcloud_* codes, as the recorder reports them.
func talkProbeFailingWith(rt *Runtime, failures int32, code string, calls *atomic.Int32) func(context.Context, string) ([]readinessCheck, error) {
	state := "needs_action"
	if strings.HasPrefix(code, "nextcloud_") {
		state = "warn"
	}
	return func(ctx context.Context, room string) ([]readinessCheck, error) {
		n := calls.Add(1)
		rt.recordingSetup.mu.Lock()
		rt.recordingSetup.probedAt = nil
		rt.recordingSetup.mu.Unlock()
		if failures < 0 || n <= failures {
			return []readinessCheck{{ID: "talk.discovery", State: state, Code: code, Message: "failing"}}, nil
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
	rt.recordingSetup.probe = talkProbeFailingWith(rt, -1, "nextcloud_timeout", &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())

	if got := calls.Load(); got != 4 {
		t.Fatalf("probes = %d, want 4 (boot plus one per scheduled retry)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "warn" {
		t.Fatalf("state = %q, want warn to stand", got)
	}
}

func TestStartupTalkRetriesStopBeforeNextcloudThrottlesARejectedSecret(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, -1, &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != startupCostlyFailureLimit {
		t.Fatalf("probes = %d, want %d: each one is a failed login to Nextcloud's brute-force protection", got, startupCostlyFailureLimit)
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

// onStartupTalkRetry runs act at the moment each scheduled retry would fire,
// before the retry takes checkMu, instead of racing a timer.
func onStartupTalkRetry(t *testing.T, act func(attempt int)) {
	t.Helper()
	saved := startupTalkRetryWait
	attempt := 0
	startupTalkRetryWait = func(ctx context.Context, _ time.Duration) bool {
		act(attempt)
		attempt++
		return ctx.Err() == nil
	}
	t.Cleanup(func() { startupTalkRetryWait = saved })
}

func TestStartupTalkRetriesStopBeforeNextcloudThrottlesAMissingRoom(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	// The test conversation was deleted; the boot scope keeps its URL, so
	// every probe asks Talk for the same unknown token, and Talk throttles
	// each 404 under talkRoomToken.
	rt.recordingSetup.probe = talkProbeFailingWith(rt, -1, "talk_or_room_unavailable", &calls)

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != startupCostlyFailureLimit {
		t.Fatalf("probes = %d, want %d", got, startupCostlyFailureLimit)
	}
}

func TestEveryRejectedAdministratorCheckCountsAgainstTheThrottleBudget(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, -1, &calls)
	// Two Check clicks in the first wait, both rejected: with the boot check
	// that is the whole budget, though the loop sees only one change.
	onStartupTalkRetry(t, func(attempt int) {
		if attempt == 0 {
			rt.checkRecordingReadiness(context.Background())
			rt.checkRecordingReadiness(context.Background())
		}
	})

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != startupCostlyFailureLimit {
		t.Fatalf("probes = %d, want %d (boot and two clicks, no retry of its own)", got, startupCostlyFailureLimit)
	}
}

func TestTalkRetryWantedCapsCostlyFailures(t *testing.T) {
	row := func(state, code string) []readinessCheck {
		return []readinessCheck{{ID: "talk.discovery", State: state, Code: code}}
	}
	for _, tc := range []struct {
		code   string
		state  string
		costly int
		want   bool
	}{
		{"recording_auth_rejected", "needs_action", startupCostlyFailureLimit - 1, true},
		{"recording_auth_rejected", "needs_action", startupCostlyFailureLimit, false},
		{"talk_or_room_unavailable", "needs_action", startupCostlyFailureLimit, false},
		{"test_room_unavailable", "needs_action", startupCostlyFailureLimit - 1, true},
		{"test_room_unavailable", "needs_action", startupCostlyFailureLimit, false},
		// Nextcloud not answering costs nothing: the whole schedule runs.
		{"nextcloud_timeout", "warn", startupCostlyFailureLimit + 5, true},
	} {
		if got := talkRetryWanted(row(tc.state, tc.code), tc.costly); got != tc.want {
			t.Errorf("talkRetryWanted(%s, costly=%d) = %v, want %v", tc.code, tc.costly, got, tc.want)
		}
	}
}

func TestPassingAdministratorCheckEndsStartupTalkRetries(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingWith(rt, 1, "nextcloud_timeout", &calls)
	// Check again, pressed while the loop waits for its first retry, passes:
	// that verdict stands and nothing is left to retry.
	onStartupTalkRetry(t, func(attempt int) {
		if attempt == 0 {
			rt.checkRecordingReadiness(context.Background())
		}
	})

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 2 {
		t.Fatalf("probes = %d, want 2 (boot and the administrator's)", got)
	}
}

func TestFailingAdministratorCheckKeepsStartupTalkRetries(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingWith(rt, 2, "nextcloud_timeout", &calls)
	// Check again, pressed ten seconds after a restart, meets the same slow
	// Nextcloud as the boot check. It is no reason to stop: the retries go on
	// from the next delay, without probing again straight after it.
	onStartupTalkRetry(t, func(attempt int) {
		if attempt == 0 {
			rt.checkRecordingReadiness(context.Background())
		}
	})

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 3 {
		t.Fatalf("probes = %d, want 3 (boot, the administrator's, one passing retry)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "passed" {
		t.Fatalf("state after retries = %q, want passed", got)
	}
}

func TestSetupEditDoesNotEndStartupTalkRetries(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingFor(rt, 1, &calls)
	// The administrator corrects the internal secret during the first wait
	// and saves without pressing Check. The save clears the findings; it is
	// not a verdict, so the retry still runs, against the new setup.
	onStartupTalkRetry(t, func(attempt int) {
		if attempt == 0 {
			putRecordingSetup(t, rt, `{"internal_secret":"corrected"}`, 200)
		}
	})

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 2 {
		t.Fatalf("probes = %d, want 2 (boot, then the retry after the save)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "passed" {
		t.Fatalf("state after retry = %q, want passed", got)
	}
}

func TestSetupEditAfterAdministratorCheckRetriesTheNewSetup(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = talkProbeFailingWith(rt, 2, "nextcloud_timeout", &calls)
	// Within one wait the administrator presses Check, then saves a corrected
	// secret, which clears that check's findings. Nothing has checked the new
	// setup, so the next retry does.
	onStartupTalkRetry(t, func(attempt int) {
		if attempt == 0 {
			rt.checkRecordingReadiness(context.Background())
			putRecordingSetup(t, rt, `{"internal_secret":"corrected"}`, 200)
		}
	})

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 3 {
		t.Fatalf("probes = %d, want 3 (boot, the administrator's, the retry of the new setup)", got)
	}
	if got := talkDiscoveryState(t, rt); got != "passed" {
		t.Fatalf("state after retry = %q, want passed", got)
	}
}

func TestStartupTalkRetriesSkipFindingsWaitingCannotChange(t *testing.T) {
	rt, cleanup := readinessRuntime(t)
	defer cleanup()
	putRecordingSetup(t, rt, `{"internal_secret":"internal","test_room_url":"https://cloud.test/call/testroom"}`, 200)
	shortTalkRetries(t, time.Millisecond, time.Millisecond)
	var calls atomic.Int32
	rt.recordingSetup.probe = func(ctx context.Context, room string) ([]readinessCheck, error) {
		calls.Add(1)
		rt.recordingSetup.mu.Lock()
		rt.recordingSetup.probedAt = nil
		rt.recordingSetup.mu.Unlock()
		return []readinessCheck{
			{ID: "talk.discovery", State: "passed", Code: "recording_authenticated", Message: "connected"},
			{ID: "talk.hpb", State: "needs_action", Code: "hpb_disabled", Message: "no HPB"},
		}, nil
	}

	rt.checkRecordingReadinessScoped(context.Background(), startupScope())
	rt.retryTalkReadinessAfterStartup(context.Background(), startupScope())
	if got := calls.Load(); got != 1 {
		t.Fatalf("probes = %d, want only the boot check: no HPB is not a slow start", got)
	}
}

func TestTalkFindingMayRecover(t *testing.T) {
	for code, want := range map[string]bool{
		"nextcloud_unreachable":         true,
		"nextcloud_timeout":             true,
		"recording_auth_rejected":       true,
		"talk_or_room_unavailable":      true,
		"test_room_unavailable":         true,
		"probe_failed":                  true,
		"signaling_mode_unknown":        true,
		"signaling_unreachable":         true,
		"signaling_handshake_failed":    true,
		"nextcloud_unexpected_response": true,
		"nextcloud_tls_untrusted":       false,
		"signaling_backend_rejected":    false,
		"hpb_disabled":                  false,
		"recording_secret_missing":      false,
		"talk_backend_url_invalid":      false,
		"hpb_declared_unverified":       false,
	} {
		if got := talkFindingMayRecover(code); got != want {
			t.Errorf("talkFindingMayRecover(%q) = %v, want %v", code, got, want)
		}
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
