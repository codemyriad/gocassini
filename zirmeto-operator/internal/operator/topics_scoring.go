package operator

import (
	"zirmeto-annotations/startertopics"

	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Scoring a meeting against the library and storing the outcome
// (docs/proposals/automatic-tagging, "Scoring"). Vectors are read and scores
// computed outside any annotations transaction; one short transaction then
// writes one meeting's rows.

// Text vector kinds in topic_text_vector.
const (
	topicTextDefinition = "definition"
	topicTextControl    = "control"
)

// topicTextSHA keys a definition or control by its text.
func topicTextSHA(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

// topicVersions are the CLI's current versions (`zirmeto-nc topics versions`).
type topicVersions struct {
	ModelRevision   string `json:"modelRevision"`
	ChunkerVersion  string `json:"chunkerVersion"`
	RecipeVersion   string `json:"recipeVersion"`
	DetectorVersion string `json:"detectorVersion"`
}

// embedKey is the key the CLI gives a transcript with this payload digest
// under these versions (topics.EmbedKey in the recorder; change both).
func (v topicVersions) embedKey(payloadSHA256 string) string {
	sum := sha256.Sum256([]byte(payloadSHA256 + "\n" + v.ModelRevision + "\n" + v.ChunkerVersion + "\n" + v.RecipeVersion))
	return hex.EncodeToString(sum[:])
}

func (s *topicsStore) textVector(ctx context.Context, kind, sha string, v topicVersions) ([]float32, bool, error) {
	var blob []byte
	err := s.db.QueryRowContext(ctx, `SELECT vector FROM topic_text_vector WHERE kind=? AND sha=? AND model_revision=? AND recipe_version=?`, kind, sha, v.ModelRevision, v.RecipeVersion).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	vector, err := decodeTopicVector(blob)
	return vector, err == nil, err
}

func (s *topicsStore) putTextVector(ctx context.Context, kind, sha string, v topicVersions, vector []float32) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO topic_text_vector(kind,sha,model_revision,recipe_version,vector) VALUES(?,?,?,?,?)
 ON CONFLICT(kind,sha,model_revision,recipe_version) DO UPDATE SET vector=excluded.vector`, kind, sha, v.ModelRevision, v.RecipeVersion, encodeTopicVector(vector))
	return err
}

// topicText is a text that needs a vector: a control or a definition.
type topicText struct {
	Kind, SHA, Text string
}

// missingTextVectors lists the controls and active definitions with no vector
// for the current versions.
func (s *topicsStore) missingTextVectors(ctx context.Context, v topicVersions) ([]topicText, error) {
	var want []topicText
	for _, c := range topicControls {
		want = append(want, topicText{topicTextControl, topicTextSHA(c.Definition), c.Definition})
	}
	definitions, err := queryTopicRows(ctx, s.db, func(scan func(...any) error) (topicText, error) {
		t := topicText{Kind: topicTextDefinition}
		err := scan(&t.SHA, &t.Text)
		return t, err
	}, `SELECT DISTINCT definition_sha,definition FROM topic_library WHERE status='active'`)
	if err != nil {
		return nil, err
	}
	want = append(want, definitions...)
	var missing []topicText
	for _, t := range want {
		_, ok, err := s.textVector(ctx, t.Kind, t.SHA, v)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, t)
		}
	}
	return missing, nil
}

// topicForScoring is an active library topic with its definition vector.
type topicForScoring struct {
	Starter       *startertopics.Starter
	TagID         string
	LabelFolded   string
	DefinitionSHA string
	Vector        []float32
	// Params are the global constants with the topic's fitted gate, if it
	// has one; ScorerKey names them.
	Params    topicScorerParams
	ScorerKey string
}

// params are the topic's scorer constants; a topic built without them gets
// the global ones.
func (t topicForScoring) params() topicScorerParams {
	if t.Params == (topicScorerParams{}) {
		return topicScorerDefaults
	}
	return t.Params
}

// scorerKey names the topic's constants.
func (t topicForScoring) scorerKey() string {
	if t.ScorerKey == "" {
		return topicScorerKeyFor(t.params())
	}
	return t.ScorerKey
}

// topicScoringInputs is everything a meeting is scored against.
type topicScoringInputs struct {
	Versions  topicVersions
	Controls  [][]float32
	Topics    []topicForScoring
	ScorerKey string
}

// scoringInputs loads the controls and every active topic that has a vector
// for the current versions. ready is false until every control has one: no
// meeting is scored before then.
func (s *topicsStore) scoringInputs(ctx context.Context, v topicVersions) (topicScoringInputs, bool, error) {
	in := topicScoringInputs{Versions: v, ScorerKey: topicsScorerKey()}
	if v.ModelRevision == "" {
		return in, false, nil
	}
	for _, c := range topicControls {
		vector, ok, err := s.textVector(ctx, topicTextControl, topicTextSHA(c.Definition), v)
		if err != nil || !ok {
			return in, false, err
		}
		in.Controls = append(in.Controls, vector)
	}
	topics, err := queryTopicRows(ctx, s.db, func(scan func(...any) error) (topicForScoring, error) {
		var t topicForScoring
		var blob []byte
		var origin string
		if err := scan(&t.TagID, &t.LabelFolded, &t.DefinitionSHA, &origin, &blob); err != nil {
			return t, err
		}
		var err error
		if t.Vector, err = decodeTopicVector(blob); err != nil {
			return t, err
		}
		t.Starter = currentStarter(origin, t.DefinitionSHA)
		t.Params, t.ScorerKey = topicScorerDefaults, in.ScorerKey
		return t, nil
	}, `SELECT l.tag_id,l.label_folded,l.definition_sha,l.origin,t.vector FROM topic_library l
 JOIN topic_text_vector t ON t.kind=? AND t.sha=l.definition_sha AND t.model_revision=? AND t.recipe_version=?
 WHERE l.status='active' ORDER BY l.tag_id`, topicTextDefinition, v.ModelRevision, v.RecipeVersion)
	if err != nil {
		return in, false, err
	}
	in.Topics = append(in.Topics, topics...)
	gates, err := topicGates(ctx, s.db)
	if err != nil {
		return in, false, err
	}
	for i, t := range in.Topics {
		if g, ok := gates[t.TagID]; t.Starter == nil && ok && g.appliesTo(t, v) {
			in.Topics[i].Params.Threshold, in.Topics[i].Params.Margin = g.Threshold, g.Margin
			in.Topics[i].ScorerKey = topicScorerKeyFor(in.Topics[i].Params)
		}
	}
	return in, true, nil
}

// topicMeetingScore is one topic's outcome for one meeting.
type topicMeetingScore struct {
	Topic    topicForScoring
	Decision topicDecision
}

// scoreMeetingTopics scores every topic for one meeting's passages.
func scoreMeetingTopics(passages []topicPassage, in topicScoringInputs) []topicMeetingScore {
	out, _ := scoreMeetingTopicsUntil(context.Background(), passages, in, nil)
	return out
}

// scoreMeetingTopicsUntil scores every topic for one meeting's passages, and
// stops between two topics once ctx is done: a recording that starts while
// a long meeting is scored against a large library takes the CPU back at
// once, not after the last topic. A recording that starts during the last
// topic is not seen here: the caller writes the scores under ctx, so it
// stops the write. before, when set, runs as each topic starts to be
// scored, after the check.
func scoreMeetingTopicsUntil(ctx context.Context, passages []topicPassage, in topicScoringInputs, before func(i int)) ([]topicMeetingScore, error) {
	out := make([]topicMeetingScore, 0, len(in.Topics))
	for i, t := range in.Topics {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if before != nil {
			before(i)
		}
		var decision topicDecision
		if t.Starter != nil {
			decision = scoreStarter(passages, t, in.Controls)
		} else {
			decision = scoreTopic(passages, t.Vector, in.Controls, t.params())
		}
		out = append(out, topicMeetingScore{Topic: t, Decision: decision})
	}
	return out, nil
}

// topicEmbedResult is what one embed produced, as the CLI's header says.
type topicEmbedResult struct {
	EmbedKey           string
	PayloadSHA256      string
	Language           string
	LanguageConfidence float64
	DetectorVersion    string
	Passages           int
	Tokens             int
	Versions           topicVersions
}

// finishMeeting records a scored meeting: suggestions, direct verdicts and the
// work row, in one transaction. Nothing is written when the claim was lost,
// when the meeting was retired, or when a publish arrived meanwhile (the row
// is queued again instead).
func (s *topicsStore) finishMeeting(ctx context.Context, row topicMeetingRow, generation string, result topicEmbedResult, scores []topicMeetingScore) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		ok, requeued, err := s.finishClaim(ctx, tx, row)
		if err != nil || !ok {
			return err
		}
		if requeued {
			// The vectors stay in the sidecar under their key, so the next run
			// skips the embed when the transcript did not change.
			_, err := tx.ExecContext(ctx, `UPDATE topic_meeting SET embed_key=?,payload_sha256=? WHERE meeting_id=?`, result.EmbedKey, result.PayloadSHA256, row.OpusName)
			return err
		}
		if err := s.notRetired(ctx, row.OpusName); err != nil {
			return err
		}
		// A topic edited, retired or given a new gate while this meeting was
		// scored keeps nothing from this run. Its own rescore may already have
		// passed this meeting, which was not done yet, so it is queued again:
		// once this commits the meeting is done and the rescore covers it.
		current, err := currentScoresTx(ctx, tx, scores, result.Versions)
		if err != nil {
			return err
		}
		if len(current) < len(scores) {
			kept := make(map[string]bool, len(current))
			for _, sc := range current {
				kept[sc.Topic.TagID] = true
			}
			for _, sc := range scores {
				if kept[sc.Topic.TagID] {
					continue
				}
				if err := addRescoreTx(ctx, tx, sc.Topic.TagID); err != nil {
					return err
				}
			}
		}
		if err := s.applyScores(ctx, tx, row.OpusName, result.PayloadSHA256, current); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE topic_meeting SET state=?,claim=NULL,reason='',last_error='',attempts=0,retry_at=0,finished_at=?,
 embed_key=?,payload_sha256=?,language=?,language_confidence=?,detector_version=?,vectors_generation=?,scorer_key=?,
 model_revision=?,chunker_version=?,recipe_version=?,passages=?,tokens=? WHERE meeting_id=?`,
			topicStateDone, s.unix(), result.EmbedKey, result.PayloadSHA256, result.Language, result.LanguageConfidence, result.DetectorVersion,
			generation, topicsScorerKey(), result.Versions.ModelRevision, result.Versions.ChunkerVersion, result.Versions.RecipeVersion,
			result.Passages, result.Tokens, row.OpusName)
		return err
	})
}

