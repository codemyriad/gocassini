package operator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// The topics worker (docs/proposals/automatic-tagging, "Per-meeting
// pipeline"): one meeting at a time, it embeds the delivered transcript with
// `zirmeto-nc topics embed`, stores the vectors and scores them against the
// library. It yields to recordings, waits for memory, and never counts a
// wait as a failed attempt.

// topicSettings is the topic_suggestions block of settings.json.
type topicSettings struct {
	Enabled bool `json:"enabled"`
	// Threads is the embed's CPU thread count, 0 for the default.
	Threads int `json:"threads,omitempty"`
}

const (
	// The zirmeto CLI's `topics` exit codes.
	topicsCLIExitUnavailable = 3
	topicsCLIExitModelFault  = 4
	topicsCLIExitTranscript  = 5

	// topicsEmbedTimeout bounds one embed once it holds the inference lock;
	// waiting for the lock behind a build is not timed.
	topicsEmbedTimeout = 10 * time.Minute
	// topicsMemoryRetry is how long a meeting waits after low memory.
	topicsMemoryRetry = 5 * time.Minute
	// topicsEmbedMemMB is the embed's peak (0.58 GB measured) with a margin,
	// as modelBuildPeakMB gives the probe.
	topicsEmbedMemMB = 1536
	// topicsHoldMax is the longest the whole worker waits before it tries
	// again after the archive or the model did not answer.
	topicsHoldMax = 15 * time.Minute
	// topicsArchiveProbeTimeout bounds the question "does the archive answer".
	topicsArchiveProbeTimeout = 30 * time.Second
	// topicsReconcileEvery is the reconciler's period.
	topicsReconcileEvery = time.Hour
	// topicsWorkerTick is how often the idle worker looks for work without
	// being woken: a hold that ends or a retry that falls due is picked up
	// within it.
	topicsWorkerTick = 30 * time.Second
	// topicsVersionsTTL is how long the worker trusts the versions the CLI
	// last reported.
	topicsVersionsTTL = time.Minute
	// topicsVersionsTimeout bounds `zirmeto-nc topics versions`, as
	// modelInventory bounds `models list`.
	topicsVersionsTimeout = 15 * time.Second
	maxTopicsCLIStderr    = 2048
	// The worker's private directories under the work root: one meeting's
	// recording for an embed, and the definitions for an embed of texts.
	topicsWorkDirPrefix  = "topics-"
	topicsTextsDirPrefix = "topics-texts-"
)

// Worker-facing reasons in status and in topic_meeting.reason.
const (
	topicReasonModelUnavailable   = "model-unavailable"
	topicReasonModelFault         = "model-fault"
	topicReasonArchiveUnavailable = "archive-unavailable"
	topicReasonDefinitionsFailed  = "definitions-failed"
)

// errTopicsLockWait is a deferral: the embed was stopped before it held the
// inference lock.
var errTopicsLockWait = errors.New("waiting for the inference lock")

// topicsArchiveError is a failed read of the recordings archive. It may be
// the meeting's own (a file Nextcloud cannot serve) or the whole archive's
// (Nextcloud down or in maintenance): archiveDown tells them apart.
type topicsArchiveError struct{ err error }

func (e *topicsArchiveError) Error() string { return e.err.Error() }
func (e *topicsArchiveError) Unwrap() error { return e.err }

// topicsHold is a pause of the whole worker after something every meeting
// needs did not answer. It uses no meeting's attempt.
type topicsHold struct {
	reason string
	// cause is the error text of the latest failure behind the hold.
	cause string
	// message is what the hold wrote as the worker's last error; ending
	// the hold takes it away again.
	message string
	until   time.Time
	// failures counts the holds in a row for the same reason; the wait
	// doubles with each.
	failures int
}

type topicsService struct {
	rt      *Runtime
	exapp   ExAppConfig
	store   *topicsStore
	vectors *topicsVectorStore
	logger  *log.Logger
	wake    chan struct{}
	start   sync.Once

	previewSlot chan struct{}
	drafts      topicDraftPreviews

	versionsMu sync.Mutex
	versionsAt time.Time
	versions   topicVersions
	// versionsTimeout bounds one `zirmeto-nc topics versions`.
	versionsTimeout time.Duration
	// seenVersions are the versions the worker last ran with.
	seenVersions topicVersions

	statsMu sync.Mutex
	stats   topicsWorkerStats
	// tooLong are the definitions the CLI found over the token cap, by
	// tooLongKey: not sent again until edited or the model changes.
	tooLong map[string]bool
	// tooLongNotice names the topics tooLong keeps out now. It stays in the
	// last error while it holds, since a finished meeting does not end it.
	tooLongNotice string
	// tooLongNow are the definition hashes the last pass kept out for being
	// too long: what the library shows as definitionTooLong.
	tooLongNow map[string]bool
	// passProblems are what failed in the last pass's own steps (gate
	// fitting, rescoring), none when they all succeeded. A finished meeting
	// does not end them either: those steps fail apart from any one meeting.
	passProblems []string
	// hold pauses the whole worker; guarded by statsMu.
	hold topicsHold
	// reconcileNow asks the loop for a reconcile before its next pass.
	reconcileNow atomic.Bool
	// unseenLogged is how many meetings with topic data no listing had
	// named at the last vanished-meeting pass that logged them.
	unseenLogged atomic.Int64

	// recomputeWaited says when each proposal that waits in recompute was
	// last tried (recomputeProposals; the worker's goroutine only).
	recomputeWaited map[string]int64

	// Seams for tests.
	archive   func(ctx context.Context, opusName, dir string) (path, digest string, err error)
	delivered func(ctx context.Context, meeting meetingRef) (digest string, exists bool, err error)
	targets   func(ctx context.Context) ([]searchBackfillTarget, error)
	// listing is targets with the file id of the meetings folder the
	// recordings were listed from; reconcile reads the archive through it.
	listing func(ctx context.Context) (topicsArchiveListing, error)
	memory  func(ctx context.Context) error
	// rescoreBeforeWrite runs in an in-place rescore between scoring a
	// meeting and writing its scores: tests change things in that gap.
	rescoreBeforeWrite func()
	// beforeScoringTopic runs as each topic a meeting is scored against
	// starts to be scored, in the worker and in the in-place rescore: tests
	// start a recording there.
	beforeScoringTopic func(i int)
	// archiveAnswers asks the archive for its recordings folder: nil when
	// Nextcloud answers at all, whatever a single recording does.
	archiveAnswers func(ctx context.Context) error
	// meetingsFolderID asks the archive for its meetings folder's file id, 0
	// when it is not there: a lookup in a missing or replaced folder says
	// nothing about the recordings that were in it, so it must name the
	// folder the listing came from.
	meetingsFolderID func(ctx context.Context) (int64, error)
	proposalSeams
}

