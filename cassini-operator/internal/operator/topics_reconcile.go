package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// The topics reconciler (docs/proposals/automatic-tagging, "Triggers") finds
// missing or stale work from durable state: at startup, every hour and when
// the feature is switched on.

// topic_meta keys.
const (
	topicMetaEnabledAt     = "enabled_at"
	topicMetaBackfillSince = "backfill_since"
)

// topicSecondsPerMeeting is the CPU-seconds checking one meeting costs: a
// 30-minute meeting takes about 25 at 4 threads (about 6 s of wall time).
// Settings shows it per meeting and the backfill estimate multiplies it.
const topicSecondsPerMeeting = 25

func (t *topicsService) reconcile(ctx context.Context) error {
	// Starters that cannot be installed now are tried again at the next
	// reconcile; the rest of the pass does not depend on them.
	if t.on(ctx) {
		if err := t.store.installStarters(ctx); err != nil && ctx.Err() == nil {
			t.logf("reconcile: starter topics: %v", err)
		}
	}
	if _, err := t.store.recoverRunning(ctx); err != nil {
		return err
	}
	// Before anything that needs the model: a deleted meeting's data goes
	// even when the versions cannot be read.
	archive := t.archiveListing(ctx)
	t.forgetGoneMeetings(ctx, archive)
	versions, err := t.currentVersions(ctx)
	if err != nil {
		return err
	}
	stored, err := t.vectors.embedKeys(ctx)
	if err != nil {
		return err
	}
	queued, rescore, err := t.store.requeueStale(ctx, versions, t.vectors.generation, stored, t.vectors.embedKey)
	if err != nil {
		return err
	}
	rescored, handed, err := t.rescoreStaleScorer(ctx, rescore, versions)
	if err != nil {
		return err
	}
	queued += handed
	if rescored > 0 {
		t.statsMu.Lock()
		t.stats.Rescored += rescored
		t.statsMu.Unlock()
		t.logf("reconcile rescored %d meetings from their stored vectors for a changed scorer", rescored)
	}
	missing, err := t.queueMissedPublishes(ctx, archive)
	if err != nil {
		t.logf("reconcile: missed publishes: %v", err)
	}
	t.statsMu.Lock()
	t.stats.LastReconcileUTC = nowUTCString()
	t.statsMu.Unlock()
	if queued+missing > 0 {
		t.logf("reconcile queued %d stale and %d missed meetings", queued, missing)
		t.wakeUp()
	}
	return nil
}

// topicStaleScorer is a checked meeting whose vectors are current and whose
// suggestions were made by another scorer.
type topicStaleScorer struct{ name, job string }

// requeueStale queues done and unavailable rows whose stored result no longer
// matches: vectors lost or from another model, chunker or recipe, or a rerun
// whose publish hook never ran. It also gives blocked rows a new try: those
// blocked by their failures topicBlockedRetryAfter ago, and those blocked by
// a model fault once another model is in use. Meetings that only a changed
// scorer makes stale are returned, not queued: they can be scored from the
// vectors they have (rescoreStaleScorer). stored is the embed key the vectors file held
// for each meeting before the scan; nil skips that comparison. It is read
// before the rows, so a meeting the worker finished in between can differ
// from it: storedKey reads that one meeting's key again, and the meeting is
// queued only if the file still disagrees with its row.
func (s *topicsStore) requeueStale(ctx context.Context, v topicVersions, generation string, stored map[string]string, storedKey func(context.Context, string) (string, error)) (int, []topicStaleScorer, error) {
	work, rescore, err := s.staleWork(ctx, v, generation, stored, storedKey)
	if err != nil {
		return 0, nil, err
	}
	queued := 0
	for _, w := range work {
		// A newer delivery forgets the older one's digest.
		newer := w.attempt > 0
		changed, err := s.enqueue(ctx, w.name, w.job, w.priority, topicEnqueue{Attempt: w.attempt, ResetDigest: newer, Unblock: w.unblock})
		if errors.Is(err, errMeetingRetired) {
			continue
		}
		if err != nil {
			return queued, nil, err
		}
		if changed {
			queued++
		}
	}
	return queued, rescore, nil
}

