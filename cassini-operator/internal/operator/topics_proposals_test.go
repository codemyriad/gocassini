package operator

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func uvec(v ...float32) []float32 { return normalizedSum([][]float32{v}) }

func candidateAt(meeting string, day int, start int64, v []float32) proposalCandidate {
	return proposalCandidate{Opus: meeting, At: time.Date(2026, 9, day, 10, 0, 0, 0, time.UTC), StartMS: start, EndMS: start + 30000, Duration: 600000, Vector: v}
}

func TestClusteringKeepsRecurringGroupsAndIsDeterministic(t *testing.T) {
	var candidates []proposalCandidate
	// A theme on three meetings on three days, near enough to join.
	for i, m := range []string{"a.opus", "b.opus", "c.opus"} {
		candidates = append(candidates, candidateAt(m, i+1, 100000, uvec(1, 0.1*float32(i), 0, 0)))
		candidates = append(candidates, candidateAt(m, i+1, 200000, uvec(1, 0.05, 0.05, 0)))
	}
	// Another on two meetings only: not recurring enough.
	candidates = append(candidates, candidateAt("a.opus", 1, 300000, uvec(0, 0, 1, 0)), candidateAt("b.opus", 2, 300000, uvec(0, 0, 1, 0)))
	// One theme on three meetings of the same day: not three days.
	for _, m := range []string{"d.opus", "e.opus", "f.opus"} {
		candidates = append(candidates, candidateAt(m, 5, 100000, uvec(0, 1, 0, 0)))
	}
	groups, _ := clusterProposals(context.Background(), append([]proposalCandidate(nil), candidates...))
	if len(groups) != 1 || len(groups[0].meetings()) != 3 || len(groups[0].Members) != 6 || groups[0].days() != 3 {
		t.Fatalf("groups %+v", groups)
	}
	shuffled := append([]proposalCandidate(nil), candidates...)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	again, _ := clusterProposals(context.Background(), shuffled)
	if !reflect.DeepEqual(groups, again) {
		t.Fatal("the same input in another order gives other groups")
	}
}

func TestProposalIdentityAcrossPassesAndModels(t *testing.T) {
	v := topicVersions{ModelRevision: "m@1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	group := proposalGroup{Members: []proposalCandidate{candidateAt("a.opus", 1, 0, uvec(1, 0)), candidateAt("b.opus", 2, 0, uvec(1, 0)), candidateAt("c.opus", 3, 0, uvec(1, 0))}, Centroid: uvec(1, 0)}
	stored := []storedProposal{
		{ID: "other", ModelRevision: "m@1", Recipe: "r1", Chunker: "natural-1", Centroid: uvec(0, 1), Members: []proposalCandidate{candidateAt("x.opus", 1, 0, nil)}},
		{ID: "same", ModelRevision: "m@1", Recipe: "r1", Chunker: "natural-1", Centroid: uvec(0, 1), Members: []proposalCandidate{candidateAt("a.opus", 1, 0, nil), candidateAt("b.opus", 2, 0, nil)}},
	}
	if got, _ := matchProposals([]proposalGroup{group}, stored, v); got[0] != 1 {
		t.Fatalf("member overlap: %v", got)
	}
	stored[1].Members = nil
	stored[1].Centroid = uvec(1, 0.01)
	if got, _ := matchProposals([]proposalGroup{group}, stored, v); got[0] != 1 {
		t.Fatalf("centroid: %v", got)
	}
	// From another model: centroids are never compared, members match by
	// meeting and overlapping time even though starts moved.
	stored[1].ModelRevision = "m@0"
	if got, _ := matchProposals([]proposalGroup{group}, stored, v); got[0] != -1 {
		t.Fatalf("an old-space centroid must not match: %v", got)
	}
	stored[1].Members = []proposalCandidate{{Opus: "a.opus", StartMS: 5000, EndMS: 30000}, {Opus: "b.opus", StartMS: 2000, EndMS: 28000}}
	if got, _ := matchProposals([]proposalGroup{group}, stored, v); got[0] != 1 {
		t.Fatalf("time overlap: %v", got)
	}
}

// A group whose members all moved on is matched by centroid: to the nearest
// stored proposal, whatever the order of their ids, and never to one whose
// members another group holds.
func TestCentroidMatchingTakesTheNearestProposalAfterMemberMatches(t *testing.T) {
	v := topicVersions{ModelRevision: "m@1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	space := func(p storedProposal) storedProposal {
		p.ModelRevision, p.Recipe, p.Chunker = v.ModelRevision, v.RecipeVersion, v.ChunkerVersion
		return p
	}
	group := proposalGroup{Members: []proposalCandidate{candidateAt("a.opus", 1, 0, uvec(1, 0)), candidateAt("b.opus", 2, 0, uvec(1, 0)), candidateAt("c.opus", 3, 0, uvec(1, 0))}, Centroid: uvec(1, 0)}
	stored := []storedProposal{
		space(storedProposal{ID: "tp_aaa", State: proposalDismissed, Centroid: uvec(1, 0.45), Members: []proposalCandidate{candidateAt("x.opus", 1, 0, nil)}}),
		space(storedProposal{ID: "tp_bbb", State: proposalOpen, Centroid: uvec(1, 0.01), Members: []proposalCandidate{candidateAt("y.opus", 1, 0, nil)}}),
	}
	if cos := topicCosine(group.Centroid, stored[0].Centroid); cos < proposalMatchCentroid {
		t.Fatalf("the fixture needs both proposals near enough: %.3f", cos)
	}
	if got, _ := matchProposals([]proposalGroup{group}, stored, v); got[0] != 1 {
		t.Fatalf("matched %s, not the nearer tp_bbb", stored[got[0]].ID)
	}
	// A larger group near tp_bbb comes first, but a later group holds
	// tp_bbb's members: the proposal is its own.
	larger := proposalGroup{Members: append([]proposalCandidate{candidateAt("d.opus", 4, 0, uvec(1, 0))}, group.Members...), Centroid: uvec(1, 0)}
	owner := proposalGroup{Members: []proposalCandidate{candidateAt("y.opus", 1, 0, uvec(1, 0.3))}, Centroid: uvec(1, 0.3)}
	if got, _ := matchProposals([]proposalGroup{larger, owner}, stored, v); got[0] != 0 || got[1] != 1 {
		t.Fatalf("matches %v: the group with tp_bbb's members continues it, the other takes what is left", got)
	}
}

// seedRoomMeeting makes a checked meeting in a room with uncovered passages,
// its catalog entry and its searchable text.
func seedRoomMeeting(t *testing.T, s *topicsService, name, room string, day int, fileID int64, v topicVersions, vector []float32, text string, speakerNames ...string) {
	t.Helper()
	ctx := context.Background()
	key, err := s.store.speakerKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var speakerHashes []string
	for _, name := range speakerNames {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(name))
		speakerHashes = append(speakerHashes, hex.EncodeToString(mac.Sum(nil)))
	}
	if _, err := s.store.db.Exec(`INSERT INTO topic_meeting(opus_name,job_id,state,priority,model_revision,recipe_version,chunker_version,queued_at) VALUES(?,?,'done',0,?,?,?,1)
 ON CONFLICT(opus_name) DO UPDATE SET model_revision=excluded.model_revision`, name, meetingIDFromFileName(name), v.ModelRevision, v.RecipeVersion, v.ChunkerVersion); err != nil {
		t.Fatal(err)
	}
	set := topicPassageSet{EmbedKey: "k" + name, ModelRevision: v.ModelRevision, ChunkerVersion: v.ChunkerVersion, RecipeVersion: v.RecipeVersion, SpeakerTermHashes: speakerHashes}
	for i := range 2 {
		set.Passages = append(set.Passages, topicStoredPassage{topicPassage: topicPassage{StartMS: int64(100000 + i*40000), EndMS: int64(130000 + i*40000), WordCount: 60, Vector: vector}, Ordinal: i, TokenCount: 70, Boundary: "sentence"})
	}
	set.Passages = append(set.Passages, topicStoredPassage{topicPassage: topicPassage{StartMS: 900000, EndMS: 960000, WordCount: 60, Vector: uvec(0, 0, 1, 0)}, Ordinal: 2})
	// The rest of the meeting: short passages of everyday talk, too short to
	// be proposed, that naming weighs the theme's words against.
	for i := range 5 {
		set.Passages = append(set.Passages, topicStoredPassage{topicPassage: topicPassage{StartMS: int64(300000 + i*60000), EndMS: int64(350000 + i*60000), WordCount: 30, Vector: uvec(1, 0, 0, 0)}, Ordinal: 3 + i})
	}
	if err := s.vectors.replaceMeeting(ctx, name, set); err != nil {
		t.Fatal(err)
	}
	date := time.Now().AddDate(0, 0, -day).Format("2006-01-02") + " 10:00"
	entry, _ := json.Marshal(map[string]string{"id": meetingIDFromFileName(name), "roomId": room, "roomName": "Team " + room, "dateLabel": date, "audioPath": "./meetings/" + name})
	if err := s.rt.meetingMetadata.Put(ctx, fileID, name, entry); err != nil {
		t.Fatal(err)
	}
	rows := []searchRow{
		{SegmentID: "1", StartMS: 100000, EndMS: 170000, SpeakerID: "spk_anna", Text: text},
		{SegmentID: "2", StartMS: 900000, EndMS: 960000, SpeakerID: "spk_anna", Text: "thanks everyone, see you next week anna"},
	}
	// The rest of the meeting: everyday words every passage shares.
	for i, filler := range []string{"the plan for the week and the team", "the notes for the review with the team", "and the budget for the quarter", "the slides for the call", "the agenda for the day"} {
		rows = append(rows, searchRow{SegmentID: fmt.Sprintf("f%d", i), StartMS: int64(300000 + i*60000), EndMS: int64(350000 + i*60000), SpeakerID: "spk_anna", Text: filler})
	}
	if err := s.rt.searchStore.ReplaceMeeting(ctx, name, "d", searchRowSourceSegments, rows); err != nil {
		t.Fatal(err)
	}
}

