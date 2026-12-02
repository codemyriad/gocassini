package operator

import (
	"database/sql"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Every route that keeps a topic receipt answers a retried request id with
// the same bytes, whichever route wrote it, and a reused id with another body
// with the same refusal.
func TestTopicReceiptRepliesAreStableAcrossRoutes(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	topics.store.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	db := topics.store.db
	seedSuggestion(t, topics, "tag_release", "Release planning", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_audio", "Audio bugs", "MEETING1.opus")
	mustExec(t, db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','open',x'00','m','r1','natural-1','plans / quarter','["plans"]','{}',3,3,3,1,1)`)
	mustExec(t, db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1)`)

	const collision = `{"error":"request-collision"}`
	cases := []struct {
		name              string
		path, body, other string
		replay            string
	}{
		{
			name: "create", path: "/library",
			body:   createTopicBody("c1", "Hiring", "Recruiting new people."),
			other:  createTopicBody("c1", "Hiring", "Something else."),
			replay: `{"replayed":true,"topic":{"tagId":"tag_hiring","label":"Hiring","definition":"Recruiting new people.","color":null,"icon":null,"status":"active","revision":1,"updatedAt":"2027-01-15T08:00:00Z","preparing":false,"broad":false,"usage":{"meetings":0,"pending":0}}}`,
		},
		{
			name: "edit", path: "/library/tag_hiring",
			body:   `{"requestId":"e1","expectRevision":1,"definition":"Recruiting and onboarding."}`,
			other:  `{"requestId":"e1","expectRevision":1,"definition":"Other."}`,
			replay: `{"replayed":true,"topic":{"tagId":"tag_hiring","label":"Hiring","definition":"Recruiting and onboarding.","color":null,"icon":null,"status":"active","revision":2,"updatedAt":"2027-01-15T08:00:00Z","preparing":false,"broad":false,"usage":{"meetings":0,"pending":0}}}`,
		},
		{
			name: "reject", path: "/meetings/MEETING1/tag_release",
			body:   `{"requestId":"j1","decision":"reject"}`,
			other:  `{"requestId":"j1","decision":"reopen"}`,
			replay: `{"replayed":true,"verdict":{"at":"2027-01-15T08:00:00Z","by":"alice","label":"","source":"review","tagId":"tag_release","verdict":"rejected"}}`,
		},
		{
			name: "proposal", path: "/proposals/tp1",
			body:   `{"requestId":"p1","action":"dismiss"}`,
			other:  `{"requestId":"p1","action":"restore"}`,
			replay: `{"proposal":{"id":"tp1","state":"dismissed"},"replayed":true}`,
		},
		{
			name: "batch", path: "/review/batch",
			body:   `{"requestId":"b1","tagId":"tag_audio","meetingIds":["MEETING1"],"decision":"reject"}`,
			other:  `{"requestId":"b1","tagId":"tag_audio","meetingIds":["MEETING1"],"decision":"confirm"}`,
			replay: `{"replayed":true,"results":[{"meetingId":"MEETING1","status":"rejected"}]}`,
		},
	}
	for _, c := range cases {
		first := topicCall(h, http.MethodPost, c.path, "alice", c.body)
		if first.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.name, first.Code, first.Body)
		}
		again := topicCall(h, http.MethodPost, c.path, "alice", c.body)
		if got := strings.TrimSpace(again.Body.String()); again.Code != http.StatusOK || got != c.replay {
			t.Errorf("%s replay: %d\n got %s\nwant %s", c.name, again.Code, got, c.replay)
		}
		refused := topicCall(h, http.MethodPost, c.path, "alice", c.other)
		if got := strings.TrimSpace(refused.Body.String()); refused.Code != http.StatusConflict || got != collision {
			t.Errorf("%s collision: %d %s", c.name, refused.Code, got)
		}
	}
}

// The topic routes read their bodies as the tag routes do: one JSON object
// with only the documented fields, nothing after it, and no more than the
// limit, which is refused as too large rather than cut short.
func TestTopicRoutesReadTheirBodiesStrictly(t *testing.T) {
	_, h, _ := topicLibraryService(t, "MEETING1.opus")
	for _, c := range []struct {
		name, body string
		status     int
	}{
		{"trailing data", createTopicBody("r1", "Hiring", "Recruiting.") + `{"requestId":"r2"}`, http.StatusBadRequest},
		{"unknown field", `{"requestId":"r1","label":"Hiring","definition":"Recruiting.","owner":"bob"}`, http.StatusBadRequest},
		{"too large", `{"requestId":"r1","label":"Hiring","definition":"` + strings.Repeat("a", maxTopicBodyBytes) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		rec := topicCall(h, http.MethodPost, "/library", "alice", c.body)
		if rec.Code != c.status {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "invalid character") || strings.Contains(rec.Body.String(), "owner") {
			t.Errorf("%s: the decoder's own text is served: %s", c.name, rec.Body)
		}
	}
	if rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r3", "Hiring", "Recruiting.")); rec.Code != http.StatusOK {
		t.Fatalf("a well-formed create: %d %s", rec.Code, rec.Body)
	}
}

// A failure of the topic store is answered as one, not as a tag index read.
func TestATopicStoreFailureIsAnsweredAsOne(t *testing.T) {
	_, h, topics := topicLibraryService(t, "MEETING1.opus")
	mustExec(t, topics.store.db, `DROP TABLE topic_library_event`)
	rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r1", "Hiring", "Recruiting."))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), topicsUnavailableMessage) {
		t.Fatalf("a failed write: %d %s", rec.Code, rec.Body)
	}
}

// A failed read of the tag namespace is a tag-index failure, answered and
// logged as one, on a create and on a proposal approval alike.
func TestANamespaceReadFailureIsATagIndexFailure(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	mustExec(t, topics.store.db, `INSERT INTO topic_proposal(id,room_id,state,centroid,model_revision,recipe_version,chunker_version,draft_name,hints_json,flags_json,meeting_count,day_count,passage_count,created_at,updated_at)
 VALUES('tp1','r1','open',x'00','m','r1','natural-1','plans / quarter','["plans"]','{}',3,3,3,1,1)`)
	mustExec(t, topics.store.db, `INSERT INTO topic_proposal_member VALUES('tp1','MEETING1.opus',0,500,1)`)
	var logged strings.Builder
	s.logger = log.New(&logged, "", 0)
	mustExec(t, s.rt.annotationReads().db, `DROP TABLE meeting_annotations`)
	for name, call := range map[string][2]string{
		"a create":   {"/library", createTopicBody("r1", "Hiring", "Recruiting.")},
		"a approval": {"/proposals/tp1", `{"requestId":"p1","action":"approve","label":"Roadmap","definition":"Planning the quarter."}`},
	} {
		logged.Reset()
		rec := topicCall(h, http.MethodPost, call[0], "alice", call[1])
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), tagIndexUnreadableMessage) {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if !strings.Contains(logged.String(), "annotations tags:") {
			t.Fatalf("%s logged %q", name, logged.String())
		}
	}
	s.rt.annotationReads().rebuildPending.Store(true)
	rec := topicCall(h, http.MethodPost, "/library", "alice", createTopicBody("r2", "Hiring", "Recruiting."))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a create while the index builds: %d %s", rec.Code, rec.Body)
	}
}

// mustScan reads a row a test needs, failing the test if there is none or it
// cannot be read.
func mustScan(t *testing.T, row *sql.Row, dest ...any) {
	t.Helper()
	if err := row.Scan(dest...); err != nil {
		t.Fatalf("scan: %v", err)
	}
}

// mustExec runs a statement a test needs, failing the test if it fails.
func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}
