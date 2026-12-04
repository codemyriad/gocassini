package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ann "cassini-annotations"
	"cassini-operator/internal/operator/appapi"
)

// topicLibraryService is the annotation routes with topic suggestions on,
// over the fake Nextcloud of the tag tests: MEETING1 (hiring, budget) is the
// caller's, SECRET (hiring, layoffs) is not.
func topicLibraryService(t *testing.T, visible ...string) (*annotationService, http.Handler, *topicsService) {
	t.Helper()
	nc := newAnnotationsNextcloud(t, visible...)
	bin := fakeCassini(t, annTestCLIPrints(tagChangeResult(t, testTag{"tag_hiring", "hiring"})))
	s, h := tagChangeService(t, nc.url, bin, seedTagChanges(t))
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Enabled = true
	s.rt.setSettings(settings)
	topics := newTopicsService(s.rt, s.exapp, log.New(io.Discard, "", 0))
	if topics == nil {
		t.Fatal("no topics service")
	}
	t.Cleanup(func() { topics.vectors.Close() })
	s.rt.topics = topics
	unlockTopicsPreview(t, topics)
	return s, h, topics
}

func topicCall(h http.Handler, method, path, caller, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "/annotations/topics"+path, reader)
	req = req.WithContext(appapi.WithUserID(req.Context(), caller))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeTopic(t *testing.T, rec *httptest.ResponseRecorder) topicView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Topic topicView `json:"topic"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Topic
}

func createTopicBody(id, label, definition string) string {
	return fmt.Sprintf(`{"requestId":%q,"label":%q,"definition":%q}`, id, label, definition)
}

func TestTopicCreateAdoptsOnlyVisibleTagsAndReplays(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Hiring", "Recruiting new people.")))
	if hiring.TagID != "tag_hiring" || hiring.Revision != 1 || !hiring.Preparing {
		t.Fatalf("a visible tag's label adopts its id: %+v", hiring)
	}
	// layoffs exists only on a meeting alice cannot read: a new id.
	layoffs := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "layoffs", "Letting people go.")))
	if layoffs.TagID == "tag_layoffs" || !strings.HasPrefix(layoffs.TagID, "tag_") {
		t.Fatalf("an id only hidden meetings carry is never adopted: %+v", layoffs)
	}
	again := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Hiring", "Recruiting new people.")))
	if again.TagID != hiring.TagID {
		t.Fatal("a retried create replays its first answer")
	}
	if rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Other", "Something else.")); rec.Code != http.StatusConflict {
		t.Fatalf("a reused requestId with another body: %d", rec.Code)
	}
	if rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r3", "hiring ", "Again.")); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "label-taken") {
		t.Fatalf("labels are unique among active topics: %d %s", rec.Code, rec.Body)
	}
	if ids, _ := topics.store.rescoreQueue(context.Background()); len(ids) != 2 {
		t.Fatalf("each create queues a rescore: %v", ids)
	}
}

func TestTopicRetiredLabelOffersRestoreOrASeparateTopic(t *testing.T) {
	_, h, _ := topicLibraryService(t, "MEETING1.opus")
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "hiring", "Recruiting.")))
	retired := decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r2","expectRevision":1,"status":"retired"}`))
	if retired.Status != topicStatusRetired || retired.Revision != 2 {
		t.Fatalf("retire: %+v", retired)
	}
	rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r3", "hiring", "Recruiting."))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"topic-retired"`) || !strings.Contains(rec.Body.String(), hiring.TagID) {
		t.Fatalf("a retired topic's label: %d %s", rec.Code, rec.Body)
	}
	separate := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", `{"requestId":"r4","label":"hiring","definition":"Recruiting.","separate":true}`))
	if separate.TagID == hiring.TagID {
		t.Fatal("a separate topic mints a new id")
	}
	// Restoring the old one now collides with the new active label.
	if rec := topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r5","expectRevision":2,"status":"active"}`); rec.Code != http.StatusConflict {
		t.Fatalf("restore over a taken label: %d %s", rec.Code, rec.Body)
	}
}

// A retired topic nobody confirmed is on none of the caller's files. Its name
// still offers the restore: a silent second topic would forget its rejections.
func TestARetiredTopicsNameOffersRestoreThoughNoFileCarriesItsTag(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	roadmap := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Roadmap", "What we plan to build.")))
	if roadmap.TagID == "tag_hiring" || roadmap.TagID == "tag_budget" {
		t.Fatalf("roadmap is on no file, so its id is new: %+v", roadmap)
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+roadmap.TagID, "alice", `{"requestId":"r2","expectRevision":1,"status":"retired"}`))
	rec := topicCall(h, http.MethodPost, "/library", "bob", createTopicBody("r3", "roadmap", "Plans."))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"topic-retired"`) || !strings.Contains(rec.Body.String(), roadmap.TagID) {
		t.Fatalf("a retired topic's name: %d %s", rec.Code, rec.Body)
	}
	// Approving a proposal under that name gets the same answer.
	mustExec(t, db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','open',x'00','m','r1','natural-1','plans / quarter','["plans"]','{}',3,3,3,1,1)`)
	mustExec(t, db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1)`)
	rec = reviewCall(h, http.MethodPost, "proposals/tp1", "alice", `{"requestId":"a1","action":"approve","label":"Roadmap","definition":"What is built next."}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"topic-retired"`) || !strings.Contains(rec.Body.String(), roadmap.TagID) {
		t.Fatalf("approving a proposal under a retired topic's name: %d %s", rec.Code, rec.Body)
	}
	var named int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_library WHERE label_folded='roadmap'`), &named)
	if named != 1 {
		t.Fatalf("%d topics are named roadmap", named)
	}
	separate := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "bob", `{"requestId":"r4","label":"roadmap","definition":"Plans.","separate":true}`))
	if separate.TagID == roadmap.TagID || separate.Status != topicStatusActive {
		t.Fatalf("a separate topic: %+v", separate)
	}
}

