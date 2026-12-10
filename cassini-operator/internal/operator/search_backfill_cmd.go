package operator

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// `cassini-operator backfill-search`: index meetings published before the
// search index existed (D-623).
//
// A hand-run admin command. It scans the owner archive without turning a
// normal operator restart into a potentially large indexing job.
//
// It is safe to re-run and safe to interrupt. A meeting already indexed from
// the same delivered artifact is skipped — one PROPFIND when the delivery
// stamped a checksum, a re-download to learn the digest when it did not
// (uploads from before OC-Checksum) — and a meeting it could not index is
// recorded with a reason rather than left to look searched.
const backfillSearchCommand = "backfill-search"

// backfillSearchTimeout bounds the whole interactive run.
const backfillSearchTimeout = 2 * time.Hour

const (
	// backfillSearchExitOK: the run completed. Meetings it could not index are
	// reported and recorded, and that is a normal outcome rather than a failure
	// — an archive always has some.
	backfillSearchExitOK = 0
	// backfillSearchExitUsage: bad flags.
	backfillSearchExitUsage = 2
	// backfillSearchExitNotStarted: nothing was read or written. Distinguished
	// because the index is disposable, so "nothing happened" and "the index is
	// now partly rebuilt" call for different next steps.
	backfillSearchExitNotStarted = 3
	// backfillSearchExitFailed: the run started and could not finish.
	backfillSearchExitFailed = 1
)

func runBackfillSearch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cassini-operator "+backfillSearchCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false, "fail on unreadable recordings or indexing failures (empty transcripts are reported)")
	dryRun := fs.Bool("dry-run", false,
		"list what would be indexed, without opening or writing the index")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Index meetings that were published before the search index existed.

Reads the owner's Nextcloud recording directory to learn which meetings exist,
then indexes each from its promoted bundle on this
volume. A bundle is used only when its digest matches the checksum the
archive records for the delivered recording; otherwise the recording itself
is downloaded and indexed, so what search cites is always what a caller can
play. A read that fails is counted failed and changes nothing — re-running
is the fix. The job database is not touched.

Safe to re-run and safe to interrupt. Normal publishing indexes new meetings
on its own and needs nothing from this command.

Usage:
  cassini-operator `+backfillSearchCommand+` [--dry-run]