func TestAProposalPassFindsARecurringThemeAndKeepsADismissal(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	embedTopicTestControls(t, s)
	v := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	for i, text := range []string{"the parking garage permits are late again", "parking permits for the garage, still waiting", "garage parking permits arrived for some"} {
		seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0), text)
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := loadProposals(ctx, s.store.db, `room_id='room-a' AND flags_json NOT LIKE '%"edges":true%'`)
	if err != nil || len(stored) != 1 {
		t.Fatalf("proposals %+v %v", stored, err)
	}
	var wrapups int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE flags_json LIKE '%"edges":true%'`), &wrapups)
	if wrapups != 1 {
		t.Fatalf("the recurring goodbye is kept, flagged as greetings and wrap-ups: %d", wrapups)
	}
	p := stored[0]
	if p.State != proposalOpen || p.MeetingCount != 3 || !strings.Contains(p.DraftName, "parking") && !strings.Contains(p.DraftName, "garage") && !strings.Contains(p.DraftName, "permits") || strings.Contains(p.DraftName, "the") {
		t.Fatalf("proposal %+v", p)
	}
	for _, h := range p.Hints {
		if h == "anna" || h == "the" {
			t.Fatalf("hints %v", p.Hints)
		}
	}
	// Dismissed, then the model changes and the room is clustered again: the
	// same theme stays dismissed.
	mustExec(t, s.store.db, `UPDATE topic_proposal SET state='dismissed' WHERE id=?`, p.ID)
	v2 := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	mustExec(t, s.store.db, `UPDATE topic_proposal SET model_revision='old@0' WHERE id=?`, p.ID)
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	stored, _ = loadProposals(ctx, s.store.db, `id=?`, p.ID)
	if len(stored) != 1 || stored[0].ID != p.ID || stored[0].State != proposalDismissed || stored[0].ModelRevision != v2.ModelRevision {
		t.Fatalf("after the model change %+v", stored)
	}
}

func TestProposalsServeOnlyFullyVisibleOnesAndNeedAHumanDefinition(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	insert := func(id, state string, members ...string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,'r1',?,?,'m','r1','natural-1','parking / garage','["parking","garage","permits"]','{}',3,3,3,1,1)`, id, state, encodeTopicVector(uvec(1, 0))); err != nil {
			t.Fatal(err)
		}
		for i, m := range members {
			mustExec(t, db, `INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,?,?,?,1)`, id, m, i*1000, i*1000+500)
		}
	}
	insert("tp_visible", proposalOpen, "MEETING1.opus", "MEETING1.opus")
	insert("tp_hidden", proposalOpen, "MEETING1.opus", "SECRET.opus")
	insert("tp_empty", proposalOpen)
	insert("tp_recompute", proposalRecompute, "MEETING1.opus")
	rec := reviewCall(h, http.MethodGet, "proposals", "alice", "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "tp_visible") || strings.Contains(body, "tp_hidden") || strings.Contains(body, "tp_empty") || strings.Contains(body, "tp_recompute") {
		t.Fatalf("listing: %d %s", rec.Code, body)
	}
	if rec := reviewCall(h, http.MethodPost, "proposals/tp_hidden", "alice", `{"requestId":"x","action":"dismiss"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("acting on a hidden one: %d", rec.Code)
	}
	if rec := reviewCall(h, http.MethodPost, "proposals/tp_visible", "alice", `{"requestId":"a0","action":"approve"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve without a definition: %d", rec.Code)
	}
	rec = reviewCall(h, http.MethodPost, "proposals/tp_visible", "alice", `{"requestId":"a1","action":"approve","label":"Parking permits","definition":"Staff car parking and its permits."}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "terms-from-meetings") || !strings.Contains(rec.Body.String(), "parking") {
		t.Fatalf("draft words need confirming: %d %s", rec.Code, rec.Body)
	}
	rec = reviewCall(h, http.MethodPost, "proposals/tp_visible", "alice", `{"requestId":"a2","action":"approve","label":"Parking permits","definition":"Staff car parking and its permits.","confirmTerms":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Topic struct {
			TagID string `json:"tagId"`
		} `json:"topic"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	row, exists, _ := topicByID(context.Background(), db, out.Topic.TagID)
	var origin, proposal string
	mustScan(t, db.QueryRow(`SELECT origin,COALESCE(proposal_id,'') FROM topic_library WHERE tag_id=?`, out.Topic.TagID), &origin, &proposal)
	if !exists || row.Label != "Parking permits" || origin != "proposal" || proposal != "tp_visible" {
		t.Fatalf("topic %+v %s %s", row, origin, proposal)
	}
	insert("tp_single", proposalOpen, "MEETING1.opus")
	rec = reviewCall(h, http.MethodPost, "proposals/tp_single", "alice", `{"requestId":"single","action":"approve","label":"Garage","definition":"Using the garage."}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("one distinct draft term in both fields should save directly: %d %s", rec.Code, rec.Body)
	}
	var verdicts int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_verdict`), &verdicts)
	if verdicts != 0 {
		t.Fatal("approving creates no verdicts")
	}
	_ = s
}

// The inbox lists the themes on most meetings first, greetings and wrap-ups
// last, whatever the order of the random ids.
func TestProposalsAreListedLargestFirst(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	for _, p := range []struct {
		id                 string
		meetings, passages int
		flags              string
	}{{"tp_a", 3, 9, `{}`}, {"tp_b", 9, 12, `{}`}, {"tp_c", 9, 20, `{}`}, {"tp_0", 30, 60, `{"edges":true}`}} {
		if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,'r1','open',?,'m','r1','natural-1','parking / garage','[]',?,?,3,?,1,1)`, p.id, encodeTopicVector(uvec(1, 0)), p.flags, p.meetings, p.passages); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,'MEETING1.opus',0,500,0.84),(?,'MEETING1.opus',9000,9500,0.97),(?,'MEETING1.opus',20000,20500,0.9)`, p.id, p.id, p.id)
	}
	rec := reviewCall(h, http.MethodGet, "proposals", "alice", "")
	var out struct {
		Proposals []proposalView `json:"proposals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range out.Proposals {
		ids = append(ids, p.ID)
		// One quote per meeting: of its passage nearest the theme.
		if len(p.Evidence) != 1 || p.Evidence[0].StartMS != 9000 {
			t.Fatalf("%s is shown with %+v, not with its nearest passage", p.ID, p.Evidence)
		}
		if p.RoomID != "r1" {
			t.Fatalf("%s: room %q", p.ID, p.RoomID)
		}
	}
	if strings.Join(ids, ",") != "tp_c,tp_b,tp_a,tp_0" {
		t.Fatalf("order %v", ids)
	}
}

