package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"
)

// topicTestLeftovers checks a meeting, then gives it one of everything the
// two topic stores can hold about a meeting.
func topicTestLeftovers(t *testing.T, s *topicsService, job string) string {
	t.Helper()
	name := publishTopicTestMeeting(t, s, job, "transcript of "+job, 1)
	s.runOnce(context.Background())
	if row := topicRow(t, s, name); row.State != topicStateDone {
		t.Fatalf("%s was not checked: %+v", name, row)
	}
	for _, q := range []string{
		`INSERT INTO topic_suggestion(meeting_id,tag_id,state,rule,support_words,definition_sha,scorer_key,created_at,updated_at) VALUES(?1,'tag_x','pending','supporting-words',90,'d','s',1,1)`,
		`INSERT INTO topic_evidence(meeting_id,tag_id,ordinal,start_ms,end_ms,word_count,counted) VALUES(?1,'tag_x',0,0,9000,90,1)`,
		`INSERT INTO topic_verdict(meeting_id,tag_id,verdict,source,actor_id,at) VALUES(?1,'tag_y','rejected','review','alice',1)`,
		`INSERT INTO topic_receipt(caller,request_id,request_hash,meeting_id,response,created_at) VALUES('alice','single-'||?2,'h',?1,'{"verdict":"rejected"}',1)`,
		`INSERT INTO topic_receipt(caller,request_id,request_hash,response,created_at) VALUES('alice','batch-'||?2,'h','{"results":[{"meetingId":"'||?2||'","status":"confirmed"}]}',1)`,
		`INSERT INTO topic_receipt_target(caller,request_id,meeting_id) VALUES('alice','batch-'||?2,?1)`,
		`INSERT INTO topic_proposal(id,room_id,state,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('proposal-'||?2,'room','open','m','r','c','words from the meeting','["hint"]','{}',1,1,1,1,1)`,
		`INSERT INTO topic_proposal_member(proposal_id,meeting_id,start_ms,end_ms,sim) VALUES('proposal-'||?2,?1,0,9000,0.9)`,
	} {
		if _, err := s.store.db.Exec(q, name, job); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return name
}

// topicTestHoldings is what the two topic stores still hold about a meeting,
// as "table=count" for every table that holds something.
func topicTestHoldings(t *testing.T, s *topicsService, name string) string {
	t.Helper()
	var held []string
	for _, table := range []string{"topic_meeting", "topic_suggestion", "topic_evidence", "topic_verdict", "topic_proposal_member", "topic_receipt_target"} {
		var n int
		if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE meeting_id=?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			held = append(held, fmt.Sprintf("%s=%d", table, n))
		}
	}
	var passages int
	if err := s.vectors.db.QueryRow(`SELECT COUNT(*) FROM passage WHERE meeting_id=?`, name).Scan(&passages); err != nil {
		t.Fatal(err)
	}
	if passages > 0 {
		held = append(held, fmt.Sprintf("passage=%d", passages))
	}
	return strings.Join(held, " ")
}

const topicTestAllHoldings = "topic_meeting=1 topic_suggestion=1 topic_evidence=1 topic_verdict=1 topic_proposal_member=1 topic_receipt_target=1 passage=4"

// listedFrom is an archive listing seam that reads the meetings folder with
// file id folder (0: not there); nil when targets is nil.
func listedFrom(folder int64, targets func(context.Context) ([]searchBackfillTarget, error)) func(context.Context) (topicsArchiveListing, error) {
	if targets == nil {
		return nil
	}
	return func(ctx context.Context) (topicsArchiveListing, error) {
		found, err := targets(ctx)
		if err != nil {
			return topicsArchiveListing{}, err
		}
		return topicsArchiveListing{targets: found, folderID: folder}, nil
	}
}

