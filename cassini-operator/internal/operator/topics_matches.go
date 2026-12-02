package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const previewMeetingLimit = 60
const previewExampleLimit = 3
const previewMatchPageSize = 20

// A draft nobody has saved is embedded for its preview: a model load, like a
// saved definition's, but one that every pause in typing can ask for.
const (
	// previewDraftBurst is how many new draft texts one person may have
	// embedded back to back, and previewDraftRefill how fast one comes back.
	// The editor asks at each pause in typing, so the burst covers writing a
	// definition; the refill is what a loop gets.
	previewDraftBurst  = 30
	previewDraftRefill = 5 * time.Second
	// A draft's vector is kept this long, in memory only, so paging through
	// its matches, Retry and typing back to an earlier wording do not run
	// the model again.
	previewDraftVectorTTL = 10 * time.Minute
	previewDraftVectors   = 64
)

// topicWorkGate admits optional model work now or not at all. ok is false
// while a recording leaves no room for it. Otherwise work derives from parent
// and is cancelled with errRecordingPriority the moment a recording starts,
// and done ends the admission.
type topicWorkGate func(parent context.Context) (work context.Context, done func(), ok bool)

// topicDraftPreviews is what the preview keeps between requests. Its zero
// value is ready to use.
type topicDraftPreviews struct {
	// gate admits a draft embed; nil means yieldToRecordings.
	gate topicWorkGate

	mu      sync.Mutex
	vectors map[draftVectorKey]draftVector
	limiter *searchRateLimiter
	// now is the clock of the vectors' lifetime; nil means time.Now.
	now func() time.Time
}

// draftVectorKey names a draft text in one vector space.
type draftVectorKey struct{ sha, modelRevision, recipeVersion string }

// draftVector is what embedding a draft gave: its vector, or that it is over
// the model's token limit.
type draftVector struct {
	vector  []float32
	tooLong bool
	at      time.Time
}

func (d *topicDraftPreviews) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *topicDraftPreviews) vector(key draftVectorKey) (draftVector, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.vectors[key]
	if ok && d.clock().Sub(v.at) >= previewDraftVectorTTL {
		delete(d.vectors, key)
		return draftVector{}, false
	}
	return v, ok
}

// keep stores a draft's vector, dropping those past their lifetime and then
// the oldest while there are more than previewDraftVectors.
func (d *topicDraftPreviews) keep(key draftVectorKey, v draftVector) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	if d.vectors == nil {
		d.vectors = map[draftVectorKey]draftVector{}
	}
	v.at = now
	d.vectors[key] = v
	for k, old := range d.vectors {
		if now.Sub(old.at) >= previewDraftVectorTTL {
			delete(d.vectors, k)
		}
	}
	for len(d.vectors) > previewDraftVectors {
		var oldest draftVectorKey
		found := false
		for k, old := range d.vectors {
			if k != key && (!found || old.at.Before(d.vectors[oldest].at)) {
				oldest, found = k, true
			}
		}
		delete(d.vectors, oldest)
	}
}

// allow says whether this person may have one more new draft embedded now,
// and how long to wait if not.
func (d *topicDraftPreviews) allow(caller string) (bool, time.Duration) {
	d.mu.Lock()
	if d.limiter == nil {
		d.limiter = &searchRateLimiter{buckets: map[string]*searchBucket{}, now: time.Now, burst: previewDraftBurst, refill: previewDraftRefill}
	}
	limiter := d.limiter
	d.mu.Unlock()
	return limiter.allow(caller)
}

