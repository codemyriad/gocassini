package operator

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Per-topic thresholds (docs/proposals/automatic-tagging, "In production"):
// once a topic has enough verdicts on its current definition, its Threshold
// and Margin are fitted to them, and kept only when leave-one-meeting-out
// validation says they decide those verdicts clearly better than the global
// gate and than ignoring the score. The fit lives in topic_meta and in the
// topic's scorer key, so a change rescores the topic from stored vectors.

const (
	topicGateMinVerdicts   = 20
	topicGateMinRejections = 5
	// A fitted gate must still suggest this share of the meetings people
	// confirmed: a gate that decides more verdicts right by hiding what
	// people wanted is switching the topic off.
	topicGateMinConfirmedKept = 0.8
	topicGateMetaPrefix       = "topic_gate:"
	// A topic is refitted at most this often while only its verdicts change.
	topicGateRefitSeconds = 3600
	// topicGateRule names the acceptance test of fitTopicGate. A stored gate
	// fitted under another rule is fitted again as a topic's first fit.
	topicGateRule = 2
	// The strictest gate a fit may choose, in hundredths: a threshold of
	// 0.80 and a margin of 0.12.
	topicGateMaxThreshold = 80
	topicGateMaxMargin    = 12
)

// topicGateGrid are the gates a fit chooses from, in steps of 0.01: both
// cutoffs start at the global gate and only grow stricter, because verdicts
// on surfaced suggestions cannot validate newly admitted meetings.
var topicGateGrid = func() [][2]float64 {
	var grid [][2]float64
	for t := int(math.Round(topicScorerDefaults.Threshold * 100)); t <= topicGateMaxThreshold; t++ {
		for m := int(math.Round(topicScorerDefaults.Margin * 100)); m <= topicGateMaxMargin; m++ {
			grid = append(grid, [2]float64{float64(t) / 100, float64(m) / 100})
		}
	}
	return grid
}()

// topicGate is a topic's fit, stored as JSON under topic_gate:<tag id>.
// Threshold and Margin are the global ones when the fit did not beat them.
type topicGate struct {
	Threshold     float64 `json:"threshold"`
	Margin        float64 `json:"margin"`
	DefinitionSHA string  `json:"definitionSha"`
	ModelRevision string  `json:"modelRevision"`
	RecipeVersion string  `json:"recipeVersion"`
	// The global scorer it was fitted against: a change to it voids the fit.
	GlobalKey string `json:"globalKey"`
	// The topic's review verdicts when it was fitted (a digest of the set
	// and its counts), and how many of them had vectors and were used.
	VerdictsDigest string `json:"verdictsDigest"`
	Verdicts       int    `json:"verdicts"`
	Rejections     int    `json:"rejections"`
	Samples        int    `json:"samples"`
	// Share of those verdicts the fitted gate decides right when each
	// meeting is left out of its own fit, and the global gate's share.
	HeldOutAccuracy float64 `json:"heldOutAccuracy"`
	GlobalAccuracy  float64 `json:"globalAccuracy"`
	// The best share an answer that ignores the score reaches (the global
	// gate, suggesting every meeting, suggesting none), and the share of
	// confirmed meetings this gate still suggests.
	TrivialAccuracy float64 `json:"trivialAccuracy"`
	ConfirmedKept   float64 `json:"confirmedKept"`
	FittedAt        int64   `json:"fittedAt"`
	// The topicGateRule it was fitted under.
	Rule int `json:"rule,omitempty"`
}

// fitted says whether the gate differs from the global one.
func (g topicGate) fitted() bool {
	return g.Threshold != topicScorerDefaults.Threshold || g.Margin != topicScorerDefaults.Margin
}

// appliesTo says whether the gate was fitted on this definition and vector
// space; a definition edit or a model change voids it.
func (g topicGate) appliesTo(t topicForScoring, v topicVersions) bool {
	fittedIn := topicVersions{ModelRevision: g.ModelRevision, RecipeVersion: g.RecipeVersion}
	return g.DefinitionSHA == t.DefinitionSHA && fittedIn.sameSpace(v) && g.GlobalKey == topicsScorerKey()
}

