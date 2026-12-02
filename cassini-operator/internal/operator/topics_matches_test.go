package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cassini-operator/internal/operator/appapi"
)

func TestDraftPreviewUsesVisibleCurrentPassagesAndLeavesNoTopic(t *testing.T) {
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The fake CLI embeds the new draft on the fourth axis.
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	for i, name := range []string{"shown.opus", "hidden.opus", "stale.opus"} {
		seedRoomMeeting(t, s, name, "room", i+1, int64(i+1), v, uvec(0, 0, 0, 1), "sample from "+name)
		if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key=? WHERE opus_name=?`, "k"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='replaced' WHERE opus_name='stale.opus'`); err != nil {
		t.Fatal(err)
	}
	scope := tagScope{visible: []string{"shown.opus", "stale.opus"}, entries: []catalogHydration{{id: "shown", opusName: "shown.opus"}, {id: "stale", opusName: "stale.opus"}}}
	const definition = "A draft to preview"
	out, err := s.matchDraft(ctx, scope, definition, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if out.Checked != 1 || out.Available != 2 || out.Matched == 0 || len(out.Matches) == 0 || len(out.Closest) != previewExampleLimit {
		t.Fatalf("preview %+v", out)
	}
	for _, p := range out.Matches {
		if p.MeetingID != "shown" || p.Quote != "sample from shown.opus" {
			t.Fatalf("match %+v", p)
		}
	}
	for _, p := range out.Closest {
		if p.MeetingID != "shown" {
			t.Fatalf("other %+v", p)
		}
		for _, m := range out.Matches {
			if p.StartMS < m.EndMS && p.EndMS > m.StartMS {
				t.Fatalf("matched span in both groups: %+v", p)
			}
		}
	}
	if _, persisted, err := s.store.textVector(ctx, topicTextDefinition, topicTextSHA(definition), v); err != nil || persisted {
		t.Fatalf("draft persisted %v: %v", persisted, err)
	}
	for _, table := range []string{"topic_library", "topic_suggestion", "topic_verdict"} {
		var n int
		if err := s.store.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("preview changed %s: %d %v", table, n, err)
		}
	}
	cli.write("too-long", "too many")
	if _, err := s.matchDraft(ctx, scope, "too many tokens", "", 0); err != errPreviewTooLong {
		t.Fatalf("oversize draft: %v", err)
	}
}

func TestDraftPreviewPagesCoverEveryRankedMatch(t *testing.T) {
	// Equal scores keep scan order, including across page boundaries.
	all := make([]previewPassage, 43)
	for i := range all {
		all[i] = previewPassage{proposalEvidence: proposalEvidence{StartMS: int64(i)}, score: float64(i % 2)}
	}
	page := func(n int) topicMatchPreview {
		out := topicMatchPreview{PageSize: previewMatchPageSize, Matches: append([]previewPassage(nil), all...)}
		out.selectMatchPage(n)
		return out
	}
	var ranked []previewPassage
	for i := 1; i <= 3; i++ {
		p := page(i)
		if p.Matched != len(all) || p.Page != i {
			t.Fatalf("page %d: %+v", i, p)
		}
		ranked = append(ranked, p.Matches...)
	}
	if len(ranked) != len(all) {
		t.Fatalf("got %d of %d matches", len(ranked), len(all))
	}
	for i, p := range ranked {
		want := 2*i + 1
		if i >= 21 {
			want = 2 * (i - 21)
		}
		if p.StartMS != int64(want) {
			t.Fatalf("rank %d: got passage %d, want %d", i, p.StartMS, want)
		}
	}
	sample := page(0)
	if len(sample.Matches) != 3 || sample.Matches[2] != ranked[2] {
		t.Fatalf("sample: %+v", sample)
	}
	last := page(500)
	if last.Page != 3 || len(last.Matches) != 3 || last.Matches[2] != ranked[42] {
		t.Fatalf("last page: %+v", last)
	}
}

