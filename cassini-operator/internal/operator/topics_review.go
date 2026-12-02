package operator

import (
	ann "cassini-annotations"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reviewing suggestions (docs/proposals/automatic-tagging, "Review: states
// and API"). A confirm writes a whole-meeting mark or the selected time-range
// marks, credited to the person, and the verdict in the same transaction. Nothing reaches the file
// before a confirm, and no score is ever served.

const (
	topicDecisionConfirm  = "confirm"
	topicDecisionPassages = "confirm-passages"
	topicDecisionReject   = "reject"
	topicDecisionUndo     = "undo"
	topicDecisionReopen   = "reopen"
)

// topicSuggestionView is one pending suggestion for a meeting.
type topicSuggestionView struct {
	TagID        string              `json:"tagId"`
	Label        string              `json:"label"`
	Definition   string              `json:"definition"`
	Color        *string             `json:"color"`
	Icon         *string             `json:"icon"`
	Rule         string              `json:"rule"`
	SupportWords int                 `json:"supportWords"`
	Evidence     []topicEvidenceView `json:"evidence"`
}

type topicEvidenceView struct {
	StartMS   int64 `json:"startMs"`
	EndMS     int64 `json:"endMs"`
	WordCount int   `json:"wordCount"`
	Counted   bool  `json:"counted"`
}

type topicDecidedView struct {
	TagID   string `json:"tagId"`
	Label   string `json:"label"`
	Verdict string `json:"verdict"`
	Source  string `json:"source"`
	By      string `json:"by,omitempty"`
	At      string `json:"at"`
}

// topicMeetingView is GET annotations/topics/meetings/<id>.
type topicMeetingView struct {
	Enabled           bool                  `json:"enabled"`
	State             string                `json:"state"`
	Reason            string                `json:"reason,omitempty"`
	Language          string                `json:"language"`
	ValidatedLanguage bool                  `json:"validatedLanguage"`
	Confirmable       bool                  `json:"confirmable"`
	BlockedReason     string                `json:"blockedReason,omitempty"`
	Suggestions       []topicSuggestionView `json:"suggestions"`
	Decided           []topicDecidedView    `json:"decided"`
}

func (s *annotationService) routeTopicReview(w http.ResponseWriter, r *http.Request, caller string, parts []string) bool {
	switch {
	case len(parts) == 2 && parts[0] == "meetings" && r.Method == http.MethodGet:
		s.serveMeetingSuggestions(w, r, caller, parts[1])
	case len(parts) == 3 && parts[0] == "meetings" && r.Method == http.MethodPost:
		s.decideSuggestion(w, r, caller, parts[1], parts[2])
	case len(parts) == 1 && parts[0] == "coverage" && r.Method == http.MethodGet:
		s.serveTopicCoverage(w, r, caller)
	case len(parts) >= 1 && (parts[0] == "meetings" || parts[0] == "coverage"):
		writeMethodNotAllowed(w, "GET, POST")
	default:
		return s.routeTopicQueue(w, r, caller, parts)
	}
	return true
}

func (s *annotationService) serveMeetingSuggestions(w http.ResponseWriter, r *http.Request, caller, meetingID string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	if !isPlainMeetingID(meetingID) {
		writeJSONError(w, http.StatusBadRequest, "that is not a meeting id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), annotateRequestTimeout)
	defer cancel()
	_, opusName, _, ok := s.visibleRecording(ctx, w, r, caller, meetingID)
	if !ok {
		return
	}
	// As the caller, right now: a share Nextcloud stopped honouring since the
	// list was built serves nothing.
	if _, err := s.authorizeRecording(ctx, caller, opusName); err != nil {
		s.answerFailure(w, r, "topics meeting="+meetingID, err)
		return
	}
	view, err := s.rt.topics.meetingView(ctx, opusName)
	if err != nil {
		s.answerFailure(w, r, "topics meeting="+meetingID, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// meetingView is what the meeting page shows of one meeting's suggestions.
func (t *topicsService) meetingView(ctx context.Context, opusName string) (topicMeetingView, error) {
	view := topicMeetingView{Enabled: true, State: "not-checked", Language: "unknown", Suggestions: []topicSuggestionView{}, Decided: []topicDecidedView{}}
	var state, reason string
	var language, detector sql.NullString
	err := t.store.db.QueryRowContext(ctx, `SELECT state,reason,language,detector_version FROM topic_meeting WHERE opus_name=?`, opusName).Scan(&state, &reason, &language, &detector)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return view, err
	default:
		view.State, view.Reason = state, reason
		if state == topicStateQueued || state == topicStateRunning {
			view.State = "waiting"
		}
		if state == topicStateDone && language.String != "" && language.String != "unknown" && detector.String == topicsExpectedDetectorVersion {
			view.Language = language.String
		}
		view.ValidatedLanguage = topicsLanguageValidated(language.String, detector.String)
	}
	view.Confirmable = true
	if doc, err := t.store.document(ctx, opusName); err == nil && doc.Resolved != nil && !*doc.Resolved {
		view.Confirmable, view.BlockedReason = false, "marks-unresolved"
	}
	rows, err := t.store.db.QueryContext(ctx, `SELECT s.tag_id,l.label,l.definition,l.color,l.icon,s.rule,s.support_words FROM topic_suggestion s
 JOIN topic_library l ON l.tag_id=s.tag_id AND l.status='active'
 WHERE s.opus_name=? AND s.state='pending' AND NOT EXISTS(SELECT 1 FROM topic_verdict v WHERE v.opus_name=s.opus_name AND v.tag_id=s.tag_id)
 ORDER BY s.support_words DESC, l.label_folded`, opusName)
	if err != nil {
		return view, err
	}
	for rows.Next() {
		var v topicSuggestionView
		if err := rows.Scan(&v.TagID, &v.Label, &v.Definition, &v.Color, &v.Icon, &v.Rule, &v.SupportWords); err != nil {
			rows.Close()
			return view, err
		}
		v.Evidence = []topicEvidenceView{}
		view.Suggestions = append(view.Suggestions, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return view, err
	}
	for i := range view.Suggestions {
		ev, err := t.store.db.QueryContext(ctx, `SELECT start_ms,end_ms,word_count,counted FROM topic_evidence WHERE opus_name=? AND tag_id=? ORDER BY ordinal`, opusName, view.Suggestions[i].TagID)
		if err != nil {
			return view, err
		}
		for ev.Next() {
			var e topicEvidenceView
			if err := ev.Scan(&e.StartMS, &e.EndMS, &e.WordCount, &e.Counted); err != nil {
				ev.Close()
				return view, err
			}
			view.Suggestions[i].Evidence = append(view.Suggestions[i].Evidence, e)
		}
		if err := errors.Join(ev.Err(), ev.Close()); err != nil {
			return view, err
		}
	}
	decided, err := t.store.db.QueryContext(ctx, `SELECT v.tag_id,COALESCE(l.label,v.tag_id),v.verdict,v.source,COALESCE(v.actor_id,''),v.at FROM topic_verdict v
 LEFT JOIN topic_library l ON l.tag_id=v.tag_id WHERE v.opus_name=? ORDER BY v.at DESC`, opusName)
	if err != nil {
		return view, err
	}
	defer decided.Close()
	for decided.Next() {
		var d topicDecidedView
		var at int64
		if err := decided.Scan(&d.TagID, &d.Label, &d.Verdict, &d.Source, &d.By, &at); err != nil {
			return view, err
		}
		d.At = time.Unix(at, 0).UTC().Format(time.RFC3339)
		view.Decided = append(view.Decided, d)
	}
	return view, decided.Err()
}

// topicDecisionRequest is the body of POST annotations/topics/meetings/<id>/<tagId>.
type topicDecisionRequest struct {
	RequestID string              `json:"requestId"`
	Decision  string              `json:"decision"`
	Passages  []topicPassageRange `json:"passages,omitempty"`
}

type topicPassageRange struct {
	StartMS int64 `json:"startMs"`
	EndMS   int64 `json:"endMs"`
}

// Canonical order keeps a retry of the same selection idempotent.
func validPassageSelection(ranges []topicPassageRange) bool {
	if len(ranges) == 0 || len(ranges) > maxAnnotateOps {
		return false
	}
	slices.SortFunc(ranges, func(a, b topicPassageRange) int {
		if a.StartMS != b.StartMS {
			return cmp.Compare(a.StartMS, b.StartMS)
		}
		return cmp.Compare(a.EndMS, b.EndMS)
	})
	for i, r := range ranges {
		if r.StartMS < 0 || r.EndMS <= r.StartMS || (i > 0 && ranges[i-1] == r) {
			return false
		}
	}
	return true
}

// topicDerivedID derives a stable id from parts: hex for request ids, an
// annotation operation id ("op_" and 26 base32 letters) when asked.
func topicDerivedID(operation bool, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	if operation {
		return "op_" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(sum[:16])
	}
	return hex.EncodeToString(sum[:])
}

func (s *annotationService) decideSuggestion(w http.ResponseWriter, r *http.Request, caller, meetingID, tagID string) {
	var in topicDecisionRequest
	if !readTopicRequest(w, r, &in) {
		return
	}
	if !annotateOpIDPattern.MatchString(in.RequestID) {
		writeJSONError(w, http.StatusBadRequest, "requestId is required")
		return
	}
	switch in.Decision {
	case topicDecisionPassages:
		if !validPassageSelection(in.Passages) {
			writeJSONError(w, http.StatusBadRequest, "choose between 1 and 200 distinct passage ranges")
			return
		}
	case topicDecisionConfirm, topicDecisionReject, topicDecisionUndo, topicDecisionReopen:
		if in.Passages != nil {
			writeJSONError(w, http.StatusBadRequest, "only confirm-passages accepts passages")
			return
		}
	default:
		writeJSONError(w, http.StatusBadRequest, "decision must be confirm, confirm-passages, reject, undo or reopen")
		return
	}
	if !isPlainMeetingID(meetingID) || !annotateOpIDPattern.MatchString(tagID) {
		http.NotFound(w, r)
		return
	}
	if !s.topicsOn(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), annotateRequestTimeout)
	defer cancel()
	relPath, opusName, visible, ok := s.visibleRecording(ctx, w, r, caller, meetingID)
	if !ok {
		return
	}
	if _, err := s.authorizeRecording(ctx, caller, opusName); err != nil {
		s.answerFailure(w, r, "topics decide meeting="+meetingID, err)
		return
	}
	target := topicDecisionTarget{caller: caller, meetingID: meetingID, opusName: opusName, relPath: relPath, visible: visible, tagID: tagID}
	var body any
	var err error
	switch in.Decision {
	case topicDecisionConfirm, topicDecisionPassages:
		body, err = s.confirmSuggestion(ctx, target, in.RequestID, in.Passages)
	case topicDecisionUndo:
		body, err = s.undoSuggestion(ctx, target, in.RequestID)
	default:
		body, err = s.recordVerdictChange(ctx, target, in)
	}
	if err != nil {
		var refusal *topicError
		if errors.As(err, &refusal) {
			writeJSON(w, refusal.status, refusal.body)
			return
		}
		s.answerFailure(w, r, "topics decide meeting="+meetingID, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// topicDecisionTarget is the (meeting, topic) a decision is about, as the
// caller reaches it: relPath is the recording in the caller's Files, visible
// the files the caller can read.
type topicDecisionTarget struct {
	caller    string
	meetingID string
	opusName  string
	relPath   string
	visible   []string
	tagID     string
}

// confirmSuggestion marks the meeting with the topic, as the caller, and
// records the verdict in the same transaction.
func (s *annotationService) confirmSuggestion(ctx context.Context, target topicDecisionTarget, clientRequest string, passages []topicPassageRange) (any, error) {
	t := s.rt.topics
	requestID := topicDerivedID(false, "topic-confirm", target.opusName, target.tagID, target.caller, clientRequest)
	operationID := topicDerivedID(true, "topic-confirm-op", requestID)
	if passages != nil {
		operationID = topicDerivedID(true, "topic-passages-op", requestID, topicRequestHash(passages))
	}
	replay := func() (any, bool, error) {
		return s.replayConfirm(ctx, target.caller, requestID, operationID, target.opusName, target.tagID)
	}
	// Replay first: after the first confirm the suggestion is no longer
	// pending, so the checks below would refuse a retry.
	if body, ok, err := replay(); err != nil || ok {
		return body, err
	}
	topic, exists, err := topicByID(ctx, t.store.db, target.tagID)
	if err != nil {
		return nil, err
	}
	if !exists || topic.Status != topicStatusActive {
		return nil, refuseTopic(http.StatusConflict, "topic-retired")
	}
	var state string
	err = t.store.db.QueryRowContext(ctx, `SELECT state FROM topic_suggestion WHERE opus_name=? AND tag_id=?`, target.opusName, target.tagID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && state != "pending") {
		// The same confirm may have just committed.
		if body, ok, err := replay(); err != nil || ok {
			return body, err
		}
		return nil, refuseTopic(http.StatusConflict, "not-pending")
	}
	if err != nil {
		return nil, err
	}
	store := s.rt.annotationReads()
	namespace, err := store.Namespace(ctx)
	if err != nil {
		if errors.Is(err, errAnnotationIndexBuilding) {
			return nil, &annotateFailure{status: http.StatusServiceUnavailable, public: "tag index preparing", cause: err}
		}
		return nil, err
	}
	var annotations json.RawMessage
	if doc, err := store.document(ctx, target.opusName); err == nil {
		annotations = doc.Annotations
	}
	mark := chooseMarkTag(annotations, topic)
	var verdict topicDecidedView
	request := annotateWriteRequest{
		Accepted: true, ActorKind: "person", RequestID: requestID, OperationID: operationID,
		Ops: confirmOps(mark, passages), TagStyles: confirmTagStyles(mark, topic), Namespace: namespace,
		InTx: func(ctx context.Context, tx *sql.Tx, written annotateResult) (err error) {
			verdict, err = t.recordConfirmTx(ctx, tx, target, topic, mark, operationID, passages, written)
			return err
		},
	}
	result, err := s.commitDocument(ctx, target.meetingID, target.opusName, target.relPath, target.visible, target.caller, request)
	if err != nil {
		var unresolved *ann.Failure
		if errors.As(err, &unresolved) && unresolved.Code == annotateExitUnresolved {
			return nil, refuseTopic(http.StatusConflict, "marks-unresolved")
		}
		if errors.Is(err, errAnnotateRequestCollision) {
			// The library's look changed between two tries: the first
			// confirm stands.
			if body, ok, err := replay(); err != nil || ok {
				return body, err
			}
		}
		return nil, err
	}
	if result.Replayed {
		body, _, err := replay()
		return body, err
	}
	return map[string]any{"verdict": verdict, "annotations": topicAnnotationsResponse(target.meetingID, result)}, nil
}

// topicMark is the tag a confirm marks the file with. alias: the file knows
// the topic under another tag id with the topic's name.
type topicMark struct {
	id, label string
	alias     bool
}

// chooseMarkTag picks the tag a confirm marks: the topic's own tag as the
// file names it, else a tag the file already has by the topic's name, so one
// file never shows two chips with one label, else the topic as the library
// names it. annotations is the file's projected document, if any.
func chooseMarkTag(annotations json.RawMessage, topic topicLibraryRow) topicMark {
	mark := topicMark{id: topic.TagID, label: topic.Label}
	var projected projectedDocument
	if len(annotations) == 0 || json.Unmarshal(annotations, &projected) != nil {
		return mark
	}
	for _, tag := range projected.Tags {
		if tag.ID == topic.TagID {
			return topicMark{id: topic.TagID, label: tag.Label}
		}
		if foldTagLabel(tag.Label) == foldTagLabel(topic.Label) {
			mark = topicMark{id: tag.ID, label: tag.Label, alias: true}
		}
	}
	return mark
}

// confirmOps are the marks a confirm writes: the whole meeting, or each
// chosen passage.
func confirmOps(mark topicMark, passages []topicPassageRange) []json.RawMessage {
	var ops []json.RawMessage
	add := func(target any) {
		op, _ := json.Marshal(map[string]any{"op": "mark", "tag": map[string]string{"id": mark.id, "label": mark.label}, "target": target})
		ops = append(ops, op)
	}
	if passages == nil {
		add(map[string]string{"kind": "meeting"})
		return ops
	}
	for _, p := range passages {
		add(map[string]any{"kind": "time-range", "startMs": p.StartMS, "endMs": p.EndMS})
	}
	return ops
}

// confirmTagStyles is the look a confirm gives a new tag. A style needs a
// palette colour: a topic without one (made without, or approved from a
// proposal) makes a plain tag, as any new tag is.
func confirmTagStyles(mark topicMark, topic topicLibraryRow) []annotateTagStyle {
	if topic.Color == nil {
		return nil
	}
	style := annotateTagStyle{Label: mark.label, Color: *topic.Color}
	if topic.Icon != nil {
		style.Icon = *topic.Icon
	}
	return []annotateTagStyle{style}
}

// recordConfirmTx records a confirm's verdict inside the transaction that
// writes its marks (written is the document as written), and refuses it when
// the suggestion is no longer the one the caller confirmed.
func (t *topicsService) recordConfirmTx(ctx context.Context, tx *sql.Tx, target topicDecisionTarget, topic topicLibraryRow, mark topicMark, operationID string, passages []topicPassageRange, written annotateResult) (topicDecidedView, error) {
	opusName, tagID := target.opusName, target.tagID
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM topic_suggestion WHERE opus_name=? AND tag_id=?`, opusName, tagID).Scan(&state); err != nil || state != "pending" {
		return topicDecidedView{}, refuseTopic(http.StatusConflict, "not-pending")
	}
	if len(passages) > 0 {
		// Check the ranges against the current suggestion inside the mark transaction.
		// A rescore while the panel was open must not tag stale passages.
		raw, _ := json.Marshal(passages)
		var matches int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM json_each(?) p WHERE EXISTS
                    (SELECT 1 FROM topic_evidence e WHERE e.opus_name=? AND e.tag_id=?
                     AND e.start_ms=json_extract(p.value,'$.startMs') AND e.end_ms=json_extract(p.value,'$.endMs'))`,
			string(raw), opusName, tagID).Scan(&matches); err != nil {
			return topicDecidedView{}, err
		}
		if matches != len(passages) {
			return topicDecidedView{}, refuseTopic(http.StatusConflict, "evidence-changed")
		}
	}
	// Another write may have added a tag with this name since it was
	// chosen: never leave two chips with one name.
	if duplicateTagLabel(written.Annotations, mark.label) {
		return topicDecidedView{}, refuseTopic(http.StatusConflict, "retry")
	}
	now := t.store.unix()
	var rule string
	var words int
	var peak, margin sql.NullFloat64
	var defSHA, scorer string
	if err := tx.QueryRowContext(ctx, `SELECT rule,support_words,peak,min_margin,definition_sha,scorer_key FROM topic_suggestion WHERE opus_name=? AND tag_id=?`, opusName, tagID).Scan(&rule, &words, &peak, &margin, &defSHA, &scorer); err != nil {
		return topicDecidedView{}, err
	}
	local := sql.NullString{String: mark.id, Valid: mark.id != tagID}
	res, err := tx.ExecContext(ctx, `INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at,operation_id,local_tag_id,payload_sha256,definition_sha,scorer_key,rule,support_words,peak,min_margin)
 VALUES(?,?,'confirmed','review',?,?,?,?,(SELECT payload_sha256 FROM topic_meeting WHERE opus_name=?),?,?,?,?,?,?)
 ON CONFLICT(opus_name,tag_id) DO NOTHING`,
		opusName, tagID, target.caller, now, operationID, local, opusName, defSHA, scorer, rule, words, peak, margin)
	if err != nil {
		return topicDecidedView{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return topicDecidedView{}, err
	} else if n == 0 {
		return topicDecidedView{}, refuseTopic(http.StatusConflict, "already-decided")
	}
	if mark.alias {
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_tag_alias(alias_tag_id,tag_id,created_at) VALUES(?,?,?) ON CONFLICT(alias_tag_id) DO NOTHING`, mark.id, tagID, now); err != nil {
			return topicDecidedView{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state='decided',updated_at=? WHERE opus_name=? AND tag_id=?`, now, opusName, tagID); err != nil {
		return topicDecidedView{}, err
	}
	return topicDecidedView{TagID: tagID, Label: topic.Label, Verdict: "confirmed", Source: "review", By: target.caller, At: time.Unix(now, 0).UTC().Format(time.RFC3339)}, nil
}

// duplicateTagLabel says whether a document has two tags with label.
func duplicateTagLabel(annotations json.RawMessage, label string) bool {
	var doc projectedDocument
	if len(annotations) == 0 || json.Unmarshal(annotations, &doc) != nil {
		return false
	}
	n := 0
	for _, tag := range doc.Tags {
		if foldTagLabel(tag.Label) == foldTagLabel(label) {
			n++
		}
	}
	return n > 1
}

// replayConfirm answers a confirm whose derived request already committed.
func (s *annotationService) replayConfirm(ctx context.Context, caller, requestID, operationID, opusName, tagID string) (any, bool, error) {
	store := s.rt.annotationReads()
	var response []byte
	err := store.db.QueryRowContext(ctx, `SELECT response FROM annotation_receipt WHERE caller=? AND request_id=?`, caller, requestID).Scan(&response)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var result annotateResult
	if err := json.Unmarshal(response, &result); err != nil {
		return nil, false, err
	}
	if result.OperationID != operationID {
		return nil, false, errTopicRequestCollision()
	}
	// The verdict this confirm wrote, if it still stands (an undo or a later
	// decision may have replaced it).
	var verdict *topicDecidedView
	var v topicDecidedView
	var at int64
	err = store.db.QueryRowContext(ctx, `SELECT v.verdict,v.source,COALESCE(v.actor_id,''),v.at,COALESCE(l.label,v.tag_id) FROM topic_verdict v LEFT JOIN topic_library l ON l.tag_id=v.tag_id
 WHERE v.opus_name=? AND v.tag_id=? AND v.operation_id=?`, opusName, tagID, result.OperationID).Scan(&v.Verdict, &v.Source, &v.By, &at, &v.Label)
	switch {
	case err == nil:
		v.TagID, v.At = tagID, time.Unix(at, 0).UTC().Format(time.RFC3339)
		verdict = &v
	case !errors.Is(err, sql.ErrNoRows):
		return nil, false, err
	}
	return map[string]any{"verdict": verdict, "annotations": topicAnnotationsResponse(meetingStem(opusName), result), "replayed": true}, true, nil
}

func topicAnnotationsResponse(meetingID string, result annotateResult) annotationsWriteResponse {
	return annotationsWriteResponse{
		MeetingID: meetingID, StateToken: result.StateToken, Sync: result.Sync, Revision: result.Revision,
		OperationID: result.OperationID, Added: nonNilStrings(result.Added), Removed: nonNilStrings(result.Removed),
		NotFound: nonNilStrings(result.NotFound), Annotations: result.Annotations, Resolved: result.Resolved,
	}
}

// undoSuggestion takes back a confirm: the mark it wrote is undone in the
// file and the suggestion is pending again at once, in one transaction,
// unless it is out of date (reviveSuggestion). A rejection is undone like a
// reopen.
func (s *annotationService) undoSuggestion(ctx context.Context, target topicDecisionTarget, clientRequest string) (any, error) {
	t := s.rt.topics
	caller, meetingID, opusName, tagID := target.caller, target.meetingID, target.opusName, target.tagID
	requestID := topicDerivedID(false, "topic-undo", opusName, tagID, caller, clientRequest)
	// Replays first: a successful undo removed the verdict this looks up.
	var response []byte
	err := t.store.db.QueryRowContext(ctx, `SELECT response FROM annotation_receipt WHERE caller=? AND request_id=?`, caller, requestID).Scan(&response)
	switch {
	case err == nil:
		var result annotateResult
		if err := json.Unmarshal(response, &result); err != nil {
			return nil, err
		}
		return map[string]any{"annotations": topicAnnotationsResponse(meetingID, result), "replayed": true}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	// An undo of a rejection is a reopen, and replays as one.
	if _, used, err := lookupTopicReceipt(ctx, t.store.db, caller, clientRequest); err != nil {
		return nil, err
	} else if used {
		return s.recordVerdictChange(ctx, target, topicDecisionRequest{RequestID: clientRequest, Decision: topicDecisionReopen})
	}
	var verdict, source string
	var operation sql.NullString
	err = t.store.db.QueryRowContext(ctx, `SELECT verdict,source,operation_id FROM topic_verdict WHERE opus_name=? AND tag_id=?`, opusName, tagID).Scan(&verdict, &source, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, refuseTopic(http.StatusConflict, "not-decided")
	}
	if err != nil {
		return nil, err
	}
	if verdict == "rejected" {
		return s.recordVerdictChange(ctx, target, topicDecisionRequest{RequestID: clientRequest, Decision: topicDecisionReopen})
	}
	if source != "review" || !operation.Valid {
		return nil, refuseTopic(http.StatusConflict, "not-undoable")
	}
	op, _ := json.Marshal(map[string]string{"op": "undo-operation", "operationId": operation.String})
	request := annotateWriteRequest{
		Accepted: true, ActorKind: "person", RequestID: requestID, Ops: []json.RawMessage{op},
		InTx: func(ctx context.Context, tx *sql.Tx, written annotateResult) error {
			// The confirm's mark may be gone already and the tag on the file
			// again under another write: then this is no longer that confirm.
			if len(written.Removed) == 0 {
				if carried, err := carriedTopicTags(ctx, tx, opusName); err != nil {
					return err
				} else if carried.ids[tagID] {
					return refuseTopic(http.StatusConflict, "confirmed")
				}
			}
			var decidedOn sql.NullString
			err := tx.QueryRowContext(ctx, `DELETE FROM topic_verdict WHERE opus_name=? AND tag_id=? AND operation_id=? RETURNING payload_sha256`, opusName, tagID, operation.String).Scan(&decidedOn)
			if errors.Is(err, sql.ErrNoRows) {
				return refuseTopic(http.StatusConflict, "not-decided")
			}
			if err != nil {
				return err
			}
			if _, err := reviveSuggestion(ctx, tx, opusName, tagID, decidedOn, t.store.unix()); err != nil {
				return err
			}
			// Another mark or an alias may still carry the topic: then it
			// stays confirmed, directly, rather than pending.
			return settleCarriedSuggestions(ctx, tx, opusName, t.store.unix())
		},
	}
	result, err := s.commitDocument(ctx, meetingID, opusName, target.relPath, target.visible, caller, request)
	if err != nil {
		return nil, err
	}
	if !result.Replayed {
		t.rescoreRevived(ctx, opusName, tagID)
	}
	return map[string]any{"annotations": topicAnnotationsResponse(meetingID, result)}, nil
}

// reviveSuggestion brings a decided suggestion back once its verdict is
// gone (an undo or a reopen). The scorer leaves a decided suggestion alone,
// so the row is as old as the verdict: it is pending again at once only when
// the topic's definition and the meeting's transcript are still the ones it
// was scored on (decidedOn is the transcript the verdict was given on).
// Otherwise it is withdrawn, so that passages found under another definition
// or transcript are never served as current, and the rescore the caller runs
// next decides. It reports whether there was a row.
func reviveSuggestion(ctx context.Context, tx *sql.Tx, opusName, tagID string, decidedOn sql.NullString, now int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET updated_at=?3,state=CASE WHEN
 definition_sha IS (SELECT definition_sha FROM topic_library WHERE tag_id=?2 AND status='active')
 AND ?4 IS (SELECT payload_sha256 FROM topic_meeting WHERE opus_name=?1)
 THEN 'pending' ELSE 'withdrawn' END WHERE opus_name=?1 AND tag_id=?2 AND state='decided'`, opusName, tagID, now, decidedOn)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// rescoreRevived scores a pair whose verdict was just taken back: the scorer
// skipped it for as long as the verdict stood, so a new definition, gate,
// model or transcript has not reached it yet. If that cannot be done now, the
// topic's own rescore is queued instead.
func (t *topicsService) rescoreRevived(ctx context.Context, opusName, tagID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), annotateRequestTimeout)
	defer cancel()
	if err := t.rescoreMeetingTopic(ctx, opusName, tagID); err != nil {
		t.logf("rescore of reopened %s %s: %v", opusName, tagID, err)
		t.queueRescore(ctx, tagID)
	}
}

// topicReceiptKeepSeconds is how long a topic receipt answers a retried
// request: the seven days an annotation receipt is kept.
const topicReceiptKeepSeconds = 7 * 24 * 60 * 60

// pruneTopicReceipts deletes the topic receipts past that age, and the
// lists of meetings the batch and proposal ones named.
func pruneTopicReceipts(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM topic_receipt WHERE created_at<unixepoch()-?`, topicReceiptKeepSeconds); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM topic_receipt_target AS t WHERE NOT EXISTS(SELECT 1 FROM topic_receipt r WHERE r.caller=t.caller AND r.request_id=t.request_id)`)
	return err
}

// recordVerdictChange rejects or reopens: no file changes, so idempotency is
// a topic_receipt naming the meeting (retirement deletes it).
func (s *annotationService) recordVerdictChange(ctx context.Context, target topicDecisionTarget, in topicDecisionRequest) (any, error) {
	t := s.rt.topics
	caller, opusName, tagID := target.caller, target.opusName, target.tagID
	// Re-check the share as the caller, right now. No file changes, so the
	// annotations need not be imported yet.
	if err := s.exapp.meetingNotRetired(ctx, opusName); err != nil {
		return nil, annotateNotFound(err)
	}
	if _, err := s.authorizeRecording(ctx, caller, opusName); err != nil {
		return nil, err
	}
	hash := topicRequestHash(in.Decision, opusName, tagID)
	var out any
	rescore := false
	err := t.store.inTx(ctx, func(tx *sql.Tx) error {
		if err := replayTopicWrite(ctx, tx, caller, in.RequestID, hash, replayStoredAnswer); err != nil {
			return err
		}
		if err := t.store.notRetired(ctx, opusName); err != nil {
			return annotateNotFound(err)
		}
		now := t.store.unix()
		var verdict, decidedOn sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT verdict,payload_sha256 FROM topic_verdict WHERE opus_name=? AND tag_id=?`, opusName, tagID).Scan(&verdict, &decidedOn); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var body map[string]any
		switch in.Decision {
		case topicDecisionReject:
			if verdict.Valid {
				return refuseTopic(http.StatusConflict, "already-decided")
			}
			var state string
			if err := tx.QueryRowContext(ctx, `SELECT state FROM topic_suggestion WHERE opus_name=? AND tag_id=?`, opusName, tagID).Scan(&state); err != nil || state != "pending" {
				return refuseTopic(http.StatusConflict, "not-pending")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at,payload_sha256,definition_sha,scorer_key,rule,support_words,peak,min_margin)
 SELECT s.opus_name,s.tag_id,'rejected','review',?,?,m.payload_sha256,s.definition_sha,s.scorer_key,s.rule,s.support_words,s.peak,s.min_margin
 FROM topic_suggestion s LEFT JOIN topic_meeting m ON m.opus_name=s.opus_name WHERE s.opus_name=? AND s.tag_id=?`, caller, now, opusName, tagID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state='decided',updated_at=? WHERE opus_name=? AND tag_id=?`, now, opusName, tagID); err != nil {
				return err
			}
			body = map[string]any{"verdict": topicDecidedView{TagID: tagID, Verdict: "rejected", Source: "review", By: caller, At: time.Unix(now, 0).UTC().Format(time.RFC3339)}}
		case topicDecisionReopen:
			if !verdict.Valid {
				return refuseTopic(http.StatusConflict, "not-decided")
			}
			if verdict.String == "confirmed" {
				// A confirm is reopened only once its tag is off the file:
				// while the meeting carries it, it would be confirmed again.
				carried, err := carriedTopicTags(ctx, tx, opusName)
				if err != nil {
					return err
				}
				topic := topicForScoring{TagID: tagID}
				_ = tx.QueryRowContext(ctx, `SELECT label_folded FROM topic_library WHERE tag_id=?`, tagID).Scan(&topic.LabelFolded)
				if carried.has(ctx, tx, topic) {
					return refuseTopic(http.StatusConflict, "confirmed")
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM topic_verdict WHERE opus_name=? AND tag_id=?`, opusName, tagID); err != nil {
				return err
			}
			if _, err := reviveSuggestion(ctx, tx, opusName, tagID, decidedOn, now); err != nil {
				return err
			}
			// Someone may have tagged the meeting by hand while the rejection
			// stood: then the topic is confirmed, directly, not pending.
			if err := settleCarriedSuggestions(ctx, tx, opusName, now); err != nil {
				return err
			}
			// Scored afterwards in every case: a direct verdict never had a
			// suggestion, and a revived one may be out of date.
			rescore = true
			body = map[string]any{"reopened": tagID}
		}
		raw, _ := json.Marshal(body)
		if err := insertTopicReceipt(ctx, tx, caller, in.RequestID, hash, opusName, raw, now); err != nil {
			return err
		}
		out = body
		return nil
	})
	var replay *topicReplayed
	if errors.As(err, &replay) {
		return replay.body, nil
	}
	if err != nil {
		return nil, err
	}
	if rescore {
		t.rescoreRevived(ctx, opusName, tagID)
	}
	return out, nil
}

// rescoreMeetingTopic scores one (meeting, topic) from stored vectors, under
// the checks the topic's own rescore applies.
func (t *topicsService) rescoreMeetingTopic(ctx context.Context, opusName, tagID string) error {
	versions, err := t.currentVersions(ctx)
	if err != nil {
		return err
	}
	inputs, ready, err := t.store.scoringInputs(ctx, versions)
	if err != nil || !ready {
		return err
	}
	for _, topic := range inputs.Topics {
		if topic.TagID != tagID {
			continue
		}
		// A topic changed meanwhile queued its own rescore.
		if _, err := t.rescoreTopicOnMeeting(ctx, topic, inputs, opusName); err != nil && !errors.Is(err, errTopicChanged) {
			return err
		}
		return nil
	}
	return nil
}

// topicCoverage is GET annotations/topics/coverage, over the caller's
// visible meetings (optionally one room's).
type topicCoverage struct {
	Visible             int            `json:"visible"`
	Checked             int            `json:"checked"`
	Waiting             int            `json:"waiting"`
	NotChecked          int            `json:"notChecked"`
	Unavailable         map[string]int `json:"unavailable"`
	Blocked             int            `json:"blocked"`
	CheckedSince        string         `json:"checkedSince,omitempty"`
	UnvalidatedLanguage int            `json:"unvalidatedLanguage"`
	UnknownLanguage     int            `json:"unknownLanguage"`
}

func (s *annotationService) serveTopicCoverage(w http.ResponseWriter, r *http.Request, caller string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	room := r.URL.Query().Get("room")
	var names []string
	for _, entry := range scope.entries {
		if entry.opusName != "" && topicRoomMatches(entry, room) {
			names = append(names, entry.opusName)
		}
	}
	coverage, err := s.rt.topics.coverage(r.Context(), names)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	writeJSON(w, http.StatusOK, coverage)
}

func (t *topicsService) coverage(ctx context.Context, names []string) (topicCoverage, error) {
	names = uniqueNames(names)
	c := topicCoverage{Visible: len(names), Unavailable: map[string]int{}}
	set, _ := json.Marshal(names)
	rows, err := t.store.db.QueryContext(ctx, `SELECT state,reason,COALESCE(language,''),COALESCE(detector_version,'') FROM topic_meeting WHERE opus_name IN (SELECT value FROM json_each(?))`, string(set))
	if err != nil {
		return c, err
	}
	known := 0
	for rows.Next() {
		var state, reason, language, detector string
		if err := rows.Scan(&state, &reason, &language, &detector); err != nil {
			rows.Close()
			return c, err
		}
		known++
		switch state {
		case topicStateDone:
			c.Checked++
			switch {
			case topicsLanguageValidated(language, detector):
			case language == "" || language == "unknown" || detector != topicsExpectedDetectorVersion:
				c.UnknownLanguage++
			default:
				c.UnvalidatedLanguage++
			}
		case topicStateQueued, topicStateRunning:
			c.Waiting++
		case topicStateUnavailable:
			c.Unavailable[reason]++
		case topicStateBlocked:
			c.Blocked++
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return c, err
	}
	c.NotChecked = c.Visible - known
	since, _ := t.store.meta(ctx, topicMetaBackfillSince)
	if since == "" {
		if at, _ := t.store.meta(ctx, topicMetaEnabledAt); at != "" {
			since = at
		}
	}
	if since != "all" {
		c.CheckedSince = since
	}
	return c, nil
}

// routeTopicQueue serves the cross-meeting review routes: the queue of
// pending suggestions over the caller's visible meetings, grouped by topic,
// and a batch decision of one topic on many meetings.
func (s *annotationService) routeTopicQueue(w http.ResponseWriter, r *http.Request, caller string, parts []string) bool {
	switch {
	case len(parts) == 1 && parts[0] == "review" && r.Method == http.MethodGet:
		s.serveReviewQueue(w, r, caller)
	case len(parts) == 2 && parts[0] == "review" && parts[1] == "batch" && r.Method == http.MethodPost:
		s.decideSuggestionBatch(w, r, caller)
	case len(parts) >= 1 && parts[0] == "review":
		writeMethodNotAllowed(w, "GET, POST")
	case len(parts) == 1 && parts[0] == "proposals" && r.Method == http.MethodGet:
		s.serveProposals(w, r, caller)
	case len(parts) == 2 && parts[0] == "proposals" && r.Method == http.MethodPost:
		s.decideProposal(w, r, caller, parts[1])
	case len(parts) >= 1 && parts[0] == "proposals":
		writeMethodNotAllowed(w, "GET, POST")
	default:
		return false
	}
	return true
}

// topicRoomKey is the viewer's room key for a meeting (rooms.ts roomKeyOf):
// "id:<roomId>", else "name:<roomName>", else "no-room".
func topicRoomKey(e catalogHydration) string {
	switch {
	case e.roomID != "":
		return "id:" + e.roomID
	case e.roomName != "":
		return "name:" + e.roomName
	}
	return "no-room"
}

// topicRoomMatches says whether entry is in room, given as a room key or a
// bare room id; "" matches every meeting.
func topicRoomMatches(e catalogHydration, room string) bool {
	return room == "" || topicRoomKey(e) == room || (e.roomID != "" && e.roomID == room)
}

// The queue's cursor names the last row served, so a page starts after it
// even when rows before it were decided or added meanwhile.
type topicQueueCursor struct {
	Label, TagID, Opus string
}

func encodeTopicCursor(c topicQueueCursor) string {
	raw, _ := json.Marshal([]string{c.Label, c.TagID, c.Opus})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeTopicCursor(text string) (topicQueueCursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(text)
	var parts []string
	if err != nil || json.Unmarshal(raw, &parts) != nil || len(parts) != 3 {
		return topicQueueCursor{}, false
	}
	return topicQueueCursor{parts[0], parts[1], parts[2]}, true
}

const (
	topicQueuePageMax = 50
	topicBatchMax     = 100
	topicQuoteRunes   = 200
)

type topicQueueItem struct {
	MeetingID string `json:"meetingId"`
	Title     string `json:"title"`
	Date      string `json:"date"`
	// RecordedAtUTC is the meeting's start as an RFC 3339 instant, so the
	// viewer can name its day in the reader's own zone; omitted when the
	// catalog has none.
	RecordedAtUTC string `json:"recordedAtUtc,omitempty"`
	Room          string `json:"room,omitempty"`
	Rule          string `json:"rule"`
	SupportWords  int    `json:"supportWords"`
	// Passages is how many passages the suggestion rests on.
	Passages     int    `json:"passages"`
	Quote        string `json:"quote,omitempty"`
	QuoteStartMS *int64 `json:"quoteStartMs,omitempty"`
}

type topicQueueGroup struct {
	TagID string           `json:"tagId"`
	Label string           `json:"label"`
	Color *string          `json:"color"`
	Icon  *string          `json:"icon"`
	Total int              `json:"total"`
	Items []topicQueueItem `json:"items"`
}

type topicQueue struct {
	Groups []topicQueueGroup `json:"groups"`
	// Next is the cursor of the next page, "" at the end.
	Next string `json:"next"`
	// Total is every pending suggestion over the caller's visible meetings
	// (in the room, when one is asked for); ByMeeting the same per meeting.
	Total     int            `json:"total"`
	ByMeeting map[string]int `json:"byMeeting"`
	Coverage  topicCoverage  `json:"coverage"`
}

func (s *annotationService) serveReviewQueue(w http.ResponseWriter, r *http.Request, caller string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := topicQueuePageMax
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}
	var after *topicQueueCursor
	if text := q.Get("cursor"); text != "" {
		c, ok := decodeTopicCursor(text)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "that is not a cursor from this queue")
			return
		}
		after = &c
	}
	queue, err := s.rt.topics.reviewQueue(r.Context(), scope.entries, q.Get("room"), q.Get("tag"), after, limit, s.rt.searchStore)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	writeJSON(w, http.StatusOK, queue)
}

// reviewQueue pages pending suggestions over the given visible entries.
func (t *topicsService) reviewQueue(ctx context.Context, entries []catalogHydration, room, tag string, after *topicQueueCursor, limit int, search *searchStore) (topicQueue, error) {
	out := topicQueue{Groups: []topicQueueGroup{}, ByMeeting: map[string]int{}}
	byName := map[string]catalogHydration{}
	var names []string
	for _, e := range entries {
		if e.opusName == "" || !topicRoomMatches(e, room) {
			continue
		}
		byName[e.opusName] = e
		names = append(names, e.opusName)
	}
	coverage, err := t.coverage(ctx, names)
	if err != nil {
		return out, err
	}
	out.Coverage = coverage
	set, _ := json.Marshal(uniqueNames(names))
	const pending = `FROM topic_suggestion s JOIN topic_library l ON l.tag_id=s.tag_id AND l.status='active'
 WHERE s.state='pending' AND s.opus_name IN (SELECT value FROM json_each(?1))
 AND NOT EXISTS(SELECT 1 FROM topic_verdict v WHERE v.opus_name=s.opus_name AND v.tag_id=s.tag_id)`
	// One pass gives the counts per meeting and per topic; the page below
	// reads its topics' totals from here.
	counts, err := t.store.db.QueryContext(ctx, `SELECT s.opus_name,s.tag_id,COUNT(*) `+pending+` GROUP BY s.opus_name,s.tag_id`, string(set))
	if err != nil {
		return out, err
	}
	byTopic := map[string]int{}
	for counts.Next() {
		var name, tagID string
		var n int
		if err := counts.Scan(&name, &tagID, &n); err != nil {
			counts.Close()
			return out, err
		}
		out.ByMeeting[byName[name].id] += n
		byTopic[tagID] += n
		out.Total += n
	}
	if err := errors.Join(counts.Err(), counts.Close()); err != nil {
		return out, err
	}
	var c topicQueueCursor
	if after != nil {
		c = *after
	}
	rows, err := t.store.db.QueryContext(ctx, `SELECT s.tag_id,l.label,l.color,l.icon,s.opus_name,s.rule,s.support_words,
 (SELECT COUNT(*) FROM topic_evidence e WHERE e.opus_name=s.opus_name AND e.tag_id=s.tag_id),l.label_folded
 `+pending+` AND (?2='' OR s.tag_id=?2) AND (?5=0 OR (l.label_folded,s.tag_id,s.opus_name)>(?6,?7,?8))
 ORDER BY l.label_folded,s.tag_id,s.opus_name LIMIT ?3`,
		string(set), tag, limit+1, 0, after != nil, c.Label, c.TagID, c.Opus)
	if err != nil {
		return out, err
	}
	type row struct {
		group topicQueueGroup
		item  topicQueueItem
		name  string
		fold  string
	}
	// Read the page whole first: the database has one connection, and the
	// quotes below need it.
	var page []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.group.TagID, &r.group.Label, &r.group.Color, &r.group.Icon, &r.name, &r.item.Rule, &r.item.SupportWords, &r.item.Passages, &r.fold); err != nil {
			rows.Close()
			return out, err
		}
		r.group.Total = byTopic[r.group.TagID]
		page = append(page, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		out.Next = encodeTopicCursor(topicQueueCursor{last.fold, last.group.TagID, last.name})
	}
	for _, r := range page {
		entry := byName[r.name]
		item := r.item
		item.MeetingID, item.Title, item.Date, item.Room = entry.id, entry.title, entry.dateLabel, entry.roomName
		item.RecordedAtUTC = entry.recordedAtUTC
		item.Quote, item.QuoteStartMS = t.queueQuote(ctx, search, r.name, r.group.TagID)
		if last := len(out.Groups) - 1; last >= 0 && out.Groups[last].TagID == r.group.TagID {
			out.Groups[last].Items = append(out.Groups[last].Items, item)
			continue
		}
		g := r.group
		g.Items = []topicQueueItem{item}
		out.Groups = append(out.Groups, g)
	}
	return out, nil
}

// queueQuote is one short quote from a suggestion's strongest evidence, read
// from the search index of a meeting the caller can read; "" when search
// does not hold it.
func (t *topicsService) queueQuote(ctx context.Context, search *searchStore, opusName, tagID string) (string, *int64) {
	if search == nil {
		return "", nil
	}
	var start, end int64
	if err := t.store.db.QueryRowContext(ctx, `SELECT start_ms,end_ms FROM topic_evidence WHERE opus_name=? AND tag_id=? ORDER BY counted DESC,word_count DESC,ordinal LIMIT 1`, opusName, tagID).Scan(&start, &end); err != nil {
		return "", nil
	}
	segments, err := search.SegmentsInRange(ctx, opusName, start, end, 4)
	if err != nil {
		return "", nil
	}
	var b strings.Builder
	var first int64
	for _, sg := range segments {
		text := strings.TrimSpace(sg.Text)
		if text == "" {
			continue
		}
		if b.Len() == 0 {
			first = sg.StartMS
		} else {
			b.WriteString(" ")
		}
		b.WriteString(text)
	}
	if b.Len() == 0 {
		return "", nil
	}
	quote := []rune(b.String())
	if len(quote) > topicQuoteRunes {
		return strings.TrimSpace(string(quote[:topicQuoteRunes])) + "…", &first
	}
	return string(quote), &first
}

type topicBatchRequest struct {
	RequestID  string   `json:"requestId"`
	TagID      string   `json:"tagId"`
	MeetingIDs []string `json:"meetingIds"`
	Decision   string   `json:"decision"`
}

type topicBatchResult struct {
	MeetingID string `json:"meetingId"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	// transient: the meeting failed in a way a retry may not repeat.
	transient bool
}

// decideSuggestionBatch confirms or rejects one topic on many meetings, each
// through the same path a single decision takes.
func (s *annotationService) decideSuggestionBatch(w http.ResponseWriter, r *http.Request, caller string) {
	var in topicBatchRequest
	if !readTopicRequest(w, r, &in) {
		return
	}
	if !annotateOpIDPattern.MatchString(in.RequestID) || !annotateOpIDPattern.MatchString(in.TagID) {
		writeJSONError(w, http.StatusBadRequest, "requestId and tagId are required")
		return
	}
	if in.Decision != topicDecisionConfirm && in.Decision != topicDecisionReject {
		writeJSONError(w, http.StatusBadRequest, "decision must be confirm or reject")
		return
	}
	if len(in.MeetingIDs) == 0 || len(in.MeetingIDs) > topicBatchMax {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("meetingIds must name 1-%d meetings", topicBatchMax))
		return
	}
	seen := map[string]bool{}
	for _, id := range in.MeetingIDs {
		if !isPlainMeetingID(id) || seen[id] {
			writeJSONError(w, http.StatusBadRequest, "meetingIds must be distinct meeting ids")
			return
		}
		seen[id] = true
	}
	if !s.topicsOn(w, r) {
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	byID := map[string]catalogHydration{}
	for _, e := range scope.entries {
		byID[e.id] = e
	}
	ctx := r.Context()
	t := s.rt.topics
	hash := topicRequestHash("batch", in.TagID, in.Decision, in.MeetingIDs)
	// Claim the request id before any work: a concurrent request with the same
	// id waits for this one's answer or is refused, never runs as well.
	replay, err := t.claimBatchReceipt(ctx, caller, in.RequestID, hash)
	if err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	if replay != nil {
		status, body := replayBatch(replay, byID)
		writeJSON(w, status, body)
		return
	}
	results := s.runBatch(ctx, caller, byID, scope.visible, in)
	// The receipt is settled even if the caller went away meanwhile.
	if err := t.settleBatchReceipt(context.WithoutCancel(ctx), caller, in.RequestID, results, byID); err != nil {
		s.logf("topics: batch receipt: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// claimBatchReceipt claims a batch's request id with a pending receipt. It
// returns the stored answer when the id was used for this same batch (still
// pending, or settled), and a request-collision refusal when it was used for
// another request. A pending receipt older than twice the request timeout is
// a batch that died before it answered: it is claimed again.
func (t *topicsService) claimBatchReceipt(ctx context.Context, caller, requestID, hash string) (replay []byte, err error) {
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		r, found, err := lookupTopicReceipt(ctx, tx, caller, requestID)
		if err != nil {
			return err
		}
		if found && r.pending() && r.CreatedAt < t.store.unix()-int64(2*annotateRequestTimeout/time.Second) {
			if err := deleteTopicReceipt(ctx, tx, caller, requestID); err != nil {
				return err
			}
			found = false
		}
		if found {
			if r.Hash != hash {
				return errTopicRequestCollision()
			}
			replay = r.Response
			return nil
		}
		return insertTopicReceipt(ctx, tx, caller, requestID, hash, "", []byte(topicReceiptPending), t.store.unix())
	})
	if err != nil {
		return nil, err
	}
	return replay, nil
}

// replayBatch answers a batch from its stored answer. A batch still running
// is refused; an entry for a meeting retired since says why it is gone, and
// one for a meeting the caller can no longer read (not in visible) says
// not-found.
func replayBatch(stored []byte, visible map[string]catalogHydration) (int, any) {
	var receipt struct {
		Pending bool `json:"pending"`
		Results []struct {
			topicBatchResult
			// A meeting retired since is scrubbed to its id and why.
			Expired bool `json:"expired"`
			Deleted bool `json:"deleted"`
		} `json:"results"`
	}
	_ = json.Unmarshal(stored, &receipt)
	if receipt.Pending {
		return http.StatusConflict, map[string]string{"error": "in-progress"}
	}
	results := make([]topicBatchResult, len(receipt.Results))
	for i, r := range receipt.Results {
		results[i] = r.topicBatchResult
		_, readable := visible[r.MeetingID]
		switch {
		case r.Expired:
			results[i] = topicBatchResult{MeetingID: r.MeetingID, Status: "expired"}
		case r.Deleted:
			results[i] = topicBatchResult{MeetingID: r.MeetingID, Status: "deleted"}
		case !readable:
			// What the caller can no longer read is not reported back.
			results[i] = topicBatchResult{MeetingID: r.MeetingID, Status: "not-found"}
		}
	}
	return http.StatusOK, map[string]any{"results": results, "replayed": true}
}

// runBatch decides the batch on each meeting the caller can read, a few at a
// time, under its own timeout: the caller going away does not stop it half
// way.
func (s *annotationService) runBatch(ctx context.Context, caller string, byID map[string]catalogHydration, visible []string, in topicBatchRequest) []topicBatchResult {
	batchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), annotateRequestTimeout)
	defer cancel()
	results := make([]topicBatchResult, len(in.MeetingIDs))
	sem := make(chan struct{}, topicBatchParallel)
	var wg sync.WaitGroup
	for i, id := range in.MeetingIDs {
		entry, readable := byID[id]
		if !readable || !isMeetingFile(entry.opusName) {
			results[i] = topicBatchResult{MeetingID: id, Status: "not-found"}
			continue
		}
		wg.Add(1)
		go func(i int, entry catalogHydration) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = s.batchResult(batchCtx, caller, entry, visible, in)
		}(i, entry)
	}
	wg.Wait()
	return results
}

// settleBatchReceipt stores a batch's answer in its receipt, naming the
// meetings it decided so retiring one scrubs its entry. A batch with a
// transient failure is not stored: a retry with its id runs the failed
// meetings again, and replays the decided ones by their derived ids.
func (t *topicsService) settleBatchReceipt(ctx context.Context, caller, requestID string, results []topicBatchResult, byID map[string]catalogHydration) error {
	transient := slices.ContainsFunc(results, func(r topicBatchResult) bool { return r.transient })
	return t.store.inTx(ctx, func(tx *sql.Tx) error {
		if transient {
			return deleteTopicReceipt(ctx, tx, caller, requestID)
		}
		stored := make([]topicBatchResult, len(results))
		copy(stored, results)
		for i, r := range stored {
			entry, ok := byID[r.MeetingID]
			if !ok || r.Status == "not-found" {
				continue
			}
			// A meeting retired meanwhile was already scrubbed: its entry
			// is stored expired, with no target left to find.
			if errors.Is(t.store.notRetired(ctx, entry.opusName), errMeetingRetired) {
				stored[i] = topicBatchResult{MeetingID: r.MeetingID, Status: "expired"}
				continue
			}
			if err := addTopicReceiptTargets(ctx, tx, caller, requestID, entry.opusName); err != nil {
				return err
			}
		}
		raw, _ := json.Marshal(map[string]any{"results": stored})
		return settleTopicReceipt(ctx, tx, caller, requestID, raw)
	})
}

// topicBatchParallel bounds how many meetings of a batch are decided at once.
const topicBatchParallel = 4

func (s *annotationService) batchResult(ctx context.Context, caller string, entry catalogHydration, visible []string, in topicBatchRequest) topicBatchResult {
	return batchOutcome(entry.id, in.Decision, s.batchDecideOne(ctx, caller, entry, visible, in))
}

// batchOutcome is one meeting's entry in a batch's answer, from the error its
// decision returned.
func batchOutcome(meetingID, decision string, err error) topicBatchResult {
	result := topicBatchResult{MeetingID: meetingID}
	var refusal *topicError
	var failure *annotateFailure
	switch {
	case err == nil && decision == topicDecisionConfirm:
		result.Status = "confirmed"
	case err == nil:
		result.Status = "rejected"
	case errors.As(err, &refusal):
		result.Status, result.Error, result.transient = "error", refusal.code, !refusal.permanent()
	case errors.As(err, &failure) && failure.status == http.StatusNotFound:
		result.Status = "not-found"
	case errors.As(err, &failure):
		result.Status, result.Error, result.transient = "error", failure.public, true
	default:
		result.Status, result.Error, result.transient = "error", "unavailable", true
	}
	return result
}

// batchDecideOne decides one meeting of a batch as a single decision would,
// with ids derived from the batch's, so a retried batch replays per meeting.
func (s *annotationService) batchDecideOne(ctx context.Context, caller string, entry catalogHydration, visible []string, in topicBatchRequest) error {
	// The decision paths check the caller's access to the file themselves.
	relPath, err := s.exapp.recipientRecordingPath(ctx, s.client, caller, entry.opusName, s.exapp.meetingMetadata)
	if err != nil {
		return annotateUnavailable(err)
	}
	perMeeting := topicDerivedID(false, "topic-batch", in.RequestID, entry.opusName)
	target := topicDecisionTarget{caller: caller, meetingID: entry.id, opusName: entry.opusName, relPath: relPath, visible: visible, tagID: in.TagID}
	if in.Decision == topicDecisionConfirm {
		_, err = s.confirmSuggestion(ctx, target, perMeeting, nil)
		return err
	}
	_, err = s.recordVerdictChange(ctx, target, topicDecisionRequest{RequestID: perMeeting, Decision: topicDecisionReject})
	return err
}
