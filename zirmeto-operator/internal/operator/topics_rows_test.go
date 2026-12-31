package operator

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// A result set that fails part way is an error, not a short list: closing
// the rows after a failed iteration reports nothing, rows.Err does.
func TestQueryTopicRowsReportsAFailureInTheMiddleOfTheResults(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE t(n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`WITH RECURSIVE c(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM c WHERE n<4999) INSERT INTO t SELECT n FROM c`); err != nil {
		t.Fatal(err)
	}
	all, err := queryTopicRows(context.Background(), db, func(scan func(...any) error) (int, error) {
		var n int
		err := scan(&n)
		return n, err
	}, `SELECT n FROM t ORDER BY n`)
	if err != nil || len(all) != 5000 {
		t.Fatalf("whole result: %d rows, %v", len(all), err)
	}
	// The rows after the 500th overflow, so the failure comes from the
	// iteration itself, after rows that scanned well.
	got, err := queryTopicRows(context.Background(), db, func(scan func(...any) error) (int, error) {
		var n int
		err := scan(&n)
		return n, err
	}, `WITH RECURSIVE c(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM c WHERE n<999) SELECT CASE WHEN n<500 THEN n ELSE abs(-9223372036854775807-1) END FROM c`)
	if err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("a result set cut short read as complete: %d rows, err %v", len(got), err)
	}
	// The connection is free again for the next statement.
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM t`).Scan(&n); err != nil || n != 5000 {
		t.Fatalf("after the failed read: %d %v", n, err)
	}
}
