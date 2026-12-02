package operator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	ann "cassini-annotations"
	"cassini-annotations/startertopics"
)

const starterOrigin = "starter:"
const topicReasonStarter = "starter-passage"

// Included in the scorer key so changing the policy rescores saved passages.
// Similarity is the default; a starter may ask for more.
type starterScoringPolicy struct {
	MinWords             int
	Similarity, Margin   float64
	OpeningMS, ClosingMS int64
}

var starterPolicy = starterScoringPolicy{MinWords: 4, Similarity: 0.61, Margin: 0.015, OpeningMS: 300000, ClosingMS: 120000}

// starterAuthor is the actor recorded for library changes Cassini makes.
const starterAuthor = "Cassini starter library"

// installStarters brings the library up to the catalogue, one library
// version at a time and each version once: on opt-in, and on a server already
// trying the preview. Library edits, retirements and existing names belong to
// the people using it. A starter nobody edited moves to its current wording.
func (s *topicsStore) installStarters(ctx context.Context) error {
	// The first build of the tag index is still running: wait for it, so a
	// starter finds the tag people already use under its name. The worker
	// reconciles again as soon as the build is done (startersDue).
	if s.rebuildPending.Load() {
		s.startersDeferred.Store(true)
		return nil
	}
	for version := 1; version <= startertopics.LibraryVersion; version++ {
		marker := fmt.Sprintf("starter_library_v%d", version)
		if done, err := s.meta(ctx, marker); err != nil {
			return err
		} else if done == "1" {
			continue
		}
		if err := s.inTx(ctx, func(tx *sql.Tx) error {
			claimed, err := tx.ExecContext(ctx, `INSERT INTO topic_meta(key,value) VALUES(?,'1') ON CONFLICT(key) DO NOTHING`, marker)
			if err != nil {
				return err
			}
			if n, err := claimed.RowsAffected(); err != nil || n == 0 {
				return err
			}
			if err := addStarters(ctx, tx, version, s.unix()); err != nil {
				return err
			}
			return rewordStarters(ctx, tx, s.unix())
		}); err != nil {
			return err
		}
	}
	s.startersDeferred.Store(false)
	return nil
}

// startersDue says whether an installation that waited for the first build
// of the tag index can run now that the build is done.
func (s *topicsStore) startersDue() bool {
	return s.startersDeferred.Load() && !s.rebuildPending.Load()
}

// addStarters installs the starters a library version introduced.
func addStarters(ctx context.Context, tx *sql.Tx, version int, now int64) error {
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_library WHERE status='active'`).Scan(&active); err != nil {
		return err
	}
	for _, starter := range startertopics.Catalog {
		if starter.Added != version {
			continue
		}
		if active >= maxActiveTopics {
			break
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_library WHERE label_folded=? OR origin=?)`, foldTagLabel(starter.Label), starterOrigin+starter.Key).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		// A tag people already use under this name becomes the starter, as a
		// described tag does: a confirm then marks that tag, never a second
		// one with the same name.
		id, found, err := tagInUseByLabel(ctx, tx, starter.Label)
		if err != nil {
			return err
		}
		if !found {
			if id, err = ann.NewAnnotationTagID(); err != nil {
				return err
			}
		}
		if err := insertLibraryTopic(ctx, tx, starterAuthor, now, libraryInsert{TagID: id, Label: starter.Label, Definition: starter.Definition, Origin: starterOrigin + starter.Key}); err != nil {
			return err
		}
		active++
	}
	return nil
}