// seenInTopicTestFolder records that a listing of the meetings folder with
// file id folder named the meetings, as an earlier pass does.
func seenInTopicTestFolder(t *testing.T, s *topicsService, folder int64, names ...string) {
	t.Helper()
	if err := s.vectors.markMeetingsListed(context.Background(), names, folder); err != nil {
		t.Fatal(err)
	}
}

// reconcileTopicTestTwice runs two reconcile passes topicsVanishedConfirmAfter
// apart: a recording must be found gone at both before its data goes.
func reconcileTopicTestTwice(t *testing.T, s *topicsService) {
	t.Helper()
	now := time.Now()
	s.store.now = func() time.Time { return now }
	for range 2 {
		if err := s.reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(topicsVanishedConfirmAfter)
	}
}

// topicTestMissingSince is when the vanished pass first found the meeting's
// recording gone, 0 when it has not; -1 when no listing has named it.
func topicTestMissingSince(t *testing.T, s *topicsService, name string) int64 {
	t.Helper()
	var since sql.NullInt64
	err := s.vectors.db.QueryRow(`SELECT missing_since FROM meeting_folder WHERE meeting_id=?`, name).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return -1
	}
	if err != nil {
		t.Fatal(err)
	}
	return since.Int64
}

// A recording deleted in Nextcloud Files leaves no tombstone, so retirement
// never runs for it. The reconciler removes its topic data once a listing of
// the folder it was last listed in has stopped naming it and a lookup of the
// recording agrees, at two passes some minutes apart.
func TestTopicsReconcileForgetsAMeetingDeletedOutsideCassini(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	gone := topicTestLeftovers(t, s, "job-gone")
	kept := topicTestLeftovers(t, s, "job-kept")
	listing := []searchBackfillTarget{{"job-gone", fileFormat(gone)}, {"job-kept", fileFormat(kept)}}
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return listing, nil })
	var asked []string
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		asked = append(asked, name)
		return "", false, nil
	}
	probes := 0
	s.meetingsFolderID = func(context.Context) (int64, error) {
		probes++
		return 7, nil
	}
	now := time.Now()
	s.store.now = func() time.Time { return now }
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if topicTestMissingSince(t, s, gone) != 0 || topicTestMissingSince(t, s, kept) != 0 {
		t.Fatal("a listing that names the meetings did not record their folder")
	}
	listing = listing[1:]
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, gone); held != topicTestAllHoldings {
		t.Fatalf("the recording's topic data went at the first pass that found it gone: %s", held)
	}
	if topicTestMissingSince(t, s, gone) != now.Unix() {
		t.Fatal("the first pass that found the recording gone did not record it")
	}
	now = now.Add(topicsVanishedConfirmAfter - time.Second)
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, gone); held != topicTestAllHoldings {
		t.Fatalf("the recording's topic data went before it had been gone for %v: %s", topicsVanishedConfirmAfter, held)
	}
	now = now.Add(time.Second)
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if probes != 3 {
		t.Fatalf("the meetings folder was asked for %d times, want once after the lookups of each pass", probes)
	}
	if held := topicTestHoldings(t, s, gone); held != "" {
		t.Fatalf("the deleted recording's topic data is still there: %s", held)
	}
	if topicTestMissingSince(t, s, gone) != -1 {
		t.Fatal("the deleted recording's folder row is still there")
	}
	if held := topicTestHoldings(t, s, kept); held != topicTestAllHoldings {
		t.Fatalf("a recording the archive still holds lost topic data: %s", held)
	}
	if fmt.Sprint(asked) != fmt.Sprint([]string{gone, gone, gone}) {
		t.Fatalf("looked up %v: only a recording the listing does not name is looked up", asked)
	}
	var batch, state string
	var single int
	var draft, hints *string
	db := s.store.db
	if err := db.QueryRow(`SELECT COUNT(*) FROM topic_receipt WHERE request_id='single-job-gone'`).Scan(&single); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT response FROM topic_receipt WHERE request_id='batch-job-gone'`).Scan(&batch); err != nil {
		t.Fatal(err)
	}
	if single != 0 || strings.Contains(batch, "confirmed") {
		t.Fatalf("receipts still answer for the deleted recording: %d of its own / %s", single, batch)
	}
	if err := db.QueryRow(`SELECT state,draft_name,hints_json FROM topic_proposal WHERE id='proposal-job-gone'`).Scan(&state, &draft, &hints); err != nil {
		t.Fatal(err)
	}
	if state != "recompute" || draft != nil || hints != nil {
		t.Fatalf("a proposal drawn on the deleted recording keeps its words: %s %v %v", state, draft, hints)
	}
	if err := db.QueryRow(`SELECT state FROM topic_proposal WHERE id='proposal-job-kept'`).Scan(&state); err != nil || state != "open" {
		t.Fatalf("the other proposal: %s %v", state, err)
	}
}

// Nothing is removed on one reading alone: the listing must be there and
// must not name the meeting, and the recording itself must then be found
// gone.
func TestTopicsReconcileKeepsTopicDataItCannotProveGone(t *testing.T) {
	notThere := func(context.Context, meetingRef) (string, bool, error) { return "", false, nil }
	other := func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	}
	empty := func(context.Context) ([]searchBackfillTarget, error) { return nil, nil }
	folderThere := func(context.Context) (int64, error) { return 7, nil }
	// folderNotThere also lists no folder.
	folderNotThere := func(context.Context) (int64, error) { return 0, nil }
	for name, tc := range map[string]struct {
		targets   func(context.Context) ([]searchBackfillTarget, error)
		delivered func(context.Context, meetingRef) (string, bool, error)
		folder    func(context.Context) (int64, error)
	}{
		"the archive cannot be listed": {func(context.Context) ([]searchBackfillTarget, error) {
			return nil, errors.New("owner recording inventory returned 503")
		}, notThere, folderThere},
		"the listing is empty and the recording is there": {empty,
			func(context.Context, meetingRef) (string, bool, error) { return "digest", true, nil }, folderThere},
		"the listing is empty and the recording cannot be looked up": {empty,
			func(context.Context, meetingRef) (string, bool, error) { return "", false, errors.New("timeout") }, folderThere},
		"the listing is empty and its meetings folder is not there": {empty, notThere, folderNotThere},
		"the listing is empty and its meetings folder cannot be looked up": {empty, notThere,
			func(context.Context) (int64, error) {
				return 0, errors.New("PROPFIND CassiniRecordings/meetings -> 503")
			}},
		"the listing is empty and its meetings folder cannot be looked up from here": {empty, notThere, nil},
		"the listing is minutes old and its meetings folder is not there":            {other, notThere, folderNotThere},
		"the listing is minutes old and its meetings folder cannot be looked up": {other, notThere,
			func(context.Context) (int64, error) {
				return 0, errors.New("PROPFIND CassiniRecordings/meetings -> 503")
			}},
		"the listing names it": {func(context.Context) ([]searchBackfillTarget, error) {
			return []searchBackfillTarget{{"job-a", meetingFormatOpus}}, nil
		}, notThere, folderThere},
		"the listing is minutes old and the recording is there": {other, func(context.Context, meetingRef) (string, bool, error) { return "digest", true, nil }, folderThere},
		"the recording cannot be looked up":                     {other, func(context.Context, meetingRef) (string, bool, error) { return "", false, errors.New("timeout") }, folderThere},
		"the archive is not reachable from here":                {nil, notThere, folderThere},
		"the recording cannot be looked up from here":           {other, nil, folderThere},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			meeting := topicTestLeftovers(t, s, "job-a")
			listed := int64(7)
			if tc.folder != nil {
				if id, err := tc.folder(context.Background()); err == nil {
					listed = id
				}
			}
			seenInTopicTestFolder(t, s, listed, meeting)
			s.listing, s.delivered, s.meetingsFolderID = listedFrom(listed, tc.targets), tc.delivered, tc.folder
			reconcileTopicTestTwice(t, s)
			if held := topicTestHoldings(t, s, meeting); held != topicTestAllHoldings {
				t.Fatalf("topic data was removed: %s", held)
			}
		})
	}
}

// A row queued for a meeting after its retirement ran (the backfill command
// in a second process can do that) has no one left to remove it. Its
// tombstone says Cassini took the recording away, so no lookup is needed.
func TestTopicsReconcileForgetsARowLeftAfterRetirement(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := topicTestLeftovers(t, s, "job-a")
	if _, err := s.vectors.db.Exec(`DELETE FROM passage_set WHERE meeting_id=?`, name); err != nil {
		t.Fatal(err)
	}
	retireTopicTestMeeting(t, s, name)
	if _, err := s.rt.store.db.Exec(`UPDATE meeting_lifecycle SET reason=? WHERE name=?`, meetingRetireReasonDeleted, name); err != nil {
		t.Fatal(err)
	}
	s.targets = func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	}
	s.delivered = func(context.Context, meetingRef) (string, bool, error) {
		return "", false, errMeetingRetired
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, name); held != "" {
		t.Fatalf("a retired meeting's rows are still there: %s", held)
	}
	var single int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_receipt WHERE request_id='single-job-a'`).Scan(&single); err != nil || single != 0 {
		t.Fatalf("the meeting's own receipt is kept: %d %v", single, err)
	}
}

