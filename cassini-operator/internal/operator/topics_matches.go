package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const previewMeetingLimit = 60
const previewExampleLimit = 3
const previewMatchPageSize = 20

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
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, errPreviewTooLong):
		writeJSONError(w, http.StatusUnprocessableEntity, "definition-too-long")
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	default:
		writeJSONError(w, http.StatusServiceUnavailable, "preview-unavailable")
	}
}

var errPreviewTooLong = errors.New("definition exceeds model token limit")
var errPreviewPreparing = errors.New("preview index is preparing")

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
	inputs, err := t.draftScoringInputs(ctx, definition, tagID, v)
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

func (t *topicsService) draftScoringInputs(ctx context.Context, definition, tagID string, v topicVersions) (topicScoringInputs, error) {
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
		if !t.recordingIdle() || t.buildsWaiting(ctx) {
			return topicScoringInputs{}, errPreviewPreparing
		}
		text := topicText{Kind: topicTextDefinition, SHA: topic.DefinitionSHA, Text: definition}
		vectors, tooLong, err := t.embedTopicTexts(ctx, v, []topicText{text})
		if err != nil {
			return topicScoringInputs{}, err
		}
		if len(tooLong) > 0 {
			return topicScoringInputs{}, errPreviewTooLong
		}
		topic.Vector = vectors[text]
		if len(topic.Vector) == 0 {
			return topicScoringInputs{}, errPreviewPreparing
		}
	}
	inputs.Topics = []topicForScoring{topic}
	return inputs, nil
}

// Match examples use the production meeting qualification and counted spans.
// Other passages are ranked separately by cosine similarity to the draft.
func (out *topicMatchPreview) scorePreviewMeeting(e catalogHydration, passages []topicPassage, inputs topicScoringInputs) {
	topic := inputs.Topics[0]
	d := scoreMeetingTopics(passages, inputs)[0].Decision
	example := func(start, end int64, score float64) previewPassage {
		return previewPassage{proposalEvidence: proposalEvidence{MeetingID: e.id, Title: e.title, Date: e.dateLabel, StartMS: start, EndMS: end}, opus: e.opusName, score: score}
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