// tagInUseByLabel is the tag the indexed recordings use for label, whoever
// may read them: the one on the most recordings, then the one spelled exactly
// so, then the smallest id. A tag that is a library topic already is
// not offered. Only a starter asks: its name is Cassini's own, so taking the
// id tells nobody that a meeting they cannot read carries the word.
func tagInUseByLabel(ctx context.Context, tx *sql.Tx, label string) (string, bool, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT t.tag_id FROM annotation_tag t
 JOIN meeting_annotations m ON m.opus_name=t.opus_name AND m.state=?2
 WHERE t.label_folded=?1 AND NOT EXISTS(SELECT 1 FROM topic_library l WHERE l.tag_id=t.tag_id)
 GROUP BY t.tag_id ORDER BY COUNT(*) DESC, SUM(t.label=?3) DESC, t.tag_id LIMIT 1`,
		foldTagLabel(label), annotationsStateIndexed, label).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// rewordStarters moves starters still on a definition Cassini shipped earlier
// to the current one, as a recorded edit. An edited definition has another
// hash and is left alone.
func rewordStarters(ctx context.Context, tx *sql.Tx, now int64) error {
	for _, starter := range startertopics.Catalog {
		for _, earlier := range starter.Earlier {
			// The database has one connection: read the ids before writing.
			rows, err := tx.QueryContext(ctx, `SELECT tag_id FROM topic_library WHERE origin=? AND definition_sha=?`, starterOrigin+starter.Key, topicDefinitionSHA(earlier))
			if err != nil {
				return err
			}
			var ids []string
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			for _, id := range ids {
				row, exists, err := topicByID(ctx, tx, id)
				if err != nil || !exists {
					return err
				}
				row.Revision++
				if _, err := tx.ExecContext(ctx, `UPDATE topic_library SET definition=?,definition_sha=?,revision=?,updated_by=?,updated_at=? WHERE tag_id=?`,
					starter.Definition, topicDefinitionSHA(starter.Definition), row.Revision, starterAuthor, now, id); err != nil {
					return err
				}
				if err := appendTopicEvent(ctx, tx, id, row.Revision, starterAuthor, now, topicChange{Kind: "definition", Label: row.Label, Definition: starter.Definition, Color: row.Color, Icon: row.Icon, Status: row.Status}); err != nil {
					return err
				}
				if row.Status == topicStatusActive {
					if err := addRescoreTx(ctx, tx, id); err != nil {
						return err
					}
					if err := markProposalRoomsDirtyTx(ctx, tx, now); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// currentStarter is the starter a library topic still is: it came from the
// catalogue and holds a definition Cassini wrote. An earlier wording keeps the
// cue rules until installStarters replaces it.
func currentStarter(origin, definitionSHA string) *startertopics.Starter {
	for i := range startertopics.Catalog {
		s := &startertopics.Catalog[i]
		if origin != starterOrigin+s.Key {
			continue
		}
		for _, definition := range append([]string{s.Definition}, s.Earlier...) {
			if definitionSHA == topicTextSHA(definition) {
				return s
			}
		}
	}
	return nil
}

// starterViewOf is what the library tells the editor about a topic that still
// follows the cue rules, or nil.
func starterViewOf(row topicLibraryRow) *topicStarterView {
	starter := currentStarter(row.Origin, row.DefinitionSHA)
	if starter == nil {
		return nil
	}
	switch starter.Position {
	case startertopics.Opening:
		return &topicStarterView{Position: "opening"}
	case startertopics.Closing:
		return &topicStarterView{Position: "closing"}
	default:
		return &topicStarterView{Position: "anywhere"}
	}
}

// An explicit cue narrows these broad concepts. One grounded passage is
// useful for navigation, even when it only takes a few words to end a call.
func starterMatch(starter *startertopics.Starter, p topicPassage, end int64, score, margin float64) bool {
	if p.StarterCues&starter.Bit == 0 || p.WordCount < starterPolicy.MinWords || score < max(starterPolicy.Similarity, starter.Similarity) || margin < starterPolicy.Margin {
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

// starterRule is what the catalogue decides about scoring one starter. The
// rules are in the scorer key, so a changed bit, position or threshold
// rescores. Changed cue patterns need a new chunker version instead: the cue
// bits are stored with the passages.
type starterRule struct {
	Key        string  `json:"key"`
	Bit        uint16  `json:"bit"`
	Position   int     `json:"position"`
	Similarity float64 `json:"similarity"`
}

func starterRules() []starterRule {
	rules := make([]starterRule, 0, len(startertopics.Catalog))
	for _, s := range startertopics.Catalog {
		rules = append(rules, starterRule{s.Key, s.Bit, int(s.Position), s.Similarity})
	}
	return rules
}
