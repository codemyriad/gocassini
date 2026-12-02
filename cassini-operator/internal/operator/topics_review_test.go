package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"cassini-operator/internal/operator/appapi"
)

// seedSuggestion makes a topic and a pending suggestion of it on a meeting.
func seedSuggestion(t *testing.T, topics *topicsService, tagID, label, opusName string) {
	t.Helper()
	db := topics.store.db
	if _, err := db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,color,status,origin,revision,created_by,created_at,updated_by,updated_at)
 VALUES(?,?,?,'About '||?,'sha','teal','active','manual',1,'bob',1,'bob',1) ON CONFLICT(tag_id) DO NOTHING`, tagID, label, foldTagLabel(label), label); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO topic_suggestion(opus_name,tag_id,state,rule,support_words,peak,min_margin,definition_sha,scorer_key,created_at,updated_at)
 VALUES(?,?,'pending','supporting-words',120,0.91,0.12,'sha','sk',1,1)`, opusName, tagID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO topic_evidence(opus_name,tag_id,ordinal,start_ms,end_ms,word_count,counted) VALUES(?,?,0,1000,40000,120,1)`, opusName, tagID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO topic_meeting(opus_name,job_id,state,priority,language,detector_version,payload_sha256,queued_at) VALUES(?,?,'done',0,'en',?,'payload',1) ON CONFLICT(opus_name) DO NOTHING`, opusName, meetingStem(opusName), topicsExpectedDetectorVersion); err != nil {
		t.Fatal(err)
	}
}

func reviewCall(h http.Handler, method, path, caller, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "/annotations/topics/"+path, reader)
	req = req.WithContext(appapi.WithUserID(req.Context(), caller))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func meetingSuggestions(t *testing.T, h http.Handler, caller string) topicMeetingView {
	t.Helper()
	rec := reviewCall(h, http.MethodGet, "meetings/MEETING1", caller, "")
	var view topicMeetingView
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil {
		t.Fatalf("suggestions: %d %s", rec.Code, rec.Body)
	}
	return view
}

func TestASuggestionIsServedWithEvidenceAndNoScores(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_secret", "Layoffs", "SECRET.opus")
	rec := reviewCall(h, http.MethodGet, "meetings/MEETING1", "alice", "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "0.91") || strings.Contains(body, "0.12") || strings.Contains(body, "peak") {
		t.Fatalf("scores leak: %d %s", rec.Code, body)
	}
	view := meetingSuggestions(t, h, "alice")
	if len(view.Suggestions) != 1 || view.Suggestions[0].TagID != "tag_release" || len(view.Suggestions[0].Evidence) != 1 || view.Suggestions[0].SupportWords != 120 {
		t.Fatalf("view %+v", view)
	}
	if view.State != topicStateDone || view.Language != "en" || !view.ValidatedLanguage || !view.Confirmable {
		t.Fatalf("meeting state %+v", view)
	}
	if rec := reviewCall(h, http.MethodGet, "meetings/SECRET", "alice", ""); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Layoffs") {
		t.Fatalf("a hidden meeting's suggestions: %d %s", rec.Code, rec.Body)
	}
}

