package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
)

// Topic receipts make the topic writes that change no file idempotent: a
// library write, a reject or reopen, a proposal decision and a batch keep
// their answer in topic_receipt under (caller, request id), with a hash of
// the request. A retry with the same id and request is answered from the
// receipt; the same id with another request is refused. Retiring a meeting
// deletes or scrubs the receipts that name it (forgetTopicMeeting).

// topicReceiptPending is what a batch's receipt holds while the batch runs.
const topicReceiptPending = `{"pending":true}`

// topicReceipt is one topic_receipt row.
type topicReceipt struct {
	Hash      string
	Response  []byte
	CreatedAt int64
}

// pending says whether the receipt belongs to a batch that has not answered.
func (r topicReceipt) pending() bool { return string(r.Response) == topicReceiptPending }

// replayedBody is the stored answer, marked as a replay.
func (r topicReceipt) replayedBody() map[string]any {
	var body map[string]any
	_ = json.Unmarshal(r.Response, &body)
	if body == nil {
		body = map[string]any{}
	}
	body["replayed"] = true
	return body
}

// errTopicRequestCollision refuses a request id already used for another
// request.
func errTopicRequestCollision() *topicError {
	return refuseTopic(http.StatusConflict, "request-collision")
}

// lookupTopicReceipt reads the receipt of a request id; found is false when
// the id is new.
func lookupTopicReceipt(ctx context.Context, q topicQuerier, caller, requestID string) (r topicReceipt, found bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT request_hash,response,created_at FROM topic_receipt WHERE caller=? AND request_id=?`, caller, requestID).Scan(&r.Hash, &r.Response, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return topicReceipt{}, false, nil
	}
	return r, err == nil, err
}

// usedTopicReceipt is the receipt of a request id used for this same
// request (hash); found is false when the id is new, and a receipt of another
// request is a request-collision refusal.
func usedTopicReceipt(ctx context.Context, q topicQuerier, caller, requestID, hash string) (topicReceipt, bool, error) {
	r, found, err := lookupTopicReceipt(ctx, q, caller, requestID)
	if err != nil || !found {
		return r, false, err
	}
	if r.Hash != hash {
		return r, false, errTopicRequestCollision()
	}
	return r, true, nil
}

// topicReplayed carries a replayed answer out of a route's checks or its
// transaction; writeTopicFailure writes it.
type topicReplayed struct {
	status int
	body   any
}

func (r *topicReplayed) Error() string { return "replayed" }

// replayTopicWrite answers a used request id. It returns nil when the id is
// new, a *topicReplayed built by answer when it was used for this request,
// and a request-collision refusal when it was used for another. Called first
// outside the write transaction and again inside it, so two identical
// requests cannot both pass.
func replayTopicWrite(ctx context.Context, q topicQuerier, caller, requestID, hash string, answer func(topicReceipt) (*topicReplayed, error)) error {
	r, found, err := usedTopicReceipt(ctx, q, caller, requestID, hash)
	if err != nil || !found {
		return err
	}
	replay, err := answer(r)
	if err != nil {
		return err
	}
	return replay
}

// replayStoredAnswer answers a replay with the stored answer itself.
func replayStoredAnswer(r topicReceipt) (*topicReplayed, error) {
	return &topicReplayed{status: http.StatusOK, body: r.replayedBody()}, nil
}

// insertTopicReceipt stores a request's answer. opusName is the one meeting
// the receipt is about ("" for none): retiring that meeting deletes it.
func insertTopicReceipt(ctx context.Context, tx *sql.Tx, caller, requestID, hash, opusName string, response []byte, now int64) error {
	opus := sql.NullString{String: opusName, Valid: opusName != ""}
	_, err := tx.ExecContext(ctx, `INSERT INTO topic_receipt(caller,request_id,request_hash,meeting_id,response,created_at) VALUES(?,?,?,?,?,?)`, caller, requestID, hash, opus, response, now)
	return err
}

// addTopicReceiptTargets names the meetings a receipt's answer is about, so
// retiring one scrubs it from the answer.
func addTopicReceiptTargets(ctx context.Context, tx *sql.Tx, caller, requestID string, names ...string) error {
	for _, name := range names {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO topic_receipt_target(caller,request_id,meeting_id) VALUES(?,?,?)`, caller, requestID, name); err != nil {
			return err
		}
	}
	return nil
}

// settleTopicReceipt replaces a pending receipt's answer.
func settleTopicReceipt(ctx context.Context, tx *sql.Tx, caller, requestID string, response []byte) error {
	_, err := tx.ExecContext(ctx, `UPDATE topic_receipt SET response=? WHERE caller=? AND request_id=?`, response, caller, requestID)
	return err
}

// deleteTopicReceipt frees a request id.
func deleteTopicReceipt(ctx context.Context, tx *sql.Tx, caller, requestID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM topic_receipt WHERE caller=? AND request_id=?`, caller, requestID)
	return err
}
