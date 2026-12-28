package operator

import (
	"context"
	"errors"
	"time"
)

var errRecordingPriority = errors.New("build yielded to recording priority")

// reserveRecordSlot and beginBackgroundBuild share a lock: a new capture
// cannot race a background build's idle check. Canceling a build kills its
// process group, releasing model memory rather than freezing it in RAM.
//
// Recording admission is unbounded: every reserve succeeds. This pair stays
// the single choke point around a recording's lifetime, so a concurrency cap
// could be reinstated here without touching the call sites.
func (rt *Runtime) reserveRecordSlot() {
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	rt.activeRecordings++
	rt.cancelTopicWorkLocked()
	if rt.processingPolicy() == policyRecordingFirst || (rt.processingPolicy() == policyAuto && (!rt.autoFreshLocked() || !rt.autoCanContinue)) {
		rt.cancelPriorityWorkLocked()
	}
}

func (rt *Runtime) releaseRecordSlot() {
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	rt.activeRecordings--
	rt.lastRecordFinished = time.Now()
}

func (rt *Runtime) recordingIdleLocked() bool {
	return rt.activeRecordings == 0 && (rt.lastRecordFinished.IsZero() || time.Since(rt.lastRecordFinished) >= rt.cfg.RecordingIdleGrace)
}

// Wait before claiming the durable job. Intentional waiting is neither a
// running build nor a resource failure and must not consume retry attempts.
func (rt *Runtime) beginBackgroundBuild() (context.Context, func(), error) {
	return rt.beginBackgroundBuildFor(rt.ctx)
}

// beginBackgroundBuildFor is beginBackgroundBuild for a caller whose wait can
// be abandoned: an uploaded recording's import, which the person may cancel
// while it waits for a recording to finish (#505). The build context it
// returns still derives from the runtime, so a recording that starts later
// preempts it like any other build.
func (rt *Runtime) beginBackgroundBuildFor(waitCtx context.Context) (context.Context, func(), error) {
	for {
		if rt.ctx.Err() != nil {
			return nil, nil, rt.ctx.Err()
		}
		if waitCtx.Err() != nil {
			return nil, nil, waitCtx.Err()
		}
		rt.priorityMu.Lock()
		if rt.processingPolicy() == policyConcurrent || rt.recordingIdleLocked() || (rt.processingPolicy() == policyAuto && rt.autoFreshLocked() && rt.autoCanStart) {
			ctx, cancel := context.WithCancelCause(rt.ctx)
			if rt.priorityCancels == nil {
				rt.priorityCancels = map[uint64]context.CancelCauseFunc{}
			}
			rt.priorityNext++
			id := rt.priorityNext
			rt.priorityCancels[id] = cancel
			rt.priorityMu.Unlock()
			return ctx, func() {
				rt.priorityMu.Lock()
				delete(rt.priorityCancels, id)
				cancel(nil)
				rt.priorityMu.Unlock()
			}, nil
		}
		rt.priorityMu.Unlock()
		select {
		case <-rt.ctx.Done():
			return nil, nil, rt.ctx.Err()
		case <-waitCtx.Done():
			return nil, nil, waitCtx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// cancelPriorityWorkLocked cancels every running build that yields to
// recordings, and topic work with it. The caller holds priorityMu.
func (rt *Runtime) cancelPriorityWorkLocked() {
	for _, cancel := range rt.priorityCancels {
		cancel(errRecordingPriority)
	}
	rt.cancelTopicWorkLocked()
}

// Topic work (meeting embeds, definition embeds, rescoring, proposal
// clustering) is optional background work. Unlike a build it yields to
// recordings under every processing policy: it starts only while no recording
// runs and the idle grace has passed, and a recording that starts cancels it.

// tryBeginTopicWork admits topic work now, or not at all. The context it
// returns derives from parent and is cancelled with errRecordingPriority when
// a recording starts; done releases it.
func (rt *Runtime) tryBeginTopicWork(parent context.Context) (context.Context, func(), bool) {
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	if !rt.recordingIdleLocked() {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancelCause(parent)
	if rt.topicCancels == nil {
		rt.topicCancels = map[uint64]context.CancelCauseFunc{}
	}
	rt.priorityNext++
	id := rt.priorityNext
	rt.topicCancels[id] = cancel
	return ctx, func() {
		rt.priorityMu.Lock()
		delete(rt.topicCancels, id)
		cancel(nil)
		rt.priorityMu.Unlock()
	}, true
}

// beginTopicWork waits until tryBeginTopicWork admits the work. Waiting is
// not a failure and uses no attempt.
func (rt *Runtime) beginTopicWork() (context.Context, func(), error) {
	waiting := false
	defer func() {
		if waiting {
			rt.topicWaiting.Add(-1)
		}
	}()
	for {
		if rt.ctx.Err() != nil {
			return nil, nil, rt.ctx.Err()
		}
		if ctx, done, ok := rt.tryBeginTopicWork(rt.ctx); ok {
			return ctx, done, nil
		}
		if !waiting {
			waiting = true
			rt.topicWaiting.Add(1)
		}
		select {
		case <-rt.ctx.Done():
			return nil, nil, rt.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// cancelTopicWorkLocked cancels all running topic work. The caller holds
// priorityMu.
func (rt *Runtime) cancelTopicWorkLocked() {
	for _, cancel := range rt.topicCancels {
		cancel(errRecordingPriority)
	}
}

// buildCanStartNow is whether a background build would start at once rather
// than wait for recordings (the same test beginBackgroundBuildFor makes).
func (rt *Runtime) buildCanStartNow() bool {
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	return rt.processingPolicy() == policyConcurrent || rt.recordingIdleLocked() || (rt.processingPolicy() == policyAuto && rt.autoFreshLocked() && rt.autoCanStart)
}

func (rt *Runtime) waitForRecordingIdle() error {
	for {
		if rt.ctx.Err() != nil {
			return rt.ctx.Err()
		}
		rt.priorityMu.Lock()
		ready := rt.processingPolicy() == policyConcurrent || rt.recordingIdleLocked() || (rt.processingPolicy() == policyAuto && rt.autoFreshLocked() && rt.autoCanContinue)
		rt.priorityMu.Unlock()
		if ready {
			return nil
		}
		select {
		case <-rt.ctx.Done():
			return rt.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type statusScheduling struct {
	Policy                    string  `json:"policy"`
	RecordingPriority         bool    `json:"recording_priority"`
	RecordingIdleGraceSeconds float64 `json:"recording_idle_grace_seconds"`
	BuildWorkers              int     `json:"build_workers"`
	ActiveRecordings          int     `json:"active_recordings"`
	AutoTelemetryFresh        bool    `json:"auto_telemetry_fresh"`
	AutoCanStart              bool    `json:"auto_can_start"`
	AutoFreeCPU               float64 `json:"auto_free_cpu_cores"`
	AutoFreeMemMB             int     `json:"auto_free_memory_mb"`
}

func (rt *Runtime) schedulingStatus() statusScheduling {
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	return statusScheduling{
		Policy:                    rt.processingPolicy(),
		RecordingPriority:         rt.processingPolicy() == policyRecordingFirst,
		RecordingIdleGraceSeconds: rt.cfg.RecordingIdleGrace.Seconds(),
		BuildWorkers:              rt.cfg.MaxBuildWorkers,
		ActiveRecordings:          rt.activeRecordings,
		AutoTelemetryFresh:        rt.autoFreshLocked(),
		AutoCanStart:              rt.autoCanStart,
		AutoFreeCPU:               rt.autoFreeCPU,
		AutoFreeMemMB:             rt.autoFreeMemMB,
	}
}
