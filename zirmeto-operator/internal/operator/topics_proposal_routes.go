package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

// The proposal inbox (docs/proposals/automatic-tagging, "Recurring-topic
// proposals"). A proposal is served, and acted on, only by someone who can
// read every meeting it draws on: its name, hints and centroid come from all
// of them.

type proposalEvidence struct {
	MeetingID string `json:"meetingId"`
	Title     string `json:"title"`
	// Date is the catalog's zone-less date label; RecordedAtUTC, when the
	// catalog has it, is the start as an instant, which the viewer shows in
	// the reader's own zone.
	Date          string `json:"date"`
	RecordedAtUTC string `json:"recordedAtUtc,omitempty"`
	StartMS       int64  `json:"startMs"`
	EndMS         int64  `json:"endMs"`
	Quote         string `json:"quote,omitempty"`
}

type proposalView struct {
	ID        string           `json:"id"`
	RoomID    string           `json:"roomId"`
	Room      string           `json:"room"`
	State     string           `json:"state"`
	DraftName string           `json:"draftName"`
	Hints     []string         `json:"hints"`
	Flags     map[string]bool  `json:"flags"`
	Nearest   *proposalNearest `json:"nearest,omitempty"`
	// Linked: the topic a linked proposal was linked to.
	Linked   *proposalNearest   `json:"linked,omitempty"`
	Meetings int                `json:"meetings"`
	Days     int                `json:"days"`
	Evidence []proposalEvidence `json:"evidence"`
}

type proposalNearest struct {
	TagID string `json:"tagId"`
	Label string `json:"label"`
}

const proposalQuotes = 5

// visibleProposals lists the proposals of a room (all rooms for "") that a
// person can decide about or restore (open, dismissed and linked ones) and
// whose every member the caller can read. In SQL: a member exists, and none
// lies outside the visible set.
func (t *topicsService) visibleProposals(ctx context.Context, visible []string, roomID, id string) ([]storedProposal, error) {
	return visibleProposalsIn(ctx, t.store.db, visible, roomID, id)
}

func visibleProposalsIn(ctx context.Context, q topicQuerier, visible []string, roomID, id string) ([]storedProposal, error) {
	set, _ := json.Marshal(uniqueNames(visible))
	found, err := loadProposals(ctx, q, `state IN ('open','dismissed','linked') AND draft_name IS NOT NULL
 AND (?1='' OR room_id=?1) AND (?2='' OR id=?2)
 AND EXISTS(SELECT 1 FROM topic_proposal_member m WHERE m.proposal_id=topic_proposal.id)
 AND NOT EXISTS(SELECT 1 FROM topic_proposal_member m WHERE m.proposal_id=topic_proposal.id AND m.meeting_id NOT IN (SELECT value FROM json_each(?3)))`, roomID, id, string(set))
	if err != nil {
		return nil, err
	}
	// The members are read after the proposals, outside one transaction: a
	// recluster in between can add a meeting the caller cannot read. Check
	// again the members that will be quoted.
	readable := make(map[string]bool, len(visible))
	for _, name := range visible {
		readable[name] = true
	}
	out := found[:0]
	for _, p := range found {
		ok := len(p.Members) > 0
		for _, m := range p.Members {
			ok = ok && readable[m.Opus]
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *annotationService) serveProposals(w http.ResponseWriter, r *http.Request, caller string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	room := strings.TrimPrefix(r.URL.Query().Get("room"), "id:")
	t := s.rt.topics
	stored, err := t.visibleProposals(r.Context(), scope.visible, room, "")
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	// The themes on most meetings first: stored proposals come in the order
	// of their random ids.
	sort.SliceStable(stored, func(i, j int) bool {
		if stored[i].MeetingCount != stored[j].MeetingCount {
			return stored[i].MeetingCount > stored[j].MeetingCount
		}
		return stored[i].PassageCount > stored[j].PassageCount
	})
	byName := make(map[string]catalogHydration, len(scope.entries))
	for _, e := range scope.entries {
		byName[e.opusName] = e
	}
	views := make([]proposalView, 0, len(stored))
	// A quote search cannot read is left out of its card. The first such
	// error is logged once for the request, not once per quote.
	var quoteErr error
	for _, p := range stored {
		view, err := t.proposalViewFor(r.Context(), p, byName, scope.entries, &quoteErr)
		if err != nil {
			s.topicFailed(w, caller, err)
			return
		}
		views = append(views, view)
	}
	if quoteErr != nil && r.Context().Err() == nil {
		t.logf("proposals: quotes: %v", quoteErr)
	}
	// Flagged ones last: routine business and greetings start collapsed.
	sort.SliceStable(views, func(i, j int) bool {
		fi := views[i].Flags["routine"] || views[i].Flags["edges"]
		fj := views[j].Flags["routine"] || views[j].Flags["edges"]
		return !fi && fj
	})
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "proposals": views})
}

