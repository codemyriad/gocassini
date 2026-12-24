package operator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Repair actions are the alternative to telling an administrator to go and run
// a command (D-798, review 2026-09-25).
//
// The panel is ADMIN-only and the operator can already do this work, so a row
// that knows its own remedy offers a button instead of a shell line. Printing
// `cassini-operator backfill-search` asked a reader to find a terminal, find
// the right container, and get the invocation right, to trigger something the
// process showing them the message could simply do.
const repairBackfillSearch = "backfill_search"

// backfillRunTimeout bounds a run started from the panel. The CLI allows two
// hours because a human is watching it; this one reports through a row that is
// read on demand, so it is generous for the same reason.
const backfillRunTimeout = 2 * time.Hour

const (
	searchRepairArchiveUnreadable = "archive"
	searchRepairIndexUnavailable  = "index"
	searchRepairEnvironment       = "environment"
)

type searchRepairError struct {
	kind string
	err  error
}

func (e *searchRepairError) Error() string { return e.err.Error() }
func (e *searchRepairError) Unwrap() error { return e.err }

func searchRepairFailure(kind string, err error) error {
	return &searchRepairError{kind: kind, err: err}
}

type searchRepairState struct {
	mu        sync.Mutex
	running   bool
	startedAt time.Time
	finished  time.Time
	report    searchBackfillReport
	err       error
	ran       bool
}

func (s *searchRepairState) snapshot() (running bool, ran bool, report searchBackfillReport, err error, finished time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running, s.ran, s.report, s.err, s.finished
}

// The in-process repair reads the Nextcloud owner archive. A local catalog can
// be checked for gaps, but that does not give this repair a local archive reader.
func (rt *Runtime) canBackfillSearch() bool {
	if rt.searchStore == nil || rt.resolvedPublishSinkName() != publishSinkNextcloudFiles {
		return false
	}
	cfg, err := LoadExAppConfig()
	return err == nil && cfg.Active
}

// startSearchBackfill runs the backfill in this process, against the index the
// operator already has open.
//
// Not the CLI path: `cassini-operator backfill-search` opens its own store and
// resolves the storage mode itself because it is a separate process. Both of
// those are already true here, and a second process opening the same SQLite
// index while this one holds it is the thing to avoid.
//
// Returns false when a run is already in flight, so a second click joins the
// first rather than starting a competing pass over the archive.
func (rt *Runtime) startSearchBackfill() bool {
	if !rt.claimSearchBackfill() {
		return false
	}
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		rt.runClaimedSearchBackfill()
	}()
	return true
}

// claimSearchBackfill marks a run as started, or returns false when one
// already is.
func (rt *Runtime) claimSearchBackfill() bool {
	state := &rt.searchRepair
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.running {
		return false
	}
	state.running = true
	state.startedAt = time.Now()
	state.err = nil
	state.report = searchBackfillReport{}
	return true
}

// runClaimedSearchBackfill runs the backfill claimSearchBackfill claimed and
// records how it went.
func (rt *Runtime) runClaimedSearchBackfill() (searchBackfillReport, error) {
	run := rt.searchBackfillRun
	if run == nil {
		run = rt.runSearchBackfill
	}
	report, err := run()
	state := &rt.searchRepair
	state.mu.Lock()
	state.running = false
	state.ran = true
	state.finished = time.Now()
	state.report = report
	state.err = err
	state.mu.Unlock()
	// The coverage row is computed from the index, which has just changed.
	// Retake it here rather than leaving a stale finding on screen until
	// somebody presses the button again.
	rt.recordArchiveCoverage(rt.ctx)
	if err != nil {
		rt.logger.Printf("ERROR: search backfill failed: %v", err)
		return report, err
	}
	rt.logger.Printf("search backfill: indexed=%d unchanged=%d not-searchable=%d failed=%d",
		report.Indexed, report.Unchanged, report.Unavailable, report.Failed)
	return report, nil
}

// searchRefillDelays are the waits between attempts of the start-up refill,
// about 25 minutes in all.
var searchRefillDelays = []time.Duration{
	15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute,
}

// refillReplacedSearchIndex starts the health panel's backfill when this
// start replaced an index an older build wrote: a schema change empties
// search, and nobody should have to notice that and press the button. If the
// operator stops before the run ends, the health check still reports the gap
// and the button is still there.
//
// The first attempt runs seconds after start, often while Nextcloud is still
// registering the app after the upgrade and refuses its requests (401 on
// staging, 2026-12-08). So a failed attempt, or one that left meetings out,
// is tried again after a wait.
func (rt *Runtime) refillReplacedSearchIndex() {
	if rt.searchStore == nil || !rt.searchStore.replaced {
		return
	}
	if !rt.canBackfillSearch() {
		rt.logger.Printf("search index was rebuilt empty; it fills as meetings are published, or from the health panel's re-index")
		return
	}
	rt.logger.Printf("search index was rebuilt empty; re-indexing the archive")
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		rt.refillSearchIndex(searchRefillDelays)
	}()
}

// refillSearchIndex runs the backfill until a run reads the whole archive,
// waiting delays[i] after the i-th failed attempt. A run somebody started
// from the health panel takes over: this one stops.
func (rt *Runtime) refillSearchIndex(delays []time.Duration) {
	wait := rt.searchRefillWait
	if wait == nil {
		wait = sleepCtx
	}
	for attempt := 0; ; attempt++ {
		if !rt.claimSearchBackfill() {
			rt.logger.Printf("search refill: a re-index is already running; leaving it to that run")
			return
		}
		report, err := rt.runClaimedSearchBackfill()
		if err == nil && report.Failed == 0 {
			return
		}
		if attempt >= len(delays) {
			rt.logger.Printf("WARNING: search refill gave up after %d attempts; re-index from the health panel once Nextcloud answers", attempt+1)
			return
		}
		rt.logger.Printf("search refill: attempt %d did not read the whole archive; trying again in %s", attempt+1, delays[attempt])
		if !wait(rt.ctx, delays[attempt]) {
			return
		}
	}
}

func (rt *Runtime) runSearchBackfill() (searchBackfillReport, error) {
	if rt.searchStore == nil {
		return searchBackfillReport{}, searchRepairFailure(searchRepairIndexUnavailable, errors.New("the search index is not open"))
	}
	cfg, err := LoadExAppConfig()
	if err != nil {
		return searchBackfillReport{}, searchRepairFailure(searchRepairEnvironment, fmt.Errorf("read the AppAPI environment: %w", err))
	}
	if !cfg.Active {
		return searchBackfillReport{}, searchRepairFailure(searchRepairEnvironment, errors.New("backfill needs the AppAPI environment"))
	}
	cfg.lifecycle = rt.store
	ctx, cancel := context.WithTimeout(rt.ctx, backfillRunTimeout)
	defer cancel()
	targets, err := cfg.archiveBackfillTargets(ctx)
	if err != nil {
		return searchBackfillReport{}, searchRepairFailure(searchRepairArchiveUnreadable, fmt.Errorf("read the archive catalog: %w", err))
	}
	if len(targets) == 0 {
		return searchBackfillReport{}, nil
	}
	report, err := rt.backfillSearchIndex(ctx, targets,
		cfg.archiveDeliveredState(),
		cfg.archiveOpusReader(rt.cfg.CassiniBin, rt.cfg.WorkRoot))
	if err != nil {
		return report, searchRepairFailure(searchRepairIndexUnavailable, err)
	}
	return report, nil
}