func TestConfirmWritesAPersonsMarkAndTheVerdictTogether(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	doc, err := s.rt.annotationReads().document(ctx, "MEETING1.opus")
	if err != nil {
		t.Fatal(err)
	}
	raw := string(doc.Annotations)
	if !strings.Contains(raw, `"tag_release"`) || !strings.Contains(raw, `"kind":"person","id":"alice"`) || !strings.Contains(raw, testTagNamespaceA) {
		t.Fatalf("the mark is the person's, in the deployment namespace: %s", raw)
	}
	var verdict, source, actor string
	mustScan(t, topics.store.db.QueryRow(`SELECT verdict,source,actor_id FROM topic_verdict WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`), &verdict, &source, &actor)
	var state string
	mustScan(t, topics.store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`), &state)
	if verdict != "confirmed" || source != "review" || actor != "alice" || state != "decided" {
		t.Fatalf("verdict %s %s %s, suggestion %s", verdict, source, actor, state)
	}
	// A retry returns the first answer, even after the library colour moved.
	mustExec(t, topics.store.db, `UPDATE topic_library SET color='red' WHERE tag_id='tag_release'`)
	again := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"replayed":true`) {
		t.Fatalf("retried confirm: %d %s", again.Code, again.Body)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 0 || len(view.Decided) != 1 {
		t.Fatalf("after confirm %+v", view)
	}

	// Undo takes the mark back and the suggestion is pending again at once.
	undo := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"u1","decision":"undo"}`)
	if undo.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", undo.Code, undo.Body)
	}
	doc, _ = s.rt.annotationReads().document(ctx, "MEETING1.opus")
	if strings.Contains(string(doc.Annotations), `"tag_release"`) {
		t.Fatalf("undo leaves the mark: %s", doc.Annotations)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 1 || len(view.Decided) != 0 {
		t.Fatalf("after undo %+v", view)
	}
}

func TestConfirmOnlySelectedPassages(t *testing.T) {
	service, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	var ranges []topicPassageRange
	for i := 1; i <= 9; i++ {
		start := int64(i * 1000)
		if _, err := topics.store.db.Exec(`INSERT INTO topic_evidence(opus_name,tag_id,ordinal,start_ms,end_ms,word_count,counted) VALUES('MEETING1.opus','tag_release',?,?,?,25,1)`, i, start, start+400); err != nil {
			t.Fatal(err)
		}
		if i != 2 && i != 7 {
			ranges = append(ranges, topicPassageRange{start, start + 400})
		}
	}
	ranges = append(ranges, topicPassageRange{1000, 40000})
	call := func(req string, ranges []topicPassageRange) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(topicDecisionRequest{RequestID: req, Decision: topicDecisionPassages, Passages: ranges})
		return reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", string(data))
	}
	for _, invalid := range [][]topicPassageRange{nil, {}, {ranges[0], ranges[0]}, {{0, 0}}} {
		if res := call("invalid", invalid); res.Code != 400 {
			t.Fatalf("invalid choice: %d %s", res.Code, res.Body)
		}
	}
	if res := call("stale", []topicPassageRange{ranges[0], {1800, 1900}}); res.Code != 409 || !strings.Contains(res.Body.String(), "evidence-changed") {
		t.Fatalf("stale choice: %d %s", res.Code, res.Body)
	}
	marks := func() map[topicPassageRange]bool {
		t.Helper()
		doc, err := service.rt.annotationReads().document(context.Background(), "MEETING1.opus")
		if err != nil {
			t.Fatal(err)
		}
		var parsed projectedDocument
		if err = json.Unmarshal(doc.Annotations, &parsed); err != nil {
			t.Fatal(err)
		}
		got := map[topicPassageRange]bool{}
		for _, item := range parsed.Items {
			if item.TagID != "tag_release" {
				continue
			}
			if item.Target.Kind != "time-range" {
				t.Fatalf("unexpected whole-meeting mark: %+v", item)
			}
			got[topicPassageRange{*item.Target.StartMS, *item.Target.EndMS}] = true
		}
		return got
	}
	if got := marks(); len(got) != 0 {
		t.Fatalf("partial write after stale choice: %v", got)
	}
	if res := call("choose", ranges); res.Code != 200 {
		t.Fatalf("confirm: %d %s", res.Code, res.Body)
	}
	got := marks()
	if len(got) != 8 {
		t.Fatalf("wrote %d distinct marks", len(got))
	}
	for _, p := range ranges {
		if !got[p] {
			t.Fatalf("missing range %v", p)
		}
	}
	slices.Reverse(ranges)
	if res := call("choose", ranges); res.Code != 200 || !strings.Contains(res.Body.String(), `"replayed":true`) {
		t.Fatalf("retry: %d %s", res.Code, res.Body)
	}
	if res := call("choose", ranges[:2]); res.Code != 409 {
		t.Fatalf("changed retry: %d %s", res.Code, res.Body)
	}
	if res := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"undo","decision":"undo"}`); res.Code != 200 {
		t.Fatalf("undo: %d %s", res.Code, res.Body)
	}
	if got := marks(); len(got) != 0 {
		t.Fatalf("undo left %v", got)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 1 || len(view.Decided) != 0 {
		t.Fatalf("undo did not reopen: %+v", view)
	}
}