// refund gives back the token allow took for an embed that gave no vector:
// the budget counts drafts the model answered, not attempts a recording,
// a deadline or a failing model cut short.
func (d *topicDraftPreviews) refund(caller string) {
	d.mu.Lock()
	limiter := d.limiter
	d.mu.Unlock()
	if limiter == nil {
		return
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if bucket, ok := limiter.buckets[strings.TrimSpace(caller)]; ok && bucket.tokens < limiter.burst {
		bucket.tokens++
	}
}

// yieldToRecordings is the gate of a draft embed: the embed starts only while
// recordings leave room for background work, and it joins the builds a
// recording that starts cancels. The check and the registration happen under
// the lock reserveRecordSlot takes, so a capture cannot start between them.
func (t *topicsService) yieldToRecordings(parent context.Context) (context.Context, func(), bool) {
	rt := t.rt
	rt.priorityMu.Lock()
	defer rt.priorityMu.Unlock()
	if rt.processingPolicy() != policyConcurrent && !rt.recordingIdleLocked() {
		return nil, nil, false
	}
	work, cancel := context.WithCancelCause(parent)
	if rt.priorityCancels == nil {
		rt.priorityCancels = map[uint64]context.CancelCauseFunc{}
	}
	rt.priorityNext++
	id := rt.priorityNext
	rt.priorityCancels[id] = cancel
	return work, func() {
		rt.priorityMu.Lock()
		delete(rt.priorityCancels, id)
		rt.priorityMu.Unlock()
		cancel(nil)
	}, true
}

type topicMatchPreview struct {
	Page      int              `json:"page"`
	PageSize  int              `json:"pageSize"`
	Checked   int              `json:"checked"`
	Available int              `json:"available"`
	Matched   int              `json:"matched"`
	Matches   []previewPassage `json:"matches"`
	Closest   []previewPassage `json:"closest"`
	// Starter says the draft was matched by a starter's cue rules: it is a
	// starter's own wording. A passage without a cue is then skipped whatever
	// the definition says.
	Starter bool `json:"starter,omitempty"`
}

type previewPassage struct {
	proposalEvidence
	opus  string
	score float64
}

// Keep just the strongest examples as each meeting is scanned. Ties keep the
// earlier result (newer meeting first, then transcript order).
func strongestPreview(rows []previewPassage, example previewPassage) []previewPassage {
	i := sort.Search(len(rows), func(i int) bool { return rows[i].score < example.score })
	if i >= previewExampleLimit {
		return rows
	}
	if len(rows) < previewExampleLimit {
		rows = append(rows, previewPassage{})
	}
	copy(rows[i+1:], rows[i:])
	rows[i] = example
	return rows
}

func (s *annotationService) previewTopicMatches(w http.ResponseWriter, r *http.Request, caller string) {
	var draft struct {
		Definition string `json:"definition"`
		TagID      string `json:"tagId"`
		Page       int    `json:"page"`
	}
	if !s.topicsOn(w, r) || !readTopicRequest(w, r, &draft) {
		return
	}
	draft.Definition = strings.TrimSpace(draft.Definition)
	if draft.Definition == "" || utf8.RuneCountInString(draft.Definition) > maxTopicDefinitionRunes {
		writeJSONError(w, http.StatusBadRequest, "invalid definition")
		return
	}
	if draft.Page < 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid page")
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	t := s.rt.topics
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	select {
	case t.previewSlot <- struct{}{}:
		defer func() { <-t.previewSlot }()
	case <-ctx.Done():
		writeJSONError(w, http.StatusServiceUnavailable, "preview-busy")
		return
	}
	if reason := t.modelPaused(ctx); reason != "" {
		writeJSONError(w, http.StatusServiceUnavailable, reason)
		return
	}
	result, err := t.matchDraft(ctx, scope, draft.Definition, draft.TagID, draft.Page)
	var limited *previewRateLimited
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int((limited.wait+time.Second-1)/time.Second)))
		writeJSONError(w, http.StatusTooManyRequests, "preview-rate-limited")
	default:
		status, code := previewRefusal(err)
		writeJSONError(w, status, code)
	}
}

var errPreviewTooLong = errors.New("definition exceeds model token limit")
var errPreviewPreparing = errors.New("preview index is preparing")

// errPreviewWaiting: a definition with no vector yet needs the model, which
// recordings and transcriptions come before.
var errPreviewWaiting = errors.New("preview waits for a recording or a transcription")

// previewRefusal is the status and code a failed preview answers with. The
// viewer words each code, and retries by itself only the ones that pass.
func previewRefusal(err error) (int, string) {
	switch {
	case errors.Is(err, errPreviewTooLong):
		return http.StatusUnprocessableEntity, "definition-too-long"
	case errors.Is(err, errPreviewWaiting):
		return http.StatusServiceUnavailable, "preview-waiting"
	case errors.Is(err, errPreviewPreparing):
		return http.StatusServiceUnavailable, "preview-preparing"
	default:
		return http.StatusServiceUnavailable, "preview-unavailable"
	}
}

