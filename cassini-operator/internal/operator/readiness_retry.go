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
// so the delays double from 15s to 4 min: about 8 minutes in all (plus up to
// 25s per probe), six Talk checks at most, then stop. A genuinely broken
// install costs those few requests and keeps its needs_action. A var so tests
// can shorten it.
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
// and stands. The re-run takes checkMu like any other check, so it never
// overlaps one.
func (rt *Runtime) retryTalkReadinessAfterStartup(ctx context.Context, scope readinessScope) {
	s := &rt.recordingSetup
	scope = readinessScope{talk: true, keepTestRoom: scope.keepTestRoom}
	s.mu.Lock()
	last, failing := s.checkedAt, talkChecksFailing(s.checks)
	s.mu.Unlock()
	for attempt, delay := range startupTalkRetryDelays {
		if !failing {
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.checkMu.Lock()
		s.mu.Lock()
		superseded := !s.checkedAt.Equal(last)
		s.mu.Unlock()
		if superseded {
			s.checkMu.Unlock()
			rt.logger.Printf("readiness: Talk checked by someone else, automatic retries stopped")
			return
		}
		rt.logger.Printf("readiness: Talk check failed at startup, retrying (%d/%d)", attempt+1, len(startupTalkRetryDelays))
		rt.runReadinessProbesLocked(ctx, scope)
		s.mu.Lock()
		last, failing = s.checkedAt, talkChecksFailing(s.checks)
		s.mu.Unlock()
		s.checkMu.Unlock()
	}
	if failing {
		rt.logger.Printf("readiness: Talk check still failing after automatic retries; waiting for an administrator")
	}
}

// talkChecksFailing says the stored Talk findings are worth another look.
// warn counts: an unreachable Nextcloud reports its signaling mode as unknown,
// which is a warn.
func talkChecksFailing(checks []readinessCheck) bool {
	return worstReadinessState(checks) != "passed"
}
