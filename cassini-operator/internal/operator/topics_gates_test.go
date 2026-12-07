package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// gateVector points at the topic [1,0,0,0] with cosine c and away from the
// test control [0,0,0,1], so its margin is c too.
func gateVector(c float64) []float32 {
	return []float32{float32(c), float32(math.Sqrt(1 - c*c)), 0, 0}
}

func gateSample(meeting string, c float64, positive bool) topicGateSample {
	passages := []topicPassage{{StartMS: 0, EndMS: 60000, WordCount: 120, Vector: gateVector(c)}}
	return topicGateSample{Meeting: meeting, Positive: positive, Passages: topicPassageScores(passages, gateTopic, gateControls, topicScorerDefaults)}
}

var gateTopic, gateControls = []float32{1, 0, 0, 0}, [][]float32{{0, 0, 0, 1}}

// fitGate fits a topic that scores under the global gate, or under held.
func fitGate(t *testing.T, samples []topicGateSample, held ...float64) topicGate {
	t.Helper()
	p := topicScorerDefaults
	if len(held) == 1 {
		p.Threshold = held[0]
	}
	gate, err := fitTopicGate(context.Background(), samples, p)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func TestReviewFitsCannotRelaxEitherGlobalCutoff(t *testing.T) {
	for _, gate := range topicGateGrid {
		if gate[0] < topicScorerDefaults.Threshold || gate[1] < topicScorerDefaults.Margin {
			t.Fatalf("review-only fit admits unreviewed candidates: %v", gate)
		}
	}
}

func TestAGateFitsRejectionsAboveTheGlobalGate(t *testing.T) {
	var samples []topicGateSample
	for i := range 22 {
		samples = append(samples, gateSample(fmt.Sprintf("p%d", i), 0.75, true))
	}
	for i := range 8 {
		samples = append(samples, gateSample(fmt.Sprintf("n%d", i), 0.705, false))
	}
	gate := fitGate(t, samples)
	// Every gate from 0.71 to 0.75 decides all; the one nearest 0.68/0.06 wins.
	if gate.Threshold != 0.71 || gate.Margin != 0.06 || gate.HeldOutAccuracy != 1 || gate.GlobalAccuracy != 22.0/30 || gate.Rejections != 8 {
		t.Fatalf("%+v", gate)
	}
	if gate.TrivialAccuracy != 22.0/30 || gate.ConfirmedKept != 1 || gate.Rule != topicGateRule {
		t.Fatalf("what the fit was held against: %+v", gate)
	}
}

func TestAGateNeedsToBeatTheGlobalOneOnHeldOutMeetings(t *testing.T) {
	// Verdicts the score does not explain: confirms and rejections at the
	// same scores. Any fit is noise, and leaving meetings out shows it.
	var samples []topicGateSample
	for i := range 24 {
		c := []float64{0.705, 0.725, 0.745}[i%3]
		samples = append(samples, gateSample(fmt.Sprintf("m%d", i), c, i%2 == 0))
	}
	if gate := fitGate(t, samples); gate.fitted() {
		t.Fatalf("a fit on noise was kept: %+v", gate)
	}
}

// Every verdict is on a meeting that was suggested. When people reject a
// topic more often than they confirm it, "suggest less" decides more verdicts
// right at any score, and one sample in three of a balanced topic has some
// gate a verdict ahead by chance. Neither is a reason to fit.
func TestAGateIsNotFittedToVerdictsTheScoreDoesNotExplain(t *testing.T) {
	const seeds = 100
	for _, split := range [][2]int{{8, 12}, {2, 18}, {5, 15}, {10, 10}, {12, 8}, {20, 20}, {60, 40}, {50, 50}} {
		fitted := 0
		for seed := range seeds {
			// Confirmed and rejected meetings score alike: 0.69 to 0.78.
			r := rand.New(rand.NewPCG(uint64(seed), 7))
			var samples []topicGateSample
			for i := range split[0] + split[1] {
				samples = append(samples, gateSample(fmt.Sprintf("m%d", i), 0.69+0.09*r.Float64(), i < split[0]))
			}
			if fitGate(t, samples).fitted() {
				fitted++
			}
		}
		t.Logf("%d confirmed, %d rejected: fitted in %d of %d samples", split[0], split[1], fitted, seeds)
		if fitted > seeds/20 {
			t.Errorf("%d confirmed, %d rejected, no relation to the score: a gate was fitted in %d of %d samples", split[0], split[1], fitted, seeds)
		}
	}
}

func TestAGateMustLeadByMoreTheMoreEvenlyTheVerdictsSplit(t *testing.T) {
	for _, c := range []struct{ confirms, rejections, gain int }{
		{22, 8, 4}, {100, 8, 4}, {8, 12, 4}, {10, 10, 5}, {20, 20, 7}, {50, 50, 10}, {60, 40, 5},
	} {
		if got := topicGateMinGain(c.confirms, c.rejections); got != c.gain {
			t.Errorf("%d confirmed, %d rejected: gain %d, want %d", c.confirms, c.rejections, got, c.gain)
		}
	}
}

// A gate that decides more verdicts right by no longer suggesting meetings
// people confirmed is switching the topic off, not sharpening it.
func TestAGateMustStillSuggestMostConfirmedMeetings(t *testing.T) {
	samples := func(lowConfirms int) []topicGateSample {
		var out []topicGateSample
		for i := range 14 {
			out = append(out, gateSample(fmt.Sprintf("p%d", i), 0.78, true))
		}
		for i := range 12 {
			out = append(out, gateSample(fmt.Sprintf("n%d", i), 0.705, false))
		}
		for i := range lowConfirms {
			out = append(out, gateSample(fmt.Sprintf("low%d", i), 0.705, true))
		}
		return out
	}
	// 0.71 turns down the twelve rejections and five confirmed meetings of
	// nineteen: seven verdicts ahead, with a quarter of the confirmed hidden.
	if gate := fitGate(t, samples(5)); gate.fitted() || gate.HeldOutAccuracy-gate.TrivialAccuracy < 7.0/31-1e-9 {
		t.Fatalf("a gate that hides 5 of 19 confirmed meetings: %+v", gate)
	}
	if gate := fitGate(t, samples(3)); gate.Threshold != 0.71 || gate.ConfirmedKept != 14.0/17 {
		t.Fatalf("a gate that hides 3 of 17: %+v", gate)
	}
}

// An accepted gate does not fall back to the global one because later
// verdicts no longer prove it: each change withdraws or restores suggestions
// people are reviewing.
func TestAnAcceptedGateStaysUntilTheVerdictsTurnAgainstIt(t *testing.T) {
	var samples []topicGateSample
	for i := range 22 {
		samples = append(samples, gateSample(fmt.Sprintf("p%d", i), 0.75, true))
	}
	for i := range 8 {
		samples = append(samples, gateSample(fmt.Sprintf("n%d", i), 0.705, false))
	}
	if gate := fitGate(t, samples); gate.Threshold != 0.71 {
		t.Fatalf("first fit: %+v", gate)
	}
	// Twenty rejections arrive at the score of the confirmed meetings: no
	// gate tells them apart, and 0.71 leads "suggest none" by two verdicts.
	later := samples
	for i := range 20 {
		later = append(later, gateSample(fmt.Sprintf("r%d", i), 0.75, false))
	}
	if gate := fitGate(t, later); gate.fitted() {
		t.Fatalf("a first fit on these verdicts is not accepted: %+v", gate)
	}
	if gate := fitGate(t, later, 0.71); gate.Threshold != 0.71 || gate.Margin != topicScorerDefaults.Margin {
		t.Fatalf("the accepted gate still beats the global one and stays: %+v", gate)
	}
	// People confirm as many meetings under the gate as they rejected there:
	// it no longer beats the global gate, and it hides them.
	against := samples
	for i := range 8 {
		against = append(against, gateSample(fmt.Sprintf("c%d", i), 0.705, true))
	}
	if gate := fitGate(t, against, 0.71); gate.fitted() {
		t.Fatalf("a gate the verdicts turned against is dropped: %+v", gate)
	}
	// Either reason alone drops the gate. Here 0.71 still decides four
	// verdicts more than the global gate, but it hides four of the fourteen
	// confirmed meetings.
	mixed := func(high, lowConfirms, lowRejections int) []topicGateSample {
		var out []topicGateSample
		for i := range high {
			out = append(out, gateSample(fmt.Sprintf("p%d", i), 0.75, true))
		}
		for i := range lowConfirms {
			out = append(out, gateSample(fmt.Sprintf("c%d", i), 0.705, true))
		}
		for i := range lowRejections {
			out = append(out, gateSample(fmt.Sprintf("n%d", i), 0.705, false))
		}
		return out
	}
	if gate := fitGate(t, mixed(10, 4, 8), 0.71); gate.fitted() || gate.GlobalAccuracy != 14.0/22 {
		t.Fatalf("a gate that hides too many confirmed meetings is dropped: %+v", gate)
	}
	// Here 0.71 keeps twenty of twenty-four confirmed meetings, but it hides
	// as many confirms as it turns down rejections: no better than the global
	// gate.
	if gate := fitGate(t, mixed(20, 4, 4), 0.71); gate.fitted() || gate.GlobalAccuracy != 24.0/28 {
		t.Fatalf("a gate no better than the global one is dropped: %+v", gate)
	}
}

func TestARefitMovesAnAcceptedGateOnlyForAClearGain(t *testing.T) {
	samples := func(higherRejections int) []topicGateSample {
		var out []topicGateSample
		for i := range 22 {
			out = append(out, gateSample(fmt.Sprintf("p%d", i), 0.75, true))
		}
		for i := range 8 {
			out = append(out, gateSample(fmt.Sprintf("n%d", i), 0.705, false))
		}
		for i := range higherRejections {
			out = append(out, gateSample(fmt.Sprintf("h%d", i), 0.725, false))
		}
		return out
	}
	// One rejection above the accepted gate: 0.73 is one verdict ahead.
	if gate := fitGate(t, samples(1)); gate.Threshold != 0.73 {
		t.Fatalf("a first fit takes the best gate: %+v", gate)
	}
	if gate := fitGate(t, samples(1), 0.71); gate.Threshold != 0.71 {
		t.Fatalf("one verdict does not move an accepted gate: %+v", gate)
	}
	if gate := fitGate(t, samples(4), 0.71); gate.Threshold != 0.73 {
		t.Fatalf("four verdicts ahead does: %+v", gate)
	}
	// A looser gate that decides the same verdicts does not replace a
	// stricter one that was accepted.
	if gate := fitGate(t, samples(0), 0.74); gate.Threshold != 0.74 {
		t.Fatalf("an equal gate nearer the global one replaced the accepted gate: %+v", gate)
	}
}

func TestAGateFitStopsWhenItsWorkIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	samples := []topicGateSample{gateSample("m", 0.75, true)}
	if _, err := fitTopicGate(ctx, samples, topicScorerDefaults); err != context.Canceled {
		t.Fatalf("a cancelled fit: %v", err)
	}
	f := newGateFixture(t)
	f.seed(t, "m.opus", 0.75, "confirmed", "review", true)
	inputs, _, _ := f.s.store.scoringInputs(context.Background(), f.v)
	if _, err := f.s.gateSamples(ctx, inputs.Topics[0], inputs.Controls, []topicGateVerdict{{Meeting: "m.opus", Positive: true}}, f.v); err != context.Canceled {
		t.Fatalf("reading samples after a cancel: %v", err)
	}
}

