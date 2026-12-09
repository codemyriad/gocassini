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
// one waits for it), six Talk checks at most, then stop — fewer when Talk keeps
// rejecting the recording secret (startupAuthRejectedLimit). Only findings that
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

// startupAuthRejectedLimit caps how many rejected recording-secret requests
// the boot check and its retries may send between them. Talk counts every
// rejection of the recording secret on signaling/settings against Nextcloud's
// brute-force protection, per IP: past a few, Nextcloud slows and then refuses
// that endpoint for the operator's address — the one the recorder joins real
// calls through. A secret Talk is still reloading after a restart is accepted
// within a retry or two; one that is still rejected after that is wrong, and
// asking again only spends the budget the recorder needs.
const startupAuthRejectedLimit = 3

// retryTalkReadinessAfterStartup re-runs the Talk probe on the schedule above
// while its last result fails for a reason waiting can change. It stops at the
// first result that does not, when the schedule runs out, when ctx ends, or
// once the recording secret has been rejected startupAuthRejectedLimit times.
//
// Somebody else's Talk check during a wait (an administrator's Check again) is
// judged like one of ours: a pass, or a fault waiting cannot fix, stands and
// ends the retries; a result that still looks like a slow start lets them go
// on, from the next delay. A saved setup edit clears the findings without
// probing, so the next retry runs against the new setup. Every re-run takes
// checkMu like any other check, so it never overlaps one, and setup edits wait
// for it.
func (rt *Runtime) retryTalkReadinessAfterStartup(ctx context.Context, scope readinessScope) {
	s := &rt.recordingSetup
	scope = readinessScope{talk: true, keepTestRoom: scope.keepTestRoom}
	rejections := 0
	s.mu.Lock()
	last := s.talkRuns
	if talkAuthRejected(s.checks) {
		rejections++
	}
	retry := talkRetryWanted(s.checks, rejections)
	s.mu.Unlock()
	for attempt, delay := range startupTalkRetryDelays {
		if !retry {
			break
		}
		if !startupTalkRetryWait(ctx, delay) {
			return
		}
		s.checkMu.Lock()
		s.mu.Lock()
		// A zero checkedAt is a setup edit that cleared the findings, whether
		// or not somebody checked before it: retry against the new setup.
		if s.talkRuns != last && !s.checkedAt.IsZero() {
			last = s.talkRuns
			if talkAuthRejected(s.checks) {
				rejections++
			}
			retry = talkRetryWanted(s.checks, rejections)
			s.mu.Unlock()
			s.checkMu.Unlock()
			if !retry {
				rt.logger.Printf("readiness: Talk checked by someone else, automatic retries stopped")
				return
			}
			rt.logger.Printf("readiness: Talk checked by someone else and still failing, automatic retries go on")
			continue
		}
		s.mu.Unlock()
		rt.logger.Printf("readiness: Talk check failed at startup, retrying (%d/%d)", attempt+1, len(startupTalkRetryDelays))
		rt.runReadinessProbesLocked(ctx, scope)
		s.mu.Lock()
		if s.talkRuns != last {
			last = s.talkRuns
			if talkAuthRejected(s.checks) {
				rejections++
			}
			retry = talkRetryWanted(s.checks, rejections)
		}
		s.mu.Unlock()
		s.checkMu.Unlock()
	}
	if retry {
		rt.logger.Printf("readiness: Talk check still failing after automatic retries; waiting for an administrator")
	} else if rejections >= startupAuthRejectedLimit {
		rt.logger.Printf("readiness: Talk keeps rejecting the recording secret; automatic retries stopped before Nextcloud throttles it")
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

// talkRetryWanted says the stored Talk findings are worth another automatic
// look, given how many times the recording secret has been rejected so far.
func talkRetryWanted(checks []readinessCheck, rejections int) bool {
	if talkAuthRejected(checks) && rejections >= startupAuthRejectedLimit {
		// Another probe would send the rejected secret again, whatever else
		// it is retried for.
		return false
	}
	return talkChecksFailing(checks)
}

func talkAuthRejected(checks []readinessCheck) bool {
	for _, c := range checks {
		if c.Code == "recording_auth_rejected" {
			return true
		}
	}
	return false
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
// is loaded (a wrong recording secret looks the same, so those retries are
// capped by startupAuthRejectedLimit), Talk or its conversations not yet available, a signaling server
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