// topicsWorkerStats are content-free counters for ADMIN status.
type topicsWorkerStats struct {
	Embedded         int     `json:"embedded"`
	Rescored         int     `json:"rescored"`
	Preemptions      int     `json:"preemptions"`
	MemoryDeferrals  int     `json:"memoryDeferrals"`
	LockWaitSeconds  float64 `json:"lockWaitSeconds"`
	TokensPerSecond  float64 `json:"tokensPerSecond"`
	LastError        string  `json:"lastError,omitempty"`
	LastReconcileUTC string  `json:"lastReconcileUtc,omitempty"`
	Paused           string  `json:"paused,omitempty"`
	// Hold is the worker-wide hold in force now, nil when there is none.
	Hold *topicsHoldStatus `json:"hold,omitempty"`
	// Problems are the worker's standing problems, one sentence each: what
	// failed in the last pass's own steps, and definitions too long for the
	// model. LastError carries the same text joined, for logs and older
	// apps. Always sent, empty when nothing fails: the Settings card reads a
	// present list as a newer operator and stops showing LastError.
	Problems []string `json:"problems"`
}

// topicsHoldStatus is a worker-wide hold as ADMIN status shows it.
type topicsHoldStatus struct {
	Reason string `json:"reason"`
	Cause  string `json:"cause"`
}

// workerStatus is a copy of the worker's counters with the hold in force and
// the standing problems filled in.
func (t *topicsService) workerStatus() topicsWorkerStats {
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	st := t.stats
	if t.holdingLocked() {
		st.Hold = &topicsHoldStatus{Reason: t.hold.reason, Cause: t.hold.cause}
	} else if t.hold.message != "" && st.LastError == t.hold.message {
		// A hold that ran out by time is kept until the next pass, so that
		// a repeat of the same failure waits longer; its sentence no
		// longer describes the worker.
		st.LastError = t.standingErrorLocked()
	}
	st.Problems = t.standingProblemsLocked()
	return st
}

// newTopicsService is openTopicsService for a caller that only needs to know
// whether topic suggestions can run.
func newTopicsService(rt *Runtime, exapp ExAppConfig, logger *log.Logger) *topicsService {
	s, err := openTopicsService(rt, exapp, logger)
	if err != nil && logger != nil {
		logger.Printf("topic vectors unavailable (%v); topic suggestions are off", err)
	}
	return s
}

// openTopicsService opens the vectors sidecar. It returns nil and no error
// where topic suggestions cannot run at all (no durable annotations store),
// and the error when the vectors file could not be opened.
func openTopicsService(rt *Runtime, exapp ExAppConfig, logger *log.Logger) (*topicsService, error) {
	store := rt.annotationReads()
	if store == nil || strings.TrimSpace(rt.cfg.ZirmetoBin) == "" {
		return nil, nil
	}
	path := topicsVectorsPath(rt.cfg.DBPath)
	vectors, err := openTopicsVectorStore(path, logger)
	if err != nil && sqliteFileUnreadable(err) {
		// The vectors can all be made again from the recordings, so a damaged
		// file is replaced. Its new generation queues every checked meeting.
		if logger != nil {
			logger.Printf("topic vectors at %s cannot be read (%v); starting a new file, and every checked meeting is read again", path, err)
		}
		if err = removeSidecarFiles(path); err == nil {
			vectors, err = openTopicsVectorStore(path, logger)
		}
	}
	if err != nil {
		return nil, err
	}
	vectors.lifecycle = rt.store
	s := &topicsService{rt: rt, exapp: exapp, store: newTopicsStore(store), vectors: vectors, logger: logger, previewSlot: make(chan struct{}, 1), wake: make(chan struct{}, 1), versionsTimeout: topicsVersionsTimeout}
	s.store.lifecycle = rt.store
	if exapp.appAPIActive() {
		client := exapp.archiveDeliveredState()
		s.delivered = client
		s.targets = exapp.archiveBackfillTargets
		s.listing = exapp.topicsArchiveListing
		s.archive = func(ctx context.Context, meetingID, dir string) (string, string, error) {
			return exapp.downloadArchiveOpus(ctx, &http.Client{Timeout: archiveOpusReadTimeout}, meetingRef{ID: meetingID}, dir)
		}
		probe := &http.Client{Timeout: topicsArchiveProbeTimeout}
		s.archiveAnswers = func(ctx context.Context) error {
			_, err := exapp.davPropfindLeafState(ctx, probe, ncRecordingsOwner, ncRecordingsRoot)
			return err
		}
		s.meetingsFolderID = func(ctx context.Context) (int64, error) {
			state, err := exapp.davPropfindLeafState(ctx, probe, ncRecordingsOwner, ncRecordingsRoot+"/meetings")
			return state.FileID, err
		}
	}
	s.memory = func(ctx context.Context) error {
		limits := resourceLimitsFromEnv()
		return limits.waitForMemory(ctx, topicsEmbedMemMB+limits.cpuMemHeadroomMB, rt.logger.Printf)
	}
	return s, nil
}