// topicScorerKeyFor is a topic's scorer key: the global key, with its fitted
// gate folded in when it has one.
func topicScorerKeyFor(p topicScorerParams) string {
	if p.Threshold == topicScorerDefaults.Threshold && p.Margin == topicScorerDefaults.Margin {
		return topicsScorerKey()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\n%g\n%g", topicsScorerKey(), p.Threshold, p.Margin)))
	return hex.EncodeToString(sum[:])
}

// topicGateSample is one verdict: a meeting's passages, scored for the topic
// against the global gate, and whether people said the topic is in it.
type topicGateSample struct {
	Meeting  string
	Passages []topicPassageScore
	Positive bool
}

// topicGateMinGain is how many more verdicts a gate must decide right than
// what it is compared with, to count as better rather than as luck.
//
// Trying every gate of the grid finds one that is a few verdicts ahead of
// ignoring the score even when the score says nothing about the verdicts.
// Sorted by score, such verdicts are a random walk, and the best gate's lead
// is how far the walk strays past its two ends. That is rarely more than a
// when a*(a+|confirms-rejections|) reaches the number of verdicts: about the
// square root of the count for a topic confirmed as often as rejected, and
// less the more the verdicts lean one way. The gain is the smallest such a,
// and never under four. On verdicts drawn with no relation to the score, a
// fit is then accepted in a few samples in a hundred at most, at any balance
// (TestAGateIsNotFittedToVerdictsTheScoreDoesNotExplain).
func topicGateMinGain(confirms, rejections int) int {
	lean := max(confirms-rejections, rejections-confirms)
	gain := 4
	for gain*(gain+lean) < confirms+rejections {
		gain++
	}
	return gain
}

// fitTopicGate chooses a gate for one topic from its verdicts. Each grid gate
// is scored by how many verdicts it decides right; ties go to the gate
// nearest the global one. The fit is validated by leaving each meeting out:
// the gate chosen without it must decide it.
//
// Every verdict is on a meeting that was suggested, so "suggest less" decides
// more of them right for any topic people reject more often than they
// confirm, whether or not the score tells the two apart. A fit is therefore
// accepted only when its held-out verdicts beat, by topicGateMinGain, the
// global gate and both answers that ignore the score (suggest every meeting,
// suggest none), and when it still suggests topicGateMinConfirmedKept of the
// meetings people confirmed.
//
// held is the gate the topic scores under now. Once a fit is accepted it
// stays until the verdicts turn against it (it no longer beats the global
// gate, or it hides too many confirmed meetings) or another accepted fit
// decides topicGateMinGain more verdicts: each change of gate withdraws and
// restores suggestions people are reviewing, so a gate must not follow every
// small difference between two refits.
func fitTopicGate(ctx context.Context, samples []topicGateSample, held topicScorerParams) (topicGate, error) {
	global := topicScorerDefaults
	gate := topicGate{Threshold: global.Threshold, Margin: global.Margin, Samples: len(samples), Rule: topicGateRule}
	if len(samples) == 0 {
		return gate, nil
	}
	// suggests[g][i]: grid gate g suggests the topic for sample i. The last
	// two rows are the global gate and the held one.
	globalRow, heldRow := len(topicGateGrid), len(topicGateGrid)+1
	suggests := make([][]bool, heldRow+1)
	for g := range suggests {
		suggests[g] = make([]bool, len(samples))
	}
	confirms := 0
	for i, s := range samples {
		if err := ctx.Err(); err != nil {
			return gate, err
		}
		p := global
		for g, cut := range topicGateGrid {
			p.Threshold, p.Margin = cut[0], cut[1]
			suggests[g][i] = decideTopic(s.Passages, p).qualifies()
		}
		suggests[globalRow][i] = decideTopic(s.Passages, global).qualifies()
		suggests[heldRow][i] = decideTopic(s.Passages, held).qualifies()
		if s.Positive {
			confirms++
		}
	}
	// tally counts the verdicts a gate decides right and the confirmed
	// meetings it still suggests.
	tally := func(g int) (right, kept int) {
		for i, s := range samples {
			if suggests[g][i] == s.Positive {
				right++
			}
			if suggests[g][i] && s.Positive {
				kept++
			}
		}
		return right, kept
	}
	keepsConfirmed := func(kept int) bool {
		return float64(kept) >= topicGateMinConfirmedKept*float64(confirms)
	}
	totals := make([]int, len(topicGateGrid))
	for g := range topicGateGrid {
		totals[g], _ = tally(g)
	}
	byMeeting := map[string][]int{}
	for i, s := range samples {
		byMeeting[s.Meeting] = append(byMeeting[s.Meeting], i)
	}
	best := func(without []int) int {
		chosen, chosenRight := -1, -1
		for g := range topicGateGrid {
			n := totals[g]
			for _, i := range without {
				if suggests[g][i] == samples[i].Positive {
					n--
				}
			}
			if n > chosenRight || (n == chosenRight && topicGateDistance(g) < topicGateDistance(chosen)) {
				chosen, chosenRight = g, n
			}
		}
		return chosen
	}
	heldOut := 0
	for _, members := range byMeeting {
		g := best(members)
		for _, i := range members {
			if suggests[g][i] == samples[i].Positive {
				heldOut++
			}
		}
	}
	globalRight, _ := tally(globalRow)
	rejections := len(samples) - confirms
	trivial := max(globalRight, confirms, rejections)
	n := float64(len(samples))
	gate.Rejections = rejections
	gate.HeldOutAccuracy, gate.GlobalAccuracy, gate.TrivialAccuracy = float64(heldOut)/n, float64(globalRight)/n, float64(trivial)/n

	chosen := best(nil)
	chosenRight, chosenKept := tally(chosen)
	gain := topicGateMinGain(confirms, rejections)
	accepted := heldOut-trivial >= gain && keepsConfirmed(chosenKept)
	use := func(threshold, margin float64, kept int) {
		gate.Threshold, gate.Margin = threshold, margin
		if confirms > 0 {
			gate.ConfirmedKept = float64(kept) / float64(confirms)
		}
	}
	_, globalKept := tally(globalRow)
	use(global.Threshold, global.Margin, globalKept)
	heldRight, heldKept := tally(heldRow)
	heldFitted := held.Threshold != global.Threshold || held.Margin != global.Margin
	heldStands := heldFitted && heldRight > globalRight && keepsConfirmed(heldKept)
	switch {
	case accepted && (!heldStands || chosenRight-heldRight >= gain):
		use(topicGateGrid[chosen][0], topicGateGrid[chosen][1], chosenKept)
	case heldStands:
		use(held.Threshold, held.Margin, heldKept)
	}
	return gate, nil
}

// topicGateDistance is how far a grid gate is from the global one; -1 (none
// chosen yet) is the farthest.
func topicGateDistance(g int) float64 {
	if g < 0 {
		return math.Inf(1)
	}
	return math.Abs(topicGateGrid[g][0]-topicScorerDefaults.Threshold) + math.Abs(topicGateGrid[g][1]-topicScorerDefaults.Margin)
}

// topicGates reads every stored gate by tag id.
func topicGates(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]topicGate, error) {
	rows, err := q.QueryContext(ctx, `SELECT key,value FROM topic_meta WHERE key LIKE ?`, topicGateMetaPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := map[string]topicGate{}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var g topicGate
		if json.Unmarshal([]byte(raw), &g) == nil {
			gates[strings.TrimPrefix(key, topicGateMetaPrefix)] = g
		}
	}
	return gates, rows.Err()
}

