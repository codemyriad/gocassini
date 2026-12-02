package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	ann "cassini-annotations"
	"cassini-annotations/startertopics"
)

func TestStarterLibraryInstalledOnceAndPreservesExistingTopics(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	seedSuggestion(t, s, "tag_existing", "Agenda", "archive.opus")
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&count); err != nil || count != len(startertopics.Catalog)-1 {
		t.Fatalf("installed %d starters: %v", count, err)
	}
	// One starter is renamed and retired, so its first name is free again.
	// A second installation, also one that has lost the version markers,
	// must not add it back, nor any other a second time.
	if _, err := s.store.db.Exec(`UPDATE topic_library SET status='retired',label='Old name',label_folded='old name' WHERE origin='starter:tech-check'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`DELETE FROM topic_meta WHERE key LIKE 'starter_library_v%'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.store.db.Query(`SELECT origin,count(*),max(status) FROM topic_library WHERE origin LIKE 'starter:%' GROUP BY origin`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	origins := 0
	for rows.Next() {
		var origin, status string
		var n int
		if err := rows.Scan(&origin, &n, &status); err != nil {
			t.Fatal(err)
		}
		origins++
		if n != 1 || (status == topicStatusRetired) != (origin == "starter:tech-check") {
			t.Fatalf("%s: %d rows, %s", origin, n, status)
		}
	}
	if err := rows.Err(); err != nil || origins != count {
		t.Fatalf("%d starters after the second installation, %d after the first: %v", origins, count, err)
	}
	var agendas int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE label_folded='agenda'`).Scan(&agendas); err != nil || agendas != 1 {
		t.Fatalf("%d topics named agenda: %v", agendas, err)
	}
	// The renamed starter's own name is free again; a second install still
	// adds nothing.
	var again, distinct int
	if err := s.store.db.QueryRow(`SELECT count(*),count(DISTINCT origin) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&again, &distinct); err != nil || again != count || distinct != count {
		t.Fatalf("after a second install: %d starters, %d origins, want %d: %v", again, distinct, count, err)
	}
}

// A team that already tags meetings "decisions" gets the starter on that tag,
// not a second tag of the same name beside it.
func TestAStarterTakesTheTagPeopleAlreadyUseUnderItsName(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	store := s.store.annotationStore
	for i, name := range []string{"a.opus", "b.opus"} {
		recordMarks(t, store, name, annotatedFile(t, fmt.Sprintf("c%d", i), testTagNamespaceA,
			[]testTag{{"tag_decided", "decisions"}, {"tag_agenda", "Agenda"}}, meetingMark("m1", "tag_decided"), meetingMark("m2", "tag_agenda")))
	}
	// One file spells it otherwise under another id: the tag on more files wins.
	recordMarks(t, store, "c.opus", annotatedFile(t, "c9", testTagNamespaceA, []testTag{{"tag_other", "Decisions"}}, meetingMark("m1", "tag_other")))
	// Agenda's tag is a described topic already: the starter stays out, as before.
	seedSuggestion(t, s, "tag_agenda", "Agenda", "a.opus")

	// While the tag index is still being built for the first time, nothing
	// is installed: the tags are not all known yet.
	store.rebuildPending.Store(true)
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%d starters installed before the tag index was built: %v", count, err)
	}
	store.rebuildPending.Store(false)
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var id, label string
	if err := s.store.db.QueryRow(`SELECT tag_id,label FROM topic_library WHERE origin='starter:decisions'`).Scan(&id, &label); err != nil || id != "tag_decided" || label != "Decisions" {
		t.Fatalf("the starter is %q %q, want the tag in use: %v", id, label, err)
	}
	if row, _, _ := topicByID(ctx, s.store.db, id); starterViewOf(row) == nil {
		t.Fatal("the adopted tag is not served as a starter")
	}
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&count); err != nil || count != len(startertopics.Catalog)-1 {
		t.Fatalf("installed %d starters: %v", count, err)
	}
	// A name nobody uses as a tag gets an id of its own.
	if err := s.store.db.QueryRow(`SELECT tag_id FROM topic_library WHERE origin='starter:wrap-up'`).Scan(&id); err != nil || !ann.IsAnnotationID(id) || id == "tag_decided" {
		t.Fatalf("a starter without a tag: %q %v", id, err)
	}
}

func TestStarterMatchesShortEvidenceInItsPartOfTheMeeting(t *testing.T) {
	for i := range startertopics.Catalog {
		s := &startertopics.Catalog[i]
		if currentStarter(starterOrigin+s.Key, "edited") != nil || currentStarter("manual", topicTextSHA(s.Definition)) != nil {
			t.Fatal("special rules leaked into an edited or custom definition")
		}
		topic := topicForScoring{Starter: currentStarter(starterOrigin+s.Key, topicTextSHA(s.Definition)), Vector: []float32{1, 0}}
		var passages []topicPassage
		for _, at := range []int64{0, 600000, 1190000} {
			passages = append(passages, topicPassage{StartMS: at, EndMS: at + 10000, WordCount: 8, Vector: []float32{1, 0}, StarterCues: s.Bit})
		}
		passages = append(passages, topicPassage{StartMS: 2000, EndMS: 3000, WordCount: 30, Vector: []float32{1, 0}})
		decision := scoreStarter(passages, topic, [][]float32{{0, 1}})
		want := 3
		if s.Position != startertopics.Anywhere {
			want = 1
		}
		if decision.Reason != topicReasonStarter || len(decision.Spans) != want {
			t.Fatalf("%s: %+v", s.Key, decision)
		}
		if s.Position == startertopics.Opening && decision.Spans[0].StartMS != 0 || s.Position == startertopics.Closing && decision.Spans[0].StartMS != 1190000 {
			t.Fatal("wrong meeting position")
		}
	}
}

