package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewQueueGroupsTheCallersPendingSuggestionsWithAQuote(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	search, err := openSearchStore(filepath.Join(t.TempDir(), "search.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { search.Close() })
	s.rt.searchStore = search
	if err := search.ReplaceMeeting(context.Background(), "MEETING1.opus", "d", searchRowSourceSegments, []searchRow{
		{SegmentID: "s1", StartMS: 0, EndMS: 30000, Text: "We cut the release on Thursday."},
		{SegmentID: "s2", StartMS: 90000, EndMS: 99000, Text: "Unrelated."},
	}); err != nil {
		t.Fatal(err)
	}
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_audio", "Audio bugs", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "SECRET.opus")
	seedSuggestion(t, topics, "tag_layoffs", "Layoffs", "SECRET.opus")
	rec := reviewCall(h, http.MethodGet, "review", "alice", "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "SECRET") || strings.Contains(body, "Layoffs") {
		t.Fatalf("queue leaks a hidden meeting: %d %s", rec.Code, body)
	}
	var q topicQueue
	json.Unmarshal(rec.Body.Bytes(), &q)
	if q.Total != 2 || q.ByMeeting["MEETING1"] != 2 || len(q.Groups) != 2 || q.Coverage.Visible != 1 {
		t.Fatalf("queue %+v", q)
	}
	release := q.Groups[1]
	if release.TagID != "tag_release" || release.Total != 1 || release.Items[0].MeetingID != "MEETING1" || release.Items[0].QuoteStartMS == nil || *release.Items[0].QuoteStartMS != 0 || release.Items[0].Quote != "We cut the release on Thursday." {
		t.Fatalf("release group %+v", release)
	}
	// Paging.
	var page topicQueue
	json.Unmarshal(reviewCall(h, http.MethodGet, "review?limit=1", "alice", "").Body.Bytes(), &page)
	if len(page.Groups) != 1 || page.Groups[0].TagID != "tag_audio" || page.Next == "" {
		t.Fatalf("page %+v", page)
	}
	// Someone decides the first item meanwhile: the next page still starts
	// right after what was served, skipping nothing.
	mustExec(t, topics.store.db, `UPDATE topic_suggestion SET state='decided' WHERE tag_id='tag_audio'`)
	cursor := page.Next
	page = topicQueue{}
	json.Unmarshal(reviewCall(h, http.MethodGet, "review?limit=1&cursor="+cursor, "alice", "").Body.Bytes(), &page)
	if len(page.Groups) != 1 || page.Groups[0].TagID != "tag_release" || page.Next != "" {
		t.Fatalf("second page %+v", page)
	}
	if rec := reviewCall(h, http.MethodGet, "review?cursor=1", "alice", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("a foreign cursor: %d", rec.Code)
	}
}

func TestBatchConfirmDecidesEachVisibleMeetingAndReplays(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "SECRET.opus")
	body := `{"requestId":"b1","tagId":"tag_release","meetingIds":["MEETING1","SECRET"],"decision":"confirm"}`
	rec := reviewCall(h, http.MethodPost, "review/batch", "alice", body)
	var out struct {
		Results []topicBatchResult `json:"results"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body)
	}
	if len(out.Results) != 2 || out.Results[0].Status != "confirmed" || out.Results[1].Status != "not-found" {
		t.Fatalf("results %+v", out.Results)
	}
	doc, _ := s.rt.annotationReads().document(context.Background(), "MEETING1.opus")
	if !strings.Contains(string(doc.Annotations), `"tag_release"`) {
		t.Fatalf("the library id is on the file: %s", doc.Annotations)
	}
	var n int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_verdict WHERE opus_name='SECRET.opus'`), &n)
	if n != 0 {
		t.Fatal("a hidden meeting was decided")
	}
	again := reviewCall(h, http.MethodPost, "review/batch", "alice", body)
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"replayed":true`) {
		t.Fatalf("replay: %d %s", again.Code, again.Body)
	}
	var targets int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_receipt_target WHERE request_id='b1'`), &targets)
	if targets != 1 {
		t.Fatalf("receipt targets %d", targets)
	}
	// Retiring the meeting scrubs its entry; a replay says why it is gone.
	ctx := context.Background()
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error {
		return forgetTopicMeeting(ctx, tx, "MEETING1.opus", meetingRetireReasonExpired)
	}); err != nil {
		t.Fatal(err)
	}
	again = reviewCall(h, http.MethodPost, "review/batch", "alice", body)
	if again.Code != http.StatusOK || json.Unmarshal(again.Body.Bytes(), &out) != nil || len(out.Results) != 2 || out.Results[0].Status != "expired" || strings.Contains(again.Body.String(), "Release") {
		t.Fatalf("replay after retirement: %d %s", again.Code, again.Body)
	}
	ids := make([]string, topicBatchMax+1)
	for i := range ids {
		ids[i] = "MEETING1"
	}
	raw, _ := json.Marshal(map[string]any{"requestId": "b2", "tagId": "tag_release", "meetingIds": ids, "decision": "reject"})
	if rec := reviewCall(h, http.MethodPost, "review/batch", "alice", string(raw)); rec.Code != http.StatusBadRequest {
		t.Fatalf("101 meetings: %d", rec.Code)
	}
}