// A search index that cannot be read leaves the cards without quotes and
// writes one line to the log for the request, not one per quote.
func TestUnreadableQuotesAreLoggedOncePerListing(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	search, err := openSearchStore(filepath.Join(t.TempDir(), "search.db"), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { search.Close() })
	topics.rt.searchStore = search
	if _, err := search.db.Exec(`ALTER TABLE segment_ref RENAME COLUMN text TO words`); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	topics.logger = log.New(&logged, "", 0)
	for _, id := range []string{"tp_a", "tp_b", "tp_c"} {
		seedOpenProposal(t, topics.store.db, id, "MEETING1.opus")
	}
	rec := reviewCall(h, http.MethodGet, "proposals", "alice", "")
	var out struct {
		Proposals []proposalView `json:"proposals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Proposals) != 3 {
		t.Fatalf("listing %d: %s", rec.Code, rec.Body.String())
	}
	for _, p := range out.Proposals {
		if len(p.Evidence) != 1 || p.Evidence[0].Quote != "" {
			t.Fatalf("%s evidence %+v", p.ID, p.Evidence)
		}
	}
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), "proposals: quotes:") {
		t.Fatalf("%d log lines for one listing: %s", n, logged.String())
	}
}

func TestProposalEvidenceIsTheNearestPassageOfTheFiveNearestMeetings(t *testing.T) {
	var members []proposalCandidate
	for i := range 7 {
		name := fmt.Sprintf("m%d.opus", i)
		// Each meeting's first passage is its weakest; the later the meeting
		// sorts, the nearer its best passage.
		members = append(members,
			proposalCandidate{Opus: name, StartMS: 0, EndMS: 500, Sim: 0.83},
			proposalCandidate{Opus: name, StartMS: 1000, EndMS: 1500, Sim: 0.9 + 0.01*float64(i)})
	}
	var got []string
	for _, m := range proposalEvidenceMembers(members) {
		got = append(got, fmt.Sprintf("%s@%d", m.Opus, m.StartMS))
	}
	if want := "m6.opus@1000,m5.opus@1000,m4.opus@1000,m3.opus@1000,m2.opus@1000"; strings.Join(got, ",") != want {
		t.Fatalf("evidence %v, want %s", got, want)
	}
}

// seedOpenProposal stores an open proposal drawn on the given meetings.
func seedOpenProposal(t *testing.T, db *sql.DB, id string, members ...string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,'r1','open',?,'m','r1','natural-1','garage','["garage"]','{}',3,3,3,1,1)`, id, encodeTopicVector(uvec(1, 0))); err != nil {
		t.Fatal(err)
	}
	for i, m := range members {
		if _, err := db.Exec(`INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,?,?,?,1)`, id, m, i*1000, i*1000+500); err != nil {
			t.Fatal(err)
		}
	}
}