func TestAGateLeavesOutEveryVerdictOfAMeetingTogether(t *testing.T) {
	// Each held-out meeting is the only one rejected at its score: without
	// it, nothing argues for a higher gate, so a per-verdict fit would look
	// right only by seeing the meeting's twin verdict.
	var samples []topicGateSample
	for i := range 20 {
		samples = append(samples, gateSample(fmt.Sprintf("p%d", i), 0.78, true))
	}
	for i := range 3 {
		s := gateSample(fmt.Sprintf("n%d", i), 0.705+float64(i)*0.02, false)
		samples = append(samples, s, s)
	}
	gate := fitGate(t, samples)
	if gate.HeldOutAccuracy >= 1 {
		t.Fatalf("held-out accuracy must count each meeting out of its own fit: %+v", gate)
	}
}

type gateFixture struct {
	s   *topicsService
	v   topicVersions
	sha string
}

func newGateFixture(t *testing.T) gateFixture {
	t.Helper()
	s, _ := newTopicsTestService(t)
	embedTopicTestControls(t, s)
	f := gateFixture{s: s, v: topicVersions{ModelRevision: "embeddinggemma-2-text-int8@rev1", ChunkerVersion: "natural-1", RecipeVersion: "r1"}, sha: topicTextSHA("Exes.")}
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','X','x','Exes.',?,'active','manual',1,'a',1,'a',1)`, f.sha); err != nil {
		t.Fatal(err)
	}
	if err := s.store.putTextVector(context.Background(), topicTextDefinition, f.sha, f.v, gateTopic); err != nil {
		t.Fatal(err)
	}
	return f
}