// topicStaleWork is a checked meeting requeueStale queues again.
type topicStaleWork struct {
	name, job string
	priority  int
	// attempt is a newer published attempt, 0 when the delivery is the same.
	attempt int
	unblock bool
}

// staleWork is requeueStale's decision: which checked meetings to queue
// again and which to rescore, from the topic rows and the job database.
func (s *topicsStore) staleWork(ctx context.Context, v topicVersions, generation string, stored map[string]string, storedKey func(context.Context, string) (string, error)) ([]topicStaleWork, []topicStaleScorer, error) {
	type checked struct {
		name, job, state, key, payload, gen, scorer, reason, model string
		attempt                                                    int
		finished                                                   int64
	}
	retryBlockedBefore := s.now().Add(-topicBlockedRetryAfter).Unix()
	seen, err := queryTopicRows(ctx, s.db, func(scan func(...any) error) (checked, error) {
		var c checked
		err := scan(&c.name, &c.job, &c.state, &c.key, &c.payload, &c.gen, &c.scorer, &c.attempt, &c.reason, &c.model, &c.finished)
		return c, err
	}, `SELECT meeting_id,job_id,state,COALESCE(embed_key,''),COALESCE(payload_sha256,''),COALESCE(vectors_generation,''),COALESCE(scorer_key,''),COALESCE(published_attempt,0),
 reason,COALESCE(model_revision,''),COALESCE(finished_at,0)
 FROM topic_meeting WHERE state IN (?,?,?)`, topicStateDone, topicStateUnavailable, topicStateBlocked)
	if err != nil {
		return nil, nil, err
	}
	// The job database is asked only now: this store has one connection, and
	// an open scan would keep every other reader and writer waiting for each
	// of these lookups.
	var work []topicStaleWork
	var rescore []topicStaleScorer
	for _, c := range seen {
		published := publishedAttempt(ctx, s.lifecycle, c.job)
		switch {
		case published > c.attempt:
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityPublish, published, true})
		case c.state == topicStateBlocked && c.reason == topicReasonFailed && c.finished <= retryBlockedBefore:
			// Blocked by its failures a long time ago: try it again.
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityBackfill, 0, true})
		case c.state == topicStateBlocked && c.reason == topicReasonModelFault && v.ModelRevision != "" && c.model != v.ModelRevision:
			// The model it failed under has been replaced.
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityBackfill, 0, true})
		case c.state != topicStateDone:
		case c.gen != generation:
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityBackfill, 0, false})
		case stored != nil && stored[c.name] != c.key && !s.storedKeyNow(ctx, storedKey, c.name, c.key):
			// The file has the generation the row was checked under but not
			// these vectors: it was put back from an older copy.
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityBackfill, 0, false})
		case v.ModelRevision != "" && c.payload != "" && c.key != v.embedKey(c.payload):
			work = append(work, topicStaleWork{c.name, c.job, topicPriorityBackfill, 0, false})
		case c.scorer != topicsScorerKey():
			rescore = append(rescore, topicStaleScorer{c.name, c.job})
		}
	}
	return work, rescore, nil
}

// storedKeyNow says whether the vectors file now holds key for name. Without
// a way to read it, or when the read fails, it says no.
func (s *topicsStore) storedKeyNow(ctx context.Context, storedKey func(context.Context, string) (string, error), name, key string) bool {
	if storedKey == nil {
		return false
	}
	now, err := storedKey(ctx, name)
	return err == nil && now == key
}