// Dismiss, its replay, Restore and Link through the route, with the states,
// conflicts and rows each leaves.
func TestProposalDecisionsRoundTrip(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	ctx := context.Background()
	seedOpenProposal(t, db, "tp_a", "MEETING1.opus")
	seedOpenProposal(t, db, "tp_b", "MEETING1.opus")
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error {
		return insertLibraryTopic(ctx, tx, "bob", 1, libraryInsert{TagID: "tag_budget", Label: "Budget", Definition: "Money for the year.", Origin: "manual"})
	}); err != nil {
		t.Fatal(err)
	}
	// The new topic's own rescore is not what a link is checked against.
	mustExec(t, db, `DELETE FROM topic_meta WHERE key=?`, topicMetaRescore)
	row := func(id string) (state, linked, by string) {
		// tp_none has no row: it reads as empty.
		err := db.QueryRow(`SELECT state,COALESCE(linked_tag_id,''),COALESCE(decided_by,'') FROM topic_proposal WHERE id=?`, id).Scan(&state, &linked, &by)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return
	}
	for _, step := range []struct {
		id, body     string
		code         int
		answer       string
		state, topic string
	}{
		{"tp_a", `{"requestId":"d1","action":"dismiss"}`, http.StatusOK, `"state":"dismissed"`, proposalDismissed, ""},
		{"tp_a", `{"requestId":"d1","action":"dismiss"}`, http.StatusOK, `"replayed":true`, proposalDismissed, ""},
		{"tp_a", `{"requestId":"d1","action":"restore"}`, http.StatusConflict, `request-collision`, proposalDismissed, ""},
		{"tp_a", `{"requestId":"d2","action":"dismiss"}`, http.StatusConflict, `proposal-dismissed`, proposalDismissed, ""},
		{"tp_a", `{"requestId":"d3","action":"link","tagId":"tag_budget"}`, http.StatusConflict, `proposal-dismissed`, proposalDismissed, ""},
		{"tp_a", `{"requestId":"d4","action":"restore"}`, http.StatusOK, `"state":"open"`, proposalOpen, ""},
		{"tp_a", `{"requestId":"d5","action":"restore"}`, http.StatusConflict, `proposal-open`, proposalOpen, ""},
		{"tp_none", `{"requestId":"n1","action":"dismiss"}`, http.StatusNotFound, `"error":"not-found"`, "", ""},
		{"tp_b", `{"requestId":"l0","action":"link"}`, http.StatusBadRequest, `tagId`, proposalOpen, ""},
		{"tp_b", `{"requestId":"l1","action":"link","tagId":"tag_gone"}`, http.StatusConflict, `topic-retired`, proposalOpen, ""},
		{"tp_b", `{"requestId":"l2","action":"link","tagId":"tag_budget"}`, http.StatusOK, `"state":"linked"`, proposalLinked, "tag_budget"},
		{"tp_b", `{"requestId":"l3","action":"dismiss"}`, http.StatusConflict, `proposal-linked`, proposalLinked, "tag_budget"},
	} {
		rec := reviewCall(h, http.MethodPost, "proposals/"+step.id, "alice", step.body)
		state, linked, by := row(step.id)
		if rec.Code != step.code || !strings.Contains(rec.Body.String(), step.answer) || state != step.state || linked != step.topic {
			t.Fatalf("%s %s: %d %s; the proposal is %s, linked to %q", step.id, step.body, rec.Code, rec.Body, state, linked)
		}
		if rec.Code == http.StatusOK && by != "alice" {
			t.Fatalf("%s %s: decided by %q", step.id, step.body, by)
		}
	}
	var targets int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_receipt_target WHERE caller='alice' AND request_id='d1' AND opus_name='MEETING1.opus'`), &targets)
	if targets != 1 {
		t.Fatal("the receipt of a decision names the meetings the proposal draws on")
	}
	// A link scores nothing again: the topic's definition did not change.
	if queue, err := topics.store.rescoreQueue(ctx); err != nil || len(queue) != 0 {
		t.Fatalf("rescore queue after a link: %v %v", queue, err)
	}
	// A linked proposal is listed with its topic, so the link can be undone.
	rec := reviewCall(h, http.MethodGet, "proposals", "alice", "")
	var out struct {
		Proposals []proposalView `json:"proposals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	listed := map[string]proposalView{}
	for _, p := range out.Proposals {
		listed[p.ID] = p
	}
	if b := listed["tp_b"]; b.State != proposalLinked || b.Linked == nil || b.Linked.Label != "Budget" || listed["tp_a"].State != proposalOpen {
		t.Fatalf("listing: %s", rec.Body)
	}
	rec = reviewCall(h, http.MethodPost, "proposals/tp_b", "alice", `{"requestId":"l4","action":"restore"}`)
	if state, linked, _ := row("tp_b"); rec.Code != http.StatusOK || state != proposalOpen || linked != "" {
		t.Fatalf("undoing a link: %d %s; the proposal is %s, linked to %q", rec.Code, rec.Body, state, linked)
	}
}

// A proposal decision without separate hashes as it did before approvals
// could ask for a separate topic, so a retry of a request stored then replays
// its answer and is not taken for another request.
func TestAProposalDecisionKeepsItsRequestHash(t *testing.T) {
	const stored = "4dff3116a1df82bc7e20ebf0732d03eca0b9173858a047245ab395892767cf23"
	if got := topicRequestHash("proposal", "tp_a", proposalAction{RequestID: "d1", Action: "dismiss"}); got != stored {
		t.Fatalf("the hash of a dismissal is %s, not the stored %s", got, stored)
	}
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	seedOpenProposal(t, db, "tp_a", "MEETING1.opus")
	body := `{"requestId":"d1","action":"dismiss"}`
	if rec := reviewCall(h, http.MethodPost, "proposals/tp_a", "alice", body); rec.Code != http.StatusOK {
		t.Fatalf("dismiss: %d %s", rec.Code, rec.Body)
	}
	mustExec(t, db, `UPDATE topic_receipt SET request_hash=? WHERE caller='alice' AND request_id='d1'`, stored)
	if rec := reviewCall(h, http.MethodPost, "proposals/tp_a", "alice", body); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"replayed":true`) {
		t.Fatalf("a retry of a stored dismissal: %d %s", rec.Code, rec.Body)
	}
}

// A card named after a retired topic can make a separate topic beside it, as
// the topic editor can.
func TestApprovingWithARetiredTopicsNameCanMakeASeparateTopic(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	ctx := context.Background()
	seedOpenProposal(t, db, "tp_a", "MEETING1.opus")
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error {
		return insertLibraryTopic(ctx, tx, "bob", 1, libraryInsert{TagID: "tag_hiring", Label: "hiring", Definition: "Hiring people.", Origin: "tag"})
	}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE topic_library SET status='retired' WHERE tag_id='tag_hiring'`)
	rec := reviewCall(h, http.MethodPost, "proposals/tp_a", "alice", `{"requestId":"a1","action":"approve","label":"hiring","definition":"Interviews and offers."}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "topic-retired") {
		t.Fatalf("approve with a retired topic's name: %d %s", rec.Code, rec.Body)
	}
	rec = reviewCall(h, http.MethodPost, "proposals/tp_a", "alice", `{"requestId":"a2","action":"approve","label":"hiring","definition":"Interviews and offers.","separate":true}`)
	var out struct {
		Topic struct {
			TagID string `json:"tagId"`
		} `json:"topic"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	row, exists, _ := topicByID(ctx, db, out.Topic.TagID)
	if rec.Code != http.StatusOK || out.Topic.TagID == "tag_hiring" || !exists || row.Status != topicStatusActive || proposalState(t, topics, "tp_a") != proposalApproved {
		t.Fatalf("approve as a separate topic: %d %s; topic %+v", rec.Code, rec.Body, row)
	}
	if retired, _, _ := topicByID(ctx, db, "tag_hiring"); retired.Status != topicStatusRetired {
		t.Fatalf("the retired topic is %s", retired.Status)
	}
}

