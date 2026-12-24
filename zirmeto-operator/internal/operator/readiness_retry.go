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
// refusing the recording secret or the test conversation
// (startupCostlyFailureLimit). Only findings that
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

// startupCostlyFailureLimit caps how many costly Talk failures (see
// talkCostlyFailure) the boot check and its retries may run into between
// them. Talk counts a rejected recording secret and a conversation token it
// does not know against Nextcloud's brute-force protection on
// signaling/settings, per IP: past a few, Nextcloud slows and then refuses
// that endpoint for the operator's address — the one the recorder joins real
// calls through. A failed test-conversation create may have created one all
// the same, so each retry of it can leave another behind. A secret Talk is
// still reloading after a restart, or a Talk app still loading, is past it
// within a retry or two; one still failing after that is not a slow start,
// and asking again only spends the budget the recorder needs.
const startupCostlyFailureLimit = 3

// retryTalkReadinessAfterStartup re-runs the Talk probe on the schedule above
// while its last result fails for a reason waiting can change. It stops at the
// first result that does not, when the schedule runs out, when ctx ends, or
// once startupCostlyFailureLimit costly failures have been seen.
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
	costly := 0
	var last uint64
	// tally takes in the Talk checks stored since the last look. Every one of
	// them ran into the same costly failure when the newest did: checks
	// nobody saw in between (several Check clicks in one wait) spent the
	// budget too. Caller holds mu.
	tally := func() bool {
		runs := s.talkRuns - last
		last = s.talkRuns
		if talkCostlyFailure(s.checks) {
			costly += int(runs)
		}
		return talkRetryWanted(s.checks, costly)
	}
	s.mu.Lock()
	if s.talkRuns > 0 {
		last = s.talkRuns - 1 // so tally counts the boot check
	}
	retry := tally()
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
			retry = tally()
			s.mu.Unlock()
			s.checkMu.Unlock()
			if !retry {
				if costly < startupCostlyFailureLimit {
					rt.logger.Printf("readiness: Talk checked by someone else, automatic retries stopped")
				}
				break
			}
			rt.logger.Printf("readiness: Talk checked by someone else and still failing, automatic retries go on")
			continue
		}
		s.mu.Unlock()
		rt.logger.Printf("readiness: Talk check failed at startup, retrying (%d/%d)", attempt+1, len(startupTalkRetryDelays))
		rt.runReadinessProbesLocked(ctx, scope)
		s.mu.Lock()
		if s.talkRuns != last {
			retry = tally()
		}
		s.mu.Unlock()
		s.checkMu.Unlock()
	}
	if retry {
		rt.logger.Printf("readiness: Talk check still failing after automatic retries; waiting for an administrator")
	} else if costly >= startupCostlyFailureLimit {
		rt.logger.Printf("readiness: Talk keeps refusing the recording secret or the test conversation; automatic retries stopped before Nextcloud throttles the recorder")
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
// look, given how many costly failures have been seen so far.
func talkRetryWanted(checks []readinessCheck, costly int) bool {
	if talkCostlyFailure(checks) && costly >= startupCostlyFailureLimit {
		// Another probe would spend the brute-force budget again, or create
		// another conversation, whatever else it is retried for.
		return false
	}
	return talkChecksFailing(checks)
}

// talkCostlyFailure says the stored findings are a failure that retrying
// spends something on: recording_auth_rejected and talk_or_room_unavailable
// are a rejected secret and an unknown conversation token, both counted by
// Talk's brute-force protection; test_room_unavailable is a create that may
// have succeeded on Nextcloud's side after the probe stopped waiting.
func talkCostlyFailure(checks []readinessCheck) bool {
	for _, c := range checks {
		switch c.Code {
		case "recording_auth_rejected", "talk_or_room_unavailable", "test_room_unavailable":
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
// capped by startupCostlyFailureLimit), Talk or its conversations not yet available, a signaling server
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