func TestBatchIsClaimedOnceValidatedAndReplaysOnlyWhatIsVisible(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	if rec := reviewCall(h, http.MethodPost, "review/batch", "alice", `{"requestId":"b0","tagId":"tag_release","meetingIds":["MEETING1","MEETING1"],"decision":"reject"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate ids: %d", rec.Code)
	}
	// Another request holds the id: refused, not run twice.
	mustExec(t, topics.store.db, `INSERT INTO topic_receipt(caller,request_id,request_hash,response,created_at) VALUES('alice','b1',?,'{"pending":true}',?)`,
		topicRequestHash("batch", "tag_release", "reject", []string{"MEETING1"}), topics.store.unix())
	if rec := reviewCall(h, http.MethodPost, "review/batch", "alice", `{"requestId":"b1","tagId":"tag_release","meetingIds":["MEETING1"],"decision":"reject"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "in-progress") {
		t.Fatalf("in progress: %d %s", rec.Code, rec.Body)
	}
	if rec := reviewCall(h, http.MethodPost, "review/batch", "alice", `{"requestId":"b1","tagId":"tag_other","meetingIds":["MEETING1"],"decision":"reject"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "request-collision") {
		t.Fatalf("collision: %d %s", rec.Code, rec.Body)
	}
	var n int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_verdict`), &n)
	if n != 0 {
		t.Fatal("a refused batch decided something")
	}
	// A stored answer naming a meeting the caller can no longer read.
	mustExec(t, topics.store.db, `INSERT INTO topic_receipt(caller,request_id,request_hash,response,created_at) VALUES('alice','b2',?,'{"results":[{"meetingId":"SECRET","status":"confirmed"}]}',?)`,
		topicRequestHash("batch", "tag_release", "confirm", []string{"SECRET"}), topics.store.unix())
	rec := reviewCall(h, http.MethodPost, "review/batch", "alice", `{"requestId":"b2","tagId":"tag_release","meetingIds":["SECRET"],"decision":"confirm"}`)
	if !strings.Contains(rec.Body.String(), `"status":"not-found"`) || strings.Contains(rec.Body.String(), `"confirmed"`) {
		t.Fatalf("replay of a hidden meeting: %s", rec.Body)
	}
}

func TestQueueRoomKeysMatchTheViewers(t *testing.T) {
	entries := []catalogHydration{{id: "a", opusName: "a.opus", roomID: "r1"}, {id: "b", opusName: "b.opus", roomName: "Board"}, {id: "c", opusName: "c.opus"}}
	for room, want := range map[string]string{"id:r1": "a", "r1": "a", "name:Board": "b", "no-room": "c"} {
		var got []string
		for _, e := range entries {
			if topicRoomMatches(e, room) {
				got = append(got, e.id)
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("room %q: %v", room, got)
		}
	}
}

// The catalog's date label has no time zone, so a queue item also carries
// the meeting's start as an instant, as the passage preview and proposal
// evidence do.
func TestReviewQueueItemsCarryTheMeetingStart(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus", "MEETING2.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING2.opus")
	const start = "2026-11-30T23:30:00Z"
	entries := []catalogHydration{
		{id: "MEETING1", opusName: "MEETING1.opus", title: "Weekly sync", dateLabel: "2026-11-30 23:30", recordedAtUTC: start},
		{id: "MEETING2", opusName: "MEETING2.opus", title: "Undated", dateLabel: "2026-11-29"},
	}
	q, err := topics.reviewQueue(context.Background(), entries, "", "", nil, topicQueuePageMax, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Groups) != 1 || len(q.Groups[0].Items) != 2 {
		t.Fatalf("queue %+v", q)
	}
	for _, item := range q.Groups[0].Items {
		want := ""
		if item.MeetingID == "MEETING1" {
			want = start
		}
		if item.RecordedAtUTC != want {
			t.Fatalf("item %+v, want recordedAtUtc %q", item, want)
		}
	}
	raw, _ := json.Marshal(q)
	if strings.Count(string(raw), `"recordedAtUtc"`) != 1 {
		t.Fatalf("an undated meeting should omit recordedAtUtc: %s", raw)
	}
}

// The quote starts at the first segment with words: an empty segment in the
// evidence range is skipped, and so is its start.
func TestReviewQueueQuoteSkipsEmptySegments(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	search, err := openSearchStore(filepath.Join(t.TempDir(), "search.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { search.Close() })
	if err := search.ReplaceMeeting(context.Background(), "MEETING1.opus", "d", searchRowSourceSegments, []searchRow{
		{SegmentID: "s0", StartMS: 0, EndMS: 1000, Text: "  "},
		{SegmentID: "s1", StartMS: 1000, EndMS: 30000, Text: "We cut the release on Thursday."},
	}); err != nil {
		t.Fatal(err)
	}
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	quote, at := topics.queueQuote(context.Background(), search, "MEETING1.opus", "tag_release")
	if quote != "We cut the release on Thursday." || at == nil || *at != 1000 {
		t.Fatalf("quote %q at %v", quote, at)
	}
}