// sqliteFileUnreadable says whether err is SQLite refusing the file's own
// content (not a database, or a damaged one), as opposed to a file it could
// not reach or a database that is busy.
func sqliteFileUnreadable(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	// The low byte is the primary result code.
	switch sqliteErr.Code() & 0xff {
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

func (t *topicsService) logf(format string, args ...any) {
	if t.logger != nil {
		t.logger.Printf("topics: "+format, args...)
	}
}

func (t *topicsService) wakeUp() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *topicsService) settings() topicSettings { return t.rt.currentSettings().TopicSuggestions }

// on is the runtime's gate, asked again at each step of the loop.
func (t *topicsService) on(ctx context.Context) bool { return t.rt.topicSuggestionsOn(ctx) }

// startWorker runs the worker and the reconciler until the runtime stops.
// It must be called before the operator serves requests: it first removes
// the work directories of an earlier run, and a request may make one.
func (t *topicsService) startWorker() {
	t.start.Do(func() {
		t.removeLeftoverWorkDirs()
		t.rt.workerWG.Add(1)
		go t.loop()
	})
}

// removeLeftoverWorkDirs deletes the work directories an operator that was
// killed left under the work root. A deferred removal does not run then, and
// each directory holds a link to or a copy of a whole recording, or draft
// definitions, that retention and deletion would never reach.
func (t *topicsService) removeLeftoverWorkDirs() {
	root := t.rt.cfg.WorkRoot
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.logf("look for leftover work directories: %v", err)
		}
		return
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !isTopicsWorkDir(entry.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			t.logf("remove leftover work directory %s: %v", entry.Name(), err)
			continue
		}
		removed++
	}
	if removed > 0 {
		t.logf("removed %d work directories an earlier run left behind", removed)
	}
}