// seed adds a checked meeting whose one passage scores c, with a verdict of
// the given source unless verdict is "". withVectors false leaves its vectors
// out, as right after a model change.
func (f gateFixture) seed(t *testing.T, name string, c float64, verdict, source string, withVectors bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.s.store.db.Exec(`INSERT INTO topic_meeting(opus_name,job_id,state,priority,embed_key,model_revision,recipe_version,chunker_version,queued_at) VALUES(?,?,'done',0,?,?,?,?,1)`,
		name, meetingIDFromFileName(name), "k"+name, f.v.ModelRevision, f.v.RecipeVersion, f.v.ChunkerVersion); err != nil {
		t.Fatal(err)
	}
	if withVectors {
		f.addVectors(t, name, c)
	}
	if verdict != "" {
		if _, err := f.s.store.db.Exec(`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,at,definition_sha,scorer_key) VALUES(?,'tag_x',?,?,1,?,?)`, name, verdict, source, f.sha, topicsScorerKey()); err != nil {
			t.Fatal(err)
		}
	}
	_ = ctx
}

func (f gateFixture) addVectors(t *testing.T, name string, c float64) {
	t.Helper()
	set := topicPassageSet{EmbedKey: "k" + name, ModelRevision: f.v.ModelRevision, ChunkerVersion: f.v.ChunkerVersion, RecipeVersion: f.v.RecipeVersion,
		Passages: []topicStoredPassage{{topicPassage: topicPassage{StartMS: 0, EndMS: 60000, WordCount: 120, Vector: gateVector(c)}}}}
	if err := f.s.vectors.replaceMeeting(context.Background(), name, set); err != nil {
		t.Fatal(err)
	}
}