// applyScores writes one meeting's suggestions inside tx. A topic with a
// verdict is left alone; a topic the meeting already carries (by its tag, an
// alias, or its label as the library holds it now) gets a direct confirmed
// verdict; a decided suggestion is never touched.
func (s *topicsStore) applyScores(ctx context.Context, tx *sql.Tx, name, payload string, scores []topicMeetingScore) error {
	carried, err := carriedTopicTags(ctx, tx, name)
	if err != nil {
		return err
	}
	now := s.unix()
	for _, sc := range scores {
		t := sc.Topic
		var verdict string
		err := tx.QueryRowContext(ctx, `SELECT verdict FROM topic_verdict WHERE meeting_id=? AND tag_id=?`, name, t.TagID).Scan(&verdict)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// The label is matched as it is now, not as it was when the library
		// was read for scoring: a topic renamed meanwhile must not be
		// confirmed on a tag that carries its old name. A label is not a
		// scoring input, so the scores stay good under the new one.
		if err := tx.QueryRowContext(ctx, `SELECT label_folded FROM topic_library WHERE tag_id=?`, t.TagID).Scan(&t.LabelFolded); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if has, err := carried.has(ctx, tx, t); err != nil {
			return err
		} else if has {
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_verdict(meeting_id,tag_id,verdict,source,at,payload_sha256,definition_sha,scorer_key) VALUES(?,?,?,?,?,?,?,?)`,
				name, t.TagID, topicVerdictConfirmed, topicVerdictSourceDirect, now, payload, t.DefinitionSHA, t.scorerKey()); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE meeting_id=? AND tag_id=? AND state=?`, topicSuggestionWithdrawn, now, name, t.TagID, topicSuggestionPending); err != nil {
				return err
			}
			continue
		}
		var state string
		err = tx.QueryRowContext(ctx, `SELECT state FROM topic_suggestion WHERE meeting_id=? AND tag_id=?`, name, t.TagID).Scan(&state)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if state == topicSuggestionDecided {
			continue
		}
		d := sc.Decision
		if !d.qualifies() {
			if exists && state == topicSuggestionPending {
				if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE meeting_id=? AND tag_id=?`, topicSuggestionWithdrawn, now, name, t.TagID); err != nil {
					return err
				}
			}
			continue
		}
		words, peak, minMargin := topicDecisionSummary(d)
		rule := "supporting-words"
		if d.Reason == topicReasonStrong {
			rule = "short-strong"
		} else if d.Reason == topicReasonStarter {
			rule = topicReasonStarter
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_suggestion(meeting_id,tag_id,state,rule,support_words,peak,min_margin,definition_sha,scorer_key,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(meeting_id,tag_id) DO UPDATE SET state=excluded.state,rule=excluded.rule,support_words=excluded.support_words,
 peak=excluded.peak,min_margin=excluded.min_margin,definition_sha=excluded.definition_sha,scorer_key=excluded.scorer_key,updated_at=excluded.updated_at`,
			name, t.TagID, topicSuggestionPending, rule, words, peak, minMargin, t.DefinitionSHA, t.scorerKey(), now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM topic_evidence WHERE meeting_id=? AND tag_id=?`, name, t.TagID); err != nil {
			return err
		}
		for i, span := range d.Spans {
			counted := d.counts(span)
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_evidence(meeting_id,tag_id,ordinal,start_ms,end_ms,word_count,counted) VALUES(?,?,?,?,?,?,?)`,
				name, t.TagID, i, span.StartMS, span.EndMS, span.WordCount, counted); err != nil {
				return err
			}
		}
	}
	return nil
}

