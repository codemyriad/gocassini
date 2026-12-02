package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// The topic suggestions scorer (docs/proposals/automatic-tagging, "Scoring"):
// pure Go over passage vectors from `cassini topics embed` and definition
// vectors from `cassini topics embed-texts`. It reads no text.
//
// topicsScorerVersion names every constant below, the two control
// definitions, the validated languages and the expected detector version.
// Changing any of them changes topicsScorerKey, which rescores every meeting
// without embedding it again.
// Version 4 adds cue- and position-aware starter passage suggestions.
// Version 5 puts each starter's rule in the key and lets a starter ask for a
// higher similarity than the default.
const topicsScorerVersion = 5

// topicScorerParams are the scorer's constants.
type topicScorerParams struct {
	// A passage supports a topic when it has at least MinSupportWords words,
	// its cosine to the definition is at least Threshold, and that cosine
	// minus the best control's is at least Margin.
	Threshold       float64 `json:"threshold"`
	Margin          float64 `json:"margin"`
	MinSupportWords int     `json:"minSupportWords"`
	// Consecutive supporting passages form a span unless the gap between
	// them is over SpanGapMS or their own cosine is under SpanJoinCosine.
	SpanGapMS      int64   `json:"spanGapMs"`
	SpanJoinCosine float64 `json:"spanJoinCosine"`
	// A meeting qualifies on QualifyWords words from spans of at least
	// SubstantialSpanWords words, or on one span of at least StrongSpanWords
	// words whose every passage scores StrongMinScore and StrongMinMargin.
	SubstantialSpanWords int     `json:"substantialSpanWords"`
	QualifyWords         int     `json:"qualifyWords"`
	StrongSpanWords      int     `json:"strongSpanWords"`
	StrongMinScore       float64 `json:"strongMinScore"`
	StrongMinMargin      float64 `json:"strongMinMargin"`
}

// topicScorerDefaults are the global constants, which a topic's fitted gate
// overrides only in Threshold and Margin. They were chosen against labelled
// meetings on the retrieval prompts of embed recipe r2 (Gate 2,
// evaluation.md), by cross-validation over meetings. Every supporting word
// counts: joining spans by their passages' cosine, and dropping spans under
// 25 words, both lost topics the labellers saw. The short-strong rule rarely
// fires and is kept for short, unmistakable discussions.
var topicScorerDefaults = topicScorerParams{
	Threshold: 0.68, Margin: 0.06, MinSupportWords: 12,
	SpanGapMS: 2500, SpanJoinCosine: 0,
	SubstantialSpanWords: 0, QualifyWords: 80,
	StrongSpanWords: 40, StrongMinScore: 0.76, StrongMinMargin: 0.10,
}

// topicControl is a built-in definition no meeting should be about. A passage
// that is about as close to a control as to a topic is generic talk, not
// evidence for the topic.
type topicControl struct {
	ID         string `json:"id"`
	Definition string `json:"definition"`
}

// topicControls are two controls, gardening and astronomy, each written in
// several languages. Text in a language scores higher against a definition in the
// same language, so a margin over English controls alone was far too easy to
// clear for an Italian definition on an Italian meeting and far too hard for
// an English one (Gate 2, evaluation.md). The best control is the highest of
// all of them, so the margin follows each passage's language with no
// language logic. Adding languages left the English decisions unchanged.
var topicControls = []topicControl{
	{ID: "control-gardening", Definition: "Growing vegetables, planting flowers, watering gardens, composting, soil fertility and pruning trees."},
	{ID: "control-astronomy", Definition: "Observing stars, planets and galaxies through telescopes, orbital mechanics, astrophysics and astronomical observations."},
	{ID: "control-gardening-it", Definition: "Coltivare ortaggi, piantare fiori, annaffiare il giardino, fare il compost, la fertilità del terreno e la potatura degli alberi."},
	{ID: "control-astronomy-it", Definition: "Osservare stelle, pianeti e galassie con il telescopio, meccanica orbitale, astrofisica e osservazioni astronomiche."},
	{ID: "control-gardening-de", Definition: "Gemüse anbauen, Blumen pflanzen, den Garten gießen, kompostieren, Bodenfruchtbarkeit und Bäume schneiden."},
	{ID: "control-astronomy-de", Definition: "Sterne, Planeten und Galaxien durch Teleskope beobachten, Himmelsmechanik, Astrophysik und astronomische Beobachtungen."},
	{ID: "control-gardening-fr", Definition: "Cultiver des légumes, planter des fleurs, arroser le jardin, faire du compost, la fertilité du sol et la taille des arbres."},
	{ID: "control-astronomy-fr", Definition: "Observer les étoiles, les planètes et les galaxies au télescope, la mécanique orbitale, l'astrophysique et les observations astronomiques."},
	{ID: "control-gardening-es", Definition: "Cultivar hortalizas, plantar flores, regar el jardín, hacer compost, la fertilidad del suelo y la poda de árboles."},
	{ID: "control-astronomy-es", Definition: "Observar estrellas, planetas y galaxias con telescopios, mecánica orbital, astrofísica y observaciones astronómicas."},
	{ID: "control-gardening-pt", Definition: "Cultivar legumes, plantar flores, regar o jardim, fazer compostagem, a fertilidade do solo e a poda de árvores."},
	{ID: "control-astronomy-pt", Definition: "Observar estrelas, planetas e galáxias com telescópios, mecânica orbital, astrofísica e observações astronómicas."},
	{ID: "control-gardening-nl", Definition: "Groenten kweken, bloemen planten, de tuin water geven, composteren, bodemvruchtbaarheid en bomen snoeien."},
	{ID: "control-astronomy-nl", Definition: "Sterren, planeten en sterrenstelsels door telescopen bekijken, hemelmechanica, astrofysica en astronomische waarnemingen."},
}