func (f gateFixture) gate(t *testing.T) (topicGate, bool) {
	t.Helper()
	gates, err := topicGates(context.Background(), f.s.store.db)
	if err != nil {
		t.Fatal(err)
	}
	g, ok := gates["tag_x"]
	return g, ok
}

// expire lets the next pass refit at once.
func (f gateFixture) expire(t *testing.T) {
	t.Helper()
	g, _ := f.gate(t)
	g.FittedAt = 0
	raw, _ := json.Marshal(g)
	if _, err := f.s.store.db.Exec(`UPDATE topic_meta SET value=? WHERE key=?`, string(raw), topicGateMetaPrefix+"tag_x"); err != nil {
		t.Fatal(err)
	}
}

func TestFittedGatesRescoreTheirTopicAndLapseWithTheDefinition(t *testing.T) {
	f := newGateFixture(t)
	s, v, ctx := f.s, f.v, context.Background()
	seed := func(name string, c float64, verdict string) { f.seed(t, name, c, verdict, "review", true) }
	for i := range 22 {
		seed(fmt.Sprintf("p%d.opus", i), 0.75, "confirmed")
	}
	for i := range 8 {
		seed(fmt.Sprintf("n%d.opus", i), 0.705, "rejected")
	}
	// A meeting no one has looked at, just above the global gate.
	seed("open.opus", 0.705, "")
	s.queueRescore(ctx, "tag_x")
	if err := s.rescorePending(ctx, v); err != nil {
		t.Fatal(err)
	}
	suggestion := func() (string, string) {
		var state, key string
		if err := s.store.db.QueryRow(`SELECT state,scorer_key FROM topic_suggestion WHERE opus_name='open.opus' AND tag_id='tag_x'`).Scan(&state, &key); err != nil {
			t.Fatal(err)
		}
		return state, key
	}
	if state, key := suggestion(); state != "pending" || key != topicsScorerKey() {
		t.Fatalf("under the global gate: %s %s", state, key)
	}
	if err := s.fitGates(ctx, v); err != nil {
		t.Fatal(err)
	}
	if queue, _ := s.store.rescoreQueue(ctx); queue["tag_x"] == 0 {
		t.Fatal("a fitted gate queues its topic's rescore")
	}
	inputs, _, _ := s.store.scoringInputs(ctx, v)
	fitted := inputs.Topics[0]
	if fitted.Params.Threshold != 0.71 || fitted.ScorerKey == topicsScorerKey() || fitted.ScorerKey != topicScorerKeyFor(fitted.Params) {
		t.Fatalf("scoring inputs: %+v %s", fitted.Params, fitted.ScorerKey)
	}
	if err := s.rescorePending(ctx, v); err != nil {
		t.Fatal(err)
	}
	if state, _ := suggestion(); state != "withdrawn" {
		t.Fatalf("the fitted gate withdraws it: %s", state)
	}
	// Nothing changed: no refit, no rescore.
	if err := s.fitGates(ctx, v); err != nil {
		t.Fatal(err)
	}
	if queue, _ := s.store.rescoreQueue(ctx); len(queue) != 0 {
		t.Fatalf("an unchanged topic is not rescored: %v", queue)
	}
	// A new definition voids the fit: its verdicts were about the old one.
	newSHA := topicTextSHA("Exes and wyes.")
	if _, err := s.store.db.Exec(`UPDATE topic_library SET definition='Exes and wyes.',definition_sha=? WHERE tag_id='tag_x'`, newSHA); err != nil {
		t.Fatal(err)
	}
	s.store.putTextVector(ctx, topicTextDefinition, newSHA, v, gateTopic)
	inputs, _, _ = s.store.scoringInputs(ctx, v)
	if inputs.Topics[0].Params != topicScorerDefaults || inputs.Topics[0].ScorerKey != topicsScorerKey() {
		t.Fatalf("a fit on another definition is ignored: %+v", inputs.Topics[0].Params)
	}
	if err := s.fitGates(ctx, v); err != nil {
		t.Fatal(err)
	}
	if gates, _ := topicGates(ctx, s.store.db); len(gates) != 0 {
		t.Fatalf("too few verdicts on the new definition: the gate goes, %v", gates)
	}
}

