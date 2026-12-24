package operator

import (
	"context"
	"database/sql"
	"errors"
)

// topicRowsQuerier is a database or a transaction.
type topicRowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryTopicRows runs query and returns every row, each made by scan from the
// row's Scan. The result set is read to its end and closed before it returns,
// so the caller can run its next statement at once on the annotations
// store's single connection. A failure in the middle of the result set is an
// error, never a short list.
func queryTopicRows[T any](ctx context.Context, q topicRowsQuerier, scan func(func(...any) error) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []T
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		out = append(out, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return out, nil
}

// scanTopicString scans a row of one text column.
func scanTopicString(scan func(...any) error) (string, error) {
	var s string
	err := scan(&s)
	return s, err
}