func TestRetiringAHiddenMemberHidesTheProposalUntilRecomputed(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	mustExec(t, db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','dismissed',x'00','m','r1','natural-1','a / b','[]','{}',3,3,3,1,1)`)
	mustExec(t, db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1),('tp1','OTHER.opus',0,500,1)`)
	ctx := context.Background()
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "OTHER.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	var state, prior string
	var name *string
	mustScan(t, db.QueryRow(`SELECT state,COALESCE(prior_state,''),draft_name FROM topic_proposal WHERE id='tp1'`), &state, &prior, &name)
	if state != proposalRecompute || prior != proposalDismissed || name != nil {
		t.Fatalf("state %s prior %s name %v", state, prior, name)
	}
	// The recompute never ran (crashed, or naming waits): nobody sees it.
	if rec := reviewCall(h, http.MethodGet, "proposals", "alice", ""); strings.Contains(rec.Body.String(), "tp1") {
		t.Fatalf("a proposal in recompute is served: %s", rec.Body)
	}
}

func TestRecomputeRebuildsFromLiveMeetingsAndGoesStaleBelowThree(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	embedTopicTestControls(t, s)
	v := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	for i := range 4 {
		seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0), "garage parking permits again")
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var id string
	mustScan(t, s.store.db.QueryRow(`SELECT id FROM topic_proposal WHERE meeting_count=4`), &id)
	retire := func(name string) {
		t.Helper()
		retireTopicTestMeeting(t, s, name)
		if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, name, meetingRetireReasonExpired) }); err != nil {
			t.Fatal(err)
		}
		if err := s.proposalPass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (string, int) {
		var st string
		var n int
		mustScan(t, s.store.db.QueryRow(`SELECT state,meeting_count FROM topic_proposal WHERE id=?`, id), &st, &n)
		return st, n
	}
	retire("m3.opus")
	if st, n := state(); st != proposalOpen || n != 3 {
		t.Fatalf("after one retirement: %s %d", st, n)
	}
	retire("m2.opus")
	if st, n := state(); st != proposalStale || n != 2 {
		t.Fatalf("below three meetings: %s %d", st, n)
	}
}

// proposalFixture seeds n meetings of one theme in room-a and runs a pass.
func proposalFixture(t *testing.T, n int, text string, speakers ...string) (*topicsService, topicVersions, string) {
	t.Helper()
	s, _ := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	v := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	for i := range n {
		seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0), text, speakers...)
	}
	if err := s.proposalPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var id string
	mustScan(t, s.store.db.QueryRow(`SELECT id FROM topic_proposal WHERE flags_json NOT LIKE '%"edges":true%'`), &id)
	if id == "" {
		t.Fatal("no proposal")
	}
	return s, v, id
}

func proposalState(t *testing.T, s *topicsService, id string) string {
	t.Helper()
	var state string
	mustScan(t, s.store.db.QueryRow(`SELECT state FROM topic_proposal WHERE id=?`, id), &state)
	return state
}

func TestSpeakersNamesNeverNameAProposal(t *testing.T) {
	s, _, id := proposalFixture(t, 3, "zelda says the garage parking permits are late, zelda again", "zelda")
	var hints string
	mustScan(t, s.store.db.QueryRow(`SELECT hints_json FROM topic_proposal WHERE id=?`, id), &hints)
	if strings.Contains(hints, "zelda") || hints == "[]" {
		t.Fatalf("hints %s", hints)
	}
}

// A search index that cannot be read is an error in the log, and the room's
// proposals keep their names: they are not hidden by a pass that could not
// name them.
func TestANamingReadThatFailsIsLoggedAndKeepsTheNames(t *testing.T) {
	s, _, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	var logged bytes.Buffer
	s.logger = log.New(&logged, "", 0)
	if _, err := s.rt.searchStore.db.Exec(`ALTER TABLE segment_ref RENAME COLUMN text TO words`); err != nil {
		t.Fatal(err)
	}
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var name string
	mustScan(t, s.store.db.QueryRow(`SELECT COALESCE(draft_name,'') FROM topic_proposal WHERE id=?`, id), &name)
	if name == "" || !strings.Contains(logged.String(), "room room-a: naming:") {
		t.Fatalf("draft name %q after a pass that could not read search; log: %s", name, logged.String())
	}
	if quote, err := s.quoteRange(ctx, "m0.opus", 0, 200000); quote != "" || err == nil {
		t.Fatalf("quote %q, error %v", quote, err)
	}
}

// A person who speaks in the room, but in none of the meetings a proposal
// draws on, is talked about in them: their name is not a draft word either.
// Speakers of another room are no reason to drop a word here.
func TestARoomsOtherSpeakersNeverNameAProposal(t *testing.T) {
	s, _ := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	ctx := context.Background()
	v := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	for i := range 3 {
		seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0), "zelda owes us the garage permits, ask zelda, zelda again", "anna")
	}
	// Zelda spoke in the room once, in a meeting embedded under an older
	// model, which clustering leaves out.
	old := v
	old.ModelRevision = "embeddinggemma-2-text-int8@rev0"
	seedRoomMeeting(t, s, "z.opus", "room-a", 7, 9, old, uvec(0, 0, 0, 1), "something else entirely", "zelda")
	seedRoomMeeting(t, s, "other.opus", "room-b", 7, 10, v, uvec(0, 0, 0, 1), "something else entirely", "garage")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var hints string
	mustScan(t, s.store.db.QueryRow(`SELECT COALESCE(hints_json,'') FROM topic_proposal WHERE room_id='room-a' AND flags_json NOT LIKE '%"edges":true%'`), &hints)
	if strings.Contains(hints, "zelda") || !strings.Contains(hints, "garage") {
		t.Fatalf("hints %s: want garage, and no zelda", hints)
	}
	// The same after a retirement, when the proposal is named again from its
	// live members.
	for i := 3; i < 5; i++ {
		seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0), "zelda owes us the garage permits, ask zelda, zelda again", "anna")
	}
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	retireTopicTestMeeting(t, s, "m4.opus")
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m4.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	if err := s.recomputeProposals(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	hints = ""
	mustScan(t, s.store.db.QueryRow(`SELECT COALESCE(hints_json,'') FROM topic_proposal WHERE room_id='room-a' AND meeting_count=4`), &hints)
	if strings.Contains(hints, "zelda") || !strings.Contains(hints, "garage") {
		t.Fatalf("hints after the recompute %s: want garage, and no zelda", hints)
	}
}

func TestAPassNeverOverwritesAProposalWaitingForItsRecompute(t *testing.T) {
	s, v, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	// A retirement put it into recompute; the next pass of the room still
	// builds the same group from the meetings it read before.
	mustExec(t, s.store.db, `UPDATE topic_proposal SET prior_state=state,state='recompute',draft_name=NULL WHERE id=?`, id)
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	meetings, _ := s.roomMeetings(ctx, v)
	if err := s.clusterRoom(ctx, "room-a", meetings["room-a"], inputs, nil, s.store.unix()); err != nil {
		t.Fatal(err)
	}
	var count int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE flags_json NOT LIKE '%"edges":true%'`), &count)
	if proposalState(t, s, id) != proposalRecompute || count != 1 {
		t.Fatalf("state %s, %d proposals: the pass overwrote it or inserted a twin", proposalState(t, s, id), count)
	}
}

func TestADecidedProposalKeepsItsDecisionThroughRecompute(t *testing.T) {
	s, v, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	mustExec(t, s.store.db, `UPDATE topic_proposal SET state='approved' WHERE id=?`, id)
	retireTopicTestMeeting(t, s, "m2.opus")
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m2.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if state := proposalState(t, s, id); state != proposalApproved {
		t.Fatalf("after recompute: %s", state)
	}
	// The theme comes up again in a new meeting: it stays approved.
	seedRoomMeeting(t, s, "m9.opus", "room-a", 5, 9, v, uvec(0, 1, 0, 0), "garage parking permits")
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if state := proposalState(t, s, id); state != proposalApproved {
		t.Fatalf("after the theme came back: %s", state)
	}
}