func TestTheExportHasScoresNoTextAndNothingFromRetiredMeetings(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	if _, err := s.store.db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES('tag_x','Secret label','secret label','A private definition.','dsha','active','manual',1,'a',1,'a',1)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kept.opus", "gone.opus"} {
		if _, err := s.store.db.Exec(`INSERT INTO topic_meeting(opus_name,job_id,state,priority,language,language_confidence,detector_version,queued_at) VALUES(?,?,'done',0,'it',0.9,'d1',1)`, name, meetingIDFromFileName(name)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.db.Exec(`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at,definition_sha,scorer_key,rule,support_words,peak,min_margin) VALUES(?,'tag_x','rejected','review','alice',5,'dsha','skey','short-strong',44,0.9,0.07)`, name); err != nil {
			t.Fatal(err)
		}
	}
	retireTopicTestMeeting(t, s, "gone.opus")
	var out strings.Builder
	n, err := exportTopicVerdicts(ctx, s.store, &out)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	text := out.String()
	for _, leak := range []string{"gone", "Secret", "private", "alice"} {
		if strings.Contains(text, leak) {
			t.Fatalf("the export carries %q:\n%s", leak, text)
		}
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	var header topicsExportHeader
	var row topicsExportRow
	json.Unmarshal([]byte(lines[0]), &header)
	json.Unmarshal([]byte(lines[1]), &row)
	if header.Format != topicsExportFormat || header.Rows != 1 || len(lines) != 2 {
		t.Fatalf("header %+v, %d lines", header, len(lines))
	}
	if row.Meeting != "kept.opus" || row.Verdict != "rejected" || *row.SupportWords != 44 || *row.Peak != 0.9 || row.Language != "it" || row.Rule != "short-strong" {
		t.Fatalf("row %+v", row)
	}
}

func TestDirectConfirmsNeverLoosenAGate(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	// Reviews the score cannot separate, and meetings people tagged by hand
	// below the gate: only rejections above the gate exist, so the tagged
	// ones would make any looser gate look better.
	for i := range 15 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.74, "confirmed", "review", true)
	}
	for i := range 5 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.74, "rejected", "review", true)
	}
	for i := range 6 {
		f.seed(t, fmt.Sprintf("d%d.opus", i), 0.65, "confirmed", "direct", true)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if g, ok := f.gate(t); !ok || g.fitted() || g.Verdicts != 20 {
		t.Fatalf("direct confirms are not samples: %+v %v", g, ok)
	}
}