// isTopicsWorkDir says whether name is one os.MkdirTemp made for the worker:
// a prefix and a number.
func isTopicsWorkDir(name string) bool {
	for _, prefix := range []string{topicsTextsDirPrefix, topicsWorkDirPrefix} {
		if rest, ok := strings.CutPrefix(name, prefix); ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

func (t *topicsService) loop() {
	defer t.rt.workerWG.Done()
	if n, err := t.store.recoverRunning(t.rt.ctx); err != nil {
		t.logf("recover running rows: %v", err)
	} else if n > 0 {
		t.logf("%d meetings were running when the operator stopped; queued again", n)
	}
	ticker := time.NewTicker(topicsWorkerTick)
	defer ticker.Stop()
	var upkeep topicsUpkeep
	for {
		t.upkeep(t.rt.ctx, &upkeep)
		for t.rt.ctx.Err() == nil && t.runOnce(t.rt.ctx) {
		}
		// Nothing to embed: recluster rooms, while no one is recording. A
		// recording that starts cancels the pass, as it cancels an embed.
		if t.on(t.rt.ctx) && t.rt.ctx.Err() == nil {
			if workCtx, done, ok := t.beginUnlessRecording(t.rt.ctx); ok {
				if err := t.proposalPass(workCtx); err != nil && workCtx.Err() == nil {
					t.logf("proposals: %v", err)
				}
				done()
			}
		}
		select {
		case <-t.rt.ctx.Done():
			return
		case <-t.wake:
		case <-ticker.C:
		}
	}
}

// topicsUpkeep is when the loop last reconciled, and when it last removed
// what deleted meetings left (a reconcile does that too).
type topicsUpkeep struct{ reconciled, forgotten time.Time }

// upkeep reconciles while suggestions are on. While they are off or locked it
// still removes, as often, what meetings deleted or retired in the meantime
// left in the topic stores: removing data does not wait for the feature to
// come back. That needs no model and reads no transcript.
func (t *topicsService) upkeep(ctx context.Context, u *topicsUpkeep) {
	if t.on(ctx) {
		if !t.reconcileNow.Swap(false) && !t.reconcileDue(u.reconciled) {
			return
		}
		if err := t.reconcile(ctx); err != nil && ctx.Err() == nil {
			t.logf("reconcile: %v", err)
			return
		}
		u.reconciled = time.Now()
		u.forgotten = u.reconciled
		return
	}
	if ctx.Err() != nil || time.Since(u.forgotten) < topicsReconcileEvery {
		return
	}
	t.forgetGoneMeetings(ctx, t.archiveListing(ctx))
	u.forgotten = time.Now()
}

// reconcileDue says whether the loop reconciles now: once an hour, and as
// soon as the first build of the tag index ends for a starter installation
// that waited for it.
func (t *topicsService) reconcileDue(last time.Time) bool {
	return time.Since(last) >= topicsReconcileEvery || t.store.startersDue()
}

// recordingIdle says whether no recording runs or has just ended. Topic work
// runs only then, whatever the processing policy allows a build.
func (t *topicsService) recordingIdle() bool {
	t.rt.priorityMu.Lock()
	defer t.rt.priorityMu.Unlock()
	return t.rt.recordingIdleLocked()
}

// beginUnlessRecording is the gate for topic work that must not wait, such as
// an embed a request asked for. ok is false while a recording runs. Otherwise
// the work runs under workCtx, which derives from ctx and is cancelled when a
// recording starts (context.Cause is then errRecordingPriority), and the
// caller calls done when the work ends.
func (t *topicsService) beginUnlessRecording(ctx context.Context) (workCtx context.Context, done func(), ok bool) {
	return t.rt.tryBeginTopicWork(ctx)
}

// paused says why the worker cannot run now, "" when it can. Locked reads
// as switched off.
func (t *topicsService) paused(ctx context.Context) string {
	if !t.rt.topicsUnlocked(ctx) {
		return "disabled"
	}
	return t.pausedWithSettings(ctx, t.settings())
}

// modelPaused says why the embedding model cannot run, "" when it can.
func (t *topicsService) modelPaused(ctx context.Context) string {
	models, err := t.rt.cachedModelInventory(ctx, deviceCPU)
	if err != nil {
		return topicReasonModelUnavailable
	}
	for _, m := range models {
		if m.Kind != modelKindEmbedding || m.ID != defaultEmbeddingModel {
			continue
		}
		switch {
		case m.Ready:
			return ""
		case m.Installed && (m.RuntimeSupported == nil || *m.RuntimeSupported):
			// Installed and runnable but not ready: its check failed.
			return topicReasonModelFault
		}
	}
	return topicReasonModelUnavailable
}

func (t *topicsService) setPaused(reason string) {
	t.statsMu.Lock()
	t.stats.Paused = reason
	t.statsMu.Unlock()
}

// holdWorker pauses the whole worker for reason: one minute, doubling while
// the same reason repeats, at most topicsHoldMax. The first hold of a run is
// recorded as the worker's last error.
func (t *topicsService) holdWorker(reason string, cause error) {
	err := fmt.Errorf("%s: %w; no meeting is read until this is over, and no attempt is used", reason, cause)
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	if t.hold.reason != reason {
		t.endHoldLocked()
		t.hold = topicsHold{reason: reason}
	}
	t.hold.cause = cause.Error()
	t.hold.failures++
	wait := min(topicRetryDelay(t.hold.failures), topicsHoldMax)
	t.hold.until = t.store.now().Add(wait)
	if t.hold.failures == 1 {
		t.logf("%v", err)
		t.hold.message = err.Error()
		t.stats.LastError = t.hold.message
	}
}

// clearHold ends the run of holds for reason: what did not answer has
// answered.
func (t *topicsService) clearHold(reason string) {
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	if t.hold.reason == reason {
		t.endHoldLocked()
	}
}

// endHoldLocked ends the current hold. A last error that still shows the
// hold falls back to what fails apart from it. The caller holds statsMu.
func (t *topicsService) endHoldLocked() {
	if t.hold.message != "" && t.stats.LastError == t.hold.message {
		t.stats.LastError = t.standingErrorLocked()
	}
	t.hold = topicsHold{}
}

// reconcileSoon has the worker reconcile before its next pass, as it does
// when suggestions are switched on.
func (t *topicsService) reconcileSoon() {
	t.reconcileNow.Store(true)
	t.wakeUp()
}

// tryNow ends any hold and wakes the worker: an administrator changed
// something, so what did not answer may answer now.
func (t *topicsService) tryNow() {
	t.statsMu.Lock()
	t.endHoldLocked()
	t.statsMu.Unlock()
	t.wakeUp()
}

// held is the reason the whole worker waits now, "" when it does not.
func (t *topicsService) held() string {
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	if t.holdingLocked() {
		return t.hold.reason
	}
	return ""
}

// holdingLocked says whether a hold is in force now. The caller holds
// statsMu.
func (t *topicsService) holdingLocked() bool {
	return t.hold.reason != "" && t.store.now().Before(t.hold.until)
}

// archiveDown says whether a failed archive read is the archive's failure
// and not the meeting's: Nextcloud does not answer for its recordings folder
// either.
func (t *topicsService) archiveDown(ctx context.Context, err error) bool {
	var archiveErr *topicsArchiveError
	if !errors.As(err, &archiveErr) || errors.Is(err, errMeetingRetired) || t.archiveAnswers == nil {
		return false
	}
	return t.archiveAnswers(ctx) != nil
}

// runOnce processes at most one meeting; false when there was nothing to do.
func (t *topicsService) runOnce(ctx context.Context) bool {
	reason := t.paused(ctx)
	if reason == "" {
		reason = t.held()
	}
	t.setPaused(reason)
	if reason != "" {
		return false
	}
	versions, err := t.currentVersions(ctx)
	if err != nil || versions.ModelRevision == "" {
		t.setPaused(topicReasonModelUnavailable)
		return false
	}
	// A new model or recipe makes every stored vector stale: queue them now
	// rather than at the next hourly pass.
	if t.seenVersions != (topicVersions{}) && t.seenVersions != versions {
		if err := t.reconcile(ctx); err != nil {
			t.logf("reconcile after a version change: %v", err)
		}
	}
	t.seenVersions = versions
	// Wait for recordings before claiming, so a claimed row is running.
	workCtx, done, err := t.rt.beginTopicWork()
	if err != nil {
		return false
	}
	defer done()
	// The preview may have been locked or switched off while this waited.
	if !t.on(ctx) {
		return false
	}
	if err := t.ensureTextVectors(workCtx, versions); err != nil {
		if !errors.Is(err, errTopicsLockWait) && workCtx.Err() == nil {
			// Every pass would start the CLI and load the model again.
			t.holdWorker(topicReasonDefinitionsFailed, fmt.Errorf("embed definitions: %w", err))
		}
		return false
	}
	t.clearHold(topicReasonDefinitionsFailed)
	// Switching off stops new claims, even one that waited for a recording.
	if !t.on(ctx) {
		return false
	}
	var problems []string
	if err := t.fitGates(workCtx, versions); err != nil && workCtx.Err() == nil {
		err = fmt.Errorf("fit topic gates: %w", err)
		t.recordError(err)
		problems = append(problems, err.Error())
	}
	if err := t.rescorePending(workCtx, versions); err != nil && workCtx.Err() == nil {
		err = fmt.Errorf("rescore: %w", err)
		t.recordError(err)
		problems = append(problems, err.Error())
	}
	// A pass a recording cut short says nothing about these steps.
	if workCtx.Err() == nil {
		t.statsMu.Lock()
		t.passProblems = problems
		t.statsMu.Unlock()
	}
	row, ok, err := t.store.claimNext(ctx, !t.buildsWaiting(ctx))
	if err != nil {
		t.logf("claim: %v", err)
		return false
	}
	if !ok {
		return false
	}
	t.process(workCtx, row, versions)
	return true
}

// buildsWaiting says whether a meeting build is queued or running: backfill
// work waits for it.
func (t *topicsService) buildsWaiting(ctx context.Context) bool {
	var n int
	err := t.rt.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE stage IN ('build','seal') AND state IN ('queued','running')`).Scan(&n)
	return err != nil || n > 0
}

// standingProblemsLocked are what still fail apart from any one meeting: the
// pass's own steps and definitions that are too long. The caller holds
// statsMu. Never nil, so that status sends an empty list.
func (t *topicsService) standingProblemsLocked() []string {
	problems := append([]string{}, t.passProblems...)
	if t.tooLongNotice != "" {
		problems = append(problems, t.tooLongNotice)
	}
	return problems
}

// standingErrorLocked is standingProblemsLocked as one line, for the last
// error. The caller holds statsMu.
func (t *topicsService) standingErrorLocked() string {
	return strings.Join(t.standingProblemsLocked(), "; ")
}

func (t *topicsService) recordError(err error) {
	t.logf("%v", err)
	t.statsMu.Lock()
	t.stats.LastError = err.Error()
	t.statsMu.Unlock()
}

// process embeds and scores one claimed meeting.
func (t *topicsService) process(ctx context.Context, row topicMeetingRow, versions topicVersions) {
	base := context.WithoutCancel(ctx)
	deferred := func(retry time.Duration, reason string) {
		if err := t.store.release(base, row, time.Now().Add(retry), reason); err != nil {
			t.logf("release %s: %v", row.OpusName, err)
		}
	}
	// fail charges the meeting an attempt, unless the work was stopped: a
	// read that a recording or shutdown cut short is not the meeting's
	// failure, whichever step it stopped.
	fail := func(err error) {
		if ctx.Err() != nil {
			if errors.Is(context.Cause(ctx), errRecordingPriority) {
				t.countPreemption()
			}
			deferred(0, "")
			return
		}
		t.failRow(base, row, err)
	}
	if err := t.memory(ctx); err != nil {
		if ctx.Err() != nil {
			t.countPreemption()
			deferred(0, "")
			return
		}
		t.statsMu.Lock()
		t.stats.MemoryDeferrals++
		t.statsMu.Unlock()
		deferred(topicsMemoryRetry, "waiting for memory")
		return
	}
	tmp, err := os.MkdirTemp(t.rt.cfg.WorkRoot, topicsWorkDirPrefix)
	if err != nil {
		fail(err)
		return
	}
	defer os.RemoveAll(tmp)
	input, local, unavailable, err := t.transcriptSource(ctx, row, tmp)
	switch {
	case ctx.Err() != nil:
		t.countPreemption()
		deferred(0, "")
		return
	case unavailable != "":
		if err := t.store.markUnavailable(base, row, unavailable); err != nil {
			t.logf("record %s unavailable: %v", row.OpusName, err)
		}
		t.logf("%s not checked (%s)", row.OpusName, unavailable)
		return
	case err != nil:
		down := t.archiveDown(ctx, err)
		switch {
		case ctx.Err() != nil:
			t.countPreemption()
			deferred(0, "")
		case down:
			// Nextcloud is down or in maintenance: every queued meeting
			// would fail the same way, so the worker waits instead.
			t.holdWorker(topicReasonArchiveUnavailable, err)
			deferred(0, topicReasonArchiveUnavailable)
		default:
			fail(err)
		}
		return
	}
	knownKey, err := t.vectors.embedKey(ctx, row.OpusName)
	if err != nil {
		fail(err)
		return
	}
	out := filepath.Join(tmp, "passages.jsonl")
	started := time.Now()
	run, err := t.runEmbed(ctx, input, out, knownKey)
	if draftFormat(err) && local {
		// Published in a pre-publication draft of the format, which this
		// build does not read. The promoted copy is the delivered build, so
		// the job's bundle beside it is the one that produced it.
		bundle, ok, linkErr := t.linkBundle(row, tmp)
		if linkErr != nil {
			fail(linkErr)
			return
		}
		if ok {
			run, err = t.runEmbed(ctx, bundle, out, knownKey)
		}
	}
	if draftFormat(err) && knownKey != "" {
		// Read from its bundle before, which retention has removed since:
		// the stored vectors still hold it, in the current vector space.
		stored, ok, verr := t.vectors.meeting(ctx, row.OpusName)
		if verr == nil && ok && stored.EmbedKey == knownKey && stored.versions().samePassages(versions) {
			run, err = topicsEmbedRun{unchanged: true, embedKey: knownKey}, nil
		}
	}
	if err != nil {
		var cliErr *topicsCLIError
		switch {
		case errors.Is(err, errTopicsLockWait) || ctx.Err() != nil:
			if errors.Is(context.Cause(ctx), errRecordingPriority) {
				t.countPreemption()
			}
			deferred(0, "")
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitTranscript:
			if err := t.store.markUnavailable(base, row, cliErr.reason()); err != nil {
				t.logf("record %s unavailable: %v", row.OpusName, err)
			}
			t.logf("%s not checked (%s)", row.OpusName, cliErr.reason())
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitModelFault:
			if err := t.store.blockNow(base, row, topicReasonModelFault, cliErr.Error(), versions.ModelRevision); err != nil {
				t.logf("block %s: %v", row.OpusName, err)
			}
			t.recordError(err)
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitUnavailable:
			// The model or runtime went away: wait for an admin, no attempt.
			// The whole worker waits, or every queued meeting would be
			// fetched and fail the same way in turn.
			t.invalidateVersions()
			t.rt.invalidateModelInventory()
			t.holdWorker(topicReasonModelUnavailable, err)
			deferred(time.Minute, topicReasonModelUnavailable)
		default:
			fail(err)
		}
		return
	}
	t.clearHold(topicReasonModelUnavailable)
	var set topicPassageSet
	if run.unchanged {
		stored, ok, err := t.vectors.meeting(ctx, row.OpusName)
		if err != nil || !ok || stored.EmbedKey != run.embedKey {
			// The sidecar lost them since the key was read: embed again.
			if err := t.vectors.forgetMeeting(ctx, row.OpusName); err != nil {
				fail(err)
				return
			}
			deferred(0, "")
			return
		}
		set = stored
		if run.speakers != nil && !slices.Equal(run.speakers, stored.SpeakerTermHashes) {
			if err := t.vectors.setSpeakerTerms(base, row.OpusName, stored.EmbedKey, run.speakers); err != nil && !errors.Is(err, errMeetingRetired) {
				fail(err)
				return
			}
			set.SpeakerTermHashes = run.speakers
		}
	} else {
		set = run.set
		if err := t.vectors.replaceMeeting(base, row.OpusName, set); err != nil {
			if errors.Is(err, errMeetingRetired) {
				t.dropRetired(base, row)
				return
			}
			fail(err)
			return
		}
		t.statsMu.Lock()
		t.stats.Embedded++
		if seconds := run.embedSeconds; seconds > 0 {
			t.stats.TokensPerSecond = float64(setTokens(set)) / seconds
		}
		t.stats.LockWaitSeconds += run.lockWait.Seconds()
		t.statsMu.Unlock()
	}
	result := topicEmbedResult{
		EmbedKey: set.EmbedKey, PayloadSHA256: set.PayloadSHA256,
		Language: set.Language, LanguageConfidence: set.LanguageConfidence, DetectorVersion: set.DetectorVersion,
		Passages: len(set.Passages), Tokens: setTokens(set),
		Versions: topicVersions{ModelRevision: set.ModelRevision, ChunkerVersion: set.ChunkerVersion, RecipeVersion: set.RecipeVersion},
	}
	// Vectors from another model never meet this one's definitions: the
	// model changed since the versions were read. Read them again, and run
	// this meeting again then, without an attempt.
	if !set.versions().samePassages(versions) {
		t.invalidateVersions()
		deferred(0, "")
		return
	}
	inputs, ready, err := t.store.scoringInputs(base, versions)
	if err != nil || !ready {
		if err == nil {
			err = errors.New("the control definitions have no vectors yet")
		}
		fail(err)
		return
	}
	// A recording that starts now stops the scoring between two topics. The
	// meeting runs again after it, from the vectors just stored, with no
	// attempt charged. The scores are written under ctx too, as the in-place
	// rescore writes them, so a recording that starts during the last topic
	// or before the write keeps the meeting from being marked done.
	scores, err := scoreMeetingTopicsUntil(ctx, set.passages(), inputs, t.beforeScoringTopic)
	if err != nil {
		fail(err)
		return
	}
	if err := t.store.finishMeeting(ctx, row, t.vectors.generation, result, scores); err != nil {
		if errors.Is(err, errMeetingRetired) {
			t.dropRetired(base, row)
			return
		}
		fail(err)
		return
	}
	t.markRoomDirty(base, row.OpusName)
	// A meeting read to the end: an earlier meeting's error no longer
	// describes the worker. What still fails outside meetings stays.
	t.statsMu.Lock()
	t.stats.LastError = t.standingErrorLocked()
	if run.unchanged {
		t.stats.Rescored++
	}
	t.statsMu.Unlock()
	// The log reaches administrators through support bundles, and an
	// administrator gets no extra view of meetings: it says that a meeting
	// was read, never what it was suggested.
	t.logf("%s done passages=%d unchanged=%t in %s", row.OpusName, len(set.Passages), run.unchanged, time.Since(started).Round(time.Millisecond))
}

func setTokens(set topicPassageSet) int {
	n := 0
	for _, p := range set.Passages {
		n += p.TokenCount
	}
	return n
}

// dropRetired deletes the claimed row of a meeting retired while it ran.
func (t *topicsService) dropRetired(ctx context.Context, row topicMeetingRow) {
	if err := t.store.dropRetired(ctx, row); err != nil {
		t.logf("drop retired %s: %v", row.OpusName, err)
	}
}

func (t *topicsService) countPreemption() {
	t.statsMu.Lock()
	t.stats.Preemptions++
	t.statsMu.Unlock()
}

func (t *topicsService) failRow(ctx context.Context, row topicMeetingRow, err error) {
	t.recordError(fmt.Errorf("%s: %w", row.OpusName, err))
	blocked, e := t.store.fail(ctx, row, err)
	if e != nil {
		t.logf("record failure of %s: %v", row.OpusName, e)
		return
	}
	if blocked {
		t.logf("%s blocked after %d attempts", row.OpusName, topicMaxAttempts)
	}
}

// transcriptSource puts the delivered recording's transcript at a private
// path under dir: the promoted local copy when it is the delivered build
// (local), else the archive's own copy. unavailable names a meeting that has
// no delivered recording to read.
func (t *topicsService) transcriptSource(ctx context.Context, row topicMeetingRow, dir string) (path string, local bool, unavailable string, err error) {
	digest := row.DeliveredDigest
	if digest == "" && t.delivered != nil {
		var exists bool
		digest, exists, err = t.delivered(ctx, meetingRef{ID: row.OpusName})
		if err != nil {
			return "", false, "", &topicsArchiveError{fmt.Errorf("read delivered state: %w", err)}
		}
		t.clearHold(topicReasonArchiveUnavailable)
		if !exists {
			return "", false, "recording-missing", nil
		}
	}
	if digest != "" {
		if path, ok, err := t.localCopy(row, digest, dir); err != nil || ok {
			return path, ok, "", err
		}
	}
	if t.archive == nil {
		return "", false, "", fmt.Errorf("the local copy is not the delivered build and the archive cannot be read")
	}
	path, _, err = t.archive(ctx, row.OpusName, dir)
	if err != nil {
		return "", false, "", &topicsArchiveError{err}
	}
	t.clearHold(topicReasonArchiveUnavailable)
	return path, false, "", nil
}

// localCopy links the promoted recording into dir when its digest is the
// delivered one, holding the archive gates so retention and promotion cannot
// change it during the check. The link keeps the bytes for the embed.
func (t *topicsService) localCopy(row topicMeetingRow, digest, dir string) (string, bool, error) {
	if t.rt.store != nil {
		t.rt.store.artifactGate.RLock()
		defer t.rt.store.artifactGate.RUnlock()
		unlock := t.rt.store.lockArtifacts(row.JobID)
		defer unlock()
	}
	// The working copy of a recording, or else of a transcript-only meeting.
	// Whichever it is, it must be the delivered bytes.
	local := canonicalOpusPath(t.rt.cfg.WorkRoot, row.JobID)
	if _, err := os.Stat(local); errors.Is(err, os.ErrNotExist) {
		local = filepath.Join(currentRoot(t.rt.cfg.WorkRoot), row.JobID+".json")
	}
	sum, err := fileSHA256(local)
	if err != nil || !strings.EqualFold(sum, digest) {
		return "", false, nil
	}
	dest := filepath.Join(dir, filepath.Base(local))
	if err := os.Link(local, dest); err != nil {
		if err := copyFile(local, dest, 0o600); err != nil {
			return "", false, err
		}
	}
	return dest, true, nil
}

// topicsCLIError is a `zirmeto-nc topics` failure with its exit code.
type topicsCLIError struct {
	code   int
	stderr string
}

func (e *topicsCLIError) Error() string {
	return fmt.Sprintf("zirmeto-nc topics exited %d: %s", e.code, e.stderr)
}

// draftFormat says whether an embed refused its input as a file in a format
// this build does not read.
func draftFormat(err error) bool {
	var cliErr *topicsCLIError
	return errors.As(err, &cliErr) && cliErr.code == topicsCLIExitTranscript && cliErr.reason() == "unsupported-format"
}

// linkBundle links the job's current bundle into dir, holding the archive
// gates while it does, as localCopy does for the recording. ok is false when
// the job has no bundle (retention removed it).
func (t *topicsService) linkBundle(row topicMeetingRow, dir string) (string, bool, error) {
	if t.rt.store != nil {
		t.rt.store.artifactGate.RLock()
		defer t.rt.store.artifactGate.RUnlock()
		unlock := t.rt.store.lockArtifacts(row.JobID)
		defer unlock()
	}
	src := canonicalMeetingPath(t.rt.cfg.WorkRoot, row.JobID)
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		return "", false, nil
	}
	dest := filepath.Join(dir, row.JobID+".meeting")
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := os.Link(path, target); err != nil {
			return copyFile(path, target, 0o600)
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return dest, true, nil
}

// reason is the stderr's reason word after the command prefix, as in
// "zirmeto-nc topics embed: transcript-integrity: ...".
func (e *topicsCLIError) reason() string {
	line := firstLine(e.stderr)
	if _, rest, ok := strings.Cut(line, ": "); ok {
		line = rest
	}
	reason, _, _ := strings.Cut(line, ":")
	switch reason = strings.TrimSpace(reason); reason {
	case "no-transcript", "transcript-has-no-words", "transcript-integrity", "unsupported-format":
		return reason
	}
	return "no-transcript"
}

// topicsEmbedRun is what one `zirmeto-nc topics embed` reported.
type topicsEmbedRun struct {
	// unchanged: the transcript still has the known key, embedKey, and the
	// stored vectors stand; speakers are its speaker terms now.
	unchanged bool
	embedKey  string
	speakers  []string
	// set is the passages the CLI wrote, when it embedded the meeting.
	set          topicPassageSet
	lockWait     time.Duration
	embedSeconds float64
}

// runEmbed runs `zirmeto-nc topics embed`. The timeout starts once the CLI holds
// the inference lock; a cancel before that is errTopicsLockWait.
func (t *topicsService) runEmbed(ctx context.Context, input, out, knownKey string) (topicsEmbedRun, error) {
	args := []string{"topics", "embed", "--input", input, "--out", out, "--cache-root", t.rt.cfg.ModelCacheRoot}
	if knownKey != "" {
		args = append(args, "--known-key", knownKey)
	}
	if n := t.embedThreads(); n > 0 {
		args = append(args, "--threads", strconv.Itoa(n))
	}
	var run topicsEmbedRun
	started := time.Now()
	var lockedAt time.Time
	key, err := t.store.speakerKey(ctx)
	if err != nil {
		return run, err
	}
	err = t.runCLIEnv(ctx, args, []string{"CASSINI_TOPICS_SPEAKER_KEY=" + string(key)}, func(line map[string]json.RawMessage) {
		if _, ok := line["locked"]; ok {
			lockedAt = time.Now()
			run.lockWait = lockedAt.Sub(started)
		}
		if raw, ok := line["unchanged"]; ok && string(raw) == "true" {
			run.unchanged = true
			_ = json.Unmarshal(line["embedKey"], &run.embedKey)
			_ = json.Unmarshal(line["speakerTermHashes"], &run.speakers)
		}
	})
	if err != nil {
		return run, err
	}
	if !lockedAt.IsZero() {
		run.embedSeconds = time.Since(lockedAt).Seconds()
	}
	if !run.unchanged {
		if run.set, _, err = readTopicPassages(out); err != nil {
			return run, err
		}
	}
	return run, nil
}

// runCLI runs `zirmeto <args>`, hands each stdout JSON line to onLine and arms
// topicsEmbedTimeout when the CLI reports {"locked":true}.
func (t *topicsService) runCLI(ctx context.Context, args []string, onLine func(map[string]json.RawMessage)) error {
	return t.runCLIEnv(ctx, args, nil, onLine)
}

func (t *topicsService) runCLIEnv(ctx context.Context, args, extraEnv []string, onLine func(map[string]json.RawMessage)) error {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(runCtx, t.rt.cfg.ZirmetoBin, args...)
	cmd.Env = append(t.rt.modelEnv(), extraEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	if err := cmd.Start(); err != nil {
		return err
	}
	var locked bool
	var timer *time.Timer
	errTimeout := errors.New("topics embed timed out")
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		var line map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if _, ok := line["locked"]; ok && !locked {
			locked = true
			timer = time.AfterFunc(topicsEmbedTimeout, func() { cancel(errTimeout) })
		}
		onLine(line)
	}
	err = cmd.Wait()
	if timer != nil {
		timer.Stop()
	}
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(runCtx), errTimeout) {
		return errTimeout
	}
	if ctx.Err() != nil {
		if !locked {
			return errTopicsLockWait
		}
		return ctx.Err()
	}
	msg := strings.TrimSpace(stderr.String())
	if len(msg) > maxTopicsCLIStderr {
		msg = msg[len(msg)-maxTopicsCLIStderr:]
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return &topicsCLIError{code: exitErr.ExitCode(), stderr: msg}
	}
	return fmt.Errorf("zirmeto %s: %w: %s", args[1], err, msg)
}

// currentVersions asks the CLI which model, chunker and recipe it would use.
func (t *topicsService) currentVersions(ctx context.Context) (topicVersions, error) {
	t.versionsMu.Lock()
	defer t.versionsMu.Unlock()
	if !t.versionsAt.IsZero() && time.Since(t.versionsAt) < topicsVersionsTTL {
		return t.versions, nil
	}
	// Bounded: callers hold versionsMu, and a status request waits on it.
	ctx, cancel := context.WithTimeout(ctx, t.versionsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, t.rt.cfg.ZirmetoBin, "topics", "versions", "--cache-root", t.rt.cfg.ModelCacheRoot)
	cmd.Env = t.rt.modelEnv()
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return topicVersions{}, fmt.Errorf("zirmeto-nc topics versions: %w", err)
	}
	var v topicVersions
	if err := json.Unmarshal(raw, &v); err != nil {
		return topicVersions{}, fmt.Errorf("zirmeto-nc topics versions: %w", err)
	}
	// No revision means no model yet: ask again next time, so the worker
	// starts as soon as an install finishes.
	if v.ModelRevision != "" {
		t.versions, t.versionsAt = v, time.Now()
	}
	return v, nil
}

func (t *topicsService) invalidateVersions() {
	t.versionsMu.Lock()
	t.versionsAt = time.Time{}
	t.versionsMu.Unlock()
}

// ensureTextVectors embeds every control and active definition that has no
// vector for the current versions.
func (t *topicsService) ensureTextVectors(ctx context.Context, v topicVersions) error {
	missing, err := t.store.missingTextVectors(ctx, v)
	if err != nil {
		return err
	}
	var kept, out []topicText
	t.statsMu.Lock()
	for _, text := range missing {
		if t.tooLong[tooLongKey(text, v)] {
			out = append(out, text)
		} else {
			kept = append(kept, text)
		}
	}
	t.statsMu.Unlock()
	// The notice names only what is still kept out: a definition edited or
	// retired since leaves it.
	t.setTooLongNotice(ctx, out)
	if len(kept) == 0 {
		return nil
	}
	vectors, tooLong, err := t.embedTopicTexts(ctx, v, kept)
	if err != nil {
		return err
	}
	for text, vector := range vectors {
		if err := t.store.putTextVector(ctx, text.Kind, text.SHA, v, vector); err != nil {
			return err
		}
	}
	t.logf("embedded %d definitions and controls", len(vectors))
	if len(tooLong) > 0 {
		t.skipTooLong(tooLong, v)
		t.recordError(errors.New(t.setTooLongNotice(ctx, append(out, tooLong...))))
	}
	return nil
}

// embedTopicTexts uses the same query embedding recipe for saved and draft definitions.
// Only the worker persists vectors for saved definitions.
func (t *topicsService) embedTopicTexts(ctx context.Context, v topicVersions, texts []topicText) (map[topicText][]float32, []topicText, error) {
	// Embedding definitions loads the model like a meeting does.
	if err := t.memory(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, nil, errTopicsLockWait
		}
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp(t.rt.cfg.WorkRoot, topicsTextsDirPrefix)
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	in := filepath.Join(tmp, "texts.jsonl")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	byID := map[string]topicText{}
	for i, text := range texts {
		id := fmt.Sprintf("t%d", i)
		byID[id] = text
		if err := enc.Encode(map[string]string{"id": id, "text": text.Text}); err != nil {
			return nil, nil, err
		}
	}
	if err := os.WriteFile(in, buf.Bytes(), 0o600); err != nil {
		return nil, nil, err
	}
	out := filepath.Join(tmp, "vectors.jsonl")
	// A definition over the token cap is left out, not the whole batch: one
	// long definition must not stop every meeting.
	args := []string{"topics", "embed-texts", "--in", in, "--out", out, "--cache-root", t.rt.cfg.ModelCacheRoot, "--skip-too-long"}
	if n := t.embedThreads(); n > 0 {
		args = append(args, "--threads", strconv.Itoa(n))
	}
	var tooLong []topicText
	if err := t.runCLI(ctx, args, func(line map[string]json.RawMessage) {
		var id string
		if json.Unmarshal(line["tooLong"], &id) == nil {
			if text, ok := byID[id]; ok {
				tooLong = append(tooLong, text)
			}
		}
	}); err != nil {
		return nil, nil, err
	}
	vectors, revision, recipe, err := readTopicTextVectors(out)
	if err != nil {
		return nil, nil, err
	}
	if !(topicVersions{ModelRevision: revision, RecipeVersion: recipe}).sameSpace(v) {
		// The model changed under us: the next pass sees the new versions.
		t.invalidateVersions()
		return nil, nil, fmt.Errorf("definitions were embedded with %s/%s, expected %s/%s", revision, recipe, v.ModelRevision, v.RecipeVersion)
	}
	result := make(map[topicText][]float32, len(vectors))
	for id, vector := range vectors {
		if text, ok := byID[id]; ok {
			result[text] = vector
		}
	}
	return result, tooLong, nil
}

func tooLongKey(t topicText, v topicVersions) string {
	return t.Kind + "\x00" + t.SHA + "\x00" + v.ModelRevision + "\x00" + v.RecipeVersion
}

// skipTooLong remembers definitions over the token cap: they are not sent
// again until edited or the model changes.
func (t *topicsService) skipTooLong(texts []topicText, v topicVersions) {
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	if t.tooLong == nil {
		t.tooLong = map[string]bool{}
	}
	for _, text := range texts {
		t.tooLong[tooLongKey(text, v)] = true
	}
}

// setTooLongNotice makes the too-long notice name the topics of texts, the
// definitions kept out now, and returns it; "" when none is. Those topics
// are not suggested until their definition is shortened. A last error that
// showed the old notice shows the new one.
func (t *topicsService) setTooLongNotice(ctx context.Context, texts []topicText) string {
	var labels []string
	for _, text := range texts {
		// A label that cannot be read leaves the notice shorter, never
		// the definition back in.
		found, err := queryTopicRows(ctx, t.store.db, scanTopicString, `SELECT label FROM topic_library WHERE definition_sha=? AND status='active' ORDER BY label`, text.SHA)
		if err != nil {
			t.logf("name a definition that is too long: %v", err)
		}
		labels = append(labels, found...)
	}
	notice := ""
	if len(texts) > 0 {
		slices.Sort(labels)
		notice = "a definition is too long for the model, so these topics are not suggested until it is shortened: " + strings.Join(labels, ", ")
	}
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	t.tooLongNow = map[string]bool{}
	for _, text := range texts {
		if text.Kind == topicTextDefinition {
			t.tooLongNow[text.SHA] = true
		}
	}
	if notice == t.tooLongNotice {
		return notice
	}
	before := t.standingErrorLocked()
	t.tooLongNotice = notice
	if t.stats.LastError == before {
		t.stats.LastError = t.standingErrorLocked()
	}
	return notice
}

// definitionTooLong says whether the worker's last pass kept the definition
// with this hash out for being over the model's token limit.
func (t *topicsService) definitionTooLong(sha string) bool {
	t.statsMu.Lock()
	defer t.statsMu.Unlock()
	return t.tooLongNow[sha]
}
