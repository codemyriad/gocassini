package operator

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// The annotations store is shared with commands run beside the operator
// (backfill-topics, backfill-annotations), each its own process with its own
// connection. A transaction that reads and then writes must not fail because
// the other process committed between its read and its write: it waits for
// the other writer instead.
func TestAnnotationsReadThenWriteSurvivesACommitFromAnotherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), annotationsStoreFilename)
	operator, err := openAnnotationStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	command, err := openAnnotationStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer command.Close()
	ctx := context.Background()
	if _, err := operator.db.Exec(`INSERT INTO topic_meta(key,value) VALUES('a','0'),('b','0')`); err != nil {
		t.Fatal(err)
	}
	committed := make(chan error, 1)
	err = operator.inTx(ctx, func(tx *sql.Tx) error {
		var value string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM topic_meta WHERE key='a'`).Scan(&value); err != nil {
			return err
		}
		// The other process commits while this transaction is between its
		// read and its write.
		go func() {
			_, err := command.db.Exec(`UPDATE topic_meta SET value='1' WHERE key='b'`)
			committed <- err
		}()
		select {
		case err := <-committed:
			committed <- err
		case <-time.After(200 * time.Millisecond):
		}
		_, err := tx.ExecContext(ctx, `UPDATE topic_meta SET value='1' WHERE key='a'`)
		return err
	})
	if err != nil {
		t.Fatalf("the operator's transaction failed on the other process's commit: %v", err)
	}
	if err := <-committed; err != nil {
		t.Fatalf("the other process's write: %v", err)
	}
	var a, b string
	if err := operator.db.QueryRow(`SELECT (SELECT value FROM topic_meta WHERE key='a'),(SELECT value FROM topic_meta WHERE key='b')`).Scan(&a, &b); err != nil || a != "1" || b != "1" {
		t.Fatalf("a=%s b=%s %v", a, b, err)
	}
}