func TestTopicEditsNeedTheRevisionAndAreLimited(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Money.")))
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r2","expectRevision":7,"definition":"More money."}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "revision-conflict") {
		t.Fatalf("a stale revision: %d %s", rec.Code, rec.Body)
	}
	edited := decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r3","expectRevision":1,"definition":"Budgets and spending."}`))
	if edited.Revision != 2 || edited.Definition != "Budgets and spending." {
		t.Fatalf("edit: %+v", edited)
	}
	// Twenty-eight more creates or definition edits fill alice's hour.
	for i := range 28 {
		if _, err := topics.store.db.Exec(`INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('x',?,'alice',?,'{"kind":"definition"}')`, i, topics.store.unix()); err != nil {
			t.Fatal(err)
		}
	}
	rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r4","expectRevision":2,"definition":"Thirty-first."}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the 31st definition edit in an hour: %d %s", rec.Code, rec.Body)
	}
	// A colour change is not a definition edit.
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r5","expectRevision":2,"color":"teal"}`); rec.Code != http.StatusOK {
		t.Fatalf("a restyle: %d %s", rec.Code, rec.Body)
	}
	for i := range maxActiveTopics {
		mustExec(t, topics.store.db, `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES(?,?,?,'d','s','active','manual',1,'bob',1,'bob',1)`,
			fmt.Sprintf("tag_cap%d", i), fmt.Sprintf("cap %d", i), fmt.Sprintf("cap %d", i))
	}
	if rec := topicCall(h, http.MethodPost, "/library", "bob", createTopicBody("r6", "one too many", "No room.")); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "library-full") {
		t.Fatalf("the 201st active topic: %d %s", rec.Code, rec.Body)
	}
}

func TestTopicLibraryNeedsAVisibleMeetingAndServesNoUserIDs(t *testing.T) {
	_, empty, topics := topicLibraryService(t)
	ctx := context.Background()
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error {
		return insertLibraryTopic(ctx, tx, "alice", 1, libraryInsert{TagID: "tag_budget", Label: "Budget", Definition: "Spending.", Origin: "manual"})
	}); err != nil {
		t.Fatal(err)
	}
	if rec := topicCall(empty, http.MethodGet, "", "carol", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a caller who can read no meeting: %d", rec.Code)
	}
	if rec := topicCall(empty, http.MethodPost, "/library", "carol", createTopicBody("r1", "Hiring", "Recruitment.")); rec.Code != http.StatusNotFound {
		t.Fatalf("creating a topic without a readable meeting: %d", rec.Code)
	}
	if rec := topicCall(empty, http.MethodPost, "/library/tag_budget", "carol", `{"requestId":"r2","expectRevision":1,"definition":"Annual spending."}`); rec.Code != http.StatusNotFound {
		t.Fatalf("editing a topic without a readable meeting: %d", rec.Code)
	}
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Money.")))
	rec := topicCall(h, http.MethodGet, "", "alice", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("library: %d %s", rec.Code, rec.Body)
	}
	var library struct {
		Enabled bool        `json:"enabled"`
		Library []topicView `json:"library"`
	}
	json.Unmarshal(rec.Body.Bytes(), &library)
	if !library.Enabled || len(library.Library) != 1 || library.Library[0].Usage.Meetings != 1 {
		t.Fatalf("budget is on alice's one meeting: %+v", library)
	}
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Enabled = false
	s.rt.setSettings(settings)
	if rec := topicCall(h, http.MethodGet, "", "alice", ""); rec.Code != http.StatusOK || rec.Body.String() != "{\"enabled\":false}\n" {
		t.Fatalf("off: %s", rec.Body)
	}
	if rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "x", "y")); rec.Code != http.StatusConflict {
		t.Fatalf("a write while off: %d", rec.Code)
	}
}

func TestTopicHistoryAndRedaction(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Words pasted from a meeting.")))
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "bob", `{"requestId":"r2","expectRevision":1,"definition":"Budgets and spending."}`))
	history := func(caller string) []topicRevisionView {
		rec := topicCall(h, http.MethodGet, "/library/"+topic.TagID+"/history", caller, "")
		var out struct {
			Revisions []topicRevisionView `json:"revisions"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("history: %d %s", rec.Code, rec.Body)
		}
		return out.Revisions
	}
	s.isAdminFn = func(context.Context, string) bool { return false }
	if h := history("carol"); len(h) != 2 || h[0].CanRedact || h[1].CanRedact {
		t.Fatalf("carol wrote neither: %+v", h)
	}
	if h := history("alice"); !h[0].CanRedact || h[1].CanRedact {
		t.Fatalf("alice may redact her old revision, never the current one: %+v", h)
	}
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID+"/history/1", "carol", `{"requestId":"x1","action":"redact"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("carol redacting: %d", rec.Code)
	}
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID+"/history/2", "bob", `{"requestId":"x2","action":"redact"}`); rec.Code != http.StatusConflict {
		t.Fatalf("the current revision: %d", rec.Code)
	}
	s.isAdminFn = func(_ context.Context, caller string) bool { return caller == "carol" }
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID+"/history/1", "carol", `{"requestId":"x3","action":"redact"}`); rec.Code != http.StatusOK {
		t.Fatalf("an admin redacting: %d %s", rec.Code, rec.Body)
	}
	got := history("alice")
	body, _ := json.Marshal(got)
	if !got[0].Redacted || got[0].Label != nil || got[0].Definition != nil || strings.Contains(string(body), "pasted") {
		t.Fatalf("a redacted revision serves no text: %s", body)
	}
}