// A server that installed the first library gets the newer starters and the
// current wording, without touching what people changed.
func TestStarterLibraryUpgradeAddsNewStartersAndRewordsUneditedOnes(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	db := s.store.db
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	// Back to what the first library left: its starters, on the wording of then.
	reworded := 0
	for _, starter := range startertopics.Catalog {
		if starter.Added > 1 {
			if _, err := db.Exec(`DELETE FROM topic_library WHERE origin=?`, starterOrigin+starter.Key); err != nil {
				t.Fatal(err)
			}
		} else if len(starter.Earlier) > 0 {
			reworded++
			if _, err := db.Exec(`UPDATE topic_library SET definition=?,definition_sha=? WHERE origin=?`, starter.Earlier[0], topicDefinitionSHA(starter.Earlier[0]), starterOrigin+starter.Key); err != nil {
				t.Fatal(err)
			}
		}
	}
	if reworded < 3 {
		t.Fatalf("the catalogue rewords %d first-library starters; this test needs three", reworded)
	}
	if _, err := db.Exec(`UPDATE topic_library SET definition='Ours',definition_sha=? WHERE origin='starter:agenda'`, topicDefinitionSHA("Ours")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE topic_library SET status='retired' WHERE origin='starter:wrap-up'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM topic_meta WHERE key IN ('starter_library_v2',?)`, topicMetaRescore); err != nil {
		t.Fatal(err)
	}

	for pass := 0; pass < 2; pass++ {
		if err := s.store.installStarters(ctx); err != nil {
			t.Fatal(err)
		}
	}
	queue, err := s.store.rescoreQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, starter := range startertopics.Catalog {
		var id, definition, status string
		var revision, events int
		if err := db.QueryRow(`SELECT tag_id,definition,status,revision FROM topic_library WHERE origin=?`, starterOrigin+starter.Key).Scan(&id, &definition, &status, &revision); err != nil {
			t.Fatalf("%s: %v", starter.Key, err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM topic_library_event WHERE tag_id=? AND actor=?`, id, starterAuthor).Scan(&events); err != nil {
			t.Fatal(err)
		}
		wantDefinition, wantRevision, wantQueued := starter.Definition, 1, starter.Added > 1
		switch {
		case starter.Key == "agenda":
			wantDefinition = "Ours"
		case starter.Added == 1 && len(starter.Earlier) > 0:
			wantRevision, wantQueued = 2, status == topicStatusActive
		}
		if definition != wantDefinition || revision != wantRevision || events != wantRevision || (queue[id] == 1) != wantQueued {
			t.Fatalf("%s: definition %q, revision %d, %d events, queued %d", starter.Key, definition, revision, events, queue[id])
		}
	}
	if agenda := currentStarter("starter:agenda", topicDefinitionSHA("Ours")); agenda != nil {
		t.Fatal("an edited starter kept the cue rules")
	}
}

// Until the library is upgraded, a starter on its earlier wording keeps the
// cue rules instead of falling to the scorer for custom definitions.
func TestEarlierStarterWordingKeepsCueRules(t *testing.T) {
	seen := false
	for _, starter := range startertopics.Catalog {
		for _, earlier := range starter.Earlier {
			seen = true
			if got := currentStarter(starterOrigin+starter.Key, topicDefinitionSHA(earlier)); got == nil || got.Key != starter.Key {
				t.Fatalf("%s lost its rules on the earlier wording", starter.Key)
			}
		}
		if starter.Added < 1 || starter.Added > startertopics.LibraryVersion {
			t.Fatalf("%s: no library version installs it", starter.Key)
		}
	}
	if !seen {
		t.Fatal("no starter has an earlier wording")
	}
}

func TestStarterMayAskForMoreSimilarityThanTheDefault(t *testing.T) {
	strict := &startertopics.Starter{Bit: 1, Similarity: 0.66}
	plain := &startertopics.Starter{Bit: 1}
	p := topicPassage{EndMS: 10000, WordCount: 8, StarterCues: 1}
	if starterMatch(strict, p, 10000, 0.65, 0.2) || !starterMatch(strict, p, 10000, 0.66, 0.2) {
		t.Fatal("a starter's own threshold was not applied")
	}
	if !starterMatch(plain, p, 10000, 0.61, 0.2) || starterMatch(plain, p, 10000, 0.60, 0.2) {
		t.Fatal("the default threshold moved")
	}
}