func TestConfirmMarksTheFilesOwnTagOfTheSameName(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	// MEETING1 carries "budget" as tag_budget; the library's budget has its own id.
	seedSuggestion(t, topics, "tag_lib_budget", "Budget", "MEETING1.opus")
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_lib_budget", "alice", `{"requestId":"c1","decision":"confirm"}`); rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	doc, _ := s.rt.annotationReads().document(context.Background(), "MEETING1.opus")
	if strings.Contains(string(doc.Annotations), "tag_lib_budget") || strings.Count(strings.ToLower(string(doc.Annotations)), `"label":"budget"`) != 1 {
		t.Fatalf("one chip per name: %s", doc.Annotations)
	}
	var alias, local string
	mustScan(t, topics.store.db.QueryRow(`SELECT tag_id FROM topic_tag_alias WHERE alias_tag_id='tag_budget'`), &alias)
	mustScan(t, topics.store.db.QueryRow(`SELECT local_tag_id FROM topic_verdict WHERE tag_id='tag_lib_budget'`), &local)
	if alias != "tag_lib_budget" || local != "tag_budget" {
		t.Fatalf("alias %q local %q", alias, local)
	}
}

func TestRejectionIsDurableAndReopenBringsItBack(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"reject"}`); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "bob", `{"requestId":"c1","decision":"confirm"}`); rec.Code != http.StatusConflict {
		t.Fatalf("a confirm after a reject: %d %s", rec.Code, rec.Body)
	}
	// The scorer never undoes it: a rescore that qualifies leaves it decided.
	topic := topicForScoring{TagID: "tag_release", LabelFolded: "release planning", DefinitionSHA: "sha", Vector: []float32{1, 0}}
	scores := scoreMeetingTopics([]topicPassage{{WordCount: 120, Vector: []float32{1, 0}}}, topicScoringInputs{Controls: [][]float32{{0, 1}}, Topics: []topicForScoring{topic}})
	if err := topics.store.inTx(ctx, func(tx *sql.Tx) error { return topics.store.applyScores(ctx, tx, "MEETING1.opus", "p", scores) }); err != nil {
		t.Fatal(err)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 0 || view.Decided[0].Verdict != "rejected" {
		t.Fatalf("a rejection survives a rescore: %+v", view)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"o1","decision":"reopen"}`); rec.Code != http.StatusOK {
		t.Fatalf("reopen: %d %s", rec.Code, rec.Body)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 1 || len(view.Decided) != 0 {
		t.Fatalf("reopened: %+v", view)
	}
}