func TestAGateWaitsForEnoughScorableVerdictsAndRefitsWhenTheyArrive(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	// After a model change: 30 verdicts, none with vectors in the new space.
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", false)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "review", false)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	g, ok := f.gate(t)
	if !ok || g.fitted() || g.Samples != 0 || g.Verdicts != 30 || math.IsNaN(g.HeldOutAccuracy) {
		t.Fatalf("no scorable verdicts: no fit, a readable record: %+v %v", g, ok)
	}
	// A few arrive: still under the minimums, still no fit.
	for i := range 3 {
		f.addVectors(t, fmt.Sprintf("p%d.opus", i), 0.75)
	}
	f.expire(t)
	f.s.fitGates(ctx, f.v)
	if g, _ := f.gate(t); g.fitted() || g.Samples != 3 {
		t.Fatalf("three scorable verdicts: %+v", g)
	}
	// All of them: the fit happens, though no verdict changed.
	for i := range 22 {
		f.addVectors(t, fmt.Sprintf("p%d.opus", i), 0.75)
	}
	for i := range 8 {
		f.addVectors(t, fmt.Sprintf("n%d.opus", i), 0.705)
	}
	f.expire(t)
	f.s.fitGates(ctx, f.v)
	if g, _ := f.gate(t); !g.fitted() || g.Samples != 30 {
		t.Fatalf("every verdict scorable: %+v", g)
	}
}

func TestSwappingAVerdictRefitsAndAScorerChangeVoidsTheGate(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", true)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "review", true)
	}
	f.s.fitGates(ctx, f.v)
	first, _ := f.gate(t)
	// One rejection moves to another meeting: the counts stay the same.
	if _, err := f.s.store.db.Exec(`DELETE FROM topic_verdict WHERE opus_name='n0.opus'`); err != nil {
		t.Fatal(err)
	}
	f.seed(t, "n9.opus", 0.725, "rejected", "review", true)
	f.expire(t)
	f.s.fitGates(ctx, f.v)
	second, _ := f.gate(t)
	if second.VerdictsDigest == first.VerdictsDigest || second.FittedAt == 0 || second.Verdicts != 30 {
		t.Fatalf("a swapped verdict refits: %+v", second)
	}
	// One verdict above the accepted gate does not move it; four do.
	if second.Threshold != 0.71 {
		t.Fatalf("the accepted gate moved for one verdict: %+v", second)
	}
	for i := 10; i < 13; i++ {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.725, "rejected", "review", true)
	}
	f.expire(t)
	f.s.fitGates(ctx, f.v)
	if second, _ = f.gate(t); second.Threshold != 0.73 {
		t.Fatalf("four rejections above the gate move it: %+v", second)
	}
	// A gate fitted against another global scorer does not apply.
	second.GlobalKey = "an older scorer"
	raw, _ := json.Marshal(second)
	if _, err := f.s.store.db.Exec(`UPDATE topic_meta SET value=? WHERE key=?`, string(raw), topicGateMetaPrefix+"tag_x"); err != nil {
		t.Fatal(err)
	}
	inputs, _, _ := f.s.store.scoringInputs(ctx, f.v)
	if inputs.Topics[0].Params != topicScorerDefaults {
		t.Fatalf("a gate from another scorer applies: %+v", inputs.Topics[0].Params)
	}
}

