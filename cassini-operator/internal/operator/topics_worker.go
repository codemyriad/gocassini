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
// `cassini topics embed`, stores the vectors and scores them against the
// library. It yields to recordings, waits for memory, and never counts a
// wait as a failed attempt.

// topicSettings is the topic_suggestions block of settings.json.
type topicSettings struct {
	Enabled bool `json:"enabled"`
	// Threads is the embed's CPU thread count, 0 for the default.
	Threads int `json:"threads,omitempty"`
}

const (
	// The cassini CLI's `topics` exit codes.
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
	topicsVersionsTTL    = time.Minute
	// topicsVersionsTimeout bounds `cassini topics versions`, as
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
	// versionsTimeout bounds one `cassini topics versions`.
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

	// recomputeWaited says when each proposal that waits in recompute was
	// last tried (recomputeProposals; the worker's goroutine only).
	recomputeWaited map[string]int64

	// Seams for tests.
	archive   func(ctx context.Context, opusName, dir string) (path, digest string, err error)
	delivered func(ctx context.Context, opusName string) (digest string, exists bool, err error)
	targets   func(ctx context.Context) ([]searchBackfillTarget, error)
	memory    func(ctx context.Context) error
	// archiveAnswers asks the archive for its recordings folder: nil when
	// Nextcloud answers at all, whatever a single recording does.
	archiveAnswers func(ctx context.Context) error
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
	// apps.
	Problems []string `json:"problems,omitempty"`
}

// topicsHoldStatus is a worker-wide hold as ADMIN status shows it.
type topicsHoldStatus struct {
	Reason string `json:"reason"`
	Cause  string `json:"cause"`
}

// workerStatus is a copy of the worker's counters with the hold in force and
// the standing problems filled in.
func (s *topicsService) workerStatus() topicsWorkerStats {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	st := s.stats
	if s.holdingLocked() {
		st.Hold = &topicsHoldStatus{Reason: s.hold.reason, Cause: s.hold.cause}
	}
	st.Problems = s.standingProblemsLocked()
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
	if store == nil || strings.TrimSpace(rt.cfg.CassiniBin) == "" {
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
		s.archive = func(ctx context.Context, opusName, dir string) (string, string, error) {
			local := filepath.Join(dir, opusName)
			digest, err := exapp.downloadArchiveOpus(ctx, &http.Client{Timeout: archiveOpusReadTimeout}, opusName, local)
			return local, digest, err
		}
		probe := &http.Client{Timeout: topicsArchiveProbeTimeout}
		s.archiveAnswers = func(ctx context.Context) error {
			_, err := exapp.davPropfindLeafState(ctx, probe, ncRecordingsOwner, ncRecordingsRoot)
			return err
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

func (s *topicsService) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf("topics: "+format, args...)
	}
}

func (s *topicsService) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *topicsService) settings() topicSettings { return s.rt.currentSettings().TopicSuggestions }

// on is the runtime's gate, asked again at each step of the loop.
func (s *topicsService) on(ctx context.Context) bool { return s.rt.topicSuggestionsOn(ctx) }

// startWorker runs the worker and the reconciler until the runtime stops.
// It must be called before the operator serves requests: it first removes
// the work directories of an earlier run, and a request may make one.
func (s *topicsService) startWorker() {
	s.start.Do(func() {
		s.removeLeftoverWorkDirs()
		s.rt.workerWG.Add(1)
		go s.loop()
	})
}