func TestRecomputeWaitsForMembersOfAnotherModelAndKeepsADismissal(t *testing.T) {
	s, v, id := proposalFixture(t, 4, "garage parking permits")
	ctx := context.Background()
	mustExec(t, s.store.db, `UPDATE topic_proposal SET state='dismissed' WHERE id=?`, id)
	// One member was embedded again under another model; another is retired.
	old := v
	old.ModelRevision = "embeddinggemma-2-text-int8@rev0"
	seedRoomMeeting(t, s, "m1.opus", "room-a", 2, 2, old, uvec(0, 1, 0, 0), "garage parking permits")
	retireTopicTestMeeting(t, s, "m3.opus")
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m3.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	if err := s.recomputeProposals(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	if state := proposalState(t, s, id); state != proposalRecompute {
		t.Fatalf("it must wait, hidden, for the member's new vectors: %s", state)
	}
	seedRoomMeeting(t, s, "m1.opus", "room-a", 2, 2, v, uvec(0, 1, 0, 0), "garage parking permits")
	// As the worker does after an embed: the proposal is tried again at once.
	s.markRoomDirty(ctx, "m1.opus")
	if err := s.recomputeProposals(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	if state := proposalState(t, s, id); state != proposalDismissed {
		t.Fatalf("the dismissal is kept: %s", state)
	}
}

// A proposal that has to wait in recompute (search lost a member's text) is
// not rebuilt on every pass of the worker: it is tried again ten minutes
// later, or as soon as a meeting of its room is embedded.
func TestAProposalWaitingInRecomputeIsTriedAgainLaterOrWhenItsRoomChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		then func(t *testing.T, s *topicsService, now *time.Time)
	}{
		{"ten minutes later", func(t *testing.T, s *topicsService, now *time.Time) { *now = now.Add(proposalRecomputeEvery) }},
		{"a meeting of the room is embedded", func(t *testing.T, s *topicsService, now *time.Time) { s.markRoomDirty(context.Background(), "m0.opus") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, v, id := proposalFixture(t, 4, "garage parking permits")
			ctx := context.Background()
			// Ahead of the dirty mark the retirement leaves.
			now := time.Now().Add(time.Hour)
			s.store.now = func() time.Time { return now }
			retireTopicTestMeeting(t, s, "m3.opus")
			if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m3.opus", meetingRetireReasonExpired) }); err != nil {
				t.Fatal(err)
			}
			if err := s.rt.searchStore.ForgetMeeting(ctx, "m0.opus"); err != nil {
				t.Fatal(err)
			}
			inputs, _, _ := s.store.scoringInputs(ctx, v)
			recompute := func() string {
				t.Helper()
				if err := s.recomputeProposals(ctx, inputs); err != nil {
					t.Fatal(err)
				}
				return proposalState(t, s, id)
			}
			if state := recompute(); state != proposalRecompute {
				t.Fatalf("with no text for a member it must wait: %s", state)
			}
			// Search holds the text again, but nothing tells the worker.
			seedRoomMeeting(t, s, "m0.opus", "room-a", 1, 1, v, uvec(0, 1, 0, 0), "garage parking permits")
			now = now.Add(30 * time.Second)
			if state := recompute(); state != proposalRecompute {
				t.Fatalf("it was rebuilt again on the next pass, 30 s later: %s", state)
			}
			tc.then(t, s, &now)
			if state := recompute(); state != proposalOpen {
				t.Fatalf("it must be tried again now: %s", state)
			}
		})
	}
}