func TestTypedLibraryLabelKeepsTheLibraryID(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Quarterly review", "Quarter results.")))
	doc, _, err := s.resolveVocabulary(context.Background(), []json.RawMessage{json.RawMessage(`{"op":"mark","tag":{"label":"quarterly review"},"target":{"kind":"meeting"}}`)}, []string{"MEETING1.opus"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), topic.TagID) {
		t.Fatalf("a typed library label must use the library id: %s", doc)
	}
	// An explicit library id is honoured though no visible file carries it.
	doc, _, err = s.resolveVocabulary(context.Background(), []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"op":"mark","tag":{"id":%q,"label":"Quarterly review"},"target":{"kind":"meeting"}}`, topic.TagID))}, []string{"MEETING1.opus"})
	if err != nil || !strings.Contains(string(doc), topic.TagID) {
		t.Fatalf("explicit id: %s %v", doc, err)
	}
}

func TestTagManagerChangesFollowTheLibrary(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "hiring", "Recruiting.")))
	rec := tagCall(h, http.MethodPost, "/tag_hiring", "alice", `{"label":"Recruiting"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	waitTagJob(t, s, "alice")
	row, _, _ := topicByID(ctx, topics.store.db, hiring.TagID)
	if row.Label != "Recruiting" || row.Revision != 2 {
		t.Fatalf("the library follows a rename: %+v", row)
	}
	// Merging budget (a topic) into hiring.
	budget := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "budget", "Money.")))
	mustExec(t, topics.store.db, `INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at) VALUES('MEETING1.opus',?,'rejected','review','alice',1)`, budget.TagID)
	mustExec(t, topics.store.db, `INSERT INTO topic_suggestion(opus_name,tag_id,state,rule,support_words,definition_sha,scorer_key,created_at,updated_at) VALUES('OTHER.opus',?,'pending','short-strong',40,'d','s',1,1)`, budget.TagID)
	if err := topics.libraryFollowMerge(ctx, budget.TagID, hiring.TagID, "Recruiting", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	from, _, _ := topicByID(ctx, topics.store.db, budget.TagID)
	if from.Status != topicStatusRetired || from.MergedInto == nil || *from.MergedInto != hiring.TagID {
		t.Fatalf("merged topic: %+v", from)
	}
	var state, verdict, source string
	mustScan(t, topics.store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE tag_id=?`, budget.TagID), &state)
	mustScan(t, topics.store.db.QueryRow(`SELECT verdict,source FROM topic_verdict WHERE tag_id=? AND opus_name='MEETING1.opus'`, hiring.TagID), &verdict, &source)
	if state != "withdrawn" || verdict != "rejected" || source != "merge" {
		t.Fatalf("pending withdrawn (%s), rejection copied (%s) and marked as copied (%s)", state, verdict, source)
	}
	// Merging into an undescribed tag gives it the definition.
	other := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r3", "travel", "Trips.")))
	if err := topics.libraryFollowMerge(ctx, other.TagID, "tag_plain", "plain", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	plain, exists, _ := topicByID(ctx, topics.store.db, "tag_plain")
	if !exists || plain.Definition != "Trips." || plain.Status != topicStatusActive {
		t.Fatalf("into takes the definition: %+v %v", plain, exists)
	}
}

func TestTopicRescoreWritesOneTopicAndDropsStaleVectors(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(ctx)
	// A topic whose definition points the same way as every passage.
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, topicTextSHA("Exes.")); err != nil {
		t.Fatal(err)
	}
	versions := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	if err := s.store.putTextVector(ctx, topicTextDefinition, topicTextSHA("Exes."), versions, []float32{1, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	s.queueRescore(ctx, "tag_x")
	// First with a stale key: the worker holds newer passages, so nothing.
	mustExec(t, s.store.db, `UPDATE topic_meeting SET embed_key='newer' WHERE opus_name=?`, name)
	if err := s.rescorePending(ctx, versions); err != nil {
		t.Fatal(err)
	}
	var n int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion`), &n)
	if n != 0 {
		t.Fatal("a rescore over stale vectors must not write")
	}
	set, _, _ := s.vectors.meeting(ctx, name)
	mustExec(t, s.store.db, `UPDATE topic_meeting SET embed_key=? WHERE opus_name=?`, set.EmbedKey, name)
	s.queueRescore(ctx, "tag_x")
	if err := s.rescorePending(ctx, versions); err != nil {
		t.Fatal(err)
	}
	var state string
	var words int
	if err := s.store.db.QueryRow(`SELECT state,support_words FROM topic_suggestion WHERE opus_name=? AND tag_id='tag_x'`, name).Scan(&state, &words); err != nil || state != "pending" || words != 120 {
		t.Fatalf("rescored: %s %d %v", state, words, err)
	}
	if ids, _ := s.store.rescoreQueue(ctx); len(ids) != 0 {
		t.Fatalf("the queue empties: %v", ids)
	}
	var _ sql.NullString
}

func TestTopicRestoreCountsTowardTheHourlyLimit(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Money.")))
	// With the create and the retirement below, alice's hour is full.
	for i := range maxTopicEditsPerHour - 2 {
		mustExec(t, topics.store.db, `INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('x',?,'alice',?,'{"kind":"restore"}')`, i, topics.store.unix())
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r2","expectRevision":1,"status":"retired"}`))
	rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r3","expectRevision":2,"status":"active"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a restore rescores the archive and is limited: %d %s", rec.Code, rec.Body)
	}
	// Redacting old events does not give the hour back.
	mustExec(t, topics.store.db, `UPDATE topic_library_event SET change_json='{"kind":"redacted"}',redacted_at=1 WHERE actor='alice' AND tag_id='x'`)
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r4","expectRevision":2,"status":"active"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after redaction: %d", rec.Code)
	}
}