// topicsExpectedDetectorVersion is the language detector the validated
// languages were measured with (cassini topics embed's header). A meeting
// detected by another version counts as language unknown.
const topicsExpectedDetectorVersion = "whatlanggo-1.0.1/vote-1"

// topicsValidatedLanguages are the detected languages whose suggestions were
// measured against labelled meetings (Gate 2, evaluation.md): English, on 678
// labelled pairs. Italian had two meetings, too few to say.
var topicsValidatedLanguages = []string{"en"}

// topicsScorerKey identifies everything that decides a suggestion apart from
// the vectors, so a change to any of it rescores.
func topicsScorerKey() string {
	raw, _ := json.Marshal(struct {
		Version         int                  `json:"version"`
		StarterPolicy   starterScoringPolicy `json:"starterPolicy"`
		Starters        []starterRule        `json:"starters"`
		Params          topicScorerParams    `json:"params"`
		Controls        []topicControl       `json:"controls"`
		Languages       []string             `json:"languages"`
		DetectorVersion string               `json:"detectorVersion"`
	}{topicsScorerVersion, starterPolicy, starterRules(), topicScorerDefaults, topicControls, topicsValidatedLanguages, topicsExpectedDetectorVersion})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// topicsLanguageValidated says whether a meeting's detected language is one
// the scorer was validated on. Another detector's answer is unknown.
func topicsLanguageValidated(language, detectorVersion string) bool {
	return detectorVersion == topicsExpectedDetectorVersion && slices.Contains(topicsValidatedLanguages, language)
}

// topicPassage is one embedded passage of a meeting, in transcript order.
type topicPassage struct {
	StarterCues uint16
	StartMS     int64
	EndMS       int64
	WordCount   int
	Vector      []float32
}

// topicSpan is a run of consecutive supporting passages: the evidence for a
// suggestion.
type topicSpan struct {
	StartMS      int64   `json:"startMs"`
	EndMS        int64   `json:"endMs"`
	WordCount    int     `json:"wordCount"`
	FirstPassage int     `json:"firstPassage"`
	LastPassage  int     `json:"lastPassage"`
	PeakScore    float64 `json:"peakScore"`
	MinScore     float64 `json:"minScore"`
	MinMargin    float64 `json:"minMargin"`
}

const (
	topicReasonWords  = "enough supporting words"
	topicReasonStrong = "short strong discussion"
)

// topicDecision is the scorer's answer for one (meeting, topic): every span,
// including those too short to count, and the rule that qualified it, if any.
type topicDecision struct {
	Reason string
	Spans  []topicSpan
	// params are the constants that decided it. Zero means the global ones: a
	// decision built without scoreTopic, such as a starter's.
	params topicScorerParams
}

func (d topicDecision) qualifies() bool { return d.Reason != "" }

// counts says whether a span counts toward the decision's rule: a
// substantial span, or for a short strong decision a strong one. The
// suggestion's supporting words and its counted evidence are those spans.
func (d topicDecision) counts(span topicSpan) bool {
	p := d.params
	if p == (topicScorerParams{}) {
		p = topicScorerDefaults
	}
	if d.Reason == topicReasonStrong {
		return span.WordCount >= p.StrongSpanWords && span.MinScore >= p.StrongMinScore && span.MinMargin >= p.StrongMinMargin
	}
	return span.WordCount >= p.SubstantialSpanWords
}

// topicPassageScore is what the scorer reads of one passage for one topic.
// With these numbers a meeting can be decided under several gates without
// its vectors.
type topicPassageScore struct {
	StartMS   int64
	EndMS     int64
	WordCount int
	// Score is the cosine to the definition.
	Score float64
	// Candidate is false for a passage with too few words or too low a Score
	// for the floor it was scored against. No stricter gate takes it, so its
	// Margin and Join are left out.
	Candidate bool
	// Margin is Score minus the best control's cosine; Join is the cosine to
	// the passage before it.
	Margin float64
	Join   float64
}

// scoreTopic decides one topic for one meeting. controls are the control
// definitions' vectors; at least one is required.
func scoreTopic(passages []topicPassage, topic []float32, controls [][]float32, p topicScorerParams) topicDecision {
	return decideTopic(topicPassageScores(passages, topic, controls, p), p)
}

// topicPassageScores scores one meeting's passages for one topic. The
// controls are most of a passage's cost, and most passages are nowhere near
// most topics: a passage that floor's word count or threshold already turns
// down is not compared with them.
func topicPassageScores(passages []topicPassage, topic []float32, controls [][]float32, floor topicScorerParams) []topicPassageScore {
	out := make([]topicPassageScore, len(passages))
	for i, passage := range passages {
		s := &out[i]
		s.StartMS, s.EndMS, s.WordCount = passage.StartMS, passage.EndMS, passage.WordCount
		s.Score = topicCosine(passage.Vector, topic)
		if passage.WordCount < floor.MinSupportWords || s.Score < floor.Threshold {
			continue
		}
		s.Candidate = true
		control := topicCosine(passage.Vector, controls[0])
		for _, c := range controls[1:] {
			control = max(control, topicCosine(passage.Vector, c))
		}
		s.Margin = s.Score - control
		// A span only ever grows from the passage right before this one.
		if i > 0 && out[i-1].Candidate {
			s.Join = topicCosine(passage.Vector, passages[i-1].Vector)
		}
	}
	return out
}

// decideTopic applies p to scored passages. p must ask for at least the word
// count and threshold of the floor they were scored against.
func decideTopic(passages []topicPassageScore, p topicScorerParams) topicDecision {
	d := topicDecision{params: p}
	var active []int
	flush := func() {
		if len(active) == 0 {
			return
		}
		first := passages[active[0]]
		span := topicSpan{
			StartMS: first.StartMS, EndMS: first.EndMS,
			FirstPassage: active[0], LastPassage: active[len(active)-1],
			PeakScore: first.Score, MinScore: first.Score, MinMargin: first.Margin,
		}
		for _, index := range active {
			passage := passages[index]
			span.StartMS = min(span.StartMS, passage.StartMS)
			span.EndMS = max(span.EndMS, passage.EndMS)
			span.WordCount += passage.WordCount
			span.PeakScore = max(span.PeakScore, passage.Score)
			span.MinScore = min(span.MinScore, passage.Score)
			span.MinMargin = min(span.MinMargin, passage.Margin)
		}
		d.Spans = append(d.Spans, span)
		active = active[:0]
	}
	for i, passage := range passages {
		if !passage.Candidate || passage.WordCount < p.MinSupportWords || passage.Score < p.Threshold || passage.Margin < p.Margin {
			// A passage that does not support the topic always ends a span.
			flush()
			continue
		}
		if len(active) > 0 && (passage.StartMS-passages[i-1].EndMS > p.SpanGapMS || passage.Join < p.SpanJoinCosine) {
			flush()
		}
		active = append(active, i)
	}
	flush()
	d.Reason = topicQualifies(d.Spans, p)
	return d
}

func topicQualifies(spans []topicSpan, p topicScorerParams) string {
	words := 0
	for _, s := range spans {
		if s.WordCount >= p.SubstantialSpanWords {
			words += s.WordCount
		}
	}
	if words >= p.QualifyWords {
		return topicReasonWords
	}
	for _, s := range spans {
		if s.WordCount >= p.StrongSpanWords && s.MinScore >= p.StrongMinScore && s.MinMargin >= p.StrongMinMargin {
			return topicReasonStrong
		}
	}
	return ""
}

// topicCosine is the dot product of two unit vectors, summed in float64. A
// float32 sum differs only in the last float32 digit, which decided none of
// Gate 1's 660 decisions on fp32 vectors (evaluation.md).
func topicCosine(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