// Receipts can outlive every other topic row of a meeting, for example once
// its verdict was undone and its work row went. They still name it, so the
// vanished pass reaches them, and once scrubbed they no longer count.
func TestTopicsReconcileScrubsReceiptsLeftAloneForADeletedMeeting(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := topicTestLeftovers(t, s, "job-r")
	for _, q := range []string{`DELETE FROM topic_evidence`, `DELETE FROM topic_suggestion`, `DELETE FROM topic_verdict`, `DELETE FROM topic_proposal_member`, `DELETE FROM topic_meeting`} {
		if _, err := s.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.vectors.db.Exec(`DELETE FROM passage_set`); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, name); held != "topic_receipt_target=1" {
		t.Fatalf("setup: %s", held)
	}
	s.targets = func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	}
	var asked []string
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		asked = append(asked, name)
		return "", false, nil
	}
	seenInTopicTestFolder(t, s, 0, name)
	reconcileTopicTestTwice(t, s)
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var batch string
	var single int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_receipt WHERE request_id='single-job-r'`).Scan(&single); err != nil {
		t.Fatal(err)
	}
	if err := s.store.db.QueryRow(`SELECT response FROM topic_receipt WHERE request_id='batch-job-r'`).Scan(&batch); err != nil {
		t.Fatal(err)
	}
	if single != 0 || strings.Contains(batch, "confirmed") {
		t.Fatalf("receipts still answer for the deleted recording: %d of its own / %s", single, batch)
	}
	if held := topicTestHoldings(t, s, name); held != "" {
		t.Fatalf("still held: %s", held)
	}
	if fmt.Sprint(asked) != fmt.Sprint([]string{name, name}) {
		t.Fatalf("looked up %v: a scrubbed receipt is not looked up again", asked)
	}
}

// Deleting the last recording in Nextcloud Files leaves an empty listing.
// The recording is then looked up like any other the listing does not name,
// and its topic data goes once a later check finds it gone too.
func TestTopicsReconcileForgetsTheLastRecordingDeletedOutsideCassini(t *testing.T) {
	s, _ := newTopicsTestService(t)
	gone := topicTestLeftovers(t, s, "job-gone")
	seenInTopicTestFolder(t, s, 7, gone)
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return nil, nil })
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { return "", false, nil }
	reconcileTopicTestTwice(t, s)
	if held := topicTestHoldings(t, s, gone); held != "" {
		t.Fatalf("the deleted recording's topic data is still there: %s", held)
	}
}

// An empty listing that a lookup contradicts is not trusted for the rest of
// the pass: a recording that is still there shows the listing went wrong, so
// the meetings after it are not removed on it either.
func TestTopicsReconcileStopsOnAnEmptyListingALookupContradicts(t *testing.T) {
	s, _ := newTopicsTestService(t)
	there := topicTestLeftovers(t, s, "job-a")
	notLookedUp := topicTestLeftovers(t, s, "job-b")
	seenInTopicTestFolder(t, s, 7, there, notLookedUp)
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return nil, nil })
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	var asked []string
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		asked = append(asked, name)
		return "digest", name == there, nil
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{there, notLookedUp} {
		if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
			t.Fatalf("%s lost topic data on a listing a lookup contradicted: %s", name, held)
		}
	}
	if fmt.Sprint(asked) != "["+there+"]" {
		t.Fatalf("looked up %v after the listing was contradicted", asked)
	}
}

// A contradiction found later in the pass also keeps the meetings looked up
// before it: a recording that is there shows the empty listing went wrong,
// so the "not there" of an earlier lookup is not trusted either.
func TestTopicsReconcileKeepsEarlierMeetingsWhenALaterLookupContradictsAnEmptyListing(t *testing.T) {
	s, _ := newTopicsTestService(t)
	notFound := topicTestLeftovers(t, s, "job-a")
	there := topicTestLeftovers(t, s, "job-b")
	seenInTopicTestFolder(t, s, 7, notFound, there)
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return nil, nil })
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	var asked []string
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		asked = append(asked, name)
		return "digest", name == there, nil
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(asked) != "["+notFound+" "+there+"]" {
		t.Fatalf("looked up %v: the contradiction must come after a recording found not there", asked)
	}
	for _, name := range []string{notFound, there} {
		if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
			t.Fatalf("%s lost topic data on an empty listing a later lookup contradicted: %s", name, held)
		}
	}
}

// A lookup that fails on an empty listing stops the pass as well: the
// listing may have gone wrong in the same way, so the meetings after it are
// not removed on it.
func TestTopicsReconcileStopsOnAnEmptyListingWhenALookupFails(t *testing.T) {
	s, _ := newTopicsTestService(t)
	failed := topicTestLeftovers(t, s, "job-a")
	notLookedUp := topicTestLeftovers(t, s, "job-b")
	seenInTopicTestFolder(t, s, 7, failed, notLookedUp)
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return nil, nil })
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	var asked []string
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		asked = append(asked, name)
		if name == failed {
			return "", false, errors.New("timeout")
		}
		return "", false, nil
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{failed, notLookedUp} {
		if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
			t.Fatalf("%s lost topic data on an empty listing after a failed lookup: %s", name, held)
		}
	}
	if fmt.Sprint(asked) != "["+failed+"]" {
		t.Fatalf("looked up %v after a lookup on an empty listing failed", asked)
	}
}

// The meetings folder can move between the listing and the lookups: every
// recording in it then looks gone, and a publish during the pass can create
// a new, empty folder in its place. The listing names the folder it was
// read from, the folder is read again once the lookups are done, and a
// folder that is no longer there, does not answer, or is another folder
// keeps every meeting the lookups did not find.
func TestTopicsReconcileKeepsTopicDataWhenTheMeetingsFolderGoesDuringTheLookups(t *testing.T) {
	empty := func(context.Context) ([]searchBackfillTarget, error) { return nil, nil }
	stale := func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	}
	noAnswer := errors.New("PROPFIND CassiniRecordings/meetings -> 503")
	type after struct {
		id  int64
		err error
	}
	for name, tc := range map[string]struct {
		targets func(context.Context) ([]searchBackfillTarget, error)
		after   after
	}{
		"the listing is empty and the folder is renamed":                       {empty, after{0, nil}},
		"the listing is minutes old and the folder is renamed":                 {stale, after{0, nil}},
		"the listing is empty and the folder then does not answer":             {empty, after{0, noAnswer}},
		"the listing is minutes old and the folder does not answer":            {stale, after{0, noAnswer}},
		"the listing is empty and a new folder replaces the renamed one":       {empty, after{8, nil}},
		"the listing is minutes old and a new folder replaces the renamed one": {stale, after{8, nil}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			a := topicTestLeftovers(t, s, "job-a")
			b := topicTestLeftovers(t, s, "job-b")
			seenInTopicTestFolder(t, s, 7, a, b)
			s.listing = listedFrom(7, tc.targets)
			moved := false
			probes := 0
			s.delivered = func(context.Context, meetingRef) (string, bool, error) {
				moved = true
				return "", false, nil
			}
			s.meetingsFolderID = func(context.Context) (int64, error) {
				probes++
				if !moved {
					return 7, nil
				}
				return tc.after.id, tc.after.err
			}
			if err := s.reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{a, b} {
				if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
					t.Fatalf("%s lost topic data while its folder was moved: %s", name, held)
				}
				if topicTestMissingSince(t, s, name) != 0 {
					t.Fatalf("%s was recorded as gone on lookups in a moved folder", name)
				}
			}
			if probes != 1 {
				t.Fatalf("the meetings folder was asked for %d times", probes)
			}
		})
	}
}

// A meeting with a tombstone goes whatever the lookups of the others say:
// Cassini itself took its recording away.
func TestTopicsReconcileForgetsARetiredMeetingWhenTheLookupsAreNotTrusted(t *testing.T) {
	s, _ := newTopicsTestService(t)
	there := topicTestLeftovers(t, s, "job-a")
	retired := topicTestLeftovers(t, s, "job-b")
	retireTopicTestMeeting(t, s, retired)
	if _, err := s.rt.store.db.Exec(`UPDATE meeting_lifecycle SET reason=? WHERE name=?`, meetingRetireReasonDeleted, retired); err != nil {
		t.Fatal(err)
	}
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) { return nil, nil })
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	s.delivered = func(_ context.Context, meeting meetingRef) (string, bool, error) {
		name := meeting.ID
		return "digest", name == there, nil
	}
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, there); held != topicTestAllHoldings {
		t.Fatalf("a recording that is there lost topic data: %s", held)
	}
	if held := topicTestHoldings(t, s, retired); held != "" {
		t.Fatalf("a retired meeting's topic data is still there: %s", held)
	}
}

// A listing can be minutes old (the owner inventory is cached), so it can
// lack a recording published since. If the meetings folder is then renamed
// and a publish makes a new one, the lookups and the folder probe all see
// the new folder, where the recording is not: the listing came from another
// folder, so nothing is removed on those lookups.
func TestTopicsReconcileKeepsTopicDataWhenTheListingCameFromAnotherFolder(t *testing.T) {
	for name, targets := range map[string]func(context.Context) ([]searchBackfillTarget, error){
		"a cached listing that lacks the recording": func(context.Context) ([]searchBackfillTarget, error) {
			return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
		},
		"an empty cached listing": func(context.Context) ([]searchBackfillTarget, error) { return nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTopicsTestService(t)
			moved := topicTestLeftovers(t, s, "job-a")
			seenInTopicTestFolder(t, s, 7, moved)
			s.listing = listedFrom(7, targets)
			s.meetingsFolderID = func(context.Context) (int64, error) { return 8, nil }
			s.delivered = func(context.Context, meetingRef) (string, bool, error) { return "", false, nil }
			reconcileTopicTestTwice(t, s)
			if held := topicTestHoldings(t, s, moved); held != topicTestAllHoldings {
				t.Fatalf("a recording in the renamed folder lost topic data: %s", held)
			}
		})
	}
}

// A listing that cannot say which folder it came from removes nothing on
// lookups when the folder can be read: there is nothing to hold it to.
func TestTopicsReconcileKeepsTopicDataOnAListingOfNoFolder(t *testing.T) {
	s, _ := newTopicsTestService(t)
	name := topicTestLeftovers(t, s, "job-a")
	s.targets = func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	}
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	seenInTopicTestFolder(t, s, 0, name)
	asked := 0
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { asked++; return "", false, nil }
	reconcileTopicTestTwice(t, s)
	if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings || asked != 0 {
		t.Fatalf("lookups=%d, held: %s", asked, held)
	}
}

// Renaming the meetings folder leaves its recordings where they are, under
// another path, and the next publish creates a new meetings folder. Once the
// cached listing expires, a fresh listing and the folder probe both name the
// new folder, and every lookup of an older recording says "not there". The
// older meetings were last listed in the old folder, so a listing of the new
// one says nothing about them: they keep their topic data and are not even
// looked up, while the new folder's meetings are recorded as seen in it.
func TestTopicsReconcileKeepsMeetingsLastListedInAReplacedFolder(t *testing.T) {
	s, _ := newTopicsTestService(t)
	old := topicTestLeftovers(t, s, "job-old")
	fresh := topicTestLeftovers(t, s, "job-new")
	folder := int64(7)
	listing := []searchBackfillTarget{{"job-old", fileFormat(old)}}
	s.listing = func(context.Context) (topicsArchiveListing, error) {
		return topicsArchiveListing{targets: listing, folderID: folder}, nil
	}
	s.meetingsFolderID = func(context.Context) (int64, error) { return folder, nil }
	asked := 0
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { asked++; return "", false, nil }
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	folder, listing = 8, []searchBackfillTarget{{"job-new", fileFormat(fresh)}}
	for range 3 {
		reconcileTopicTestTwice(t, s)
	}
	if held := topicTestHoldings(t, s, old); held != topicTestAllHoldings {
		t.Fatalf("a recording in the renamed folder lost topic data: %s", held)
	}
	if asked != 0 {
		t.Fatalf("looked up %d recordings in a folder they were never listed in", asked)
	}
	var last int64
	if err := s.vectors.db.QueryRow(`SELECT folder_id FROM meeting_folder WHERE meeting_id=?`, fresh).Scan(&last); err != nil || last != 8 {
		t.Fatalf("the new folder's meeting was not recorded as seen in it: %d %v", last, err)
	}
}

// Archive maintenance can move the meetings folder away and back. A cached
// listing from before the move proposes a recording the listing lacks; its
// lookup runs while the folder is away and says "not there"; the folder is
// back for the probe, with the id the listing has. That pass only records
// the "not there". At the next pass the folder is back, the lookup finds the
// recording and the record goes, so nothing is ever removed on it.
func TestTopicsReconcileKeepsTopicDataWhenTheFolderIsAwayOnlyDuringTheLookups(t *testing.T) {
	s, _ := newTopicsTestService(t)
	name := topicTestLeftovers(t, s, "job-a")
	seenInTopicTestFolder(t, s, 7, name)
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	})
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	away := true
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { return "digest", !away, nil }
	now := time.Now()
	s.store.now = func() time.Time { return now }
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
		t.Fatalf("one lookup while the folder was away removed topic data: %s", held)
	}
	away = false
	now = now.Add(topicsVanishedConfirmAfter)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if since := topicTestMissingSince(t, s, name); since != 0 {
		t.Fatalf("a lookup that found the recording kept the earlier \"not there\": %d", since)
	}
	away = true
	now = now.Add(topicsVanishedConfirmAfter)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
		t.Fatalf("two \"not there\" with the recording found in between removed topic data: %s", held)
	}
}

// A listing that names a recording clears an earlier "not there" without a
// lookup. A folder away during the lookups of two passes, with a listing
// that names the recording in between, therefore removes nothing: each
// "not there" starts the wait over.
func TestTopicsReconcileKeepsTopicDataWhenAListingNamesItBetweenTwoAwayLookups(t *testing.T) {
	s, _ := newTopicsTestService(t)
	name := topicTestLeftovers(t, s, "job-a")
	seenInTopicTestFolder(t, s, 7, name)
	listed := false
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) {
		out := []searchBackfillTarget{{"job-other", meetingFormatOpus}}
		if listed {
			out = append(out, searchBackfillTarget{"job-a", fileFormat(name)})
		}
		return out, nil
	})
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	asked := 0
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { asked++; return "", false, nil }
	now := time.Now()
	s.store.now = func() time.Time { return now }
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if since := topicTestMissingSince(t, s, name); since != now.Unix() {
		t.Fatalf("a lookup while the folder was away did not record the \"not there\": %d", since)
	}
	listed, asked = true, 0
	now = now.Add(topicsVanishedConfirmAfter)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Fatalf("looked up a recording the listing names: %d lookups", asked)
	}
	if since := topicTestMissingSince(t, s, name); since != 0 {
		t.Fatalf("a listing that names the recording kept the earlier \"not there\": %d", since)
	}
	listed = false
	now = now.Add(topicsVanishedConfirmAfter)
	if err := s.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
		t.Fatalf("two \"not there\" with a listing naming the recording in between removed topic data: %s", held)
	}
}

// A meeting with no meeting_folder row is kept, whatever its lookup says:
// nothing says which folder it was in. The pass logs how many such meetings
// there are only when that number changes. A folder row of a meeting that no
// longer has topic data goes.
func TestTopicsReconcileKeepsAMeetingNoListingHasNamed(t *testing.T) {
	s, _ := newTopicsTestService(t)
	var logged strings.Builder
	s.logger = log.New(&logged, "", 0)
	unseen := topicTestLeftovers(t, s, "job-a")
	seenInTopicTestFolder(t, s, 7, "job-forgotten")
	s.listing = listedFrom(7, func(context.Context) ([]searchBackfillTarget, error) {
		return []searchBackfillTarget{{"job-other", meetingFormatOpus}}, nil
	})
	s.meetingsFolderID = func(context.Context) (int64, error) { return 7, nil }
	asked := 0
	s.delivered = func(context.Context, meetingRef) (string, bool, error) { asked++; return "", false, nil }
	reconcileTopicTestTwice(t, s)
	if held := topicTestHoldings(t, s, unseen); held != topicTestAllHoldings || asked != 0 {
		t.Fatalf("lookups=%d, held: %s", asked, held)
	}
	if topicTestMissingSince(t, s, unseen) != -1 {
		t.Fatal("a meeting the listing does not name was recorded as seen")
	}
	if topicTestMissingSince(t, s, "job-forgotten") != -1 {
		t.Fatal("the folder row of a meeting with no topic data is still there")
	}
	if n := strings.Count(logged.String(), "no listing has named them yet"); n != 1 {
		t.Fatalf("two passes with the same unnamed meeting logged it %d times:\n%s", n, logged.String())
	}
}

// topics.sqlite3 files written before meeting_folder existed gain it when
// opened, keeping their vectors.
func TestTopicsVectorStoreAddsTheMeetingFolderTable(t *testing.T) {
	s, _ := newTopicsTestService(t)
	name := topicTestLeftovers(t, s, "job-a")
	if _, err := s.vectors.db.Exec(`DROP TABLE meeting_folder`); err != nil {
		t.Fatal(err)
	}
	path := s.vectors.path
	s.vectors.Close()
	vectors, err := openTopicsVectorStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vectors.Close() })
	s.vectors = vectors
	seenInTopicTestFolder(t, s, 7, name)
	if held := topicTestHoldings(t, s, name); held != topicTestAllHoldings {
		t.Fatalf("reopening lost data: %s", held)
	}
	if topicTestMissingSince(t, s, name) != 0 {
		t.Fatal("meeting_folder was not added")
	}
}
