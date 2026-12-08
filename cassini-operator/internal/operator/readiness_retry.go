package operator

import (
	"context"
	"time"
)

// startupTalkRetryDelays is how long to wait before each automatic re-run of
// the Talk check after the boot check found it failing.
//
// The boot check races Nextcloud: after an AIO restart or a nightly restore
// the operator is up seconds before Nextcloud is, so Talk answers 401/403 and
// the check records needs_action — a verdict every user then sees as "Recording
// setup isn't finished" until an administrator presses Check again. Nextcloud
// is usually back within a minute, but an upgrade or restore can take several,
// so the delays double from 15s to 4 min: 7m45s of waiting in all, plus up to
// 25s per probe (each holds checkMu, so an administrator's Check pressed during
// one waits for it), six Talk checks at most, then stop. Only findings that
// waiting can change start the retries (see talkFindingMayRecover): a missing
// High Performance Backend or recording secret is reported once, not six
// times. A var so tests can shorten it.
var startupTalkRetryDelays = []time.Duration{
	15 * time.Second,
	30 * time.Second,
	time.Minute,
	2 * time.Minute,
	4 * time.Minute,
}

// retryTalkReadinessAfterStartup re-runs the Talk probe on the schedule above
// while its last result is not a pass. It stops at the first pass, when the
// schedule runs out, when ctx ends, or as soon as somebody else has run the
// Talk check (an administrator's Check again): their result is newer than ours
// and stands, even when a setup edit cleared it again afterwards. A saved
// setup edit alone is not such a check: it clears the findings without
// probing, so the next retry runs against the new setup. The re-run
// takes checkMu like any other check, so it never overlaps one.
func (rt *Runtime) retryTalkReadinessAfterStartup(ctx context.Context, scope readinessScope) {
	s := &rt.recordingSetup
	scope = readinessScope{talk: true, keepTestRoom: scope.keepTestRoom}
	s.mu.Lock()
	last, failing := s.talkRuns, talkChecksFailing(s.checks)
	s.mu.Unlock()
	for attempt, delay := range startupTalkRetryDelays {
		if !failing {
			return
		}
		if !startupTalkRetryWait(ctx, delay) {
			return
		}
		s.checkMu.Lock()
		s.mu.Lock()
		// Counted, not read off checkedAt: a setup edit zeroes checkedAt
		// without running a check, and must neither end the retries nor hide
		// a check that ran before it.
		superseded := s.talkRuns != last
		s.mu.Unlock()
		if superseded {
			s.checkMu.Unlock()
			rt.logger.Printf("readiness: Talk checked by someone else, automatic retries stopped")
			return
		}
		rt.logger.Printf("readiness: Talk check failed at startup, retrying (%d/%d)", attempt+1, len(startupTalkRetryDelays))
		rt.runReadinessProbesLocked(ctx, scope)
		s.mu.Lock()
		last, failing = s.talkRuns, talkChecksFailing(s.checks)
		s.mu.Unlock()
		s.checkMu.Unlock()
	}
	if failing {
		rt.logger.Printf("readiness: Talk check still failing after automatic retries; waiting for an administrator")
	}
}

// startupTalkRetryWait waits out one delay of the schedule and reports
// whether to go on (false when ctx ended first). A var so tests can act at
// the exact moment a retry would fire instead of racing a timer.
var startupTalkRetryWait = func(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// talkChecksFailing says the stored Talk findings are worth another look:
// some row did not pass for a reason a Nextcloud that is still starting
// explains.
func talkChecksFailing(checks []readinessCheck) bool {
	for _, c := range checks {
		if c.State != "passed" && talkFindingMayRecover(c.Code) {
			return true
		}
	}
	return false
}

// talkFindingMayRecover lists the Talk codes a slow Nextcloud start produces:
// Nextcloud not answering, answering 401/403 before Talk's recording backend
// is loaded (a wrong recording secret looks the same, and costs the few
// retries), Talk or its conversations not yet available, a signaling server
// not yet up or not finishing its handshake, or a probe that did not finish.
// Everything else — no High Performance Backend, no recording secret, an
// invalid backend URL, a certificate Cassini does not trust, a signaling
// server that rejects this Nextcloud — is a real configuration answer, which
// waiting does not change.
func talkFindingMayRecover(code string) bool {
	if code == "nextcloud_tls_untrusted" {
		return false
	}
	if nextcloudUnreachableCodes[code] {
		return true
	}
	switch code {
	case "recording_auth_rejected", "talk_or_room_unavailable", "test_room_unavailable",
		"probe_failed", "signaling_mode_unknown", "signaling_unreachable",
		"signaling_handshake_failed":
		return true
	}
	return false
}
