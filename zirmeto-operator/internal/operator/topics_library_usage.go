package operator

import (
	"context"
	"encoding/json"
)

// topicLibraryCounts is one topic's use over a caller's visible meetings.
type topicLibraryCounts struct {
	usage     topicUsage
	confirmed int
}

// libraryUsage counts each topic's use over the visible meetings, for one
// topic (tagID) or for all (""): the meetings carrying its tag, its pending
// suggestions and its confirmations. checked is how many of the meetings
// were checked. One statement reads it all, so the visible set is parsed once
// per count, not once per topic.
func (s *topicsStore) libraryUsage(ctx context.Context, visible []string, tagID string) (counts map[string]topicLibraryCounts, checked int, err error) {
	set, _ := json.Marshal(uniqueNames(visible))
	rows, err := s.db.QueryContext(ctx, `WITH v(name) AS (SELECT value FROM json_each(?1))
SELECT 'carriers',tag_id,COUNT(DISTINCT meeting_id) FROM annotation_tag WHERE meeting_id IN (SELECT name FROM v) AND (?2='' OR tag_id=?2) GROUP BY tag_id
UNION ALL SELECT 'pending',tag_id,COUNT(*) FROM topic_suggestion WHERE state='pending' AND meeting_id IN (SELECT name FROM v) AND (?2='' OR tag_id=?2) GROUP BY tag_id
UNION ALL SELECT 'confirmed',tag_id,COUNT(*) FROM topic_verdict WHERE verdict='confirmed' AND meeting_id IN (SELECT name FROM v) AND (?2='' OR tag_id=?2) GROUP BY tag_id
UNION ALL SELECT 'checked','',COUNT(*) FROM topic_meeting WHERE state=?3 AND meeting_id IN (SELECT name FROM v)`, string(set), tagID, topicStateDone)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	counts = map[string]topicLibraryCounts{}
	for rows.Next() {
		var kind, id string
		var n int
		if err := rows.Scan(&kind, &id, &n); err != nil {
			return nil, 0, err
		}
		c := counts[id]
		switch kind {
		case "carriers":
			c.usage.Meetings = n
		case "pending":
			c.usage.Pending = n
		case "confirmed":
			c.confirmed = n
		case "checked":
			checked = n
			continue
		}
		counts[id] = c
	}
	return counts, checked, rows.Err()
}

// readyDefinitions are the digests of active topics' definitions with a
// vector for versions: the topics so defined are being suggested. Only those
// vectors are read, so a vector of a retired topic or of a replaced
// definition that does not decode leaves the library readable.
func (s *topicsStore) readyDefinitions(ctx context.Context, v topicVersions) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sha,vector FROM topic_text_vector WHERE kind=? AND model_revision=? AND recipe_version=?
 AND sha IN (SELECT definition_sha FROM topic_library WHERE status='active')`, topicTextDefinition, v.ModelRevision, v.RecipeVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ready := map[string]bool{}
	for rows.Next() {
		var sha string
		var blob []byte
		if err := rows.Scan(&sha, &blob); err != nil {
			return nil, err
		}
		if _, err := decodeTopicVector(blob); err != nil {
			return nil, err
		}
		ready[sha] = true
	}
	return ready, rows.Err()
}

// withUsage is a topic view with its use over the visible meetings, for the
// answer of a write: the same counts the library shows.
func (t *topicsService) withUsage(ctx context.Context, view topicView, visible []string) topicView {
	counts, _, err := t.store.libraryUsage(ctx, visible, view.TagID)
	if err != nil {
		// The write is saved; the counts are shown again with the library.
		t.logf("topics: usage of %s: %v", view.TagID, err)
		return view
	}
	view.Usage = counts[view.TagID].usage
	return view
}