// previewRateLimited: this person has had too many new drafts embedded.
type previewRateLimited struct{ wait time.Duration }

func (e *previewRateLimited) Error() string { return "too many draft previews" }

func (t *topicsService) matchDraft(ctx context.Context, scope tagScope, definition, tagID string, page int) (topicMatchPreview, error) {
	out := topicMatchPreview{PageSize: previewMatchPageSize, Matches: []previewPassage{}, Closest: []previewPassage{}}
	v, err := t.currentVersions(ctx)
	if err != nil {
		return out, err
	}
	keys, err := t.checkedPreviewMeetings(ctx, scope.visible, v)
	if err != nil {
		return out, err
	}
	out.Available = len(keys)
	if out.Available == 0 {
		return out, nil
	}
	inputs, err := t.draftScoringInputs(ctx, scope.caller, definition, tagID, v)
	if err != nil {
		return out, err
	}
	out.Starter = inputs.Topics[0].Starter != nil
	sort.SliceStable(scope.entries, func(i, j int) bool {
		a, b := scope.entries[i], scope.entries[j]
		if a.recordedAtUTC != b.recordedAtUTC {
			return a.recordedAtUTC > b.recordedAtUTC
		}
		if a.dateLabel != b.dateLabel {
			return a.dateLabel > b.dateLabel
		}
		return a.id > b.id
	})
	for _, e := range scope.entries {
		key, ok := keys[e.opusName]
		if !ok {
			continue
		}
		delete(keys, e.opusName)
		set, ok, err := t.vectors.meeting(ctx, e.opusName)
		if err != nil {
			return out, err
		}
		if !ok || set.EmbedKey != key {
			continue
		}
		out.Checked++
		out.scorePreviewMeeting(e, set.passages(), inputs)
		if out.Checked == previewMeetingLimit {
			break
		}
	}
	out.selectMatchPage(page)
	for _, group := range [][]previewPassage{out.Matches, out.Closest} {
		for i := range group {
			p := &group[i]
			p.Quote = t.rangeQuote(ctx, p.opus, p.StartMS, p.EndMS)
		}
	}
	return out, ctx.Err()
}

// Page zero is the compact preview. Rank all matches before selecting a page
// so the preview and full list agree even when scores tie across meetings.
func (out *topicMatchPreview) selectMatchPage(page int) {
	sort.SliceStable(out.Matches, func(i, j int) bool { return out.Matches[i].score > out.Matches[j].score })
	out.Matched = len(out.Matches)
	if page == 0 || out.Matched == 0 {
		out.Matches = out.Matches[:min(previewExampleLimit, out.Matched)]
		return
	}
	out.Page = min(page, 1+(out.Matched-1)/out.PageSize)
	start := (out.Page - 1) * out.PageSize
	out.Matches = out.Matches[start:min(start+out.PageSize, out.Matched)]
}

func (t *topicsService) checkedPreviewMeetings(ctx context.Context, visibleNames []string, v topicVersions) (map[string]string, error) {
	// Only read checked vector sets that still belong to the caller's catalog.
	visible, err := json.Marshal(visibleNames)
	if err != nil {
		return nil, err
	}
	rows, err := t.store.db.QueryContext(ctx, `SELECT opus_name,embed_key FROM topic_meeting WHERE state=? AND embed_key IS NOT NULL AND model_revision=?
 AND chunker_version=? AND recipe_version=? AND opus_name IN (SELECT value FROM json_each(?))`, topicStateDone, v.ModelRevision, v.ChunkerVersion, v.RecipeVersion, string(visible))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := map[string]string{}
	for rows.Next() {
		var name, key string
		if err := rows.Scan(&name, &key); err != nil {
			return nil, err
		}
		keys[name] = key
	}
	return keys, rows.Err()
}