// A proposal whose recompute fails (a member's vectors cannot be read) is
// logged and tried again later, as one that waits is: it neither stops the
// other rooms from being clustered nor fails every pass.
func TestARecomputeThatFailsDoesNotHoldBackTheRoomPass(t *testing.T) {
	s, v, id := proposalFixture(t, 4, "garage parking permits")
	ctx := context.Background()
	now := time.Now().Add(time.Hour)
	s.store.now = func() time.Time { return now }
	var logged bytes.Buffer
	s.logger = log.New(&logged, "", 0)
	retireTopicTestMeeting(t, s, "m3.opus")
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m3.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.vectors.db.Exec(`UPDATE passage SET vector=x'00' WHERE opus_name='m0.opus' AND ordinal=0`); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		seedRoomMeeting(t, s, fmt.Sprintf("b%d.opus", i), "room-b", i+1, int64(30+i), v, uvec(0, 1, 0, 0), "canteen menu vegetarian options")
	}
	s.markRoomDirty(ctx, "b0.opus")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatalf("a pass with one unreadable recompute member: %v", err)
	}
	var roomB int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE room_id='room-b' AND state='open'`), &roomB)
	if roomB == 0 || proposalState(t, s, id) != proposalRecompute {
		t.Fatalf("room-b has %d open proposals, the failing one is %s; log: %s", roomB, proposalState(t, s, id), logged.String())
	}
	failures := func() int { return strings.Count(logged.String(), "recompute "+id) }
	if failures() != 1 {
		t.Fatalf("log: %s", logged.String())
	}
	now = now.Add(30 * time.Second)
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if failures() != 1 {
		t.Fatalf("tried again 30 s later: %s", logged.String())
	}
}

// Retirements can leave a proposal whose text gives no name (a word needs
// two meetings). It does not wait in recompute for a name that cannot come.
func TestRecomputeFinishesAProposalThatCannotBeNamed(t *testing.T) {
	s, _, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	for _, name := range []string{"m2.opus", "m1.opus"} {
		retireTopicTestMeeting(t, s, name)
		if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, name, meetingRetireReasonExpired) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var name *string
	var meetings int
	mustScan(t, s.store.db.QueryRow(`SELECT draft_name,meeting_count FROM topic_proposal WHERE id=?`, id), &name, &meetings)
	if state := proposalState(t, s, id); state != proposalStale || name != nil || meetings != 1 {
		t.Fatalf("state %s, name %v, %d meetings: want stale, unnamed, on the one meeting left", state, name, meetings)
	}
}

func TestMeetingSetsReadAMeetingOnce(t *testing.T) {
	s, _, _ := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	sets := &meetingSets{vectors: s.vectors}
	first, ok, err := sets.get(ctx, "m0.opus")
	if err != nil || !ok || len(first.Passages) == 0 {
		t.Fatalf("first read: %d passages, %v, %v", len(first.Passages), ok, err)
	}
	if err := s.vectors.replaceMeeting(ctx, "m0.opus", topicPassageSet{EmbedKey: "k2", ModelRevision: "other"}); err != nil {
		t.Fatal(err)
	}
	again, ok, err := sets.get(ctx, "m0.opus")
	if err != nil || !ok || again.ModelRevision != first.ModelRevision || len(again.Passages) != len(first.Passages) {
		t.Fatalf("the meeting was read again: %+v, %v, %v", again.ModelRevision, ok, err)
	}
	if _, ok, err := sets.get(ctx, "none.opus"); ok || err != nil {
		t.Fatalf("a meeting with no passages: %v, %v", ok, err)
	}
}

// busyRoom is n passages of 60 meetings on 28 days, of random meaning, with
// a theme of 12 passages on 6 meetings and days among them.
func busyRoom(n int) []proposalCandidate {
	r := rand.New(rand.NewPCG(3, 4))
	random := func() []float32 {
		v := make([]float32, 768)
		for d := range v {
			v[d] = float32(r.NormFloat64())
		}
		return normalizedSum([][]float32{v})
	}
	theme := random()
	var candidates []proposalCandidate
	for i := range n {
		candidates = append(candidates, candidateAt(fmt.Sprintf("m%d.opus", i%60), 1+i%28, int64(i)*1000, random()))
	}
	for i := range 12 {
		near := random()
		v := make([]float32, 768)
		for d := range v {
			v[d] = theme[d] + 0.3*near[d]
		}
		candidates = append(candidates, candidateAt(fmt.Sprintf("theme%d.opus", i%6), 1+i%6, int64(i)*1000, normalizedSum([][]float32{v})))
	}
	return candidates
}

// A room of unrelated passages gives no group; the one theme in it is found.
// How long a busy room takes is BenchmarkClusteringABusyRoom's to measure.
func TestClusteringABusyRoomFindsItsOneTheme(t *testing.T) {
	groups, err := clusterProposals(context.Background(), busyRoom(300))
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || len(groups[0].Members) != 12 || len(groups[0].meetings()) != 6 {
		var sizes []int
		for _, g := range groups {
			sizes = append(sizes, len(g.Members))
		}
		t.Fatalf("groups of %v passages: want one theme of 12", sizes)
	}
}

// go test ./internal/operator -run '^$' -bench ClusteringABusyRoom
func BenchmarkClusteringABusyRoom(b *testing.B) {
	candidates := busyRoom(3000)
	for b.Loop() {
		if _, err := clusterProposals(context.Background(), candidates); err != nil {
			b.Fatal(err)
		}
	}
}

func TestASplitDismissedThemeStaysDismissedAndTheCapCountsOpenOnly(t *testing.T) {
	s, v, dismissedID := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	mustExec(t, s.store.db, `UPDATE topic_proposal SET state='dismissed' WHERE id=?`, dismissedID)
	// A second theme in the same room, and room for one open proposal only.
	for i := range 3 {
		seedRoomMeeting(t, s, fmt.Sprintf("n%d.opus", i), "room-a", 10+i, int64(20+i), v, uvec(0, 0.3, 0.95, 0), "canteen menu vegetarian options")
	}
	s.proposalMaxOpen = 1
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var open []string
	rows, _ := s.store.db.Query(`SELECT COALESCE(draft_name,'') FROM topic_proposal WHERE state='open'`)
	for rows.Next() {
		var name string
		rows.Scan(&name)
		open = append(open, name)
	}
	rows.Close()
	if proposalState(t, s, dismissedID) != proposalDismissed || len(open) != 1 || !strings.Contains(open[0], "canteen") && !strings.Contains(open[0], "menu") && !strings.Contains(open[0], "vegetarian") {
		t.Fatalf("dismissed %s, open %v: the dismissed theme took the only open slot", proposalState(t, s, dismissedID), open)
	}
	// The dismissed theme splits: one half matches its row, the other is a
	// new group made of dismissed passages, and must not be proposed.
	mustExec(t, s.store.db, `DELETE FROM topic_proposal_member WHERE proposal_id=? AND opus_name='m2.opus'`, dismissedID)
	mustExec(t, s.store.db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp_other','room-a','dismissed',?,?,?,?,'x','[]','{}',3,3,3,1,1)`, encodeTopicVector(uvec(0, 1, 0, 0)), v.ModelRevision, v.RecipeVersion, v.ChunkerVersion)
	mustExec(t, s.store.db, `INSERT INTO topic_proposal_member SELECT 'tp_other',opus_name,start_ms,end_ms,sim FROM topic_proposal_member WHERE proposal_id=?`, dismissedID)
	s.proposalMaxOpen = 5
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var garage int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE state='open' AND (draft_name LIKE '%garage%' OR draft_name LIKE '%parking%' OR draft_name LIKE '%permits%')`), &garage)
	if garage != 0 {
		t.Fatal("part of a dismissed theme came back open")
	}
}

// A decided theme that splits in two stays decided: one half continues the
// proposal, and the other is remembered as part of it on every later pass.
func TestADecidedThemeThatSplitsStaysDecidedOnLaterPasses(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		// moved: decided under an older model, whose passages started earlier.
		moved bool
	}{
		{"dismissed", proposalDismissed, false},
		{"linked", proposalLinked, false},
		{"approved", proposalApproved, false},
		{"dismissed under an older model", proposalDismissed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, v, id := proposalFixture(t, 6, "garage parking permits")
			ctx := context.Background()
			mustExec(t, s.store.db, `UPDATE topic_proposal SET state=? WHERE id=?`, tc.state, id)
			if tc.moved {
				mustExec(t, s.store.db, `UPDATE topic_proposal SET model_revision='old@0' WHERE id=?`, id)
				mustExec(t, s.store.db, `UPDATE topic_proposal_member SET start_ms=start_ms-2000,end_ms=end_ms-2000 WHERE proposal_id=?`, id)
			}
			// Half of the meetings drift away: the theme is two groups now.
			for i := 3; i < 6; i++ {
				seedRoomMeeting(t, s, fmt.Sprintf("m%d.opus", i), "room-a", i+1, int64(i+1), v, uvec(0, 1, 0, 0.8), "garage parking permits")
			}
			for pass := 1; pass <= 3; pass++ {
				s.store.setMeta(ctx, topicMetaNightly, "0")
				if err := s.proposalPass(ctx); err != nil {
					t.Fatal(err)
				}
				var open, members, meetings int
				mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE state='open' AND flags_json NOT LIKE '%"edges":true%'`), &open)
				mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*),COUNT(DISTINCT opus_name) FROM topic_proposal_member WHERE proposal_id=?`, id), &members, &meetings)
				if state := proposalState(t, s, id); open != 0 || state != tc.state || members != 12 || meetings != 6 {
					t.Fatalf("pass %d after the split: %d open themes; the proposal is %s with %d passages of %d meetings", pass, open, state, members, meetings)
				}
			}
		})
	}
}

// The nightly pass deletes proposals stale for longer than the window, with
// their members, and keeps those that turned stale recently.
func TestTheNightlyPassDeletesLongStaleProposals(t *testing.T) {
	s, v, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	now := s.store.now()
	for _, row := range []struct {
		id string
		at time.Time
	}{{"tp_old", now.Add(-proposalWindow - time.Hour)}, {"tp_recent", now.Add(-time.Hour)}} {
		if _, err := s.store.db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,'room-a','stale',?,?,?,?,'canteen','[]','{}',3,3,3,1,?)`, row.id, encodeTopicVector(uvec(0, 0, 1, 0)), v.ModelRevision, v.RecipeVersion, v.ChunkerVersion, row.at.Unix()); err != nil {
			t.Fatal(err)
		}
		mustExec(t, s.store.db, `INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,'gone.opus',0,500,1)`, row.id)
	}
	s.store.setMeta(ctx, topicMetaNightly, "0")
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	var old, oldMembers int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal WHERE id='tp_old'`), &old)
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_proposal_member WHERE proposal_id='tp_old'`), &oldMembers)
	if old != 0 || oldMembers != 0 || proposalState(t, s, "tp_recent") != proposalStale || proposalState(t, s, id) != proposalOpen {
		t.Fatalf("after the nightly pass: tp_old %d rows, %d members; tp_recent %q; the room's proposal %q", old, oldMembers, proposalState(t, s, "tp_recent"), proposalState(t, s, id))
	}
}

