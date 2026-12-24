package operator

import (
	"context"
	"database/sql"
	"testing"
)

// A topic is carried through an alias it was confirmed under, and a failed
// read of the aliases is an error rather than "not carried": scoring would
// otherwise suggest a topic the meeting already has.
func TestTopicCarriedReadsAliasesAndReportsAFailedRead(t *testing.T) {
	s, _ := newTopicsTestService(t)
	ctx := context.Background()
	if _, err := s.store.db.Exec(`INSERT INTO topic_tag_alias(alias_tag_id,tag_id,created_at) VALUES('tag_local','tag_x',1)`); err != nil {
		t.Fatal(err)
	}
	carried := topicCarried{ids: map[string]bool{"tag_local": true}, labels: map[string]bool{}}
	check := func(tagID string) (has bool, err error) {
		err = s.store.inTx(ctx, func(tx *sql.Tx) error {
			var err error
			has, err = carried.has(ctx, tx, topicForScoring{TagID: tagID})
			return err
		})
		return has, err
	}
	if has, err := check("tag_x"); err != nil || !has {
		t.Fatalf("through its alias: %v %v", has, err)
	}
	if has, err := check("tag_y"); err != nil || has {
		t.Fatalf("another topic: %v %v", has, err)
	}
	if _, err := s.store.db.Exec(`ALTER TABLE topic_tag_alias RENAME TO topic_tag_alias_gone`); err != nil {
		t.Fatal(err)
	}
	if has, err := check("tag_x"); err == nil {
		t.Fatalf("a failed alias read answered %v without an error", has)
	}
}