// Retiring withdraws a topic's suggestions for everyone, and a restore is
// limited: so is the retirement. A new name or colour is cheaper and has a
// wider limit of its own.
func TestTopicRetirementsAndRenamesAreLimited(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	first := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "travel", "Trips.")))
	second := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "visits", "Site visits.")))
	// Twenty-seven more, and the retirement is alice's thirtieth.
	for i := range maxTopicEditsPerHour - 3 {
		if _, err := db.Exec(`INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('x',?,'alice',?,'{"kind":"retire"}')`, i, topics.store.unix()); err != nil {
			t.Fatal(err)
		}
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+first.TagID, "alice", `{"requestId":"r3","expectRevision":1,"status":"retired"}`))
	rec := topicCall(h, http.MethodPost, "/library/"+second.TagID, "alice", `{"requestId":"r4","expectRevision":1,"status":"retired"}`)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate-limited") {
		t.Fatalf("the 31st retirement in an hour: %d %s", rec.Code, rec.Body)
	}
	if row, _, _ := topicByID(context.Background(), db, second.TagID); row.Status != topicStatusActive {
		t.Fatalf("a refused retirement retired the topic: %+v", row)
	}
	// Another person's hour is their own.
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+second.TagID, "bob", `{"requestId":"b1","expectRevision":1,"status":"retired"}`))

	// A rename is not one of the thirty, but every write is one of the
	// hundred and twenty.
	third := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "carol", createTopicBody("c1", "audits", "Checks.")))
	renamed := decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+third.TagID, "alice", `{"requestId":"r5","expectRevision":1,"label":"Audit"}`))
	var events int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_library_event WHERE actor='alice' AND at>?`, topics.store.unix()-3600), &events)
	for i := events; i < maxTopicChangesPerHour; i++ {
		if _, err := db.Exec(`INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('y',?,'alice',?,'{"kind":"edit"}')`, i, topics.store.unix()); err != nil {
			t.Fatal(err)
		}
	}
	rec = topicCall(h, http.MethodPost, "/library/"+third.TagID, "alice", fmt.Sprintf(`{"requestId":"r6","expectRevision":%d,"label":"Audits again"}`, renamed.Revision))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the 121st library write in an hour: %d %s", rec.Code, rec.Body)
	}
	if row, _, _ := topicByID(context.Background(), db, third.TagID); row.Label != "Audit" || row.Revision != renamed.Revision {
		t.Fatalf("a refused rename changed the topic: %+v", row)
	}
	// The Tag manager renames a library topic under the same limit.
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "carol", createTopicBody("c2", "hiring", "Recruiting.")))
	rec = tagCall(h, http.MethodPost, "/tag_hiring", "alice", `{"label":"Recruiting"}`)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate-limited") {
		t.Fatalf("the 121st library write in an hour, from the Tag manager: %d %s", rec.Code, rec.Body)
	}
	if row, _, _ := topicByID(context.Background(), db, hiring.TagID); row.Label != "hiring" || row.Revision != 1 {
		t.Fatalf("a refused Tag manager rename changed the topic: %+v", row)
	}
	// The refusal comes from the transaction that would save the job: no
	// job is saved, and none is shown as alice's.
	var saved int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM annotation_tag_job WHERE caller='alice'`), &saved)
	if job := s.jobs.snapshot("alice"); job != nil || saved != 0 {
		t.Fatalf("a refused Tag manager rename left a job: %+v, %d saved", job, saved)
	}
}

// A topic's history is served a page at a time, newest first.
func TestTopicHistoryIsPaged(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	s.isAdminFn = func(context.Context, string) bool { return false }
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Money.")))
	last := topicHistoryPage + 20
	for revision := 2; revision <= last; revision++ {
		if _, err := topics.store.db.Exec(`INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES(?,?,'bob',1,'{"kind":"edit","label":"budget"}')`, topic.TagID, revision); err != nil {
			t.Fatal(err)
		}
	}
	page := func(query string) (revisions []topicRevisionView, earlier int) {
		t.Helper()
		rec := topicCall(h, http.MethodGet, "/library/"+topic.TagID+"/history"+query, "alice", "")
		var out struct {
			Revisions []topicRevisionView `json:"revisions"`
			Earlier   int                 `json:"earlier"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("history%s: %d %s", query, rec.Code, rec.Body)
		}
		return out.Revisions, out.Earlier
	}
	newest, earlier := page("")
	if len(newest) != topicHistoryPage || newest[len(newest)-1].Revision != last || earlier != newest[0].Revision || earlier != 21 {
		t.Fatalf("the first page: %d revisions from %d to %d, earlier %d", len(newest), newest[0].Revision, newest[len(newest)-1].Revision, earlier)
	}
	oldest, earlier := page(fmt.Sprintf("?before=%d", earlier))
	if len(oldest) != 20 || oldest[0].Revision != 1 || oldest[0].Kind != "create" || oldest[19].Revision != 20 || earlier != 0 {
		t.Fatalf("the second page: %d revisions from %d, earlier %d", len(oldest), oldest[0].Revision, earlier)
	}
}

// A rename whose job cannot start is answered as failed and leaves the files
// alone. The library must then keep the old name too, or everyone's topic
// list and later confirms would use a name the files do not have; and the
// attempt counts in no one's hourly limit, neither the caller's nor that of
// the person who last edited the topic.
func TestATagRenameThatCannotStartLeavesTheLibraryAsItWas(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "carol", createTopicBody("r1", "hiring", "Recruiting.")))
	before, _, _ := topicByID(ctx, db, hiring.TagID)
	changes := func(actor string) int {
		t.Helper()
		var n int
		mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_library_event WHERE actor=? AND at>?`, actor, topics.store.unix()-topicLimitWindow), &n)
		return n
	}
	carolBefore, aliceBefore := changes("carol"), changes("alice")
	// The job cannot be saved.
	if _, err := db.Exec(`ALTER TABLE annotation_tag_job RENAME TO annotation_tag_job_away`); err != nil {
		t.Fatal(err)
	}
	rec := tagCall(h, http.MethodPost, "/tag_hiring", "alice", `{"label":"Recruiting"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a rename whose job cannot be saved: %d %s", rec.Code, rec.Body)
	}
	after, _, _ := topicByID(ctx, db, hiring.TagID)
	var events int
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_library_event WHERE tag_id=?`, hiring.TagID), &events)
	if after != before || events != 1 {
		t.Errorf("the library kept the failed rename: %+v (was %+v), %d events", after, before, events)
	}
	if carol, alice := changes("carol"), changes("alice"); carol != carolBefore || alice != aliceBefore {
		t.Errorf("the failed rename changed the hourly counts: carol %d to %d, alice %d to %d", carolBefore, carol, aliceBefore, alice)
	}
	if job := s.jobs.snapshot("alice"); job != nil {
		t.Errorf("a job that was never saved is alice's last one: %+v", job)
	}
	if t.Failed() {
		t.FailNow()
	}

	// From the topic editor the topic is saved, and the answer says the
	// caller's recordings were not rewritten.
	rec = topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r2","expectRevision":1,"label":"Recruiting"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"filesUnchanged":true`) || !strings.Contains(rec.Body.String(), `"job":null`) {
		t.Fatalf("a topic rename whose job cannot start: %d %s", rec.Code, rec.Body)
	}
	if job := s.jobs.snapshot("alice"); job != nil {
		t.Errorf("a job the topic editor could not save is alice's last one: %+v", job)
	}
	if _, err := db.Exec(`ALTER TABLE annotation_tag_job_away RENAME TO annotation_tag_job`); err != nil {
		t.Fatal(err)
	}
	// With a job, and with no file to rewrite, nothing is flagged.
	rec = topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r3","expectRevision":2,"label":"Recruitment"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "filesUnchanged") || !strings.Contains(rec.Body.String(), `"job":{`) {
		t.Fatalf("a topic rename with a job: %d %s", rec.Code, rec.Body)
	}
	waitTagJob(t, s, "alice")
}