// removeLeftoverWorkDirs deletes the work directories an operator that was
// killed left under the work root. A deferred removal does not run then, and
// each directory holds a link to or a copy of a whole recording, or draft
// definitions, that retention and deletion would never reach.
func (s *topicsService) removeLeftoverWorkDirs() {
	root := s.rt.cfg.WorkRoot
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.logf("look for leftover work directories: %v", err)
		}
		return
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !isTopicsWorkDir(entry.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			s.logf("remove leftover work directory %s: %v", entry.Name(), err)
			continue
		}
		removed++
	}
	if removed > 0 {
		s.logf("removed %d work directories an earlier run left behind", removed)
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

func (s *topicsService) loop() {
	defer s.rt.workerWG.Done()
	if n, err := s.store.recoverRunning(s.rt.ctx); err != nil {
		s.logf("recover running rows: %v", err)
	} else if n > 0 {
		s.logf("%d meetings were running when the operator stopped; queued again", n)
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	var upkeep topicsUpkeep
	for {
		s.upkeep(s.rt.ctx, &upkeep)
		for s.rt.ctx.Err() == nil && s.runOnce(s.rt.ctx) {
		}
		// Nothing to embed: recluster rooms, while no one is recording. A
		// recording that starts cancels the pass, as it cancels an embed.
		if s.on(s.rt.ctx) && s.rt.ctx.Err() == nil {
			if workCtx, done, ok := s.beginUnlessRecording(s.rt.ctx); ok {
				if err := s.proposalPass(workCtx); err != nil && workCtx.Err() == nil {
					s.logf("proposals: %v", err)
				}
				done()
			}
		}
		select {
		case <-s.rt.ctx.Done():
			return
		case <-s.wake:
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
func (s *topicsService) upkeep(ctx context.Context, u *topicsUpkeep) {
	if s.on(ctx) {
		if !s.reconcileNow.Swap(false) && !s.reconcileDue(u.reconciled) {
			return
		}
		if err := s.reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logf("reconcile: %v", err)
			return
		}
		u.reconciled = time.Now()
		u.forgotten = u.reconciled
		return
	}
	if ctx.Err() != nil || time.Since(u.forgotten) < topicsReconcileEvery {
		return
	}
	s.forgetGoneMeetings(ctx, s.archiveListing(ctx))
	u.forgotten = time.Now()
}

// reconcileDue says whether the loop reconciles now: once an hour, and as
// soon as the first build of the tag index ends for a starter installation
// that waited for it.
func (s *topicsService) reconcileDue(last time.Time) bool {
	return time.Since(last) >= topicsReconcileEvery || s.store.startersDue()
}

// recordingIdle says whether no recording runs or has just ended. Topic work
// runs only then, whatever the processing policy allows a build.
func (s *topicsService) recordingIdle() bool {
	s.rt.priorityMu.Lock()
	defer s.rt.priorityMu.Unlock()
	return s.rt.recordingIdleLocked()
}

// beginUnlessRecording is the gate for topic work that must not wait, such as
// an embed a request asked for. ok is false while a recording runs. Otherwise
// the work runs under workCtx, which derives from ctx and is cancelled when a
// recording starts (context.Cause is then errRecordingPriority), and the
// caller calls done when the work ends.
func (s *topicsService) beginUnlessRecording(ctx context.Context) (workCtx context.Context, done func(), ok bool) {
	return s.rt.tryBeginTopicWork(ctx)
}

// paused says why the worker cannot run now, "" when it can. Locked reads
// as switched off.
func (s *topicsService) paused(ctx context.Context) string {
	if !s.rt.topicsUnlocked(ctx) {
		return "disabled"
	}
	return s.pausedWithSettings(ctx, s.settings())
}

// modelPaused says why the embedding model cannot run, "" when it can.
func (s *topicsService) modelPaused(ctx context.Context) string {
	models, err := s.rt.cachedModelInventory(ctx, deviceCPU)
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

func (s *topicsService) setPaused(reason string) {
	s.statsMu.Lock()
	s.stats.Paused = reason
	s.statsMu.Unlock()
}

// holdWorker pauses the whole worker for reason: one minute, doubling while
// the same reason repeats, at most topicsHoldMax. The first hold of a run is
// recorded as the worker's last error.
func (s *topicsService) holdWorker(reason string, cause error) {
	err := fmt.Errorf("%s: %w; no meeting is read until this is over, and no attempt is used", reason, cause)
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.hold.reason != reason {
		s.endHoldLocked()
		s.hold = topicsHold{reason: reason}
	}
	s.hold.cause = cause.Error()
	s.hold.failures++
	wait := min(topicRetryDelay(s.hold.failures), topicsHoldMax)
	s.hold.until = s.store.now().Add(wait)
	if s.hold.failures == 1 {
		s.logf("%v", err)
		s.hold.message = err.Error()
		s.stats.LastError = s.hold.message
	}
}

// clearHold ends the run of holds for reason: what did not answer has
// answered.
func (s *topicsService) clearHold(reason string) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.hold.reason == reason {
		s.endHoldLocked()
	}
}

// endHoldLocked ends the current hold. A last error that still shows the
// hold falls back to what fails apart from it. The caller holds statsMu.
func (s *topicsService) endHoldLocked() {
	if s.hold.message != "" && s.stats.LastError == s.hold.message {
		s.stats.LastError = s.standingErrorLocked()
	}
	s.hold = topicsHold{}
}

// reconcileSoon has the worker reconcile before its next pass, as it does
// when suggestions are switched on.
func (s *topicsService) reconcileSoon() {
	s.reconcileNow.Store(true)
	s.wakeUp()
}

// tryNow ends any hold and wakes the worker: an administrator changed
// something, so what did not answer may answer now.
func (s *topicsService) tryNow() {
	s.statsMu.Lock()
	s.endHoldLocked()
	s.statsMu.Unlock()
	s.wakeUp()
}

// held is the reason the whole worker waits now, "" when it does not.
func (s *topicsService) held() string {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.holdingLocked() {
		return s.hold.reason
	}
	return ""
}

// holdingLocked says whether a hold is in force now. The caller holds
// statsMu.
func (s *topicsService) holdingLocked() bool {
	return s.hold.reason != "" && s.store.now().Before(s.hold.until)
}

// archiveDown says whether a failed archive read is the archive's failure
// and not the meeting's: Nextcloud does not answer for its recordings folder
// either.
func (s *topicsService) archiveDown(ctx context.Context, err error) bool {
	var archiveErr *topicsArchiveError
	if !errors.As(err, &archiveErr) || errors.Is(err, errMeetingRetired) || s.archiveAnswers == nil {
		return false
	}
	return s.archiveAnswers(ctx) != nil
}

// runOnce processes at most one meeting; false when there was nothing to do.
func (s *topicsService) runOnce(ctx context.Context) bool {
	reason := s.paused(ctx)
	if reason == "" {
		reason = s.held()
	}
	s.setPaused(reason)
	if reason != "" {
		return false
	}
	versions, err := s.currentVersions(ctx)
	if err != nil || versions.ModelRevision == "" {
		s.setPaused(topicReasonModelUnavailable)
		return false
	}
	// A new model or recipe makes every stored vector stale: queue them now
	// rather than at the next hourly pass.
	if s.seenVersions != (topicVersions{}) && s.seenVersions != versions {
		if err := s.reconcile(ctx); err != nil {
			s.logf("reconcile after a version change: %v", err)
		}
	}
	s.seenVersions = versions
	// Wait for recordings before claiming, so a claimed row is running.
	workCtx, done, err := s.rt.beginTopicWork()
	if err != nil {
		return false
	}
	defer done()
	// The preview may have been locked or switched off while this waited.
	if !s.on(ctx) {
		return false
	}
	if err := s.ensureTextVectors(workCtx, versions); err != nil {
		if !errors.Is(err, errTopicsLockWait) && workCtx.Err() == nil {
			// Every pass would start the CLI and load the model again.
			s.holdWorker(topicReasonDefinitionsFailed, fmt.Errorf("embed definitions: %w", err))
		}
		return false
	}
	s.clearHold(topicReasonDefinitionsFailed)
	// Switching off stops new claims, even one that waited for a recording.
	if !s.on(ctx) {
		return false
	}
	var problems []string
	if err := s.fitGates(workCtx, versions); err != nil && workCtx.Err() == nil {
		err = fmt.Errorf("fit topic gates: %w", err)
		s.recordError(err)
		problems = append(problems, err.Error())
	}
	if err := s.rescorePending(workCtx, versions); err != nil && workCtx.Err() == nil {
		err = fmt.Errorf("rescore: %w", err)
		s.recordError(err)
		problems = append(problems, err.Error())
	}
	// A pass a recording cut short says nothing about these steps.
	if workCtx.Err() == nil {
		s.statsMu.Lock()
		s.passProblems = problems
		s.statsMu.Unlock()
	}
	row, ok, err := s.store.claimNext(ctx, !s.buildsWaiting(ctx))
	if err != nil {
		s.logf("claim: %v", err)
		return false
	}
	if !ok {
		return false
	}
	s.process(workCtx, row, versions)
	return true
}

// buildsWaiting says whether a meeting build is queued or running: backfill
// work waits for it.
func (s *topicsService) buildsWaiting(ctx context.Context) bool {
	var n int
	err := s.rt.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE stage IN ('build','seal') AND state IN ('queued','running')`).Scan(&n)
	return err != nil || n > 0
}

// standingProblemsLocked are what still fail apart from any one meeting: the
// pass's own steps and definitions that are too long. The caller holds
// statsMu.
func (s *topicsService) standingProblemsLocked() []string {
	problems := slices.Clone(s.passProblems)
	if s.tooLongNotice != "" {
		problems = append(problems, s.tooLongNotice)
	}
	return problems
}

// standingErrorLocked is standingProblemsLocked as one line, for the last
// error. The caller holds statsMu.
func (s *topicsService) standingErrorLocked() string {
	return strings.Join(s.standingProblemsLocked(), "; ")
}

func (s *topicsService) recordError(err error) {
	s.logf("%v", err)
	s.statsMu.Lock()
	s.stats.LastError = err.Error()
	s.statsMu.Unlock()
}

// process embeds and scores one claimed meeting.
func (s *topicsService) process(ctx context.Context, row topicMeetingRow, versions topicVersions) {
	base := context.WithoutCancel(ctx)
	deferred := func(retry time.Duration, reason string) {
		if err := s.store.release(base, row, time.Now().Add(retry), reason); err != nil {
			s.logf("release %s: %v", row.OpusName, err)
		}
	}
	// fail charges the meeting an attempt, unless the work was stopped: a
	// read that a recording or shutdown cut short is not the meeting's
	// failure, whichever step it stopped.
	fail := func(err error) {
		if ctx.Err() != nil {
			if errors.Is(context.Cause(ctx), errRecordingPriority) {
				s.countPreemption()
			}
			deferred(0, "")
			return
		}
		s.failRow(base, row, err)
	}
	if err := s.memory(ctx); err != nil {
		if ctx.Err() != nil {
			s.countPreemption()
			deferred(0, "")
			return
		}
		s.statsMu.Lock()
		s.stats.MemoryDeferrals++
		s.statsMu.Unlock()
		deferred(topicsMemoryRetry, "waiting for memory")
		return
	}
	tmp, err := os.MkdirTemp(s.rt.cfg.WorkRoot, topicsWorkDirPrefix)
	if err != nil {
		fail(err)
		return
	}
	defer os.RemoveAll(tmp)
	input, local, unavailable, err := s.transcriptSource(ctx, row, tmp)
	switch {
	case ctx.Err() != nil:
		s.countPreemption()
		deferred(0, "")
		return
	case unavailable != "":
		if err := s.store.markUnavailable(base, row, unavailable); err != nil {
			s.logf("record %s unavailable: %v", row.OpusName, err)
		}
		s.logf("%s not checked (%s)", row.OpusName, unavailable)
		return
	case err != nil:
		down := s.archiveDown(ctx, err)
		switch {
		case ctx.Err() != nil:
			s.countPreemption()
			deferred(0, "")
		case down:
			// Nextcloud is down or in maintenance: every queued meeting
			// would fail the same way, so the worker waits instead.
			s.holdWorker(topicReasonArchiveUnavailable, err)
			deferred(0, topicReasonArchiveUnavailable)
		default:
			fail(err)
		}
		return
	}
	knownKey, err := s.vectors.embedKey(ctx, row.OpusName)
	if err != nil {
		fail(err)
		return
	}
	out := filepath.Join(tmp, "passages.jsonl")
	started := time.Now()
	run, err := s.runEmbed(ctx, input, out, knownKey)
	if draftFormat(err) && local {
		// Published in a pre-publication draft of the format, which this
		// build does not read. The promoted copy is the delivered build, so
		// the job's bundle beside it is the one that produced it.
		bundle, ok, linkErr := s.linkBundle(row, tmp)
		if linkErr != nil {
			fail(linkErr)
			return
		}
		if ok {
			run, err = s.runEmbed(ctx, bundle, out, knownKey)
		}
	}
	if draftFormat(err) && knownKey != "" {
		// Read from its bundle before, which retention has removed since:
		// the stored vectors still hold it, in the current vector space.
		stored, ok, verr := s.vectors.meeting(ctx, row.OpusName)
		if verr == nil && ok && stored.EmbedKey == knownKey && stored.ModelRevision == versions.ModelRevision &&
			stored.RecipeVersion == versions.RecipeVersion && stored.ChunkerVersion == versions.ChunkerVersion {
			run, err = topicsEmbedRun{unchanged: true, embedKey: knownKey}, nil
		}
	}
	if err != nil {
		var cliErr *topicsCLIError
		switch {
		case errors.Is(err, errTopicsLockWait) || ctx.Err() != nil:
			if errors.Is(context.Cause(ctx), errRecordingPriority) {
				s.countPreemption()
			}
			deferred(0, "")
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitTranscript:
			if err := s.store.markUnavailable(base, row, cliErr.reason()); err != nil {
				s.logf("record %s unavailable: %v", row.OpusName, err)
			}
			s.logf("%s not checked (%s)", row.OpusName, cliErr.reason())
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitModelFault:
			if err := s.store.blockNow(base, row, topicReasonModelFault, cliErr.Error(), versions.ModelRevision); err != nil {
				s.logf("block %s: %v", row.OpusName, err)
			}
			s.recordError(err)
		case errors.As(err, &cliErr) && cliErr.code == topicsCLIExitUnavailable:
			// The model or runtime went away: wait for an admin, no attempt.
			// The whole worker waits, or every queued meeting would be
			// fetched and fail the same way in turn.
			s.invalidateVersions()
			s.rt.invalidateModelInventory()
			s.holdWorker(topicReasonModelUnavailable, err)
			deferred(time.Minute, topicReasonModelUnavailable)
		default:
			fail(err)
		}
		return
	}
	s.clearHold(topicReasonModelUnavailable)
	var set topicPassageSet
	if run.unchanged {
		stored, ok, err := s.vectors.meeting(ctx, row.OpusName)
		if err != nil || !ok || stored.EmbedKey != run.embedKey {
			// The sidecar lost them since the key was read: embed again.
			if err := s.vectors.forgetMeeting(ctx, row.OpusName); err != nil {
				fail(err)
				return
			}
			deferred(0, "")
			return
		}
		set = stored
		if run.speakers != nil && !slices.Equal(run.speakers, stored.SpeakerTermHashes) {
			if err := s.vectors.setSpeakerTerms(base, row.OpusName, stored.EmbedKey, run.speakers); err != nil && !errors.Is(err, errMeetingRetired) {
				fail(err)
				return
			}
			set.SpeakerTermHashes = run.speakers
		}
	} else {
		set, err = readTopicPassagesFile(out)
		if err != nil {
			fail(err)
			return
		}
		if err := s.vectors.replaceMeeting(base, row.OpusName, set); err != nil {
			if errors.Is(err, errMeetingRetired) {
				s.dropRetired(base, row)
				return
			}
			fail(err)
			return
		}
		s.statsMu.Lock()
		s.stats.Embedded++
		if seconds := run.embedSeconds; seconds > 0 {
			s.stats.TokensPerSecond = float64(run.tokens) / seconds
		}
		s.stats.LockWaitSeconds += run.lockWait.Seconds()
		s.statsMu.Unlock()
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
	if set.ModelRevision != versions.ModelRevision || set.RecipeVersion != versions.RecipeVersion || set.ChunkerVersion != versions.ChunkerVersion {
		s.invalidateVersions()
		deferred(0, "")
		return
	}
	inputs, ready, err := s.store.scoringInputs(base, versions)
	if err != nil || !ready {
		if err == nil {
			err = errors.New("the control definitions have no vectors yet")
		}
		fail(err)
		return
	}
	scores := scoreMeetingTopics(set.passages(), inputs)
	if err := s.store.finishMeeting(base, row, s.rt.store, s.vectors.generation, result, scores); err != nil {
		if errors.Is(err, errMeetingRetired) {
			s.dropRetired(base, row)
			return
		}
		fail(err)
		return
	}
	s.markRoomDirty(base, row.OpusName)
	// A meeting read to the end: an earlier meeting's error no longer
	// describes the worker. What still fails outside meetings stays.
	s.statsMu.Lock()
	s.stats.LastError = s.standingErrorLocked()
	if run.unchanged {
		s.stats.Rescored++
	}
	s.statsMu.Unlock()
	// The log reaches administrators through support bundles, and an
	// administrator gets no extra view of meetings: it says that a meeting
	// was read, never what it was suggested.
	s.logf("%s done passages=%d unchanged=%t in %s", row.OpusName, len(set.Passages), run.unchanged, time.Since(started).Round(time.Millisecond))
}

func setTokens(set topicPassageSet) int {
	n := 0
	for _, p := range set.Passages {
		n += p.TokenCount
	}
	return n
}

// dropRetired deletes the claimed row of a meeting retired while it ran.
func (s *topicsService) dropRetired(ctx context.Context, row topicMeetingRow) {
	if err := s.store.dropRetired(ctx, row); err != nil {
		s.logf("drop retired %s: %v", row.OpusName, err)
	}
}

func (s *topicsService) countPreemption() {
	s.statsMu.Lock()
	s.stats.Preemptions++
	s.statsMu.Unlock()
}

func (s *topicsService) failRow(ctx context.Context, row topicMeetingRow, err error) {
	s.recordError(fmt.Errorf("%s: %w", row.OpusName, err))
	blocked, e := s.store.fail(ctx, row, err)
	if e != nil {
		s.logf("record failure of %s: %v", row.OpusName, e)
		return
	}
	if blocked {
		s.logf("%s blocked after %d attempts", row.OpusName, topicMaxAttempts)
	}
}

// transcriptSource puts the delivered recording's transcript at a private
// path under dir: the promoted local copy when it is the delivered build
// (local), else the archive's own copy. unavailable names a meeting that has
// no delivered recording to read.
func (s *topicsService) transcriptSource(ctx context.Context, row topicMeetingRow, dir string) (path string, local bool, unavailable string, err error) {
	digest := row.DeliveredDigest
	if digest == "" && s.delivered != nil {
		var exists bool
		digest, exists, err = s.delivered(ctx, row.OpusName)
		if err != nil {
			return "", false, "", &topicsArchiveError{fmt.Errorf("read delivered state: %w", err)}
		}
		s.clearHold(topicReasonArchiveUnavailable)
		if !exists {
			return "", false, "recording-missing", nil
		}
	}
	if digest != "" {
		if path, ok, err := s.localCopy(row, digest, dir); err != nil || ok {
			return path, ok, "", err
		}
	}
	if s.archive == nil {
		return "", false, "", fmt.Errorf("the local copy is not the delivered build and the archive cannot be read")
	}
	path, _, err = s.archive(ctx, row.OpusName, dir)
	if err != nil {
		return "", false, "", &topicsArchiveError{err}
	}
	s.clearHold(topicReasonArchiveUnavailable)
	return path, false, "", nil
}

// localCopy links the promoted recording into dir when its digest is the
// delivered one, holding the archive gates so retention and promotion cannot
// change it during the check. The link keeps the bytes for the embed.
func (s *topicsService) localCopy(row topicMeetingRow, digest, dir string) (string, bool, error) {
	if s.rt.store != nil {
		s.rt.store.artifactGate.RLock()
		defer s.rt.store.artifactGate.RUnlock()
		unlock := s.rt.store.lockArtifacts(row.JobID)
		defer unlock()
	}
	local := canonicalOpusPath(s.rt.cfg.WorkRoot, row.JobID)
	if meetingExtension(row.OpusName) == ".json" {
		local = filepath.Join(currentRoot(s.rt.cfg.WorkRoot), row.JobID+".json")
	}
	sum, err := fileSHA256(local)
	if err != nil || !strings.EqualFold(sum, digest) {
		return "", false, nil
	}
	dest := filepath.Join(dir, row.OpusName)
	if err := os.Link(local, dest); err != nil {
		if err := copyFile(local, dest, 0o600); err != nil {
			return "", false, err
		}
	}
	return dest, true, nil
}

// topicsCLIError is a `cassini topics` failure with its exit code.
type topicsCLIError struct {
	code   int
	stderr string
}

func (e *topicsCLIError) Error() string {
	return fmt.Sprintf("cassini topics exited %d: %s", e.code, e.stderr)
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
func (s *topicsService) linkBundle(row topicMeetingRow, dir string) (string, bool, error) {
	if s.rt.store != nil {
		s.rt.store.artifactGate.RLock()
		defer s.rt.store.artifactGate.RUnlock()
		unlock := s.rt.store.lockArtifacts(row.JobID)
		defer unlock()
	}
	src := canonicalMeetingPath(s.rt.cfg.WorkRoot, row.JobID)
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
// "cassini topics embed: transcript-integrity: ...".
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

type topicsEmbedRun struct {
	unchanged    bool
	embedKey     string
	speakers     []string
	header       topicPassagesHeader
	tokens       int
	lockWait     time.Duration
	embedSeconds float64
}

// runEmbed runs `cassini topics embed`. The timeout starts once the CLI holds
// the inference lock; a cancel before that is errTopicsLockWait.
func (s *topicsService) runEmbed(ctx context.Context, input, out, knownKey string) (topicsEmbedRun, error) {
	args := []string{"topics", "embed", "--input", input, "--out", out, "--cache-root", s.rt.cfg.ModelCacheRoot}
	if knownKey != "" {
		args = append(args, "--known-key", knownKey)
	}
	if n := s.embedThreads(); n > 0 {
		args = append(args, "--threads", strconv.Itoa(n))
	}
	var run topicsEmbedRun
	started := time.Now()
	var lockedAt time.Time
	key, err := s.store.speakerKey(ctx)
	if err != nil {
		return run, err
	}
	err = s.runCLIEnv(ctx, args, []string{"CASSINI_TOPICS_SPEAKER_KEY=" + string(key)}, func(line map[string]json.RawMessage) {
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
		header, tokens, err := readTopicPassagesHeader(out)
		if err != nil {
			return run, err
		}
		run.header, run.tokens, run.embedKey = header, tokens, header.EmbedKey
	}
	return run, nil
}

// runCLI runs `cassini <args>`, hands each stdout JSON line to onLine and arms
// topicsEmbedTimeout when the CLI reports {"locked":true}.
func (s *topicsService) runCLI(ctx context.Context, args []string, onLine func(map[string]json.RawMessage)) error {
	return s.runCLIEnv(ctx, args, nil, onLine)
}

func (s *topicsService) runCLIEnv(ctx context.Context, args, extraEnv []string, onLine func(map[string]json.RawMessage)) error {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(runCtx, s.rt.cfg.CassiniBin, args...)
	cmd.Env = append(s.rt.modelEnv(), extraEnv...)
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
	return fmt.Errorf("cassini %s: %w: %s", args[1], err, msg)
}

// currentVersions asks the CLI which model, chunker and recipe it would use.
func (s *topicsService) currentVersions(ctx context.Context) (topicVersions, error) {
	s.versionsMu.Lock()
	defer s.versionsMu.Unlock()
	if !s.versionsAt.IsZero() && time.Since(s.versionsAt) < topicsVersionsTTL {
		return s.versions, nil
	}
	// Bounded: callers hold versionsMu, and a status request waits on it.
	ctx, cancel := context.WithTimeout(ctx, s.versionsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.rt.cfg.CassiniBin, "topics", "versions", "--cache-root", s.rt.cfg.ModelCacheRoot)
	cmd.Env = s.rt.modelEnv()
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return topicVersions{}, fmt.Errorf("cassini topics versions: %w", err)
	}
	var v topicVersions
	if err := json.Unmarshal(raw, &v); err != nil {
		return topicVersions{}, fmt.Errorf("cassini topics versions: %w", err)
	}
	// No revision means no model yet: ask again next time, so the worker
	// starts as soon as an install finishes.
	if v.ModelRevision != "" {
		s.versions, s.versionsAt = v, time.Now()
	}
	return v, nil
}

func (s *topicsService) invalidateVersions() {
	s.versionsMu.Lock()
	s.versionsAt = time.Time{}
	s.versionsMu.Unlock()
}

// ensureTextVectors embeds every control and active definition that has no
// vector for the current versions.
func (s *topicsService) ensureTextVectors(ctx context.Context, v topicVersions) error {
	missing, err := s.store.missingTextVectors(ctx, v)
	if err != nil {
		return err
	}
	var kept, out []topicText
	s.statsMu.Lock()
	for _, t := range missing {
		if s.tooLong[tooLongKey(t, v)] {
			out = append(out, t)
		} else {
			kept = append(kept, t)
		}
	}
	s.statsMu.Unlock()
	// The notice names only what is still kept out: a definition edited or
	// retired since leaves it.
	s.setTooLongNotice(ctx, out)
	if len(kept) == 0 {
		return nil
	}
	vectors, tooLong, err := s.embedTopicTexts(ctx, v, kept)
	if err != nil {
		return err
	}
	for t, vector := range vectors {
		if err := s.store.putTextVector(ctx, t.Kind, t.SHA, v, vector); err != nil {
			return err
		}
	}
	s.logf("embedded %d definitions and controls", len(vectors))
	if len(tooLong) > 0 {
		s.skipTooLong(tooLong, v)
		s.recordError(errors.New(s.setTooLongNotice(ctx, append(out, tooLong...))))
	}
	return nil
}

// embedTopicTexts uses the same query embedding recipe for saved and draft definitions.
// Only the worker persists vectors for saved definitions.
func (s *topicsService) embedTopicTexts(ctx context.Context, v topicVersions, texts []topicText) (map[topicText][]float32, []topicText, error) {
	// Embedding definitions loads the model like a meeting does.
	if err := s.memory(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, nil, errTopicsLockWait
		}
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp(s.rt.cfg.WorkRoot, topicsTextsDirPrefix)
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	in := filepath.Join(tmp, "texts.jsonl")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	byID := map[string]topicText{}
	for i, t := range texts {
		id := fmt.Sprintf("t%d", i)
		byID[id] = t
		if err := enc.Encode(map[string]string{"id": id, "text": t.Text}); err != nil {
			return nil, nil, err
		}
	}
	if err := os.WriteFile(in, buf.Bytes(), 0o600); err != nil {
		return nil, nil, err
	}
	out := filepath.Join(tmp, "vectors.jsonl")
	// A definition over the token cap is left out, not the whole batch: one
	// long definition must not stop every meeting.
	args := []string{"topics", "embed-texts", "--in", in, "--out", out, "--cache-root", s.rt.cfg.ModelCacheRoot, "--skip-too-long"}
	if n := s.embedThreads(); n > 0 {
		args = append(args, "--threads", strconv.Itoa(n))
	}
	var tooLong []topicText
	if err := s.runCLI(ctx, args, func(line map[string]json.RawMessage) {
		var id string
		if json.Unmarshal(line["tooLong"], &id) == nil {
			if t, ok := byID[id]; ok {
				tooLong = append(tooLong, t)
			}
		}
	}); err != nil {
		return nil, nil, err
	}
	vectors, revision, recipe, err := readTopicTextVectors(out)
	if err != nil {
		return nil, nil, err
	}
	if revision != v.ModelRevision || recipe != v.RecipeVersion {
		// The model changed under us: the next pass sees the new versions.
		s.invalidateVersions()
		return nil, nil, fmt.Errorf("definitions were embedded with %s/%s, expected %s/%s", revision, recipe, v.ModelRevision, v.RecipeVersion)
	}
	result := make(map[topicText][]float32, len(vectors))
	for id, vector := range vectors {
		if t, ok := byID[id]; ok {
			result[t] = vector
		}
	}
	return result, tooLong, nil
}

func tooLongKey(t topicText, v topicVersions) string {
	return t.Kind + "\x00" + t.SHA + "\x00" + v.ModelRevision + "\x00" + v.RecipeVersion
}

// skipTooLong remembers definitions over the token cap: they are not sent
// again until edited or the model changes.
func (s *topicsService) skipTooLong(texts []topicText, v topicVersions) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if s.tooLong == nil {
		s.tooLong = map[string]bool{}
	}
	for _, t := range texts {
		s.tooLong[tooLongKey(t, v)] = true
	}
}

// setTooLongNotice makes the too-long notice name the topics of texts, the
// definitions kept out now, and returns it; "" when none is. Those topics
// are not suggested until their definition is shortened. A last error that
// showed the old notice shows the new one.
func (s *topicsService) setTooLongNotice(ctx context.Context, texts []topicText) string {
	var labels []string
	for _, t := range texts {
		// A label that cannot be read leaves the notice shorter, never
		// the definition back in.
		found, err := queryTopicRows(ctx, s.store.db, scanTopicString, `SELECT label FROM topic_library WHERE definition_sha=? AND status='active' ORDER BY label`, t.SHA)
		if err != nil {
			s.logf("name a definition that is too long: %v", err)
		}
		labels = append(labels, found...)
	}
	notice := ""
	if len(texts) > 0 {
		slices.Sort(labels)
		notice = "a definition is too long for the model, so these topics are not suggested until it is shortened: " + strings.Join(labels, ", ")
	}
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	s.tooLongNow = map[string]bool{}
	for _, t := range texts {
		if t.Kind == topicTextDefinition {
			s.tooLongNow[t.SHA] = true
		}
	}
	if notice == s.tooLongNotice {
		return notice
	}
	before := s.standingErrorLocked()
	s.tooLongNotice = notice
	if s.stats.LastError == before {
		s.stats.LastError = s.standingErrorLocked()
	}
	return notice
}

// definitionTooLong says whether the worker's last pass kept the definition
// with this hash out for being over the model's token limit.
func (s *topicsService) definitionTooLong(sha string) bool {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	return s.tooLongNow[sha]
}

// topicPassagesHeader is the first line of a `cassini topics embed` output.
type topicPassagesHeader struct {
	Format             string   `json:"format"`
	EmbedKey           string   `json:"embedKey"`
	PayloadSHA256      string   `json:"payloadSha256"`
	ModelRevision      string   `json:"modelRevision"`
	ChunkerVersion     string   `json:"chunkerVersion"`
	RecipeVersion      string   `json:"recipeVersion"`
	Dimensions         int      `json:"dimensions"`
	Count              int      `json:"count"`
	Language           string   `json:"language"`
	LanguageConfidence float64  `json:"languageConfidence"`
	DetectorVersion    string   `json:"detectorVersion"`
	SpeakerTermHashes  []string `json:"speakerTermHashes"`
}

func readTopicPassagesHeader(path string) (topicPassagesHeader, int, error) {
	set, header, err := readTopicPassages(path)
	return header, setTokens(set), err
}

func readTopicPassagesFile(path string) (topicPassageSet, error) {
	set, _, err := readTopicPassages(path)
	return set, err
}

func readTopicPassages(path string) (topicPassageSet, topicPassagesHeader, error) {
	var set topicPassageSet
	var header topicPassagesHeader
	f, err := os.Open(path)
	if err != nil {
		return set, header, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for i := 0; scanner.Scan(); i++ {
		if i == 0 {
			if err := json.Unmarshal(scanner.Bytes(), &header); err != nil || header.Format != "cassini.topic-passages.v1" {
				return set, header, fmt.Errorf("%s is not a cassini.topic-passages.v1 file", path)
			}
			continue
		}
		var line struct {
			Ordinal     int       `json:"ordinal"`
			StartMS     int64     `json:"startMs"`
			EndMS       int64     `json:"endMs"`
			WordCount   int       `json:"wordCount"`
			TokenCount  int       `json:"tokenCount"`
			Boundary    string    `json:"boundary"`
			StarterCues uint16    `json:"starterCues"`
			Vector      []float32 `json:"vector"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			return set, header, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		if len(line.Vector) != header.Dimensions {
			return set, header, fmt.Errorf("%s line %d: %d dimensions, the header says %d", path, i+1, len(line.Vector), header.Dimensions)
		}
		set.Passages = append(set.Passages, topicStoredPassage{
			topicPassage: topicPassage{StartMS: line.StartMS, EndMS: line.EndMS, WordCount: line.WordCount, Vector: line.Vector, StarterCues: line.StarterCues},
			Ordinal:      line.Ordinal, TokenCount: line.TokenCount, Boundary: line.Boundary,
		})
	}
	if err := scanner.Err(); err != nil {
		return set, header, err
	}
	if len(set.Passages) != header.Count {
		return set, header, fmt.Errorf("%s has %d passages, the header says %d", path, len(set.Passages), header.Count)
	}
	set.EmbedKey, set.ModelRevision, set.ChunkerVersion, set.RecipeVersion = header.EmbedKey, header.ModelRevision, header.ChunkerVersion, header.RecipeVersion
	set.PayloadSHA256, set.Language, set.LanguageConfidence, set.DetectorVersion = header.PayloadSHA256, header.Language, header.LanguageConfidence, header.DetectorVersion
	set.SpeakerTermHashes = header.SpeakerTermHashes
	return set, header, nil
}

func readTopicTextVectors(path string) (map[string][]float32, string, string, error) {
	defs, revision, recipe, err := readTopicsDefinitions(path)
	return defs, revision, recipe, err
}
