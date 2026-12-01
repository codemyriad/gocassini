package operator

import (
	"context"
	"database/sql"

	ann "cassini-annotations"
	"cassini-annotations/startertopics"
)

const starterOrigin = "starter:"
const topicReasonStarter = "starter-passage"

// Included in the scorer key so changing the policy rescores saved passages.
type starterScoringPolicy struct {
	MinWords             int
	Similarity, Margin   float64
	OpeningMS, ClosingMS int64
}

var starterPolicy = starterScoringPolicy{MinWords: 4, Similarity: 0.61, Margin: 0.015, OpeningMS: 300000, ClosingMS: 120000}

// Install once on opt-in, including a server already trying the preview.
// Library edits, retirements and existing names belong to the people using it.
func (s *topicsStore) installStarters(ctx context.Context) error {
	const marker = "starter_library_v1"
	if done, err := s.meta(ctx, marker); err != nil || done == "1" {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		claimed, err := tx.ExecContext(ctx, `INSERT INTO topic_meta(key,value) VALUES(?,'1') ON CONFLICT(key) DO NOTHING`, marker)
		if err != nil {
			return err
		}
		if n, err := claimed.RowsAffected(); err != nil || n == 0 {
			return err
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_library WHERE status='active'`).Scan(&active); err != nil {
			return err
		}
		for _, starter := range startertopics.Catalog {
			if active >= maxActiveTopics {
				break
			}
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_library WHERE label_folded=?)`, foldTagLabel(starter.Label)).Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			id, err := ann.NewAnnotationTagID()
			if err != nil {
				return err
			}
			if err := insertLibraryTopic(ctx, tx, "Cassini starter library", s.unix(), libraryInsert{TagID: id, Label: starter.Label, Definition: starter.Definition, Origin: starterOrigin + starter.Key}); err != nil {
				return err
			}
			active++
		}
		return nil
	})
}

func currentStarter(origin, definitionSHA string) *startertopics.Starter {
	for i := range startertopics.Catalog {
		s := &startertopics.Catalog[i]
		if origin == starterOrigin+s.Key && definitionSHA == topicTextSHA(s.Definition) {
			return s
		}
	}
	return nil
}

// An explicit cue narrows these broad concepts. One grounded passage is
// useful for navigation, even when it only takes a few words to end a call.
func starterMatch(starter *startertopics.Starter, p topicPassage, end int64, score, margin float64) bool {
	if p.StarterCues&starter.Bit == 0 || p.WordCount < starterPolicy.MinWords || score < starterPolicy.Similarity || margin < starterPolicy.Margin {
		return false
	}
	switch starter.Position {
	case startertopics.Opening:
		return p.StartMS <= min(end/5, starterPolicy.OpeningMS)
	case startertopics.Closing:
		return p.EndMS >= end-min(end/5, starterPolicy.ClosingMS)
	default:
		return true
	}
}

func scoreStarter(passages []topicPassage, topic topicForScoring, controls [][]float32) topicDecision {
	var d topicDecision
	if len(controls) == 0 {
		return d
	}
	var end int64
	for _, p := range passages {
		end = max(end, p.EndMS)
	}
	for i, p := range passages {
		if p.StarterCues&topic.Starter.Bit == 0 {
			continue
		}
		score := topicCosine(p.Vector, topic.Vector)
		control := topicCosine(p.Vector, controls[0])
		for _, c := range controls[1:] {
			control = max(control, topicCosine(p.Vector, c))
		}
		margin := score - control
		if starterMatch(topic.Starter, p, end, score, margin) {
			d.Reason = topicReasonStarter
			d.Spans = append(d.Spans, topicSpan{StartMS: p.StartMS, EndMS: p.EndMS, FirstPassage: i, LastPassage: i, WordCount: p.WordCount, PeakScore: score, MinScore: score, MinMargin: margin})
		}
	}
	return d
}