Flags:
`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return backfillSearchExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return backfillSearchExitUsage
	}

	exapp, err := LoadExAppConfig()
	if err != nil {
		fmt.Fprintf(stderr, "exapp config: %v\n", err)
		return backfillSearchExitNotStarted
	}
	if !exapp.appAPIActive() {
		// The owner archive is the source of the join key, and reading it
		// needs the AppAPI identity. Without it there is nothing to backfill
		// FROM, which is a different thing from an empty archive.
		fmt.Fprintf(stderr, "%s needs the AppAPI environment (NEXTCLOUD_URL, APP_SECRET, EX_APP_ID); nothing was read\n", backfillSearchCommand)
		return backfillSearchExitNotStarted
	}

	cfg, code, err := loadConfig(nil, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "operator config: %v\n", err)
		return backfillSearchExitNotStarted
	}
	if code != 0 {
		return backfillSearchExitNotStarted
	}

	jobs, err := OpenStore(cfg.DBPath)
	if err != nil {
		fmt.Fprintf(stderr, "open durable meeting lifecycle: %v\n", err)
		return backfillSearchExitNotStarted
	}
	defer jobs.Close()
	exapp.lifecycle = jobs

	runCtx, cancel := context.WithTimeout(ctx, backfillSearchTimeout)
	defer cancel()

	logger := log.New(stderr, "backfill-search: ", log.LstdFlags)
	targets, err := exapp.archiveBackfillTargets(runCtx)
	if err != nil {
		fmt.Fprintf(stderr, "read owner recording inventory: %v\nnothing was read or written\n", err)
		return backfillSearchExitNotStarted
	}
	if len(targets) == 0 {
		fmt.Fprintf(stdout, "the owner archive contains no meetings; nothing to index\n")
		return backfillSearchExitOK
	}
	if *dryRun {
		fmt.Fprintf(stdout, "would consider %d meeting(s):\n", len(targets))
		for _, target := range targets {
			fmt.Fprintf(stdout, "  %s  (%s)\n", target.JobID, target.Format)
		}
		return backfillSearchExitOK
	}

	// This maintenance process reads local current bundles as well as the
	// remote archive. Do not race the server's promotion/retention worker.
	unlockRoot, err := lockWorkRoot(cfg.WorkRoot)
	if err != nil {
		fmt.Fprintf(stderr, "local archive is in use; stop the operator before backfill: %v\n", err)
		return backfillSearchExitNotStarted
	}
	defer unlockRoot()
	index, err := openSearchStore(searchStorePath(cfg.DBPath), logger)
	if err != nil {
		fmt.Fprintf(stderr, "open search index: %v\nnothing was written\n", err)
		return backfillSearchExitNotStarted
	}
	defer index.Close()

	index.lifecycle = jobs
	rt := &Runtime{cfg: cfg, store: jobs, logger: logger, searchStore: index}
	// What was delivered is the archive's record to give — one PROPFIND per
	// meeting — and the archive reader is the fallback for meetings this
	// operator has no local copy of, which after a volume rebuild can be most
	// of them.
	delivered := exapp.archiveDeliveredState()
	archive := exapp.archiveOpusReader(cfg.CassiniBin, cfg.WorkRoot)
	report, err := rt.backfillSearchIndex(runCtx, targets, delivered, archive)
	if err != nil {
		fmt.Fprintf(stderr, "backfill failed: %v\n", err)
		return backfillSearchExitFailed
	}

	fmt.Fprintf(stdout, "indexed=%d unchanged=%d not-searchable=%d failed=%d of %d meeting(s)\n",
		report.Indexed, report.Unchanged, report.Unavailable, report.Failed, len(targets))
	if report.Empty > 0 {
		fmt.Fprintf(stdout, "empty-transcripts=%d (readable recordings without searchable words)\n", report.Empty)
	}
	if report.Unavailable > 0 || report.Failed > 0 {
		// Said out loud rather than left to be inferred from the counts: a
		// partially covered index is the normal state of a real archive, and an
		// operator should know it is expected rather than a broken run.
		fmt.Fprintf(stdout, "meetings that could not be indexed are recorded with a reason and reported as outside search coverage, not as having no matches\n")
		if *strict && (report.Failed > 0 || report.Unavailable > report.Empty) {
			return backfillSearchExitFailed
		}
	}
	return backfillSearchExitOK
}

// archiveBackfillTargets reads the owner archive. The local metadata database
// is disposable and may be empty after a volume restore.
func (c ExAppConfig) archiveBackfillTargets(ctx context.Context) ([]searchBackfillTarget, error) {
	names, err := c.ownerRecordingNames(ctx, &http.Client{Timeout: ncProvisionTimeout})
	if err != nil {
		return nil, err
	}
	return backfillTargetsFromNames(names), nil
}

// backfillTargetsFromNames turns an owner listing into targets, one per
// meeting id in id order, leaving out names that make no job id. An id listed
// in both formats is one meeting, read from its recording, as the key
// migrations decided.
func backfillTargetsFromNames(names map[int64]string) []searchBackfillTarget {
	formats := make(map[string]meetingFormat, len(names))
	for _, name := range names {
		ref, ok := meetingRefFromFileName(name)
		if !ok || !validMeetingID(ref.ID) || strings.ContainsAny(ref.ID, "\r\n") {
			continue
		}
		if formats[ref.ID] != meetingFormatOpus {
			formats[ref.ID] = ref.Format
		}
	}
	targets := make([]searchBackfillTarget, 0, len(formats))
	for id, format := range formats {
		targets = append(targets, searchBackfillTarget{JobID: id, Format: format})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].JobID < targets[j].JobID })
	return targets
}