// draftScoringInputs is the library's scoring inputs with the draft as their
// only topic. A draft worded like a saved definition uses that definition's
// vector; any other is embedded for caller, once per text.
func (t *topicsService) draftScoringInputs(ctx context.Context, caller, definition, tagID string, v topicVersions) (topicScoringInputs, error) {
	inputs, ready, err := t.store.scoringInputs(ctx, v)
	if err != nil {
		return topicScoringInputs{}, err
	}
	if !ready {
		return topicScoringInputs{}, errPreviewPreparing
	}
	topic := topicForScoring{TagID: tagID, DefinitionSHA: topicTextSHA(definition)}
	if tagID != "" {
		row, exists, err := topicByID(ctx, t.store.db, tagID)
		if err != nil {
			return topicScoringInputs{}, err
		}
		if !exists {
			return topicScoringInputs{}, sql.ErrNoRows
		}
		topic.Starter = currentStarter(row.Origin, topic.DefinitionSHA)
	}
	for _, existing := range inputs.Topics {
		if existing.DefinitionSHA != topic.DefinitionSHA {
			continue
		}
		topic.Vector = existing.Vector
		if existing.TagID == tagID {
			topic = existing
			break
		}
	}
	if topic.Vector == nil {
		key := draftVectorKey{topic.DefinitionSHA, v.ModelRevision, v.RecipeVersion}
		draft, known := t.drafts.vector(key)
		if !known {
			if draft, err = t.embedDraft(ctx, caller, definition, key, v); err != nil {
				return topicScoringInputs{}, err
			}
		}
		if draft.tooLong {
			return topicScoringInputs{}, errPreviewTooLong
		}
		topic.Vector = draft.vector
	}
	inputs.Topics = []topicForScoring{topic}
	return inputs, nil
}

// embedDraft runs the model on a draft nobody has saved and keeps the result
// for previewDraftVectorTTL, in memory only: the worker alone stores vectors,
// and only of saved definitions. Like the worker's embeds it starts only
// while no recording or build needs the machine and stops when a recording
// starts; unlike them it is asked for by a person, so each person gets a
// budget of new drafts.
func (t *topicsService) embedDraft(ctx context.Context, caller, definition string, key draftVectorKey, v topicVersions) (draftVector, error) {
	if t.buildsWaiting(ctx) {
		return draftVector{}, errPreviewWaiting
	}
	gate := t.drafts.gate
	if gate == nil {
		gate = t.yieldToRecordings
	}
	work, done, ok := gate(ctx)
	if !ok {
		return draftVector{}, errPreviewWaiting
	}
	defer done()
	// After the gate, so a preview a recording turns away costs nothing; an
	// embed that ends without a vector gives its token back.
	if allowed, wait := t.drafts.allow(caller); !allowed {
		return draftVector{}, &previewRateLimited{wait: wait}
	}
	text := topicText{Kind: topicTextDefinition, SHA: key.sha, Text: definition}
	vectors, tooLong, err := t.embedTopicTexts(work, v, []topicText{text})
	if err != nil {
		t.drafts.refund(caller)
		if errors.Is(context.Cause(work), errRecordingPriority) {
			return draftVector{}, errPreviewWaiting
		}
		return draftVector{}, err
	}
	draft := draftVector{vector: vectors[text], tooLong: len(tooLong) > 0}
	if !draft.tooLong && len(draft.vector) == 0 {
		t.drafts.refund(caller)
		return draftVector{}, errPreviewPreparing
	}
	t.drafts.keep(key, draft)
	return draft, nil
}

// Match examples use the production meeting qualification and counted spans.
// Other passages are ranked separately by cosine similarity to the draft.
func (out *topicMatchPreview) scorePreviewMeeting(e catalogHydration, passages []topicPassage, inputs topicScoringInputs) {
	topic := inputs.Topics[0]
	d := scoreMeetingTopics(passages, inputs)[0].Decision
	example := func(start, end int64, score float64) previewPassage {
		return previewPassage{proposalEvidence: proposalEvidence{MeetingID: e.id, Title: e.title, Date: e.dateLabel, RecordedAtUTC: e.recordedAtUTC, StartMS: start, EndMS: end}, opus: e.opusName, score: score}
	}
	matched := make([]bool, len(passages))
	if d.qualifies() {
		for _, span := range d.Spans {
			if !d.counts(span) {
				continue
			}
			out.Matches = append(out.Matches, example(span.StartMS, span.EndMS, span.PeakScore))
			for i := span.FirstPassage; i <= span.LastPassage; i++ {
				matched[i] = true
			}
		}
	}
	for i, p := range passages {
		if !matched[i] {
			out.Closest = strongestPreview(out.Closest, example(p.StartMS, p.EndMS, topicCosine(p.Vector, topic.Vector)))
		}
	}
}