// A library write that lands while a Tag manager rename's job is being
// saved, here run by a trigger on the save that then fails, must find the
// topic under its old name, and a failed rename must not change the topic's
// history afterwards. Taking the old name or redacting the old revision in
// that moment would otherwise leave the library and the files with different
// names, or put the redacted text back into the history.
func TestATagRenameThatCannotStartLetsNothingInBetween(t *testing.T) {
	for _, tc := range []struct {
		name    string
		between string
	}{
		{"another topic takes the old name", `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,color,icon,status,origin,revision,created_by,created_at,updated_by,updated_at)
 VALUES('tag_other','hiring','hiring','Other.','x',NULL,NULL,'active','tag',1,'bob',1,'bob',1)`},
		{"the old revision is redacted", `UPDATE topic_library_event SET change_json='{"kind":"redacted"}',redacted_by='carol',redacted_at=1 WHERE revision=1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, h, topics := topicLibraryService(t, "MEETING1.opus")
			ctx := context.Background()
			db := topics.store.db
			hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "carol", createTopicBody("r1", "hiring", "Recruiting.")))
			before, _, _ := topicByID(ctx, db, hiring.TagID)
			if _, err := db.Exec(`CREATE TRIGGER save_fails BEFORE INSERT ON annotation_tag_job BEGIN ` + tc.between + `; SELECT RAISE(FAIL, 'the job cannot be saved'); END`); err != nil {
				t.Fatal(err)
			}
			rec := tagCall(h, http.MethodPost, "/tag_hiring", "alice", `{"label":"Recruiting"}`)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("a rename whose job cannot be saved: %d %s", rec.Code, rec.Body)
			}
			after, _, _ := topicByID(ctx, db, hiring.TagID)
			if after != before {
				t.Errorf("the library and the files differ after a failed rename: %+v (was %+v)", after, before)
			}
			history := topicCall(h, http.MethodGet, "/library/"+hiring.TagID+"/history", "carol", "")
			var out struct {
				Revisions []topicRevisionView `json:"revisions"`
			}
			if history.Code != http.StatusOK || json.Unmarshal(history.Body.Bytes(), &out) != nil {
				t.Fatalf("history: %d %s", history.Code, history.Body)
			}
			if len(out.Revisions) != 1 || out.Revisions[0].Revision != 1 || out.Revisions[0].Redacted || out.Revisions[0].Label == nil || *out.Revisions[0].Label != "hiring" {
				t.Fatalf("the history after a failed rename: %s", history.Body)
			}
		})
	}
}

func TestTopicRenameRefusesAVisibleTagsLabelAndABusyCaller(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	hiring := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "hiring", "Recruiting.")))
	rec := topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r2","expectRevision":1,"label":"Budget"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"label-exists"`) || !strings.Contains(rec.Body.String(), "tag_budget") {
		t.Fatalf("budget is another tag on alice's meeting: %d %s", rec.Code, rec.Body)
	}
	s.jobs.start(&tagJob{ID: "j0", Actor: "alice", State: tagJobRunning})
	rec = topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r3","expectRevision":1,"label":"Recruiting"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "busy") {
		t.Fatalf("a rename while alice's job runs: %d %s", rec.Code, rec.Body)
	}
	s.jobs.finish(s.jobs.last["alice"], tagJobFinished)
	rec = topicCall(h, http.MethodPost, "/library/"+hiring.TagID, "alice", `{"requestId":"r4","expectRevision":1,"label":"Recruiting"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "alice") || !strings.Contains(rec.Body.String(), `"job":{`) {
		t.Fatalf("the rename starts a job that names no user: %d %s", rec.Code, rec.Body)
	}
	waitTagJob(t, s, "alice")
}

func TestTopicRedactionScrubsCopiesAndReceiptsHoldNoText(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	s.isAdminFn = func(context.Context, string) bool { return false }
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "PASTED SECRET")))
	// bob recolours (revision 2 copies the definition), then alice fixes it.
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "bob", `{"requestId":"b1","expectRevision":1,"color":"teal"}`))
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"r2","expectRevision":2,"definition":"Budgets."}`))
	if rec := topicCall(h, http.MethodPost, "/library/"+topic.TagID+"/history/1", "alice", `{"requestId":"x1","action":"redact"}`); rec.Code != http.StatusOK {
		t.Fatalf("redact: %d %s", rec.Code, rec.Body)
	}
	history := topicCall(h, http.MethodGet, "/library/"+topic.TagID+"/history", "carol", "")
	if strings.Contains(history.Body.String(), "PASTED SECRET") {
		t.Fatalf("a later revision still serves the redacted text: %s", history.Body)
	}
	replay := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "PASTED SECRET"))
	if replay.Code != http.StatusOK || strings.Contains(replay.Body.String(), "PASTED SECRET") {
		t.Fatalf("a replayed create serves the redacted text: %d %s", replay.Code, replay.Body)
	}
	var n int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_receipt WHERE response LIKE '%SECRET%'`), &n)
	if n != 0 {
		t.Fatal("receipts keep topic text")
	}
}

func TestTopicLibraryIsInertWhileOff(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Quarterly review", "Quarter results.")))
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Enabled = false
	s.rt.setSettings(settings)
	doc, _, err := s.resolveVocabulary(context.Background(), []json.RawMessage{json.RawMessage(`{"op":"mark","tag":{"label":"quarterly review"},"target":{"kind":"meeting"}}`)}, []string{"MEETING1.opus"})
	if err != nil || strings.Contains(string(doc), topic.TagID) {
		t.Fatalf("while off, a typed label does not resolve to the library: %s %v", doc, err)
	}
	for _, path := range []string{"/library/" + topic.TagID + "/history", "/library/" + topic.TagID + "/rooms"} {
		if rec := topicCall(h, http.MethodGet, path, "alice", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
			t.Fatalf("GET %s while off: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestLibraryAppearanceKeepsATagsColourWhenTheTopicHasNone(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", `{"requestId":"r1","label":"budget","definition":"Money.","fromTagId":"tag_budget"}`))
	red := "red"
	batch := ann.Batch{InitialTags: map[string]ann.AnnotationTag{"tag_budget": {ID: "tag_budget", Label: "budget", Color: &red}}}
	if err := s.libraryTagAppearance(context.Background(), &batch); err != nil {
		t.Fatal(err)
	}
	if got := batch.InitialTags["tag_budget"]; got.Color == nil || *got.Color != "red" {
		t.Fatalf("appearance %+v", got)
	}
}

func TestTopicMergeRespectsTheActiveCap(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	source := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "travel", "Trips.")))
	for i := range maxActiveTopics {
		mustExec(t, topics.store.db, `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES(?,?,?,'d','s','active','manual',1,'bob',1,'bob',1)`,
			fmt.Sprintf("tag_cap%d", i), fmt.Sprintf("cap %d", i), fmt.Sprintf("cap %d", i))
	}
	if err := topics.libraryFollowMerge(ctx, source.TagID, "tag_plain", "plain", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := topicByID(ctx, topics.store.db, "tag_plain"); exists {
		t.Fatal("a merge must not describe a tag past the cap")
	}
}

// A merge rewrites the caller's recordings only, so it decides nothing on a
// meeting the caller cannot read, and what it decides is the caller's.
func TestTopicMergeCopiesRejectionsOnTheCallersMeetingsAsTheCallers(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	budget := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "budget", "Money.")))
	finance := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "finance", "Accounts.")))
	for name, actor := range map[string]string{"MEETING1.opus": "bob", "SECRET.opus": "carol"} {
		if _, err := db.Exec(`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at) VALUES(?,?,'rejected','review',?,1)`, name, budget.TagID, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO topic_suggestion(opus_name,tag_id,state,rule,support_words,definition_sha,scorer_key,created_at,updated_at) VALUES(?,?,'pending','short-strong',40,'d','s',1,1)`, name, finance.TagID); err != nil {
			t.Fatal(err)
		}
	}
	if err := topics.libraryFollowMerge(ctx, budget.TagID, finance.TagID, "finance", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	var source, actor string
	var at int64
	if err := db.QueryRow(`SELECT source,actor_id,at FROM topic_verdict WHERE tag_id=? AND opus_name='MEETING1.opus'`, finance.TagID).Scan(&source, &actor, &at); err != nil || source != "merge" || actor != "alice" || at != topics.store.unix() {
		t.Fatalf("the copied rejection is %s by %s at %d: %v", source, actor, at, err)
	}
	var hidden int
	var state string
	mustScan(t, db.QueryRow(`SELECT COUNT(*) FROM topic_verdict WHERE tag_id=? AND opus_name='SECRET.opus'`, finance.TagID), &hidden)
	mustScan(t, db.QueryRow(`SELECT state FROM topic_suggestion WHERE tag_id=? AND opus_name='SECRET.opus'`, finance.TagID), &state)
	if hidden != 0 || state != "pending" {
		t.Fatalf("a meeting the caller cannot read got %d verdicts, its suggestion is %s", hidden, state)
	}
}

