package operator

import (
	"context"
	"database/sql"
	"errors"
)

// sameSpace says whether vectors made under v and o can be compared: the
// same model and the same embedding recipe.
func (v topicVersions) sameSpace(o topicVersions) bool {
	return v.ModelRevision == o.ModelRevision && v.RecipeVersion == o.RecipeVersion
}

// samePassages says whether a transcript cut and embedded under v and o
// gives the same passages and vectors: sameSpace, and the same chunker.
func (v topicVersions) samePassages(o topicVersions) bool {
	return v.sameSpace(o) && v.ChunkerVersion == o.ChunkerVersion
}

// versions are the versions a meeting's passages were made under.
func (p topicPassageSet) versions() topicVersions {
	return topicVersions{ModelRevision: p.ModelRevision, ChunkerVersion: p.ChunkerVersion, RecipeVersion: p.RecipeVersion, DetectorVersion: p.DetectorVersion}
}

// versions are the versions a proposal's centroid was made under.
func (p storedProposal) versions() topicVersions {
	return topicVersions{ModelRevision: p.ModelRevision, ChunkerVersion: p.Chunker, RecipeVersion: p.Recipe}
}

// bestControlCosine is a vector's cosine to the nearest control: the score a
// topic's must beat by the margin. controls must not be empty.
func bestControlCosine(vector []float32, controls [][]float32) float64 {
	best := topicCosine(vector, controls[0])
	for _, c := range controls[1:] {
		best = max(best, topicCosine(vector, c))
	}
	return best
}

// rescoreTopicOnMeeting scores one topic on one meeting from the meeting's
// stored vectors and writes the result. scored is false when the meeting has
// no vectors in the current vector space. The write is skipped when the
// meeting, its vectors or the topic changed since inputs were read: a meeting
// with newer passages or no longer checked is the worker's to score, and a
// retired one is gone. A topic retired, redefined or given a new gate
// meanwhile returns errTopicChanged: its new state queued its own rescore.
func (t *topicsService) rescoreTopicOnMeeting(ctx context.Context, topic topicForScoring, inputs topicScoringInputs, name string) (scored bool, err error) {
	set, ok, err := t.vectors.meeting(ctx, name)
	if err != nil {
		return false, err
	}
	if !ok || !set.versions().sameSpace(inputs.Versions) {
		return false, nil
	}
	single := topicScoringInputs{Versions: inputs.Versions, Controls: inputs.Controls, Topics: []topicForScoring{topic}, ScorerKey: inputs.ScorerKey}
	scores := scoreMeetingTopics(set.passages(), single)
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		var key, state string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(embed_key,''),state FROM topic_meeting WHERE meeting_id=?`, name).Scan(&key, &state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if key != set.EmbedKey || state != topicStateDone {
			return nil
		}
		if unchanged, err := topicUnchangedTx(ctx, tx, topic, inputs.Versions); err != nil {
			return err
		} else if !unchanged {
			return errTopicChanged
		}
		if err := t.store.notRetired(ctx, name); err != nil {
			if errors.Is(err, errMeetingRetired) {
				return nil
			}
			return err
		}
		return t.store.applyScores(ctx, tx, name, set.PayloadSHA256, scores)
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// topicUnchangedTx says, inside tx, whether a topic is still what it was
// scored as: active, with the same definition and the same effective scorer
// constants. A topic that is not was retired, or its change queued its own
// rescore, so scores made from the older state must not be written.
func topicUnchangedTx(ctx context.Context, tx *sql.Tx, topic topicForScoring, v topicVersions) (bool, error) {
	var status, sha string
	if err := tx.QueryRowContext(ctx, `SELECT status,definition_sha FROM topic_library WHERE tag_id=?`, topic.TagID).Scan(&status, &sha); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if status != topicStatusActive || sha != topic.DefinitionSHA {
		return false, nil
	}
	key, err := effectiveScorerKeyTx(ctx, tx, topic, v)
	if err != nil {
		return false, err
	}
	return key == topic.scorerKey(), nil
}

// currentScoresTx keeps, inside tx, the scores of topics that are unchanged
// since they were scored (topicUnchangedTx).
func currentScoresTx(ctx context.Context, tx *sql.Tx, scores []topicMeetingScore, v topicVersions) ([]topicMeetingScore, error) {
	kept := make([]topicMeetingScore, 0, len(scores))
	for _, sc := range scores {
		unchanged, err := topicUnchangedTx(ctx, tx, sc.Topic, v)
		if err != nil {
			return nil, err
		}
		if unchanged {
			kept = append(kept, sc)
		}
	}
	return kept, nil
}