// topicDecisionSummary is a qualifying decision's supporting words (those that
// count toward its rule), peak score and lowest margin.
func topicDecisionSummary(d topicDecision) (words int, peak, minMargin float64) {
	first := true
	for _, span := range d.Spans {
		if !d.counts(span) {
			continue
		}
		words += span.WordCount
		if first || span.PeakScore > peak {
			peak = span.PeakScore
		}
		if first || span.MinMargin < minMargin {
			minMargin = span.MinMargin
		}
		first = false
	}
	return words, peak, minMargin
}

// topicCarried is what tags a meeting's desired annotations carry: a mark not
// uploaded yet counts.
type topicCarried struct {
	ids    map[string]bool
	labels map[string]bool
}

// has says whether the meeting carries the topic: its tag, a tag with its
// label, or a tag the topic was confirmed under as an alias. A failed read of
// the aliases is an error, never "not carried".
func (c topicCarried) has(ctx context.Context, tx *sql.Tx, t topicForScoring) (bool, error) {
	if c.ids[t.TagID] || c.labels[t.LabelFolded] {
		return true, nil
	}
	aliases, err := queryTopicRows(ctx, tx, scanTopicString, `SELECT alias_tag_id FROM topic_tag_alias WHERE tag_id=?`, t.TagID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(aliases, func(alias string) bool { return c.ids[alias] }), nil
}

// settleCarriedSuggestions applies scoring's first rule to a meeting whose
// tags just changed: a pending suggestion of a topic the meeting now carries
// (someone tagged it by hand) becomes a direct confirmation, as if the scorer
// had found the tag there.
func settleCarriedSuggestions(ctx context.Context, tx *sql.Tx, name string, now int64) error {
	type pending struct{ tagID, label, definition, scorer string }
	open, err := queryTopicRows(ctx, tx, func(scan func(...any) error) (pending, error) {
		var p pending
		err := scan(&p.tagID, &p.label, &p.definition, &p.scorer)
		return p, err
	}, `SELECT s.tag_id,l.label_folded,s.definition_sha,s.scorer_key FROM topic_suggestion s
 JOIN topic_library l ON l.tag_id=s.tag_id WHERE s.meeting_id=? AND s.state=?`, name, topicSuggestionPending)
	if err != nil || len(open) == 0 {
		return err
	}
	carried, err := carriedTopicTags(ctx, tx, name)
	if err != nil {
		return err
	}
	var payload sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT payload_sha256 FROM topic_meeting WHERE meeting_id=?`, name).Scan(&payload); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, p := range open {
		if has, err := carried.has(ctx, tx, topicForScoring{TagID: p.tagID, LabelFolded: p.label}); err != nil {
			return err
		} else if !has {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO topic_verdict(meeting_id,tag_id,verdict,source,at,payload_sha256,definition_sha,scorer_key) VALUES(?,?,?,?,?,?,?,?)`,
			name, p.tagID, topicVerdictConfirmed, topicVerdictSourceDirect, now, payload, p.definition, p.scorer); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE meeting_id=? AND tag_id=? AND state=?`, topicSuggestionWithdrawn, now, name, p.tagID, topicSuggestionPending); err != nil {
			return err
		}
	}
	return nil
}

// carriedTopicTags reads the tags with at least one mark in the meeting's
// desired snapshot, or in its indexed projection when it has none.
func carriedTopicTags(ctx context.Context, tx *sql.Tx, name string) (topicCarried, error) {
	c := topicCarried{ids: map[string]bool{}, labels: map[string]bool{}}
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT s.result_json FROM annotation_head h JOIN annotation_snapshot s ON s.id=h.desired WHERE h.meeting_id=?`, name).Scan(&data)
	if err == nil {
		var result annotateResult
		if err := json.Unmarshal(data, &result); err != nil {
			return c, err
		}
		var doc projectedDocument
		if len(result.Annotations) > 0 && string(result.Annotations) != "null" {
			if err := json.Unmarshal(result.Annotations, &doc); err != nil {
				return c, err
			}
		}
		marked := map[string]bool{}
		for _, item := range doc.Items {
			marked[item.TagID] = true
		}
		for _, tag := range doc.Tags {
			if marked[tag.ID] {
				c.ids[tag.ID] = true
				c.labels[foldTagLabel(tag.Label)] = true
			}
		}
		return c, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return c, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT t.tag_id,t.label_folded FROM annotation_tag t JOIN annotation_item i ON i.meeting_id=t.meeting_id AND i.tag_id=t.tag_id WHERE t.meeting_id=?`, name)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return c, err
		}
		c.ids[id] = true
		c.labels[label] = true
	}
	return c, rows.Err()
}