// fitGates refits every active topic whose verdicts on its current
// definition changed since its last fit, and drops fits a definition edit or
// a model change voided. A topic whose effective gate changes is queued for
// a rescore. Vectors are read outside any annotations transaction.
func (t *topicsService) fitGates(ctx context.Context, versions topicVersions) error {
	inputs, ready, err := t.store.scoringInputs(ctx, versions)
	if err != nil || !ready {
		return err
	}
	gates, err := topicGates(ctx, t.store.db)
	if err != nil {
		return err
	}
	reviewed, err := t.gateVerdicts(ctx, versions)
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, topic := range inputs.Topics {
		if topic.Starter != nil {
			continue
		}
		active[topic.TagID] = true
		if ctx.Err() != nil {
			return ctx.Err()
		}
		verdicts := reviewed[topicGateVerdictKey{topic.TagID, topic.DefinitionSHA}]
		digest, rejections, embedded := topicVerdictsDigest(verdicts)
		old, had := gates[topic.TagID]
		// before is the gate the topic scores under now; held is the one a
		// refit may keep.
		before, held := topicScorerDefaults, topicScorerDefaults
		if had && old.appliesTo(topic, versions) {
			before.Threshold, before.Margin = old.Threshold, old.Margin
			if old.Rule == topicGateRule {
				held = before
				// Refit when the verdicts changed, or one of their meetings
				// gained or lost its vectors, at most once per
				// topicGateRefitSeconds. A meeting that cannot be embedded
				// does not keep its topic refitting.
				current := old.VerdictsDigest == digest && old.Samples >= embedded
				if current || t.store.unix()-old.FittedAt < topicGateRefitSeconds {
					continue
				}
			}
		}
		if len(verdicts) < topicGateMinVerdicts || rejections < topicGateMinRejections {
			if had {
				if err := t.setGate(ctx, topic.TagID, nil, before != topicScorerDefaults); err != nil {
					return err
				}
			}
			continue
		}
		samples, err := t.gateSamples(ctx, topic, inputs.Controls, verdicts, versions)
		if err != nil {
			return err
		}
		sampleRejections := 0
		for _, s := range samples {
			if !s.Positive {
				sampleRejections++
			}
		}
		gate := topicGate{Threshold: topicScorerDefaults.Threshold, Margin: topicScorerDefaults.Margin, Samples: len(samples), Rule: topicGateRule}
		// The minimums hold for the verdicts that can be scored: right
		// after a model change, few meetings have vectors in the new space.
		if len(samples) >= topicGateMinVerdicts && sampleRejections >= topicGateMinRejections {
			if gate, err = fitTopicGate(ctx, samples, held); err != nil {
				return err
			}
		}
		gate.GlobalKey, gate.VerdictsDigest, gate.Verdicts, gate.Rejections = topicsScorerKey(), digest, len(verdicts), rejections
		gate.DefinitionSHA, gate.ModelRevision, gate.RecipeVersion = topic.DefinitionSHA, versions.ModelRevision, versions.RecipeVersion
		gate.FittedAt = t.store.unix()
		changed := before.Threshold != gate.Threshold || before.Margin != gate.Margin
		if err := t.setGate(ctx, topic.TagID, &gate, changed); err != nil {
			return err
		}
		if changed {
			// No verdict count or accuracy: the log reaches administrators,
			// who see no verdicts.
			t.logf("topic %s: gate now %.2f/%.2f", topic.TagID, gate.Threshold, gate.Margin)
		}
	}
	for id := range gates {
		if !active[id] {
			// Retired or merged: its gate goes with it.
			if err := t.setGate(ctx, id, nil, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// topicGateVerdict is one review verdict a fit learns from.
type topicGateVerdict struct {
	Meeting  string
	Positive bool
	// Embedded says the meeting is checked in the current vector space, so
	// its vectors can be scored.
	Embedded bool
}

// topicGateVerdictKey names the verdicts on one definition of one topic.
type topicGateVerdictKey struct{ TagID, DefinitionSHA string }

// gateVerdicts reads, for every active topic, the verdicts on its current
// definition that came from reviewing its own suggestions, in one pass over
// topic_verdict: the table has no index by topic, and this runs on every
// worker pass. Direct confirms (the meeting already carried the tag) are left
// out: they cover every score, while rejections only cover scores that were
// suggested, so they would pull every fit toward a looser gate no one has
// checked. Rejections copied by a merge are left out too: the merged topic's
// confirms are not copied, so they would pull the other way.
func (t *topicsService) gateVerdicts(ctx context.Context, v topicVersions) (map[topicGateVerdictKey][]topicGateVerdict, error) {
	rows, err := t.store.db.QueryContext(ctx, `SELECT v.tag_id,v.definition_sha,v.meeting_id,v.verdict,
 COALESCE(m.state=? AND m.model_revision=? AND m.recipe_version=?,0)
 FROM topic_verdict v JOIN topic_library l ON l.tag_id=v.tag_id AND l.definition_sha=v.definition_sha AND l.status='active'
 LEFT JOIN topic_meeting m ON m.meeting_id=v.meeting_id
 WHERE v.source=? ORDER BY v.tag_id,v.meeting_id`, topicStateDone, v.ModelRevision, v.RecipeVersion, topicVerdictSourceReview)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[topicGateVerdictKey][]topicGateVerdict{}
	for rows.Next() {
		var key topicGateVerdictKey
		var verdict topicGateVerdict
		var kind string
		if err := rows.Scan(&key.TagID, &key.DefinitionSHA, &verdict.Meeting, &kind, &verdict.Embedded); err != nil {
			return nil, err
		}
		verdict.Positive = kind == topicVerdictConfirmed
		out[key] = append(out[key], verdict)
	}
	return out, rows.Err()
}

// topicVerdictsDigest names a verdict set and which of its meetings can be
// scored, so a swap of one verdict for another, or a meeting embedded since,
// refits even when the counts stay the same. It also counts the rejections
// and the verdicts whose meeting is embedded.
func topicVerdictsDigest(verdicts []topicGateVerdict) (digest string, rejections, embedded int) {
	h := sha256.New()
	for _, v := range verdicts {
		fmt.Fprintf(h, "%s\t%v\t%v\n", v.Meeting, v.Positive, v.Embedded)
		if !v.Positive {
			rejections++
		}
		if v.Embedded {
			embedded++
		}
	}
	return hex.EncodeToString(h.Sum(nil)), rejections, embedded
}

// gateSamples scores the verdicts' meetings for the topic, one meeting's
// vectors at a time: a sample keeps the numbers a gate reads, not the
// vectors. Meetings without vectors in the current space are left out.
func (t *topicsService) gateSamples(ctx context.Context, topic topicForScoring, controls [][]float32, verdicts []topicGateVerdict, versions topicVersions) ([]topicGateSample, error) {
	var out []topicGateSample
	for _, v := range verdicts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		set, ok, err := t.vectors.meeting(ctx, v.Meeting)
		if err != nil {
			return nil, err
		}
		// The same vector space is enough, as for a one-topic rescore
		// (rescoreTopicOnMeeting), not samePassages: a sample compares the
		// topic's vector with the passages, whatever chunker cut them.
		if !ok || !set.versions().sameSpace(versions) {
			continue
		}
		// Every gate a fit tries is at least as strict as the global one.
		out = append(out, topicGateSample{Meeting: v.Meeting, Positive: v.Positive, Passages: topicPassageScores(set.passages(), topic.Vector, controls, topicScorerDefaults)})
	}
	return out, nil
}

// setGate stores or (nil) removes a topic's gate, queueing a rescore in the
// same transaction when rescore is set.
func (t *topicsService) setGate(ctx context.Context, tagID string, gate *topicGate, rescore bool) error {
	return t.store.inTx(ctx, func(tx *sql.Tx) error {
		key := topicGateMetaPrefix + tagID
		if gate == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM topic_meta WHERE key=?`, key); err != nil {
				return err
			}
		} else {
			raw, err := json.Marshal(gate)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(raw)); err != nil {
				return err
			}
		}
		if rescore {
			return addRescoreTx(ctx, tx, tagID)
		}
		return nil
	})
}

// effectiveScorerKeyTx is the scorer key a topic scores under right now, read
// inside a transaction: a rescore computed under another gate is stale.
func effectiveScorerKeyTx(ctx context.Context, tx *sql.Tx, t topicForScoring, v topicVersions) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value FROM topic_meta WHERE key=?`, topicGateMetaPrefix+t.TagID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return topicsScorerKey(), nil
	}
	if err != nil {
		return "", err
	}
	var g topicGate
	if json.Unmarshal([]byte(raw), &g) != nil || !g.appliesTo(t, v) {
		return topicsScorerKey(), nil
	}
	p := topicScorerDefaults
	p.Threshold, p.Margin = g.Threshold, g.Margin
	return topicScorerKeyFor(p), nil
}