// rescoreStaleScorer brings checked meetings up to the current scorer from
// their stored vectors. No recording is read and no model is loaded, and a
// meeting stays checked, with the suggestions it had, until its new ones are
// written in one transaction.
//
// A meeting that cannot be scored here is queued for the worker instead,
// which reads its transcript again: when its stored vectors are not the ones
// its row names or come from other versions, and when the control
// definitions have no vectors yet. Each meeting is topic work: it starts
// only while no recording runs, and a recording that starts stops it at the
// next topic it would score, before it writes. That meeting, and every one
// after it while the recording runs, is queued too, because the worker
// waits for recordings. handed counts those.
func (t *topicsService) rescoreStaleScorer(ctx context.Context, stale []topicStaleScorer, versions topicVersions) (rescored, handed int, err error) {
	for _, m := range stale {
		if ctx.Err() != nil {
			return rescored, handed, ctx.Err()
		}
		settled := false
		if workCtx, done, ok := t.beginUnlessRecording(ctx); ok {
			var scored bool
			settled, scored, err = t.rescoreMeeting(workCtx, m.name, versions)
			if err != nil {
				if workCtx.Err() == nil {
					t.logf("rescore %s from its stored vectors: %v", m.name, err)
				}
				settled = false
			}
			done()
			if scored {
				rescored++
			}
		}
		if settled {
			continue
		}
		changed, err := t.store.enqueue(ctx, m.name, m.job, topicPriorityRescore, topicEnqueue{})
		if errors.Is(err, errMeetingRetired) {
			continue
		}
		if err != nil {
			return rescored, handed, err
		}
		if changed {
			handed++
		}
	}
	return rescored, handed, nil
}

// rescoreMeeting scores one checked meeting against every topic from its
// stored vectors and records the scorer that did it. A topic that changed
// after the library was read is not written: its change queued its own
// rescore. settled is false when
// the worker must do it instead; scored says whether suggestions were
// written (a meeting queued, retired or deleted meanwhile is settled without).
func (t *topicsService) rescoreMeeting(ctx context.Context, name string, versions topicVersions) (settled, scored bool, err error) {
	set, ok, err := t.vectors.meeting(ctx, name)
	if err != nil || !ok || !set.versions().samePassages(versions) {
		return false, false, err
	}
	// Read for each meeting, as the worker does: the library can change
	// during a long pass.
	inputs, ready, err := t.store.scoringInputs(ctx, versions)
	if err != nil || !ready {
		return false, false, err
	}
	scores, err := scoreMeetingTopicsUntil(ctx, set.passages(), inputs, t.beforeScoringTopic)
	if err != nil {
		return false, false, err
	}
	if t.rescoreBeforeWrite != nil {
		t.rescoreBeforeWrite()
	}
	// The transaction runs under ctx, so a recording that started during
	// the scoring keeps it from writing.
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		settled, scored = false, false
		var key, state string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(embed_key,''),state FROM topic_meeting WHERE meeting_id=?`, name).Scan(&key, &state)
		if errors.Is(err, sql.ErrNoRows) {
			settled = true
			return nil
		}
		if err != nil {
			return err
		}
		if state != topicStateDone {
			// Queued or claimed since: the worker scores it.
			settled = true
			return nil
		}
		if key != set.EmbedKey {
			return nil
		}
		if err := t.store.notRetired(ctx, name); err != nil {
			settled = errors.Is(err, errMeetingRetired)
			if settled {
				return nil
			}
			return err
		}
		// A topic edited, retired or given a new gate during the scoring
		// keeps what it has: its own rescore scores it as it is now.
		current, err := currentScoresTx(ctx, tx, scores, versions)
		if err != nil {
			return err
		}
		if err := t.store.applyScores(ctx, tx, name, set.PayloadSHA256, current); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topic_meeting SET scorer_key=? WHERE meeting_id=?`, inputs.ScorerKey, name); err != nil {
			return err
		}
		settled, scored = true, true
		return nil
	})
	if err != nil {
		return false, false, err
	}
	return settled, scored, nil
}

// publishedAttempt is the attempt the archive holds for a job, 0 if unknown.
func publishedAttempt(ctx context.Context, jobs *Store, job string) int {
	if jobs == nil {
		return 0
	}
	var n int
	_ = jobs.db.QueryRowContext(ctx, `SELECT published_attempt FROM artifact_availability WHERE job_id=?`, job).Scan(&n)
	return n
}

// topicsMissedHookWindow is how old a publish with no row can be and still be
// taken for one whose hook was lost to a crash. The reconciler runs at
// startup and every hour while suggestions are on, so it finds such a publish
// soon after it happened.
const topicsMissedHookWindow = 2 * topicsReconcileEvery