// The scorer leaves a decided suggestion alone, so it is as old as its
// verdict. Taking the verdict back must not serve it as current once the
// definition or the transcript has changed since.
func TestReopenAndUndoDoNotBringBackAnOutdatedSuggestion(t *testing.T) {
	changes := map[string]string{
		"the definition": `UPDATE topic_library SET definition='Something else entirely.',definition_sha='sha2' WHERE tag_id='tag_release'`,
		"the transcript": `UPDATE topic_meeting SET payload_sha256='payload2' WHERE opus_name='MEETING1.opus'`,
	}
	for what, change := range changes {
		for _, decision := range []string{"reject", "confirm"} {
			_, h, topics := topicLibraryService(t, "MEETING1.opus")
			seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
			if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"d1","decision":"`+decision+`"}`); rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", decision, rec.Code, rec.Body)
			}
			if _, err := topics.store.db.Exec(change); err != nil {
				t.Fatal(err)
			}
			// A reopen for the rejection, an undo for the confirm.
			back := map[string]string{"reject": "reopen", "confirm": "undo"}[decision]
			if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"b1","decision":"`+back+`"}`); rec.Code != http.StatusOK {
				t.Fatalf("%s after %s changed: %d %s", back, what, rec.Code, rec.Body)
			}
			var state string
			mustScan(t, topics.store.db.QueryRow(`SELECT state FROM topic_suggestion WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`), &state)
			if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 0 || len(view.Decided) != 0 || state != "withdrawn" {
				t.Fatalf("%s after %s changed: served %+v, row %s", back, what, view.Suggestions, state)
			}
			// The passages of the old suggestion can no longer be tagged.
			rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"p1","decision":"confirm-passages","passages":[{"startMs":1000,"endMs":40000}]}`)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not-pending") {
				t.Fatalf("tagging the old passages after %s changed: %d %s", what, rec.Code, rec.Body)
			}
		}
	}
}

// seedScoring gives a meeting stored passages along the first axis and the
// library what scoring needs, so one (meeting, topic) can be scored at once.
func seedScoring(t *testing.T, topics *topicsService, opusName string) topicVersions {
	t.Helper()
	ctx := context.Background()
	v := topicVersions{ModelRevision: "model@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}
	topics.versionsMu.Lock()
	topics.versions, topics.versionsAt = v, time.Now()
	topics.versionsMu.Unlock()
	for _, c := range topicControls {
		if err := topics.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, []float32{0, 0, 0, 1}); err != nil {
			t.Fatal(err)
		}
	}
	set := topicPassageSet{EmbedKey: "key", ModelRevision: v.ModelRevision, ChunkerVersion: v.ChunkerVersion, RecipeVersion: v.RecipeVersion, PayloadSHA256: "payload"}
	for i := range 4 {
		set.Passages = append(set.Passages, topicStoredPassage{topicPassage: topicPassage{StartMS: int64(i * 10000), EndMS: int64(i*10000 + 9000), WordCount: 30, Vector: []float32{1, 0, 0, 0}}, Ordinal: i, TokenCount: 40, Boundary: "sentence"})
	}
	if err := topics.vectors.replaceMeeting(ctx, opusName, set); err != nil {
		t.Fatal(err)
	}
	if _, err := topics.store.db.Exec(`UPDATE topic_meeting SET embed_key='key',model_revision=?,recipe_version=?,chunker_version=? WHERE opus_name=?`, v.ModelRevision, v.RecipeVersion, v.ChunkerVersion, opusName); err != nil {
		t.Fatal(err)
	}
	return v
}

// A reopened suggestion is scored again at once: what comes back is what the
// definition of now finds, or nothing.
func TestReopenScoresTheSuggestionAgain(t *testing.T) {
	type scoreCase struct {
		name       string
		decision   string
		back       string
		definition []float32
		suggested  bool
	}
	var cases []scoreCase
	// A reopen takes back a rejection, an undo takes back a confirm.
	for _, d := range [][2]string{{"reject", "reopen"}, {"confirm", "undo"}} {
		cases = append(cases,
			scoreCase{d[1] + ": the new definition still matches", d[0], d[1], []float32{1, 0, 0, 0}, true},
			scoreCase{d[1] + ": the new definition matches nothing", d[0], d[1], []float32{0, 1, 0, 0}, false})
	}
	for _, tc := range cases {
		_, h, topics := topicLibraryService(t, "MEETING1.opus")
		ctx := context.Background()
		seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
		v := seedScoring(t, topics, "MEETING1.opus")
		if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"`+tc.decision+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.decision, rec.Code, rec.Body)
		}
		// The definition is edited while the verdict stands. Its rescore
		// passes over the decided meeting.
		sha := topicDefinitionSHA("Shipping a release.")
		if _, err := topics.store.db.Exec(`UPDATE topic_library SET definition='Shipping a release.',definition_sha=? WHERE tag_id='tag_release'`, sha); err != nil {
			t.Fatal(err)
		}
		if err := topics.store.putTextVector(ctx, topicTextDefinition, sha, v, tc.definition); err != nil {
			t.Fatal(err)
		}
		if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"o1","decision":"`+tc.back+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.back, rec.Code, rec.Body)
		}
		view := meetingSuggestions(t, h, "alice")
		if !tc.suggested {
			if len(view.Suggestions) != 0 {
				t.Fatalf("%s: served %+v", tc.name, view.Suggestions)
			}
			continue
		}
		var scoredOn string
		mustScan(t, topics.store.db.QueryRow(`SELECT definition_sha FROM topic_suggestion WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`), &scoredOn)
		if len(view.Suggestions) != 1 || scoredOn != sha || view.Suggestions[0].Definition != "Shipping a release." {
			t.Fatalf("%s: served %+v, scored on %s", tc.name, view.Suggestions, scoredOn)
		}
		// The passages are the stored ones of now, not the seeded 1000-40000.
		if ev := view.Suggestions[0].Evidence; len(ev) == 0 || ev[0].StartMS != 0 || ev[len(ev)-1].EndMS != 39000 {
			t.Fatalf("%s: evidence %+v", tc.name, ev)
		}
	}
}