// A retired topic's tag is a plain tag: merging it away must not bring its
// definition back under another tag.
func TestMergingARetiredTopicsTagLeavesTheLibraryAlone(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	travel := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "travel", "Trips.")))
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+travel.TagID, "alice", `{"requestId":"r2","expectRevision":1,"status":"retired"}`))
	mustExec(t, topics.store.db, `DELETE FROM topic_meta WHERE key=?`, topicMetaRescore)
	if err := topics.libraryFollowMerge(ctx, travel.TagID, "tag_plain", "plain", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if row, exists, _ := topicByID(ctx, topics.store.db, "tag_plain"); exists {
		t.Fatalf("the target became a topic: %+v", row)
	}
	if queue, _ := topics.store.rescoreQueue(ctx); len(queue) != 0 {
		t.Fatalf("a rescore was queued: %v", queue)
	}
	if row, _, _ := topicByID(ctx, topics.store.db, travel.TagID); row.Status != topicStatusRetired || row.Revision != 2 {
		t.Fatalf("the retired topic changed: %+v", row)
	}
}

// A merge into a plain tag named like a retired topic leaves the tag
// undescribed: a second topic of that name would block the retired one's
// restore. Merging into a plain tag of the source's own name still describes
// it.
func TestTopicMergeDoesNotDescribeATagNamedLikeARetiredTopic(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	travel := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "travel", "Trips.")))
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+travel.TagID, "alice", `{"requestId":"r2","expectRevision":1,"status":"retired"}`))
	visits := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r3", "visits", "Site visits.")))
	if err := topics.libraryFollowMerge(ctx, visits.TagID, "tag_plain", "Travel", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if row, exists, _ := topicByID(ctx, topics.store.db, "tag_plain"); exists {
		t.Fatalf("the target became a second topic named travel: %+v", row)
	}
	if rec := topicCall(h, http.MethodPost, "/library/"+travel.TagID, "alice", `{"requestId":"r4","expectRevision":2,"status":"active"}`); rec.Code != http.StatusOK {
		t.Fatalf("restore of the retired topic: %d %s", rec.Code, rec.Body)
	}
	budget := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r5", "budget", "Money.")))
	if err := topics.libraryFollowMerge(ctx, budget.TagID, "tag_budget2", "Budget", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if row, exists, _ := topicByID(ctx, topics.store.db, "tag_budget2"); !exists || row.Status != topicStatusActive || row.Definition != "Money." {
		t.Fatalf("a duplicate tag of the source's name: %+v", row)
	}
}

// A merge that describes the target makes a topic, which rescores the
// archive: it counts in the caller's hour like any other new topic.
func TestTopicMergeThatDescribesATagCountsInTheCallersHour(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	first := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "travel", "Trips.")))
	second := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "visits", "Site visits.")))
	if err := topics.libraryFollowMerge(ctx, first.TagID, "tag_plain", "plain", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if edits := topicEditsInTx(t, topics, "alice"); edits != 3 {
		t.Fatalf("two creates and a merge that made a topic count %d", edits)
	}
	for i := range maxTopicEditsPerHour {
		mustExec(t, topics.store.db, `INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('x',?,'alice',?,'{"kind":"definition"}')`, i, topics.store.unix())
	}
	if err := topics.libraryFollowMerge(ctx, second.TagID, "tag_other", "other", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := topicByID(ctx, topics.store.db, "tag_other"); exists {
		t.Fatal("a merge past the hourly limit described its target")
	}
	if row, _, _ := topicByID(ctx, topics.store.db, second.TagID); row.Status != topicStatusRetired || row.MergedInto == nil {
		t.Fatalf("the merged topic: %+v", row)
	}
}

// topicEditsInTx is what a person's hour holds now.
func topicEditsInTx(t *testing.T, topics *topicsService, actor string) int {
	t.Helper()
	var n int
	err := topics.store.inTx(context.Background(), func(tx *sql.Tx) (err error) {
		n, err = topicEditsThisHour(context.Background(), tx, actor, topics.store.unix())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Merging a starter into a plain tag of the same name keeps it a starter:
// the built-in rules must not be lost by tidying up two tags.
func TestMergingAStarterIntoAPlainTagKeepsItsRules(t *testing.T) {
	_, _, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	if err := topics.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	starterID := func(key string) string {
		var id string
		if err := db.QueryRow(`SELECT tag_id FROM topic_library WHERE origin=? AND status='active'`, starterOrigin+key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if err := topics.libraryFollowMerge(ctx, starterID("decisions"), "tag_plain", "decided", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	target, exists, _ := topicByID(ctx, db, "tag_plain")
	if !exists || target.Status != topicStatusActive || starterViewOf(target) == nil {
		t.Fatalf("the target lost the starter's rules: %+v", target)
	}
	// A starter people reworded is a described topic, and stays one.
	edited := starterID("agenda")
	if _, err := db.Exec(`UPDATE topic_library SET definition='Ours',definition_sha=? WHERE tag_id=?`, topicTextSHA("Ours"), edited); err != nil {
		t.Fatal(err)
	}
	if err := topics.libraryFollowMerge(ctx, edited, "tag_other", "plan", "alice", []string{"MEETING1.opus"}); err != nil {
		t.Fatal(err)
	}
	if other, _, _ := topicByID(ctx, db, "tag_other"); other.Origin != "tag" || starterViewOf(other) != nil {
		t.Fatalf("an edited starter's target: %+v", other)
	}
}

func TestTopicRescoreStopsWhenItsTopicChangesAndKeepsANewRequest(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	name := publishTopicTestMeeting(t, s, "job-a", "transcript A", 1)
	s.runOnce(ctx)
	mustExec(t, s.store.db, `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, topicTextSHA("Exes."))
	versions := topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	s.store.putTextVector(ctx, topicTextDefinition, topicTextSHA("Exes."), versions, []float32{1, 0, 0, 0})
	inputs, _, _ := s.store.scoringInputs(ctx, versions)
	// Retired after the pass read its inputs: nothing is written.
	mustExec(t, s.store.db, `UPDATE topic_library SET status='retired' WHERE tag_id='tag_x'`)
	if _, err := s.rescoreTopic(ctx, inputs.Topics[0], inputs); err != nil {
		t.Fatal(err)
	}
	var n int
	mustScan(t, s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion WHERE opus_name=?`, name), &n)
	if n != 0 {
		t.Fatal("a stale pass wrote suggestions for a retired topic")
	}
	// A request during a pass survives the pass's completion.
	s.queueRescore(ctx, "tag_x")
	queue, _ := s.store.rescoreQueue(ctx)
	seq := queue["tag_x"]
	s.queueRescore(ctx, "tag_x")
	if err := s.store.doneRescore(ctx, "tag_x", seq); err != nil {
		t.Fatal(err)
	}
	if queue, _ := s.store.rescoreQueue(ctx); queue["tag_x"] == 0 {
		t.Fatal("the newer request was dropped")
	}
}

func TestApprovingAProposalAdoptsAVisibleTagOfThatName(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	mustExec(t, db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','open',x'00','m','r1','natural-1','spend / quarter','["spend"]','{}',3,3,3,1,1)`)
	mustExec(t, db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1)`)
	rec := reviewCall(h, http.MethodPost, "proposals/tp1", "alice", `{"requestId":"a1","action":"approve","label":"Budget","definition":"Money and how it is planned."}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tag_budget"`) {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
}

// Describing a tag keeps its name: nothing renames the files, so a topic
// under another label would give the tag two names.
func TestDescribingATagKeepsItsName(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	rec := topicCall(h, http.MethodPost, "/library", "alice", `{"requestId":"r1","label":"Finance","definition":"Money.","fromTagId":"tag_budget"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("describing tag_budget as Finance: %d %s", rec.Code, rec.Body)
	}
	if _, exists, _ := topicByID(context.Background(), topics.store.db, "tag_budget"); exists {
		t.Fatal("a refused description made a topic")
	}
	// The tag's own name in another case is its name.
	if topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", `{"requestId":"r2","label":"Budget","definition":"Money.","fromTagId":"tag_budget"}`)); topic.TagID != "tag_budget" {
		t.Fatalf("describing tag_budget: %+v", topic)
	}
}

// A person who tags a meeting with a colourless topic for the first time and
// picks a colour for it keeps that colour.
func TestLibraryAppearanceKeepsTheColourPickedForANewTag(t *testing.T) {
	s, h, _ := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Roadmap", "Plans.")))
	batch := ann.Batch{TagStyles: []ann.TagStyle{{Label: "roadmap", Color: "red"}}}
	if err := s.libraryTagAppearance(context.Background(), &batch); err != nil {
		t.Fatal(err)
	}
	if got := batch.InitialTags[topic.TagID]; got.Color == nil || *got.Color != "red" || got.Label != "Roadmap" {
		t.Fatalf("appearance %+v", got)
	}
}

// The starter library's author name is a valid user id. A person of that id
// can read the library, but cannot write revisions that would pass for
// Cassini's, nor redact the starter revisions as their author.
func TestTheStarterAuthorsUserIDCannotWriteTheLibrary(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("c1", "Roadmap", "What we plan to build.")))
	if _, err := topics.store.db.Exec(`UPDATE topic_library_event SET actor=? WHERE tag_id=?`, starterAuthor, topic.TagID); err != nil {
		t.Fatal(err)
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"e1","expectRevision":1,"definition":"What we build next."}`))
	for _, call := range []struct{ path, body string }{
		{"/library", createTopicBody("c2", "Budget", "Money.")},
		{"/library/" + topic.TagID, `{"requestId":"e2","expectRevision":2,"definition":"Plans."}`},
		{"/library/" + topic.TagID + "/history/1", `{"requestId":"x1","action":"redact"}`},
		{"/proposals/tp1", `{"requestId":"a1","action":"dismiss"}`},
	} {
		if rec := topicCall(h, http.MethodPost, call.path, starterAuthor, call.body); rec.Code != http.StatusForbidden {
			t.Fatalf("%s as the starter author: %d %s", call.path, rec.Code, rec.Body)
		}
	}
	if rec := topicCall(h, http.MethodGet, "", starterAuthor, ""); rec.Code != http.StatusOK {
		t.Fatalf("reading the library: %d %s", rec.Code, rec.Body)
	}
	// The Tag manager's renames, restyles and merges write library revisions
	// too when the tag is a topic.
	if err := topics.store.inTx(context.Background(), func(tx *sql.Tx) error {
		return insertLibraryTopic(context.Background(), tx, "alice", 1, libraryInsert{TagID: "tag_budget", Label: "budget", Definition: "Money we spend.", Origin: "tag"})
	}); err != nil {
		t.Fatal(err)
	}
	events := func() int {
		t.Helper()
		var n int
		if err := topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_library_event WHERE actor=?`, starterAuthor).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := events()
	for _, call := range []struct{ path, body string }{
		{"/tag_budget", `{"label":"Spending"}`},
		{"/tag_budget", `{"color":"red","icon":"flag"}`},
		{"/tag_budget/merge", `{"into":"tag_hiring"}`},
	} {
		if rec := tagCall(h, http.MethodPost, call.path, starterAuthor, call.body); rec.Code != http.StatusForbidden {
			t.Fatalf("Tag manager %s %s as the starter author: %d %s", call.path, call.body, rec.Code, rec.Body)
		}
	}
	if err := topics.libraryFollowMerge(context.Background(), "tag_budget", "tag_hiring", "hiring", starterAuthor, []string{"MEETING1.opus"}); err == nil {
		t.Fatal("a merge followed under the starter author's name")
	}
	var status string
	if err := topics.store.db.QueryRow(`SELECT status FROM topic_library WHERE tag_id='tag_budget'`).Scan(&status); err != nil || status != topicStatusActive {
		t.Fatalf("topic after the refused merge: %q %v", status, err)
	}
	if after := events(); after != before {
		t.Fatalf("%d library revisions written as the starter author", after-before)
	}
}

// A library change moves which passages the topics cover, so every room that
// holds a proposal is reclustered at its next pass, not only at the nightly
// one. A change of name alone covers nothing new.
func TestLibraryChangesMarkTheProposalRoomsDirty(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	db := topics.store.db
	for _, room := range []string{"r1", "r2"} {
		if _, err := db.Exec(`INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES(?,?,'open',x'00','m','r1','natural-1','plans / quarter','["plans"]','{}',3,3,3,1,1)`, "tp_"+room, room); err != nil {
			t.Fatal(err)
		}
	}
	dirty := func() []string {
		t.Helper()
		rows, err := db.Query(`SELECT room_id FROM topic_room_dirty ORDER BY room_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var room string
			if err := rows.Scan(&room); err != nil {
				t.Fatal(err)
			}
			out = append(out, room)
		}
		return out
	}
	want := func(step string) {
		t.Helper()
		if got := dirty(); len(got) != 2 || got[0] != "r1" || got[1] != "r2" {
			t.Fatalf("after %s, dirty rooms %v", step, got)
		}
		if _, err := db.Exec(`DELETE FROM topic_room_dirty`); err != nil {
			t.Fatal(err)
		}
	}
	topic := decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("c1", "Roadmap", "What we plan to build.")))
	want("a create")
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"e1","expectRevision":1,"label":"Plans"}`))
	if got := dirty(); len(got) != 0 {
		t.Fatalf("a rename marked rooms %v", got)
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"e2","expectRevision":2,"definition":"What we build next quarter."}`))
	want("a new definition")
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"e3","expectRevision":3,"status":"retired"}`))
	want("a retirement")
	decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+topic.TagID, "alice", `{"requestId":"e4","expectRevision":4,"status":"active"}`))
	want("a restore")
}