// queueMissedPublishes queues meetings published since the feature was first
// switched on that have no row. A recent one is a publish whose hook did not
// run (a crash between the publish record and the hook), and is read like any
// new recording. An older one was published while suggestions were switched
// off or locked: it is queued as a past meeting, so that "checked since" stays
// true without a long absence coming back as a burst of work ahead of builds.
func (t *topicsService) queueMissedPublishes(ctx context.Context, archive func() (topicsArchiveListing, error)) (int, error) {
	enabledAt, err := t.store.meta(ctx, topicMetaEnabledAt)
	if err != nil || enabledAt == "" || t.targets == nil {
		return 0, err
	}
	type publish struct{ id, finished string }
	jobs, err := queryTopicRows(ctx, t.rt.store.db, func(scan func(...any) error) (publish, error) {
		var p publish
		err := scan(&p.id, &p.finished)
		return p, err
	}, `SELECT id,COALESCE(publish_finished_at,'') FROM jobs WHERE state='succeeded' AND publish_finished_at>=?`, enabledAt)
	if err != nil || len(jobs) == 0 {
		return 0, err
	}
	recent := t.store.now().Add(-topicsMissedHookWindow)
	published := map[string]int{}
	for _, p := range jobs {
		published[p.id] = topicPriorityBackfill
		if at := parseUTCTime(p.finished); !at.Before(recent) {
			published[p.id] = topicPriorityPublish
		}
	}
	known, err := t.store.meetingNames(ctx)
	if err != nil {
		return 0, err
	}
	listing, err := archive()
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, target := range listing.targets {
		priority, ok := published[target.JobID]
		if !ok || known[target.JobID] {
			continue
		}
		n, err := t.store.queueIfMissing(ctx, target, priority)
		if err != nil {
			return queued, err
		}
		queued += n
	}
	return queued, nil
}

// queueIfMissing queues a meeting that has no row; 1 if it did.
func (s *topicsStore) queueIfMissing(ctx context.Context, t searchBackfillTarget, priority int) (int, error) {
	return s.queueMissing(ctx, []searchBackfillTarget{t}, priority, 0)
}