// proposalViewFor renders a proposal for a caller who can read all of it.
// byName holds the caller's catalog entries (entries) by file name. A quote
// that cannot be read is left empty, and the first such error is kept in
// quoteErr while it is nil.
func (t *topicsService) proposalViewFor(ctx context.Context, p storedProposal, byName map[string]catalogHydration, entries []catalogHydration, quoteErr *error) (proposalView, error) {
	view := proposalView{ID: p.ID, RoomID: p.RoomID, State: p.State, DraftName: p.DraftName, Hints: p.Hints, Flags: map[string]bool{"edges": p.Flags["edges"]},
		Meetings: p.MeetingCount, Days: p.DayCount, Evidence: []proposalEvidence{}}
	if view.Hints == nil {
		view.Hints = []string{}
	}
	for _, name := range memberNames(p.Members) {
		if e := byName[name]; e.roomName != "" {
			view.Room = e.roomName
			break
		}
	}
	// routine: the group covers most of the caller's own checked meetings in
	// the room over its dates. Computed here, never stored: a count over the
	// whole room would count meetings this caller cannot read.
	routine, err := t.routineFor(ctx, p, p.RoomID, entries)
	if err != nil {
		return view, err
	}
	view.Flags["routine"] = routine
	if p.NearestTag != "" {
		var label string
		if err := t.store.db.QueryRowContext(ctx, `SELECT label FROM topic_library WHERE tag_id=? AND status='active'`, p.NearestTag).Scan(&label); err == nil {
			view.Nearest = &proposalNearest{TagID: p.NearestTag, Label: label}
		}
	}
	if p.State == proposalLinked && p.Linked != "" {
		var label string
		if err := t.store.db.QueryRowContext(ctx, `SELECT label FROM topic_library WHERE tag_id=?`, p.Linked).Scan(&label); err == nil {
			view.Linked = &proposalNearest{TagID: p.Linked, Label: label}
		}
	}
	for _, m := range proposalEvidenceMembers(p.Members) {
		e := byName[m.Opus]
		ev := proposalEvidence{MeetingID: e.id, Title: e.title, Date: e.dateLabel, RecordedAtUTC: e.recordedAtUTC, StartMS: m.StartMS, EndMS: m.EndMS}
		quote, err := t.quoteRange(ctx, m.Opus, m.StartMS, m.EndMS)
		if err != nil && *quoteErr == nil {
			*quoteErr = err
		}
		ev.Quote = quote
		view.Evidence = append(view.Evidence, ev)
	}
	return view, nil
}

// proposalEvidenceMembers picks the passages a proposal is shown with: of
// each meeting the one nearest the theme, and of those the five nearest,
// nearest first.
func proposalEvidenceMembers(members []proposalCandidate) []proposalCandidate {
	best := map[string]proposalCandidate{}
	for _, m := range members {
		if b, ok := best[m.Opus]; !ok || m.Sim > b.Sim {
			best[m.Opus] = m
		}
	}
	out := make([]proposalCandidate, 0, len(best))
	for _, m := range best {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sim != out[j].Sim {
			return out[i].Sim > out[j].Sim
		}
		return out[i].Opus < out[j].Opus
	})
	return out[:min(proposalQuotes, len(out))]
}

// routineFor says whether a proposal's meetings are more than half of the
// caller's visible checked meetings in its room over its date range.
func (t *topicsService) routineFor(ctx context.Context, p storedProposal, roomID string, entries []catalogHydration) (bool, error) {
	if t.rt.meetingMetadata == nil || roomID == "" {
		return false, nil
	}
	members := memberNames(p.Members)
	info, err := t.rt.meetingMetadata.meetingInfo(ctx, members)
	if err != nil {
		return false, err
	}
	var from, to time.Time
	for _, m := range info {
		if from.IsZero() || m.At.Before(from) {
			from = m.At
		}
		if m.At.After(to) {
			to = m.At
		}
	}
	var visible []string
	for _, e := range entries {
		if e.roomID == roomID {
			visible = append(visible, e.opusName)
		}
	}
	set, _ := json.Marshal(uniqueNames(visible))
	rows, err := t.store.db.QueryContext(ctx, `SELECT meeting_id FROM topic_meeting WHERE state='done' AND meeting_id IN (SELECT value FROM json_each(?))`, string(set))
	if err != nil {
		return false, err
	}
	var done []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return false, err
		}
		done = append(done, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	dates, err := t.rt.meetingMetadata.meetingInfo(ctx, done)
	if err != nil {
		return false, err
	}
	inRange := 0
	for _, m := range dates {
		if !m.At.Before(from) && !m.At.After(to) {
			inRange++
		}
	}
	return inRange > 0 && len(members)*2 > inRange, nil
}