// A gate stored by a build with a looser acceptance test is not trusted:
// it is fitted again at once, and gets no credit for having been accepted.
func TestAGateFittedUnderAnEarlierRuleIsFittedAgainAsAFirstFit(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", true)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "review", true)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	current, _ := f.gate(t)
	if current.Threshold != 0.71 || current.Rule != topicGateRule {
		t.Fatalf("fit: %+v", current)
	}
	f.s.store.doneRescore(ctx, "tag_x", 1)
	// The same verdicts, just fitted, under a stricter gate than they call
	// for: only the rule differs.
	old := current
	old.Threshold, old.Rule = 0.74, 0
	if err := f.s.setGate(ctx, "tag_x", &old, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if refitted, _ := f.gate(t); refitted.Threshold != 0.71 || refitted.Rule != topicGateRule {
		t.Fatalf("a gate from an earlier rule was kept: %+v", refitted)
	}
	if queue, _ := f.s.store.rescoreQueue(ctx); queue["tag_x"] == 0 {
		t.Fatal("the changed gate rescores its topic")
	}
	// Under the current rule the same stored gate would have stayed: it
	// decides the same verdicts as 0.71.
	old.Rule = topicGateRule
	f.s.setGate(ctx, "tag_x", &old, false)
	f.expire(t)
	f.s.fitGates(ctx, f.v)
	if kept, _ := f.gate(t); kept.Threshold != 0.74 {
		t.Fatalf("an accepted gate of the current rule: %+v", kept)
	}
}

// A verdict on a meeting that cannot be embedded in the current space must
// not have its topic fitted again every hour with nothing changed.
func TestAMeetingWithoutVectorsDoesNotKeepItsTopicRefitting(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", true)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "review", true)
	}
	// Blocked since a model change: its row and vectors are of another model.
	if _, err := f.s.store.db.Exec(`INSERT INTO topic_meeting(opus_name,job_id,state,priority,model_revision,recipe_version,chunker_version,queued_at) VALUES('old.opus','old','blocked',0,'another-model',?,?,1)`, f.v.RecipeVersion, f.v.ChunkerVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.store.db.Exec(`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,at,definition_sha,scorer_key) VALUES('old.opus','tag_x','rejected','review',1,?,?)`, f.sha, topicsScorerKey()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if g, _ := f.gate(t); g.Threshold != 0.71 || g.Verdicts != 31 || g.Samples != 30 {
		t.Fatalf("fit without the meeting that has no vectors: %+v", g)
	}
	f.expire(t)
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if g, _ := f.gate(t); g.FittedAt != 0 {
		t.Fatalf("nothing changed, and the topic was fitted again: %+v", g)
	}
	// The meeting is embedded at last: that is a change.
	if _, err := f.s.store.db.Exec(`UPDATE topic_meeting SET state='done',model_revision=? WHERE opus_name='old.opus'`, f.v.ModelRevision); err != nil {
		t.Fatal(err)
	}
	f.addVectors(t, "old.opus", 0.705)
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if g, _ := f.gate(t); g.FittedAt == 0 || g.Samples != 31 {
		t.Fatalf("a meeting embedded since refits its topic: %+v", g)
	}
}

// The fit reads the verdicts of every topic in one pass over topic_verdict:
// only reviews of the topic's current definition, and only of active topics.
func TestGateVerdictsAreReadForEveryTopicAtOnce(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	db := f.s.store.db
	for _, tag := range []string{"tag_y", "tag_gone"} {
		status := topicStatusActive
		if tag == "tag_gone" {
			status = "retired"
		}
		if _, err := db.Exec(`INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,status,origin,revision,created_by,created_at,updated_by,updated_at) VALUES(?,?,?,'Wyes.','ysha',?,'manual',1,'a',1,'a',1)`, tag, tag, tag, status); err != nil {
			t.Fatal(err)
		}
	}
	f.seed(t, "a.opus", 0.75, "confirmed", "review", true)
	f.seed(t, "b.opus", 0.75, "rejected", "review", false)
	f.seed(t, "direct.opus", 0.75, "confirmed", "direct", true)
	verdict := func(name, tag, sha string) {
		if _, err := db.Exec(`INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,at,definition_sha,scorer_key) VALUES(?,?,'rejected','review',1,?,'k')`, name, tag, sha); err != nil {
			t.Fatal(err)
		}
	}
	verdict("a.opus", "tag_y", "ysha")
	verdict("b.opus", "tag_y", "an earlier definition")
	verdict("a.opus", "tag_gone", "ysha")
	verdict("never-queued.opus", "tag_y", "ysha")
	got, err := f.s.gateVerdicts(ctx, f.v)
	if err != nil {
		t.Fatal(err)
	}
	want := map[topicGateVerdictKey][]topicGateVerdict{
		{"tag_x", f.sha}:  {{Meeting: "a.opus", Positive: true, Embedded: true}, {Meeting: "b.opus", Embedded: true}},
		{"tag_y", "ysha"}: {{Meeting: "a.opus", Embedded: true}, {Meeting: "never-queued.opus"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("verdicts %+v", got)
	}
}

func TestARescoreUnderASupersededGateWritesNothing(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	f.seed(t, "open.opus", 0.705, "", "", true)
	stale, _, _ := f.s.store.scoringInputs(ctx, f.v)
	// A gate is fitted after the rescore read its inputs.
	g := topicGate{Threshold: 0.73, Margin: 0.06, GlobalKey: topicsScorerKey(), DefinitionSHA: f.sha, ModelRevision: f.v.ModelRevision, RecipeVersion: f.v.RecipeVersion}
	if err := f.s.setGate(ctx, "tag_x", &g, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.rescoreTopic(ctx, stale.Topics[0], stale); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.s.store.db.QueryRow(`SELECT COUNT(*) FROM topic_suggestion`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a rescore under the old gate must not write")
	}
}

func TestProposalsTreatAPassageAsCoveredAtTheTopicsOwnGate(t *testing.T) {
	strict := topicScorerDefaults
	strict.Threshold = 0.74
	inputs := topicScoringInputs{Controls: gateControls, Topics: []topicForScoring{{TagID: "t", Vector: gateTopic, Params: strict}}}
	if coveredByATopic(topicPassage{Vector: gateVector(0.705)}, 0, inputs) {
		t.Fatal("below the topic's fitted gate, a passage is not covered")
	}
	inputs.Topics[0].Params = topicScorerDefaults
	if !coveredByATopic(topicPassage{Vector: gateVector(0.705)}, 0, inputs) {
		t.Fatal("above the global gate it is")
	}
}

func TestRejectionsCopiedByAMergeAreNotFitted(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	// The merged topic's confirms were not copied, only its rejections.
	for i := range 22 {
		f.seed(t, fmt.Sprintf("p%d.opus", i), 0.75, "confirmed", "review", true)
	}
	for i := range 8 {
		f.seed(t, fmt.Sprintf("n%d.opus", i), 0.705, "rejected", "merge", true)
	}
	if err := f.s.fitGates(ctx, f.v); err != nil {
		t.Fatal(err)
	}
	if g, ok := f.gate(t); ok {
		t.Fatalf("copied rejections are not the topic's own reviews: %+v", g)
	}
}

func TestTheExportShowsOnlyAGateFittedAgainstTheCurrentScorer(t *testing.T) {
	f := newGateFixture(t)
	ctx := context.Background()
	f.seed(t, "m.opus", 0.9, "rejected", "review", true)
	g := topicGate{Threshold: 0.89, Margin: 0.05, GlobalKey: "an older scorer", DefinitionSHA: f.sha, ModelRevision: f.v.ModelRevision, RecipeVersion: f.v.RecipeVersion}
	f.s.setGate(ctx, "tag_x", &g, false)
	var out strings.Builder
	exportTopicVerdicts(ctx, f.s.store, &out)
	if strings.Contains(out.String(), `"gate"`) {
		t.Fatalf("a gate from another scorer is exported: %s", out.String())
	}
	g.GlobalKey = topicsScorerKey()
	f.s.setGate(ctx, "tag_x", &g, false)
	out.Reset()
	exportTopicVerdicts(ctx, f.s.store, &out)
	if !strings.Contains(out.String(), `"gate":[0.89,0.05],"gateModelRevision":"embeddinggemma-2-text-int8@rev1"`) {
		t.Fatalf("the current gate is exported with its model: %s", out.String())
	}
}