// queueMissing queues, in one transaction, the meetings of targets that have
// no row, in order, until it has queued limit of them (0: all). A retired
// meeting is passed over. It returns how many it queued.
func (s *topicsStore) queueMissing(ctx context.Context, targets []searchBackfillTarget, priority, limit int) (int, error) {
	// The job database (attempts and tombstones) is asked before the
	// transaction: the store's one connection, and in a second process the
	// write lock, are held only for the writes. A meeting retired between the
	// lookup and the insert leaves a row with a tombstone, which the worker
	// drops and the reconciler's vanished pass removes.
	attempts := make([]int, len(targets))
	retired := make([]bool, len(targets))
	for i, t := range targets {
		attempts[i] = publishedAttempt(ctx, s.lifecycle, t.JobID)
		if err := s.notRetired(ctx, t.JobID); errors.Is(err, errMeetingRetired) {
			retired[i] = true
		} else if err != nil {
			return 0, err
		}
	}
	queued := 0
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		queued = 0
		for i, t := range targets {
			if limit > 0 && queued >= limit {
				break
			}
			if retired[i] {
				continue
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO topic_meeting(meeting_id,job_id,state,priority,published_attempt,queued_at) VALUES(?,?,?,?,NULLIF(?,0),?) ON CONFLICT(meeting_id) DO NOTHING`,
				t.JobID, t.JobID, topicStateQueued, priority, attempts[i], s.unix())
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			queued += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return queued, nil
}

// forgetRetiredVectors drops vectors of meetings retired while topic
// suggestions could not see it happen (an operator that crashed mid-way).
func (t *topicsService) forgetRetiredVectors(ctx context.Context) error {
	names, err := queryTopicRows(ctx, t.vectors.db, scanTopicString, `SELECT meeting_id FROM passage_set`)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !errors.Is(t.store.notRetired(ctx, name), errMeetingRetired) {
			continue
		}
		release, err := meetingProjectionLocks.acquire(ctx, name)
		if err != nil {
			return err
		}
		err = t.vectors.forgetMeeting(ctx, name)
		release()
		if err != nil {
			return err
		}
	}
	return nil
}

// topicsArchiveListing is one listing of the archive's recordings with the
// file id of the meetings folder it was listed from, 0 when that folder was
// not there or the listing cannot say.
type topicsArchiveListing struct {
	targets  []searchBackfillTarget
	folderID int64
}

// topicsArchiveListing lists the owner archive and the meetings folder the
// listing came from, in one PROPFIND (or one cached reading of it).
func (c ExAppConfig) topicsArchiveListing(ctx context.Context) (topicsArchiveListing, error) {
	client := &http.Client{Timeout: ncProvisionTimeout}
	names, folder, err := c.ownerRecordingInventory(ctx, client)
	if err != nil {
		return topicsArchiveListing{}, err
	}
	return topicsArchiveListing{targets: backfillTargetsFromRefs(c.archiveMeetingRefs(ctx, client, names)), folderID: folder}, nil
}

// archiveListing reads the archive's recordings once for a reconcile pass,
// whichever of its steps ask; empty when the archive cannot be listed here.
func (t *topicsService) archiveListing(ctx context.Context) func() (topicsArchiveListing, error) {
	return sync.OnceValues(func() (topicsArchiveListing, error) {
		switch {
		case t.listing != nil:
			return t.listing(ctx)
		case t.targets != nil:
			targets, err := t.targets(ctx)
			return topicsArchiveListing{targets: targets}, err
		}
		return topicsArchiveListing{}, nil
	})
}

// forgetGoneMeetings removes what meetings that no longer exist left in the
// two topic stores. It needs no model and reads no transcript.
func (t *topicsService) forgetGoneMeetings(ctx context.Context, archive func() (topicsArchiveListing, error)) {
	if err := t.forgetRetiredVectors(ctx); err != nil {
		t.logf("reconcile: retired vectors: %v", err)
	}
	if _, err := t.forgetVanishedMeetings(ctx, archive); err != nil {
		t.logf("reconcile: vanished meetings: %v", err)
	}
}

// forgetVanishedMeetings removes the topic rows and vectors of meetings the
// archive no longer holds. A recording deleted in Nextcloud Files, outside
// Cassini's own delete and retention, leaves no tombstone, so retirement
// never runs for it; without this its vectors, verdicts and evidence stay
// for anyone who can run SQL against the files. It is what
// forgetVanishedMeetings does for the search index and
// forgetVanishedAnnotations for the annotations index.
//
// A meeting with a tombstone goes at once, because Cassini itself took the
// recording away. Any other meeting goes only when its recording is gone
// from the meetings folder it was last listed in, and stays gone:
//
//   - Every listing that names a meeting records the file id of the folder
//     it was listed from (meeting_folder in topics.sqlite3). A listing of
//     another folder says nothing about the meeting: a renamed folder is
//     replaced by a new one at the next publish, and every recording still
//     in the old folder is missing from the new one. Such a meeting is kept
//     until a listing names it again or its own folder is listed without it.
//     A meeting with no meeting_folder row (one checked since the last
//     listing, or one whose recording was gone at every listing since the
//     row could be recorded) is kept too.
//   - A listing of the meeting's folder that does not name it only proposes.
//     The listing can be minutes old (the owner inventory is cached), so the
//     recording itself is looked up, and once the lookups are done the folder
//     is read again: a "not there" counts only if the folder is still the
//     one the listing came from. A lookup that fails, or a folder that is
//     gone, does not answer or is another folder, keeps everything.
//   - A "not there" that counts is recorded; the data goes at a later pass
//     that finds the recording gone in the same way, at least
//     topicsVanishedConfirmAfter after the first. A listing that names the
//     recording, or a lookup that finds it, in between starts this over. A
//     folder moved away during one pass's lookups and back before its
//     probe would have to be away again, at the same moment, in a pass
//     minutes or an hour later for that to remove anything.
//
// An empty listing is what deleting the last recording leaves, and it is
// also what a listing of a missing folder looks like. So an empty listing
// proposes nothing unless it came from a meetings folder that was there. It
// then proposes every meeting, and the lookups decide as before; but the
// first recording a lookup finds, or a lookup that fails, shows the listing
// cannot be trusted: no meeting is removed on it, and no other is looked up.
func (t *topicsService) forgetVanishedMeetings(ctx context.Context, archive func() (topicsArchiveListing, error)) (int, error) {
	if (t.targets == nil && t.listing == nil) || t.delivered == nil {
		return 0, nil
	}
	known, err := t.storedMeetingNames(ctx)
	if err != nil {
		return 0, err
	}
	folders, err := t.vectors.meetingFolders(ctx)
	if err != nil {
		return 0, err
	}
	if err := t.forgetStaleMeetingFolders(ctx, known, folders); err != nil || len(known) == 0 {
		return 0, err
	}
	listing, err := archive()
	if err != nil {
		return 0, err
	}
	empty := len(listing.targets) == 0
	folder := listing.folderID
	if empty && t.meetingsFolderID == nil {
		return 0, nil
	}
	// Without the folder the listing came from, a lookup's "not there"
	// cannot be checked against it: only tombstones remove data.
	trusted := t.meetingsFolderID == nil || folder != 0
	if !trusted {
		if empty {
			t.logf("the archive listing is empty and its meetings folder is not there; no topic data is removed on that listing")
			return 0, nil
		}
		t.logf("the archive listing names no meetings folder; no recording is looked up and no topic data is removed on it")
	}
	present := make(map[string]bool, len(listing.targets))
	for _, target := range listing.targets {
		present[strings.TrimSpace(target.JobID)] = true
	}
	type vanished struct{ name, reason string }
	var retired, notFound []vanished
	var listed, found []string
	unseen := 0
	// An untrusted listing counts no unseen meeting.
	countsUnseen := trusted
	for _, name := range known {
		if present[name] {
			if last, ok := folders[name]; !ok || last != (topicMeetingFolder{folder: folder}) {
				listed = append(listed, name)
			}
			continue
		}
		reason := ""
		if t.store.lifecycle != nil {
			reason = (ExAppConfig{lifecycle: t.store.lifecycle}).retiredMeetingReasonByID(ctx, name)
		}
		if reason != "" {
			retired = append(retired, vanished{name, reason})
			continue
		}
		if !trusted {
			continue
		}
		last, ok := folders[name]
		if !ok {
			unseen++
			continue
		}
		if last.folder != folder {
			continue
		}
		_, exists, err := t.delivered(ctx, meetingRef{ID: name})
		if err != nil {
			t.logf("%s is not in the archive listing, but looking it up failed (%v); its topic data is kept", name, err)
			if empty {
				trusted = false
			}
			continue
		}
		if exists {
			if last.missingSince != 0 {
				found = append(found, name)
			}
			if empty {
				t.logf("the archive listing is empty, but %s is there; no topic data is removed on that listing", name)
				trusted = false
			}
			continue
		}
		notFound = append(notFound, vanished{name, meetingRetireReasonDeleted})
	}
	if trusted {
		if err := t.vectors.markMeetingsListed(ctx, listed, folder); err != nil {
			return 0, err
		}
	}
	if err := t.vectors.markMeetingsFound(ctx, found); err != nil {
		return 0, err
	}
	// Those meetings stay until a listing names them, so the line is logged
	// only when their number changes, not at every pass.
	if countsUnseen && t.unseenLogged.Swap(int64(unseen)) != int64(unseen) && unseen > 0 {
		t.logf("%d meetings with topic data are not in the archive listing and no listing has named them yet; their topic data is kept", unseen)
	}
	if !trusted {
		notFound = nil
	}
	if len(notFound) > 0 && t.meetingsFolderID != nil {
		after, err := t.meetingsFolderID(ctx)
		switch {
		case err != nil:
			t.logf("looking up the meetings folder after the recordings failed (%v); no topic data is removed on those lookups", err)
			notFound = nil
		case after != folder:
			t.logf("the meetings folder is gone or is another folder than the one the archive was listed from; no topic data is removed on those lookups")
			notFound = nil
		}
	}
	now := t.store.now()
	var confirmed []vanished
	var first []string
	for _, m := range notFound {
		since := folders[m.name].missingSince
		switch {
		case since == 0:
			first = append(first, m.name)
		case now.Sub(time.Unix(since, 0)) >= topicsVanishedConfirmAfter:
			confirmed = append(confirmed, m)
		}
	}
	if err := t.vectors.markMeetingsMissing(ctx, first, now); err != nil {
		return 0, err
	}
	for _, name := range first {
		t.logf("%s is no longer in the archive; its topic data goes if it is still gone at a later check", name)
	}
	forgotten := 0
	for _, m := range append(retired, confirmed...) {
		if err := t.forgetMeeting(ctx, m.name, m.reason); err != nil {
			return forgotten, err
		}
		t.logf("%s is no longer in the archive; its topic data was removed", m.name)
		forgotten++
	}
	return forgotten, nil
}

// forgetStaleMeetingFolders drops the meeting_folder rows of meetings that
// no longer have topic data, whatever removed it.
func (t *topicsService) forgetStaleMeetingFolders(ctx context.Context, known []string, folders map[string]topicMeetingFolder) error {
	keep := make(map[string]bool, len(known))
	for _, name := range known {
		keep[name] = true
	}
	var stale []string
	for name := range folders {
		if !keep[name] {
			stale = append(stale, name)
		}
	}
	return t.vectors.forgetMeetingFolders(ctx, stale)
}

// storedMeetingNames are the meetings either topic store holds anything for,
// in name order. A receipt counts until it has been scrubbed: a batch
// receipt's target row goes when its meeting is forgotten, and a single
// receipt goes with it. Nothing writes retiredReceipt into topic_receipt;
// the filter only skips a single receipt that an older operator scrubbed in
// place instead of deleting. Such a row names a meeting that is gone, and it
// goes once it is seven days old (topicReceiptKeepSeconds).
func (t *topicsService) storedMeetingNames(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	for _, source := range []struct {
		db    *sql.DB
		query string
		args  []any
	}{
		{t.store.db, `SELECT meeting_id FROM topic_meeting UNION SELECT meeting_id FROM topic_suggestion UNION SELECT meeting_id FROM topic_verdict UNION SELECT meeting_id FROM topic_proposal_member
 UNION SELECT meeting_id FROM topic_receipt_target
 UNION SELECT meeting_id FROM topic_receipt WHERE meeting_id IS NOT NULL AND CAST(response AS TEXT) NOT IN (?,?)`,
			[]any{string(retiredReceipt(meetingRetireReasonDeleted)), string(retiredReceipt(meetingRetireReasonExpired))}},
		{t.vectors.db, `SELECT meeting_id FROM passage_set`, nil},
	} {
		names, err := queryTopicRows(ctx, source.db, scanTopicString, source.query, source.args...)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			seen[name] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// forgetMeeting removes one meeting from both topic stores, as retirement
// does: the vectors under the meeting's projection lock, then the rows and
// receipts in one annotations transaction.
func (t *topicsService) forgetMeeting(ctx context.Context, name, reason string) error {
	release, err := meetingProjectionLocks.acquire(ctx, name)
	if err != nil {
		return err
	}
	err = t.vectors.forgetMeeting(ctx, name)
	if err == nil {
		err = t.vectors.forgetMeetingFolders(ctx, []string{name})
	}
	release()
	if err != nil {
		return err
	}
	release, err = annotationMutationLocks.acquire(ctx, t.store.path)
	if err != nil {
		return err
	}
	defer release()
	return t.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, name, reason) })
}

// topicBackfillResult is what a "Check past meetings" request queued.
type topicBackfillResult struct {
	Queued          int `json:"queued"`
	EstimateSeconds int `json:"estimateSeconds"`
}

// topicBackfillBatch is how many meetings a backfill queues per transaction.
// The command runs beside a serving operator, and each of its commits can
// fail a write the operator has read for but not made yet, so a whole
// archive is queued in a handful of commits. In the operator itself a batch
// this size holds the store's one connection only for a moment.
const topicBackfillBatch = 200

// queueTopicBackfill queues every archived meeting with no row, recorded on
// or after since (zero: all), at most limit (0: no limit). It takes the most
// recently recorded first, so a bounded batch is the latest meetings and the
// next one continues back in time from there.
func queueTopicBackfill(ctx context.Context, store *topicsStore, targets []searchBackfillTarget, since time.Time, limit int) (topicBackfillResult, error) {
	var out topicBackfillResult
	known, err := store.meetingNames(ctx)
	if err != nil {
		return out, err
	}
	unseen := make([]searchBackfillTarget, 0, len(targets))
	for _, t := range targets {
		if !known[t.JobID] {
			unseen = append(unseen, t)
		}
	}
	var wanted []searchBackfillTarget
	for _, t := range newestMeetingsFirst(ctx, store.lifecycle, unseen) {
		if since.IsZero() || !t.dated || !t.recorded.Before(since) {
			wanted = append(wanted, t.searchBackfillTarget)
		}
	}
	for len(wanted) > 0 && (limit == 0 || out.Queued < limit) {
		batch := wanted[:min(len(wanted), topicBackfillBatch)]
		wanted = wanted[len(batch):]
		n, err := store.queueMissing(ctx, batch, topicPriorityBackfill, max(limit-out.Queued, 0))
		if err != nil {
			return out, err
		}
		out.Queued += n
	}
	var waiting int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_meeting WHERE state IN (?,?)`, topicStateQueued, topicStateRunning).Scan(&waiting); err != nil {
		return out, err
	}
	out.EstimateSeconds = waiting * topicSecondsPerMeeting
	// A bounded trial only describes the meetings it queued. It cannot
	// establish that the entire date range was included.
	if limit > 0 {
		return out, nil
	}
	value := "all"
	if !since.IsZero() {
		value = since.UTC().Format(time.DateOnly)
	}
	if current, err := store.meta(ctx, topicMetaBackfillSince); err == nil && (current == "" || current != "all" && (value == "all" || value < current)) {
		if err := store.setMeta(ctx, topicMetaBackfillSince, value); err != nil {
			return out, err
		}
	}
	return out, nil
}

// meetingNames are the meetings that have a work row, in any state.
func (s *topicsStore) meetingNames(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT meeting_id FROM topic_meeting`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = true
	}
	return names, rows.Err()
}

// topicBackfillTarget is an archived meeting with when it was recorded; dated
// is false when neither its job nor its retention record says.
type topicBackfillTarget struct {
	searchBackfillTarget
	recorded time.Time
	dated    bool
}

// newestMeetingsFirst orders the archive's meetings by when they were
// recorded, the most recent first. An undated meeting is placed by the time
// in its job id (a ULID), and last when it has none.
func newestMeetingsFirst(ctx context.Context, jobs *Store, targets []searchBackfillTarget) []topicBackfillTarget {
	out := make([]topicBackfillTarget, len(targets))
	order := make([]time.Time, len(targets))
	for i, t := range targets {
		out[i].searchBackfillTarget = t
		out[i].recorded, out[i].dated = meetingRecordedAt(ctx, jobs, t)
		order[i] = out[i].recorded
		if !out[i].dated {
			if id, err := ulid.ParseStrict(t.JobID); err == nil {
				order[i] = ulid.Time(id.Time())
			}
		}
	}
	index := make([]int, len(targets))
	for i := range index {
		index[i] = i
	}
	sort.SliceStable(index, func(a, b int) bool {
		a, b = index[a], index[b]
		if !order[a].Equal(order[b]) {
			return order[a].After(order[b])
		}
		return out[a].JobID > out[b].JobID
	})
	sorted := make([]topicBackfillTarget, len(targets))
	for i, from := range index {
		sorted[i] = out[from]
	}
	return sorted
}

// meetingRecordedAt is when a meeting was recorded, from its job, else from
// the retention record; ok is false when neither knows.
func meetingRecordedAt(ctx context.Context, jobs *Store, t searchBackfillTarget) (time.Time, bool) {
	if jobs == nil {
		return time.Time{}, false
	}
	var created string
	err := jobs.db.QueryRowContext(ctx, `SELECT created_at FROM jobs WHERE id=?`, t.JobID).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) || created == "" {
		m, ok, err := jobs.meetingLifecycleByID(ctx, t.JobID)
		if err != nil || !ok {
			return time.Time{}, false
		}
		created = m.CreatedAtUTC
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(created))
	return at, err == nil
}

// parseTopicSince reads a backfill start date, YYYY-MM-DD; "" is no limit.
func parseTopicSince(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("since must be a date like 2026-10-01")
	}
	return at, nil
}