// quoteRange is a short quote of a time range from the search index; "" when
// search does not hold it.
func (t *topicsService) quoteRange(ctx context.Context, opusName string, start, end int64) (string, error) {
	quote, _, err := readQuote(ctx, t.rt.searchStore, opusName, start, end)
	return quote, err
}

// readQuote is a short quote of a time range of a meeting, read from the
// search index, and where it starts: the first four segments of the range,
// those with words only, cut to topicQuoteRunes. quote is "" when search is
// nil or holds no words there.
func readQuote(ctx context.Context, search *searchStore, opusName string, start, end int64) (quote string, startMS int64, err error) {
	if search == nil {
		return "", 0, nil
	}
	segments, err := search.SegmentsInRange(ctx, opusName, start, end, 4)
	if err != nil {
		return "", 0, err
	}
	quote, startMS = quoteSegments(segments)
	return quote, startMS, nil
}

// quoteSegments joins the segments with words into one quote of at most
// topicQuoteRunes, and gives the start of the first of them.
func quoteSegments(segments []searchRow) (quote string, startMS int64) {
	var b strings.Builder
	for _, sg := range segments {
		text := strings.TrimSpace(sg.Text)
		if text == "" {
			continue
		}
		if b.Len() == 0 {
			startMS = sg.StartMS
		} else {
			b.WriteString(" ")
		}
		b.WriteString(text)
	}
	runes := []rune(b.String())
	if len(runes) > topicQuoteRunes {
		return strings.TrimSpace(string(runes[:topicQuoteRunes])) + "…", startMS
	}
	return string(runes), startMS
}

// proposalAction is the body of POST annotations/topics/proposals/<id>.
type proposalAction struct {
	RequestID  string  `json:"requestId"`
	Action     string  `json:"action"`
	Label      *string `json:"label"`
	Definition *string `json:"definition"`
	Color      *string `json:"color"`
	TagID      string  `json:"tagId"`
	// ConfirmTerms: the person saw that their label or definition shares
	// multiple distinct terms with the draft name or hints.
	ConfirmTerms bool `json:"confirmTerms"`
	// Separate: a retired topic owns the label, and the person chose a new
	// topic beside it (as a create's separate). The request hash is of this
	// struct's JSON: omitempty keeps the hash of a request without separate
	// what it was before the field existed, so its receipt still replays.
	Separate bool `json:"separate,omitempty"`
}

func (s *annotationService) decideProposal(w http.ResponseWriter, r *http.Request, caller, id string) {
	var in proposalAction
	if !readTopicRequest(w, r, &in) {
		return
	}
	if !annotateOpIDPattern.MatchString(in.RequestID) {
		writeJSONError(w, http.StatusBadRequest, "requestId is required")
		return
	}
	switch in.Action {
	case "approve", "link", "dismiss", "restore":
	default:
		writeJSONError(w, http.StatusBadRequest, "action must be approve, link, dismiss or restore")
		return
	}
	if in.Action == "approve" {
		if in.Label == nil || in.Definition == nil {
			writeJSONError(w, http.StatusBadRequest, "a label and a definition, written by you, are required")
			return
		}
		if refusal := checkTopicRequest(topicRequest{RequestID: in.RequestID, Label: in.Label, Definition: in.Definition, Color: in.Color}); refusal != "" {
			writeJSONError(w, http.StatusBadRequest, refusal)
			return
		}
	}
	if in.Action == "link" && strings.TrimSpace(in.TagID) == "" {
		writeJSONError(w, http.StatusBadRequest, "a link needs the tagId of a topic")
		return
	}
	if !s.topicsOn(w, r) {
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	ctx := r.Context()
	t := s.rt.topics
	hash := topicRequestHash("proposal", id, in)
	if err := replayTopicWrite(ctx, t.store.db, caller, in.RequestID, hash, replayStoredAnswer); err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	// Visible means every member is readable; a proposal the caller cannot
	// fully read is answered as absent.
	visible, err := loadProposalsVisible(ctx, t, scope.visible, id)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	if visible == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not-found"})
		return
	}
	p := *visible
	if in.Action == "approve" {
		draft := append([]string{p.DraftName}, p.Hints...)
		if terms := sharedTopicTerms(*in.Label+" "+*in.Definition, draft); len(terms) > 1 && !in.ConfirmTerms {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "terms-from-meetings", "terms": terms})
			return
		}
	}
	// The new topic's id, as a create resolves it: a tag the caller can see
	// with this label is adopted, so one label keeps one id.
	var topicID string
	if in.Action == "approve" {
		if _, err := scope.store.Namespace(ctx); err != nil {
			s.namespaceFailed(w, caller, err)
			return
		}
		label := strings.TrimSpace(*in.Label)
		adopt, _, err := scope.store.ResolveLabel(ctx, label, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		if topicID, _, err = newTopicID(ctx, t.store.db, adopt, in.Separate); err != nil {
			s.writeTopicFailure(w, caller, err)
			return
		}
	}
	if in.Action == "link" {
		row, exists, err := topicByID(ctx, t.store.db, in.TagID)
		if err != nil {
			s.topicFailed(w, caller, err)
			return
		}
		if !exists || row.Status != topicStatusActive {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "topic-retired"})
			return
		}
	}
	if t.proposalBeforeDecide != nil {
		t.proposalBeforeDecide()
	}
	var body map[string]any
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		if err := replayTopicWrite(ctx, tx, caller, in.RequestID, hash, replayStoredAnswer); err != nil {
			return err
		}
		body, err = t.decideProposalTx(ctx, tx, caller, id, in, hash, topicID, scope.visible)
		return err
	})
	if err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	t.wakeUp()
	writeJSON(w, http.StatusOK, body)
}