// A room whose vectors cannot be read does not hold back the nightly marker:
// the other rooms are not clustered again on every pass, and the failing
// room waits six hours for its next try.
func TestARoomThatFailsIsTriedAgainLaterAndTheNightlyPassCompletes(t *testing.T) {
	s, v, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	now := time.Now()
	s.store.now = func() time.Time { return now }
	for i := range 3 {
		seedRoomMeeting(t, s, fmt.Sprintf("b%d.opus", i), "room-b", i+1, int64(30+i), v, uvec(0, 1, 0, 0), "canteen menu vegetarian options")
	}
	if _, err := s.vectors.db.Exec(`UPDATE passage SET vector=x'00' WHERE opus_name='b0.opus' AND ordinal=0`); err != nil {
		t.Fatal(err)
	}
	s.store.setMeta(ctx, topicMetaNightly, "0")
	due := func() ([]string, bool) {
		t.Helper()
		rooms, nightly, err := s.roomsDue(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rooms, nightly
	}
	clusteredAt := func() (at int64) {
		mustScan(t, s.store.db.QueryRow(`SELECT updated_at FROM topic_proposal WHERE id=?`, id), &at)
		return at
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	first := clusteredAt()
	if rooms, nightly := due(); nightly || len(rooms) != 0 {
		t.Fatalf("after a nightly pass in which room-b failed: rooms %v due, nightly due %v", rooms, nightly)
	}
	now = now.Add(time.Minute)
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if clusteredAt() != first {
		t.Fatal("room-a was clustered again a minute later")
	}
	now = now.Add(proposalRoomEvery)
	if rooms, nightly := due(); nightly || !reflect.DeepEqual(rooms, []string{"room-b"}) {
		t.Fatalf("six hours later: rooms %v due, nightly due %v; want room-b alone", rooms, nightly)
	}
	if err := s.proposalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if rooms, _ := due(); len(rooms) != 0 || clusteredAt() != first {
		t.Fatalf("room-b failed again: rooms %v due at once, room-a clustered at %d (first %d)", rooms, clusteredAt(), first)
	}
}

func TestRecomputeMapsMovedPassagesAndKeepsStale(t *testing.T) {
	s, v, id := proposalFixture(t, 4, "garage parking permits")
	ctx := context.Background()
	// m0 was transcribed again: its passages start 2 s later.
	set, _, _ := s.vectors.meeting(ctx, "m0.opus")
	for i := range set.Passages {
		set.Passages[i].StartMS += 2000
		set.Passages[i].EndMS += 2000
	}
	if err := s.vectors.replaceMeeting(ctx, "m0.opus", set); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.store.db, `UPDATE topic_proposal SET state='stale' WHERE id=?`, id)
	retireTopicTestMeeting(t, s, "m3.opus")
	if err := s.store.inTx(ctx, func(tx *sql.Tx) error { return forgetTopicMeeting(ctx, tx, "m3.opus", meetingRetireReasonExpired) }); err != nil {
		t.Fatal(err)
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	if err := s.recomputeProposals(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	var meetings int
	mustScan(t, s.store.db.QueryRow(`SELECT meeting_count FROM topic_proposal WHERE id=?`, id), &meetings)
	if state := proposalState(t, s, id); state != proposalStale || meetings != 3 {
		t.Fatalf("state %s with %d meetings: moved passages must map, and stale stays stale", state, meetings)
	}
}

func TestASkippedEmbedRefreshesTheSpeakersNames(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(ctx)
	cli.write("unchanged-speakers", `["h1","h2"]`)
	publishTopicTestMeeting(t, s, "job-a", "transcript A", 2)
	s.runOnce(ctx)
	set, _, _ := s.vectors.meeting(ctx, name)
	if strings.Join(set.SpeakerTermHashes, ",") != "h1,h2" {
		t.Fatalf("speaker terms %v", set.SpeakerTermHashes)
	}
}

func TestApproveRechecksTheDraftAndTheAdoptedTagInItsTransaction(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	for _, id := range []string{"tp_renamed", "tp_adopt"} {
		if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,'r1','open',?,'m','r1','natural-1','garage','["garage"]','{}',3,3,3,1,1)`, id, encodeTopicVector(uvec(1, 0))); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,'MEETING1.opus',0,500,1)`, id)
	}
	// A pass adds a second shared term after the request's initial check.
	topics.proposalBeforeDecide = func() {
		mustExec(t, db, `UPDATE topic_proposal SET draft_name='budget / money',hints_json='["budget","money"]' WHERE id='tp_renamed'`)
	}
	rec := reviewCall(h, http.MethodPost, "proposals/tp_renamed", "alice", `{"requestId":"r1","action":"approve","label":"Budget","definition":"Money for the year."}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "budget") {
		t.Fatalf("the renamed draft's words need confirming: %d %s", rec.Code, rec.Body)
	}
	// The visible tag "hiring" becomes a topic after the label resolved to it.
	topics.proposalBeforeDecide = func() {
		topics.store.inTx(context.Background(), func(tx *sql.Tx) error {
			return insertLibraryTopic(context.Background(), tx, "bob", 1, libraryInsert{TagID: "tag_hiring", Label: "hiring", Definition: "People joining.", Origin: "manual"})
		})
	}
	rec = reviewCall(h, http.MethodPost, "proposals/tp_adopt", "alice", `{"requestId":"r2","action":"approve","label":"hiring","definition":"People joining.","confirmTerms":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "label-taken") {
		t.Fatalf("the adopted tag became a topic meanwhile: %d %s", rec.Code, rec.Body)
	}
	if proposalState(t, topics, "tp_adopt") != proposalOpen {
		t.Fatal("the refused approve leaves the proposal open")
	}
}

// Naming a room's groups takes a while. A person who dismisses a proposal
// meanwhile keeps that decision: the pass does not reopen it.
func TestAPassKeepsADecisionMadeWhileItNamedTheGroups(t *testing.T) {
	s, v, id := proposalFixture(t, 3, "garage parking permits")
	ctx := context.Background()
	s.proposalBeforeWrite = func() {
		mustExec(t, s.store.db, `UPDATE topic_proposal SET state='dismissed' WHERE id=?`, id)
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	meetings, _ := s.roomMeetings(ctx, v)
	if err := s.clusterRoom(ctx, "room-a", meetings["room-a"], inputs, nil, s.store.unix()); err != nil {
		t.Fatal(err)
	}
	if got := proposalState(t, s, id); got != proposalDismissed {
		t.Fatalf("state %s: the pass reopened a dismissal", got)
	}
}

// memberRacingQuerier adds a member to a proposal right before its members
// are read, as a recluster committing between the two reads would.
type memberRacingQuerier struct {
	topicQuerier
	db    *sql.DB
	added bool
}

func (q *memberRacingQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if !q.added && strings.Contains(query, "FROM topic_proposal_member WHERE proposal_id=?") {
		q.added = true
		if _, err := q.db.ExecContext(ctx, `INSERT INTO topic_proposal_member(proposal_id,opus_name,start_ms,end_ms,sim) VALUES(?,'SECRET.opus',0,500,1)`, args[0]); err != nil {
			return nil, err
		}
	}
	return q.topicQuerier.QueryContext(ctx, query, args...)
}

func TestAProposalGainingAnUnreadableMemberMidReadIsNotServed(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	mustExec(t, db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','open',x'00','m','r1','natural-1','a / b','[]','{}',3,3,3,1,1)`)
	mustExec(t, db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1)`)
	q := &memberRacingQuerier{topicQuerier: db, db: db}
	found, err := visibleProposalsIn(context.Background(), q, []string{"MEETING1.opus"}, "", "")
	if err != nil || !q.added || len(found) != 0 {
		t.Fatalf("found %+v (raced %v): %v", found, q.added, err)
	}
}