// A rejection stood while someone tagged the meeting by hand. Reopening it
// must not suggest a topic whose chip is already on the meeting.
func TestReopeningARejectionOnATaggedMeetingConfirmsIt(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"reject"}`); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
	tag, _ := json.Marshal(map[string]any{"ops": []any{map[string]any{"op": "mark", "tag": map[string]any{"label": "release planning"}, "target": map[string]any{"kind": "meeting"}}}})
	if _, err := s.commitDocument(ctx, "MEETING1", "MEETING1.opus", annTestRecording, []string{"MEETING1.opus"}, "bob", mustWriteRequest(t, tag)); err != nil {
		t.Fatal(err)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"o1","decision":"reopen"}`); rec.Code != http.StatusOK {
		t.Fatalf("reopen: %d %s", rec.Code, rec.Body)
	}
	view := meetingSuggestions(t, h, "alice")
	if len(view.Suggestions) != 0 || len(view.Decided) != 1 || view.Decided[0].Verdict != "confirmed" || view.Decided[0].Source != "direct" {
		t.Fatalf("after the reopen: suggestions %+v, decided %+v", view.Suggestions, view.Decided)
	}
}

// Topic receipts answer a retried request for seven days, as annotation
// receipts do. After that they go, with the meetings a batch named.
func TestTopicReceiptsAreCollectedAfterSevenDays(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	db := topics.store.db
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_other", "Other", "MEETING1.opus")
	reject := func(tag, request string) *httptest.ResponseRecorder {
		return reviewCall(h, http.MethodPost, "meetings/MEETING1/"+tag, "alice", `{"requestId":"`+request+`","decision":"reject"}`)
	}
	if rec := reject("tag_release", "r1"); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
	batch := `{"requestId":"b1","tagId":"tag_other","meetingIds":["MEETING1"],"decision":"reject"}`
	if rec := reviewCall(h, http.MethodPost, "review/batch", "alice", batch); rec.Code != http.StatusOK {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body)
	}
	decodeTopic(t, topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("c1", "Roadmap", "Plans.")))
	count := func(table string) (n int) {
		t.Helper()
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The reject, the batch and the reject it made, and the create; the
	// batch named one meeting.
	receipts, targets := count("topic_receipt"), count("topic_receipt_target")
	if receipts != 4 || targets != 1 {
		t.Fatalf("%d receipts and %d targets were written", receipts, targets)
	}
	// Six days on, a retry is still answered from the receipt.
	age := func(days int) {
		t.Helper()
		if _, err := db.Exec(`UPDATE topic_receipt SET created_at=unixepoch()-?`, days*86400); err != nil {
			t.Fatal(err)
		}
		if err := topics.store.collectSnapshots(ctx); err != nil {
			t.Fatal(err)
		}
	}
	age(6)
	if count("topic_receipt") != receipts || count("topic_receipt_target") != targets {
		t.Fatal("receipts younger than seven days were collected")
	}
	if rec := reject("tag_release", "r1"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"replayed":true`) {
		t.Fatalf("a retry within the week: %d %s", rec.Code, rec.Body)
	}
	age(8)
	if count("topic_receipt") != 0 || count("topic_receipt_target") != 0 {
		t.Fatalf("after eight days %d receipts and %d targets are left", count("topic_receipt"), count("topic_receipt_target"))
	}
	// The decisions themselves stay.
	if count("topic_verdict") != 2 {
		t.Fatalf("%d verdicts", count("topic_verdict"))
	}
}

func TestConfirmIsRefusedOnUnresolvedMarksButRejectWorks(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_other", "Other", "MEETING1.opus")
	// The audio changed under the existing marks.
	store := s.rt.annotationReads()
	doc, _ := store.document(context.Background(), "MEETING1.opus")
	resolved := false
	doc.Resolved = &resolved
	doc.AudioOpusSHA256 = strings.Repeat("cd", 32)
	data, _ := json.Marshal(doc)
	if _, err := store.db.Exec(`UPDATE annotation_snapshot SET result_json=? WHERE id=(SELECT desired FROM annotation_head WHERE opus_name='MEETING1.opus')`, data); err != nil {
		t.Fatal(err)
	}
	if view := meetingSuggestions(t, h, "alice"); view.Confirmable || view.BlockedReason != "marks-unresolved" {
		t.Fatalf("view %+v", view)
	}
	rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "marks-unresolved") {
		t.Fatalf("confirm on unresolved marks: %d %s", rec.Code, rec.Body)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_other", "alice", `{"requestId":"r1","decision":"reject"}`); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
}

func TestTopicCoverageCountsOnlyVisibleMeetings(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	mustExec(t, topics.store.db, `INSERT INTO topic_meeting(opus_name,job_id,state,priority,reason,queued_at) VALUES('SECRET.opus','SECRET','unavailable',0,'no-transcript',1)`)
	rec := reviewCall(h, http.MethodGet, "coverage", "alice", "")
	var c topicCoverage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &c) != nil {
		t.Fatalf("coverage: %d %s", rec.Code, rec.Body)
	}
	if c.Visible != 1 || c.Checked != 1 || len(c.Unavailable) != 0 || c.UnvalidatedLanguage != 0 {
		t.Fatalf("coverage %+v", c)
	}
}

func TestConcurrentConfirmAndRejectLeaveOneVerdictThatMatchesTheFile(t *testing.T) {
	for i := range 5 {
		s, h, topics := topicLibraryService(t, "MEETING1.opus")
		seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
		done := make(chan int, 2)
		go func() {
			done <- reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`).Code
		}()
		go func() {
			done <- reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "bob", `{"requestId":"r1","decision":"reject"}`).Code
		}()
		codes := []int{<-done, <-done}
		ok := 0
		for _, code := range codes {
			if code == http.StatusOK {
				ok++
			}
		}
		var verdicts int
		var verdict string
		mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*),COALESCE(MAX(verdict),'') FROM topic_verdict WHERE tag_id='tag_release'`), &verdicts, &verdict)
		doc, _ := s.rt.annotationReads().document(context.Background(), "MEETING1.opus")
		marked := strings.Contains(string(doc.Annotations), `"tag_release"`)
		if ok != 1 || verdicts != 1 || marked != (verdict == "confirmed") {
			t.Fatalf("run %d: codes %v, %d verdicts (%s), marked %v", i, codes, verdicts, verdict, marked)
		}
	}
}

func TestRetriedUndoReplaysAndKeepsTheEvidence(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	for i := range 2 {
		if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"u1","decision":"undo"}`); rec.Code != http.StatusOK {
			t.Fatalf("undo try %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	view := meetingSuggestions(t, h, "alice")
	if len(view.Suggestions) != 1 || len(view.Suggestions[0].Evidence) != 1 {
		t.Fatalf("the suggestion comes back with its evidence: %+v", view)
	}
	reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"reject"}`)
	for i := range 2 {
		if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"u2","decision":"undo"}`); rec.Code != http.StatusOK {
			t.Fatalf("undo of a rejection, try %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

func TestAConfirmWhoseTagWasRemovedCanBeReopened(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"o1","decision":"reopen"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"confirmed"`) {
		t.Fatalf("reopen while the tag is on the file: %d %s", rec.Code, rec.Body)
	}
	// Someone removes the tag by hand.
	untag, _ := json.Marshal(map[string]any{"ops": []any{map[string]any{"op": "unmark-tag", "tagId": "tag_release"}}})
	if _, err := s.commitDocument(ctx, "MEETING1", "MEETING1.opus", annTestRecording, []string{"MEETING1.opus"}, "bob", mustWriteRequest(t, untag)); err != nil {
		t.Fatal(err)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"o2","decision":"reopen"}`); rec.Code != http.StatusOK {
		t.Fatalf("reopen after the tag went: %d %s", rec.Code, rec.Body)
	}
	if view := meetingSuggestions(t, h, "alice"); len(view.Suggestions) != 1 {
		t.Fatalf("reopened: %+v", view)
	}
}

func mustWriteRequest(t *testing.T, raw []byte) annotateWriteRequest {
	t.Helper()
	var request annotateWriteRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestAShareRemovedMeanwhileServesAndWritesNothing(t *testing.T) {
	nc := newAnnotationsNextcloud(t, "MEETING1.opus")
	bin := fakeCassini(t, annTestCLIPrints(tagChangeResult(t, testTag{"tag_hiring", "hiring"})))
	s, h := tagChangeService(t, nc.url, bin, seedTagChanges(t))
	settings := s.rt.currentSettings()
	settings.TopicSuggestions.Enabled = true
	s.rt.setSettings(settings)
	topics := newTopicsService(s.rt, s.exapp, nil)
	t.Cleanup(func() { topics.vectors.Close() })
	s.rt.topics = topics
	unlockTopicsPreview(t, topics)
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	nc.frontMu.Lock()
	delete(nc.visible, "MEETING1.opus")
	nc.frontMu.Unlock()
	if rec := reviewCall(h, http.MethodGet, "meetings/MEETING1", "alice", ""); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Release") {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"reject"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
	var n int
	mustScan(t, topics.store.db.QueryRow(`SELECT COUNT(*) FROM topic_verdict`), &n)
	if n != 0 {
		t.Fatal("a verdict was written")
	}
}

// A topic needs no colour: one made without (or approved from a proposal,
// which takes none) is confirmed like any other and makes a plain tag.
func TestConfirmingATopicWithoutAColourMakesAPlainTag(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	mustExec(t, topics.store.db, `UPDATE topic_library SET color=NULL WHERE tag_id='tag_release'`)
	rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"c1","decision":"confirm"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	doc, err := s.rt.annotationReads().document(context.Background(), "MEETING1.opus")
	if err != nil || !strings.Contains(string(doc.Annotations), `"tag_release"`) {
		t.Fatalf("document %s %v", doc.Annotations, err)
	}
}

// Someone tags the meeting by hand with a topic it was suggested: the
// suggestion turns into a direct confirmation, as at scoring, and leaves the
// review queue.
func TestTaggingByHandSettlesThePendingSuggestion(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	ctx := context.Background()
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	tag, _ := json.Marshal(map[string]any{"ops": []any{map[string]any{"op": "mark", "tag": map[string]any{"label": "release planning"}, "target": map[string]any{"kind": "meeting"}}}})
	if _, err := s.commitDocument(ctx, "MEETING1", "MEETING1.opus", annTestRecording, []string{"MEETING1.opus"}, "bob", mustWriteRequest(t, tag)); err != nil {
		t.Fatal(err)
	}
	view := meetingSuggestions(t, h, "alice")
	if len(view.Suggestions) != 0 {
		t.Fatalf("still pending after tagging by hand: %+v", view.Suggestions)
	}
	var verdict, source string
	mustScan(t, topics.store.db.QueryRow(`SELECT verdict,source FROM topic_verdict WHERE opus_name='MEETING1.opus' AND tag_id='tag_release'`), &verdict, &source)
	if verdict != "confirmed" || source != "direct" {
		t.Fatalf("verdict %q source %q", verdict, source)
	}
}

// Rejecting changes no file, so it does not wait for the meeting's
// annotations to be imported (the review queue lists meetings nobody opened).
func TestRejectingNeedsNoImportedAnnotations(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	db := s.rt.annotationReads().db
	for _, table := range []string{"annotation_head", "meeting_annotations"} {
		if _, err := db.Exec(`DELETE FROM ` + table + ` WHERE opus_name='MEETING1.opus'`); err != nil {
			t.Fatal(err)
		}
	}
	if rec := reviewCall(h, http.MethodPost, "meetings/MEETING1/tag_release", "alice", `{"requestId":"r1","decision":"reject"}`); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", rec.Code, rec.Body)
	}
}
