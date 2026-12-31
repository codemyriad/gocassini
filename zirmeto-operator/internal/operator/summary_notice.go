package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// summaryNotice is where a meeting's summary was sent (#532).
type summaryNotice struct {
	Host   string `json:"host"`
	Reason string `json:"reason,omitempty"`
}

// projectSummaryNotices adds summarySentTo to the catalog entries whose
// job's summary a receiver accepted. An entry's id is its job's id, so an
// imported meeting gets none. Added when served, like room names: the stored
// entries are not rewritten.
func (s *Store) projectSummaryNotices(ctx context.Context, entries []json.RawMessage) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, summary_sent_host, COALESCE(summary_sent_reason, '') FROM jobs WHERE COALESCE(summary_sent_host, '') <> ''`)
	if err != nil {
		return nil, fmt.Errorf("read summary notices: %w", err)
	}
	notices := map[string]summaryNotice{}
	for rows.Next() {
		var id string
		var notice summaryNotice
		if err := rows.Scan(&id, &notice.Host, &notice.Reason); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read summary notices: %w", err)
		}
		notices[id] = notice
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(notices) == 0 {
		return entries, nil
	}
	out := make([]json.RawMessage, len(entries))
	for i, raw := range entries {
		out[i] = raw
		var fields map[string]json.RawMessage
		var id string
		if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["id"], &id) != nil {
			continue
		}
		notice, ok := notices[id]
		if !ok {
			continue
		}
		fields["summarySentTo"], _ = json.Marshal(notice)
		if projected, err := json.Marshal(fields); err == nil {
			out[i] = projected
		}
	}
	return out, nil
}

// claimSummaryNoticePost reports what to tell jobID's room about its
// summary (#532) and marks it told, once: when a receiver accepted its
// summary, it was published, its audience is the room (the others get no chat
// post) and its room is known. ok is false otherwise, or once told.
func (s *Store) claimSummaryNoticePost(ctx context.Context, jobID, at string) (summaryNotice, talkJobBinding, bool, error) {
	var notice summaryNotice
	var binding sql.NullString
	var audience string
	var published, posted bool
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(summary_sent_host, ''), COALESCE(summary_sent_reason, ''), talk_binding, audience_mode,
 EXISTS(SELECT 1 FROM job_attempts WHERE job_id = jobs.id AND state = 'succeeded' AND stage = 'done'),
 summary_notice_posted_at IS NOT NULL
 FROM jobs WHERE id = ?`, jobID).Scan(&notice.Host, &notice.Reason, &binding, &audience, &published, &posted)
	if err == sql.ErrNoRows {
		return summaryNotice{}, talkJobBinding{}, false, nil
	}
	if err != nil {
		return summaryNotice{}, talkJobBinding{}, false, fmt.Errorf("read summary notice: %w", err)
	}
	var b talkJobBinding
	if notice.Host == "" || !published || posted || normalizeSavedAudience(audience) != shareAudienceRoom ||
		!binding.Valid || json.Unmarshal([]byte(binding.String), &b) != nil || strings.TrimSpace(b.Owner) == "" || strings.TrimSpace(b.RoomToken) == "" {
		return summaryNotice{}, talkJobBinding{}, false, nil
	}
	result, err := s.db.ExecContext(ctx, `UPDATE jobs SET summary_notice_posted_at = ? WHERE id = ? AND summary_notice_posted_at IS NULL`, at, jobID)
	if err != nil {
		return summaryNotice{}, talkJobBinding{}, false, fmt.Errorf("mark summary notice posted: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return summaryNotice{}, talkJobBinding{}, false, err
	}
	b.Owner, b.RoomToken = strings.TrimSpace(b.Owner), strings.TrimSpace(b.RoomToken)
	return notice, b, true, nil
}

// postSummaryNotice tells a meeting's room, once, that its summary was sent
// (#532). The delivery worker calls it when a receiver accepts a
// summary.completed. Best effort: a failure is logged and never retried.
func (rt *Runtime) postSummaryNotice(jobID string) {
	rt.summaryNoticeMu.Lock()
	defer rt.summaryNoticeMu.Unlock()
	rt.postSummaryNoticeLocked(jobID)
}

// postSummaryNoticeLocked is postSummaryNotice for a caller holding
// summaryNoticeMu.
func (rt *Runtime) postSummaryNoticeLocked(jobID string) {
	sink, ok := rt.sink().(interface {
		talkNotificationClient() *talkNotificationClient
	})
	if !ok {
		return
	}
	client := sink.talkNotificationClient()
	if client == nil {
		return
	}
	notice, binding, ok, err := rt.store.claimSummaryNoticePost(rt.ctx, jobID, nowUTCString())
	if err != nil {
		rt.logger.Printf("Talk summary notice skipped id=%s: %v", jobID, err)
	}
	if !ok {
		return
	}
	if _, err := client.sendSummaryNotice(rt.ctx, binding, jobID, notice); err != nil {
		rt.logger.Printf("Talk summary notice failed id=%s: %v", jobID, err)
	}
}