// The editor words its advice by whether the cue rules or the definition
// decided the preview.
func TestDraftPreviewSaysWhenStarterRulesApplied(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	seedRoomMeeting(t, s, "shown.opus", "room", 1, 1, v, uvec(0, 0, 0, 1), "sample")
	if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key='k' WHERE opus_name='shown.opus'`); err != nil {
		t.Fatal(err)
	}
	if err := s.store.installStarters(ctx); err != nil {
		t.Fatal(err)
	}
	var tagID, definition string
	if err := s.store.db.QueryRow(`SELECT tag_id,definition FROM topic_library WHERE origin='starter:decisions'`).Scan(&tagID, &definition); err != nil {
		t.Fatal(err)
	}
	scope := tagScope{visible: []string{"shown.opus"}, entries: []catalogHydration{{id: "shown", opusName: "shown.opus"}}}
	for text, want := range map[string]bool{definition: true, "Our own idea of a decision.": false} {
		out, err := s.matchDraft(ctx, scope, text, tagID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if out.Starter != want {
			t.Fatalf("%q: starter rules %v, want %v", text, out.Starter, want)
		}
	}
	if out, err := s.matchDraft(ctx, scope, definition, "", 0); err != nil || out.Starter {
		t.Fatalf("a new topic with a starter's words follows the cue rules: %v %v", out.Starter, err)
	}
}

// matchesFixture is the topics service behind the annotation routes, with one
// meeting the caller can read (MEETING1) and one they cannot (SECRET), both
// checked, and the fake CLI embedding every draft next to their passages.
type matchesFixture struct {
	h   http.Handler
	s   *topicsService
	cli fakeTopicsCLI
	v   topicVersions
}

func newMatchesFixture(t *testing.T) matchesFixture {
	t.Helper()
	s, cli := newTopicsTestService(t)
	ctx := context.Background()
	nc := newAnnotationsNextcloud(t, "MEETING1.opus")
	cfg := testExAppConfig(nc.url)
	cfg.PublishSink = publishSinkNextcloudFiles
	a := newAnnotationService(s.rt, cfg, log.New(io.Discard, "", 0))
	if a == nil {
		t.Fatal("no annotation service")
	}
	a.start.Do(func() {})
	mux := http.NewServeMux()
	a.register(mux)
	v, err := s.currentVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range topicControls {
		if err := s.store.putTextVector(ctx, topicTextControl, topicTextSHA(c.Definition), v, uvec(0, 0, 1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	seedRoomMeeting(t, s, "MEETING1.opus", "room", 1, 42, v, uvec(0, 0, 0, 1), "a passage anyone here may read")
	seedRoomMeeting(t, s, "SECRET.opus", "room", 2, 43, v, uvec(0, 0, 0, 1), "a passage from the hidden meeting")
	for _, name := range []string{"MEETING1.opus", "SECRET.opus"} {
		if _, err := s.store.db.Exec(`UPDATE topic_meeting SET embed_key=? WHERE opus_name=?`, "k"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	return matchesFixture{h: mux, s: s, cli: cli, v: v}
}

func (f matchesFixture) preview(caller, definition string, page int) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"definition": definition, "page": page})
	return reviewCall(f.h, http.MethodPost, "matches", caller, string(body))
}

func (f matchesFixture) embeds() int {
	n := 0
	for _, call := range f.cli.calls() {
		if call == "embed-texts" {
			n++
		}
	}
	return n
}

func TestTheMatchesRouteQuotesOnlyTheCallersMeetings(t *testing.T) {
	f := newMatchesFixture(t)
	rec := f.preview("alice", "A draft to preview", 0)
	var out topicMatchPreview
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	if out.Available != 1 || out.Checked != 1 || len(out.Matches) == 0 || !strings.Contains(rec.Body.String(), "anyone here may read") {
		t.Fatalf("the caller's meeting: %s", rec.Body)
	}
	if body := rec.Body.String(); strings.Contains(body, "SECRET") || strings.Contains(body, "hidden meeting") {
		t.Fatalf("a meeting the caller cannot read was quoted: %s", body)
	}
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"blank", `{"definition":"   "}`, http.StatusBadRequest},
		{"over-long", `{"definition":"` + strings.Repeat("a", maxTopicDefinitionRunes+1) + `"}`, http.StatusBadRequest},
		{"negative page", `{"definition":"A draft","page":-1}`, http.StatusBadRequest},
		{"unknown topic", `{"definition":"A draft","tagId":"tag_nowhere"}`, http.StatusNotFound},
	} {
		if rec := reviewCall(f.h, http.MethodPost, "matches", "alice", c.body); rec.Code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, rec.Code, rec.Body, c.code)
		}
	}
	if rec := reviewCall(f.h, http.MethodGet, "matches", "alice", ""); rec.Code == http.StatusOK {
		t.Errorf("GET matches: %d", rec.Code)
	}
}

func TestTheMatchesRouteSaysWhyItCannotPreviewNow(t *testing.T) {
	f := newMatchesFixture(t)
	// Another preview holds the one slot past this request's deadline.
	f.s.previewSlot <- struct{}{}
	body := `{"definition":"A draft to preview"}`
	req := httptest.NewRequest(http.MethodPost, "/annotations/topics/matches", strings.NewReader(body))
	ctx, cancel := context.WithTimeout(appapi.WithUserID(req.Context(), "alice"), 50*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "preview-busy") {
		t.Fatalf("slot taken: %d %s", rec.Code, rec.Body)
	}
	<-f.s.previewSlot

	// A recording has the machine: a new draft is not embedded.
	f.s.rt.cfg.RecordingPriority = true
	if !f.s.rt.reserveRecordSlot() {
		t.Fatal("no record slot")
	}
	rec = f.preview("alice", "A draft to preview", 0)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "preview-waiting") || f.embeds() != 0 {
		t.Fatalf("during a recording: %d %s, %d embeds", rec.Code, rec.Body, f.embeds())
	}
	f.s.rt.releaseRecordSlot()
	f.s.rt.cfg.RecordingIdleGrace = 0

	// The model is not ready.
	f.cli.setReady(false)
	f.s.rt.invalidateModelInventory()
	if rec := f.preview("alice", "A draft to preview", 0); rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "preview-waiting") {
		t.Fatalf("model not ready: %d %s", rec.Code, rec.Body)
	}
	f.cli.setReady(true)
	f.s.rt.invalidateModelInventory()

	// One person's loop of new drafts runs out; others and texts already
	// embedded are unaffected.
	f.s.drafts.limiter = &searchRateLimiter{buckets: map[string]*searchBucket{}, now: time.Now, burst: 2, refill: time.Hour}
	for i := range 2 {
		if rec := f.preview("alice", fmt.Sprintf("Draft number %d", i), 0); rec.Code != http.StatusOK {
			t.Fatalf("draft %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec = f.preview("alice", "Draft number 2", 0)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "preview-rate-limited") || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("third new draft: %d %s %v", rec.Code, rec.Body, rec.Header())
	}
	if rec := f.preview("alice", "Draft number 0", 1); rec.Code != http.StatusOK {
		t.Fatalf("a draft already embedded: %d %s", rec.Code, rec.Body)
	}
	if rec := f.preview("bob", "Draft number 2", 0); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("another person: %d %s", rec.Code, rec.Body)
	}
}

// Paging through a draft's matches, Retry and typing back to an earlier
// wording reuse the draft's vector; it lapses after a while and with the
// model.
func TestADraftIsEmbeddedOncePerTextForAWhile(t *testing.T) {
	f := newMatchesFixture(t)
	clock := time.Now()
	f.s.drafts.now = func() time.Time { return clock }
	for _, page := range []int{0, 1, 2, 1, 0} {
		if rec := f.preview("alice", "A draft to preview", page); rec.Code != http.StatusOK {
			t.Fatalf("page %d: %d %s", page, rec.Code, rec.Body)
		}
	}
	if n := f.embeds(); n != 1 {
		t.Fatalf("one draft text, %d embeds", n)
	}
	f.preview("alice", "Another draft", 0)
	f.preview("bob", "A draft to preview", 0)
	if n := f.embeds(); n != 2 {
		t.Fatalf("a second text, and the first for someone else: %d embeds", n)
	}
	clock = clock.Add(previewDraftVectorTTL)
	f.preview("alice", "A draft to preview", 0)
	if n := f.embeds(); n != 3 {
		t.Fatalf("after its lifetime: %d embeds", n)
	}
	// An over-long draft is remembered too.
	f.cli.write("too-long", "too many")
	for range 2 {
		if rec := f.preview("alice", "too many tokens", 0); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("over-long: %d %s", rec.Code, rec.Body)
		}
	}
	if n := f.embeds(); n != 4 {
		t.Fatalf("an over-long draft: %d embeds", n)
	}
	// Vectors of another model are not reused.
	if _, ok := f.s.drafts.vector(draftVectorKey{topicDefinitionSHA("Another draft"), "another-model", f.v.RecipeVersion}); ok {
		t.Fatal("a draft vector found under another model")
	}
}

// A search index that cannot be read leaves the preview's quotes empty, and
// the log says so once per preview, not once per passage.
func TestAPreviewLogsUnreadableQuotesOnce(t *testing.T) {
	f := newMatchesFixture(t)
	var logged bytes.Buffer
	f.s.logger = log.New(&logged, "", 0)
	if _, err := f.s.rt.searchStore.db.Exec(`ALTER TABLE segment_ref RENAME COLUMN text TO words`); err != nil {
		t.Fatal(err)
	}
	rec := f.preview("alice", "A draft to preview", 0)
	var out topicMatchPreview
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	if len(out.Matches)+len(out.Closest) < 2 {
		t.Fatalf("too few passages to tell one log line from many: %s", rec.Body)
	}
	if n := strings.Count(logged.String(), "preview quotes:"); n != 1 {
		t.Fatalf("%d log lines for one preview: %s", n, logged.String())
	}
	if strings.Contains(logged.String(), "topics: quote:") {
		t.Fatalf("a quote was logged on its own: %s", logged.String())
	}
}

func TestTheDraftVectorCacheStaysSmall(t *testing.T) {
	var d topicDraftPreviews
	clock := time.Unix(1000, 0)
	d.now = func() time.Time { return clock }
	for i := range previewDraftVectors + 10 {
		clock = clock.Add(time.Second)
		d.keep(draftVectorKey{sha: fmt.Sprint(i)}, draftVector{vector: []float32{1}})
	}
	if len(d.vectors) != previewDraftVectors {
		t.Fatalf("%d vectors kept", len(d.vectors))
	}
	if _, ok := d.vector(draftVectorKey{sha: "0"}); ok {
		t.Fatal("the oldest draft was kept")
	}
	if _, ok := d.vector(draftVectorKey{sha: fmt.Sprint(previewDraftVectors + 9)}); !ok {
		t.Fatal("the newest draft was dropped")
	}
}

// A draft embed yields to recordings like the worker's, under every
// processing policy: a recording that starts while it runs cancels it, and the
// preview says it was deferred.
func TestARecordingThatStartsStopsADraftEmbed(t *testing.T) {
	for _, policy := range []string{policyConcurrent, policyRecordingFirst, policyAuto} {
		t.Run(policy, func(t *testing.T) {
			f := newMatchesFixture(t)
			rt := f.s.rt
			rt.cfg.ProcessingPolicy = policy
			rt.cfg.RecordingIdleGrace = 0
			work, done, ok := f.s.beginUnlessRecording(context.Background())
			if !ok {
				t.Fatal("idle, the embed is admitted")
			}
			if !rt.reserveRecordSlot() {
				t.Fatal("no record slot")
			}
			if work.Err() == nil || !errors.Is(context.Cause(work), errRecordingPriority) {
				t.Fatalf("the recording did not stop the draft embed: %v", context.Cause(work))
			}
			done()
			rt.priorityMu.Lock()
			left := len(rt.priorityCancels) + len(rt.topicCancels)
			rt.priorityMu.Unlock()
			if left != 0 {
				t.Fatalf("%d cancels left registered", left)
			}
			if _, _, ok := f.s.beginUnlessRecording(context.Background()); ok {
				t.Fatal("admitted during a recording")
			}
			// The route itself turns a new draft away while the recording runs.
			rec := f.preview("alice", "A draft to preview", 0)
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "preview-waiting") || f.embeds() != 0 {
				t.Fatalf("during a recording: %d %s, %d embeds", rec.Code, rec.Body, f.embeds())
			}
			rt.releaseRecordSlot()
		})
	}
}

// A draft embed a recording stops gives back the person's budget.
func TestADraftEmbedARecordingStopsCostsNothing(t *testing.T) {
	f := newMatchesFixture(t)
	// The embed itself, cancelled by a recording under way.
	f.s.drafts.gate = func(parent context.Context) (context.Context, func(), bool) {
		work, cancel := context.WithCancelCause(parent)
		cancel(errRecordingPriority)
		return work, func() {}, true
	}
	f.s.drafts.limiter = &searchRateLimiter{buckets: map[string]*searchBucket{}, now: time.Now, burst: 1, refill: time.Hour}
	scope := tagScope{caller: "alice", visible: []string{"MEETING1.opus"}, entries: []catalogHydration{{id: "MEETING1", opusName: "MEETING1.opus"}}}
	for range 3 {
		if _, err := f.s.matchDraft(context.Background(), scope, "A draft to preview", "", 0); !errors.Is(err, errPreviewWaiting) {
			t.Fatalf("an embed a recording stopped: %v", err)
		}
	}
	if _, ok := f.s.drafts.vector(draftVectorKey{topicDefinitionSHA("A draft to preview"), f.v.ModelRevision, f.v.RecipeVersion}); ok {
		t.Fatal("a stopped embed left a vector")
	}
	// The stopped embeds cost the person nothing of a budget of one draft.
	f.s.drafts.gate = nil
	if _, err := f.s.matchDraft(context.Background(), scope, "A draft to preview", "", 0); err != nil {
		t.Fatalf("the first draft the model answers: %v", err)
	}
	var limited *previewRateLimited
	if _, err := f.s.matchDraft(context.Background(), scope, "Another draft", "", 0); !errors.As(err, &limited) {
		t.Fatalf("the budget of one draft is spent: %v", err)
	}
}