// The editor, the history and the review queue say how a starter is found.
// They can only do that from what the routes serve.
func TestStarterFactsReachTheReviewer(t *testing.T) {
	s, h, topics := topicLibraryService(t, "MEETING1.opus")
	s.isAdminFn = func(context.Context, string) bool { return false }
	ctx := context.Background()
	if err := topics.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	id := func(key string) string {
		var tagID string
		if err := topics.store.db.QueryRow(`SELECT tag_id FROM topic_library WHERE origin=?`, starterOrigin+key).Scan(&tagID); err != nil {
			t.Fatal(err)
		}
		return tagID
	}
	// Both topics are pending on the caller's one checked meeting.
	seedSuggestion(t, topics, id("wrap-up"), "Wrapping up", "MEETING1.opus")
	seedSuggestion(t, topics, "tag_budget", "Budget", "MEETING1.opus")
	if _, err := topics.store.db.Exec(`UPDATE topic_suggestion SET rule=? WHERE tag_id=?`, topicReasonStarter, id("wrap-up")); err != nil {
		t.Fatal(err)
	}
	if _, err := topics.store.db.Exec(`INSERT INTO topic_evidence(opus_name,tag_id,ordinal,start_ms,end_ms,word_count,counted) VALUES('MEETING1.opus',?,1,50000,60000,9,1)`, id("wrap-up")); err != nil {
		t.Fatal(err)
	}
	edited := decodeTopic(t, topicCall(h, http.MethodPost, "/library/"+id("decisions"), "alice", `{"requestId":"r1","expectRevision":1,"definition":"Our own idea of a decision."}`))
	if edited.Starter != nil {
		t.Fatalf("an edited starter is still served as one: %+v", edited)
	}

	var library struct {
		Library []topicView `json:"library"`
	}
	if rec := topicCall(h, http.MethodGet, "", "alice", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &library) != nil {
		t.Fatalf("library: %d %s", rec.Code, rec.Body)
	}
	position := map[string]string{}
	broad := map[string]bool{}
	for _, v := range library.Library {
		broad[v.Label] = v.Broad
		if v.Starter != nil {
			position[v.Label] = v.Starter.Position
		}
	}
	if len(position) != len(startertopics.Catalog)-1 || position["Agenda"] != "opening" || position["Wrapping up"] != "closing" || position["Scheduling"] != "anywhere" || position["Decisions"] != "" {
		t.Fatalf("starter positions %v", position)
	}
	if !broad["Budget"] || broad["Wrapping up"] {
		t.Fatalf("very common: %v; a described topic on every meeting is, a starter is not", broad)
	}

	var history struct {
		Revisions []topicRevisionView `json:"revisions"`
	}
	if rec := topicCall(h, http.MethodGet, "/library/"+id("decisions")+"/history", "alice", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &history) != nil {
		t.Fatalf("history: %d %s", rec.Code, rec.Body)
	}
	if len(history.Revisions) != 2 || !history.Revisions[0].ByCassini || history.Revisions[1].ByCassini {
		t.Fatalf("who made each revision: %+v", history.Revisions)
	}

	var queue topicQueue
	if rec := reviewCall(h, http.MethodGet, "review", "alice", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &queue) != nil {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body)
	}
	passages := map[string]int{}
	for _, g := range queue.Groups {
		passages[g.Label+" "+g.Items[0].Rule] = g.Items[0].Passages
	}
	if passages["Wrapping up starter-passage"] != 2 || passages["Budget supporting-words"] != 1 {
		t.Fatalf("passages behind each suggestion: %v", passages)
	}
}

// The hourly limit is a person's: Cassini's own changes in the last hour do
// not stop the next library version from installing.
func TestStartersInstallWhateverCassiniChangedThisHour(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	for i := range maxTopicEditsPerHour {
		if _, err := s.store.db.Exec(`INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES('x',?,?,?,'{"kind":"definition"}')`, i, starterAuthor, s.store.unix()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&count); err != nil || count != len(startertopics.Catalog) {
		t.Fatalf("installed %d starters: %v", count, err)
	}
}

// Suggestions switched on while the first build of the tag index runs: the
// starters wait for the build, and the worker installs them as soon as it
// ends rather than at the next hourly reconcile.
func TestStartersWaitingForTheTagIndexInstallWhenItIsBuilt(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	store := s.store.annotationStore
	store.rebuildPending.Store(true)
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	starters := func() int {
		var n int
		if err := s.store.db.QueryRow(`SELECT count(*) FROM topic_library WHERE origin LIKE 'starter:%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := starters(); n != 0 {
		t.Fatalf("%d starters installed before the tag index was built", n)
	}
	justReconciled := time.Now()
	if s.reconcileDue(justReconciled) {
		t.Fatal("a reconcile is due while the build still runs")
	}
	store.rebuildPending.Store(false)
	if !s.reconcileDue(justReconciled) {
		t.Fatal("the end of the build does not bring the reconcile forward")
	}
	if err := s.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if n := starters(); n != len(startertopics.Catalog) {
		t.Fatalf("installed %d starters, want %d", n, len(startertopics.Catalog))
	}
	if s.reconcileDue(time.Now()) {
		t.Fatal("a reconcile is still due after the starters are installed")
	}
}