// decideProposalTx applies a decision about proposal id inside tx, after the
// route's checks, and stores its answer under the request's receipt. topicID
// is the new topic's id when the decision approves; visible is the files the
// caller can read, checked again against the proposal's members.
func (t *topicsService) decideProposalTx(ctx context.Context, tx *sql.Tx, caller, id string, in proposalAction, hash, topicID string, visible []string) (map[string]any, error) {
	// Again inside the transaction: a pass since the check may have
	// added a member the caller cannot read.
	still, err := visibleProposalsIn(ctx, tx, visible, "", id)
	if err != nil {
		return nil, err
	}
	if len(still) == 0 {
		return nil, refuseTopic(http.StatusNotFound, "not-found")
	}
	// Restore undoes a dismissal or a link; the other actions decide
	// about an open proposal.
	state := still[0].State
	allowed := state == proposalOpen
	if in.Action == "restore" {
		allowed = state == proposalDismissed || state == proposalLinked
	}
	if !allowed {
		return nil, refuseTopic(http.StatusConflict, "proposal-"+state)
	}
	if in.Action == "approve" {
		// The words are checked against the proposal as it is now: a
		// pass may have renamed it since.
		draft := append([]string{still[0].DraftName}, still[0].Hints...)
		if terms := sharedTopicTerms(*in.Label+" "+*in.Definition, draft); len(terms) > 1 && !in.ConfirmTerms {
			return nil, refuseTopic(http.StatusConflict, "terms-from-meetings").with("terms", terms)
		}
		// Checked here, after the replay: an adopted tag may be a topic,
		// or have become one since it was resolved.
		if err := refuseTopicID(ctx, tx, topicID); err != nil {
			return nil, err
		}
	}
	now := t.store.unix()
	var next string
	var linked any
	switch in.Action {
	case "approve":
		label, definition := strings.TrimSpace(*in.Label), strings.TrimSpace(*in.Definition)
		if err := insertLibraryTopic(ctx, tx, caller, now, libraryInsert{TagID: topicID, Label: label, Definition: definition, Color: in.Color, Origin: "proposal", ProposalID: id, Separate: in.Separate}); err != nil {
			return nil, err
		}
		next, linked = proposalApproved, topicID
	case "link":
		// Nothing is scored again: the topic's definition is the one its
		// suggestions were made with. A person who sharpens it next saves
		// an edit, which queues the rescore.
		if row, exists, err := topicByID(ctx, tx, in.TagID); err != nil {
			return nil, err
		} else if !exists || row.Status != topicStatusActive {
			return nil, refuseTopic(http.StatusConflict, "topic-retired")
		}
		next, linked = proposalLinked, in.TagID
	case "dismiss":
		next = proposalDismissed
	case "restore":
		next = proposalOpen
	}
	// linked_tag_id is the topic of an approved or linked proposal, and
	// empty again once a link is undone.
	if _, err := tx.ExecContext(ctx, `UPDATE topic_proposal SET state=?,linked_tag_id=?,decided_by=?,decided_at=?,updated_at=? WHERE id=?`,
		next, linked, caller, now, now, id); err != nil {
		return nil, err
	}
	body := map[string]any{"proposal": map[string]string{"id": id, "state": next}}
	if topicID != "" {
		body["topic"] = map[string]string{"tagId": topicID}
	}
	raw, _ := json.Marshal(body)
	if err := insertTopicReceipt(ctx, tx, caller, in.RequestID, hash, "", raw, now); err != nil {
		return nil, err
	}
	// The meetings of the proposal as decided, which a pass since the
	// first read may have changed.
	if err := addTopicReceiptTargets(ctx, tx, caller, in.RequestID, memberNames(still[0].Members)...); err != nil {
		return nil, err
	}
	return body, nil
}

func loadProposalsVisible(ctx context.Context, t *topicsService, visible []string, id string) (*storedProposal, error) {
	found, err := t.visibleProposals(ctx, visible, "", id)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}
