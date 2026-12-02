package operator

import (
	ann "cassini-annotations"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The topic library (docs/proposals/automatic-tagging, "Topic library"): the
// tags people describe so Cassini can suggest them. Anyone who can read a
// meeting may edit it, so every route answers over the caller's visible set
// and serves no user ids.

const (
	maxTopicDefinitionRunes = 1000
	maxActiveTopics         = 200
	// maxTopicEditsPerHour bounds, per person, the writes that change what
	// is suggested to everyone: a create, a definition edit or a restore
	// rescores the archive for that topic, and a retirement withdraws its
	// suggestions on every meeting.
	maxTopicEditsPerHour = 30
	// maxTopicChangesPerHour bounds every library write a person makes, a
	// new name or colour included: each one changes the topic for everyone
	// and adds a history row holding a copy of the definition.
	maxTopicChangesPerHour = 120
	// topicLimitWindow is the time, in seconds, the per-person limits above
	// count writes over.
	topicLimitWindow = 60 * 60
	// topicHistoryPage is how many revisions one history answer holds.
	topicHistoryPage = 100
	// topicBroadShare is the share of checked meetings above which a topic is
	// flagged "very common".
	topicBroadShare = 0.6
)

const (
	topicStatusActive  = "active"
	topicStatusRetired = "retired"
)

// topicLibraryRow is one topic_library row.
type topicLibraryRow struct {
	TagID         string
	Label         string
	Definition    string
	DefinitionSHA string
	Color, Icon   *string
	Status        string
	MergedInto    *string
	Origin        string
	Revision      int
	UpdatedAt     int64
}

// topicView is a topic as USER routes serve it.
type topicView struct {
	TagID      string     `json:"tagId"`
	Label      string     `json:"label"`
	Definition string     `json:"definition"`
	Color      *string    `json:"color"`
	Icon       *string    `json:"icon"`
	Status     string     `json:"status"`
	MergedInto *string    `json:"mergedInto,omitempty"`
	Revision   int        `json:"revision"`
	UpdatedAt  string     `json:"updatedAt"`
	Preparing  bool       `json:"preparing"`
	Broad      bool       `json:"broad"`
	Usage      topicUsage `json:"usage"`
	// Starter is set while the topic is one Cassini installed and still on
	// Cassini's wording: it is found by spoken cues, not by the scorer for
	// described topics.
	Starter *topicStarterView `json:"starter,omitempty"`
	// DefinitionTooLong: the worker last found this definition over the
	// model's token limit, so the topic is not suggested until it is
	// shortened. Preparing stays true too, so a client that does not read
	// this field still shows the topic as not ready; a client that does
	// should show this state instead of preparing.
	DefinitionTooLong bool `json:"definitionTooLong,omitempty"`
}

// topicStarterView tells the editor how a starter is found.
type topicStarterView struct {
	// Position is where in the meeting it looks: opening | closing | anywhere.
	Position string `json:"position"`
}

type topicUsage struct {
	Meetings int `json:"meetings"`
	Pending  int `json:"pending"`
}

// topicChange is one library event: the topic as it stood after the edit.
type topicChange struct {
	Kind       string  `json:"kind"` // create | edit | definition | retire | restore | merge | redacted
	Label      string  `json:"label,omitempty"`
	Definition string  `json:"definition,omitempty"`
	Color      *string `json:"color,omitempty"`
	Icon       *string `json:"icon,omitempty"`
	Status     string  `json:"status,omitempty"`
	// Scrubbed names fields removed because a redacted revision held the
	// same text: "label", "definition".
	Scrubbed []string `json:"scrubbed,omitempty"`
}

const topicLibraryColumns = `tag_id,label,definition,definition_sha,color,icon,status,merged_into,origin,revision,updated_at`

func scanTopicRow(scan func(...any) error) (topicLibraryRow, error) {
	var r topicLibraryRow
	err := scan(&r.TagID, &r.Label, &r.Definition, &r.DefinitionSHA, &r.Color, &r.Icon, &r.Status, &r.MergedInto, &r.Origin, &r.Revision, &r.UpdatedAt)
	return r, err
}

type topicQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func topicByID(ctx context.Context, q topicQuerier, tagID string) (topicLibraryRow, bool, error) {
	r, err := scanTopicRow(q.QueryRowContext(ctx, `SELECT `+topicLibraryColumns+` FROM topic_library WHERE tag_id=?`, tagID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s *topicsStore) library(ctx context.Context) ([]topicLibraryRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+topicLibraryColumns+` FROM topic_library ORDER BY status, label_folded, tag_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []topicLibraryRow
	for rows.Next() {
		r, err := scanTopicRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// activeTopicByLabel is the active topic with this folded label.
func (s *topicsStore) activeTopicByLabel(ctx context.Context, label string) (topicLibraryRow, bool, error) {
	r, err := scanTopicRow(s.db.QueryRowContext(ctx, `SELECT `+topicLibraryColumns+` FROM topic_library WHERE label_folded=? AND status='active'`, foldTagLabel(label)).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// routeTopics serves annotations/topics and everything under it.
func (s *annotationService) routeTopics(w http.ResponseWriter, r *http.Request, caller, rest string) {
	t := s.rt.topics
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if rest == "" {
		parts = nil
	}
	// Locked, every route answers as it does where topics cannot run.
	if t == nil || !s.rt.topicsUnlocked(r.Context()) {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		} else {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "disabled"})
		}
		return
	}
	// The starter library writes its revisions under starterAuthor, which
	// is also a valid Nextcloud user id. A library revision of that person's
	// would be shown as Cassini's and would make the starter revisions theirs
	// to redact, so every write here is refused to them, proposal decisions
	// included; they may still read the library and review suggestions. The
	// Tag manager's renames and merges, which the library follows, are
	// refused in libraryFollowTagEdit and libraryMergeRefusal.
	if caller == starterAuthor && r.Method != http.MethodGet && len(parts) > 0 && (parts[0] == "library" || parts[0] == "proposals") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not-allowed"})
		return
	}
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		s.serveTopicLibrary(w, r, caller)
	case len(parts) == 0:
		writeMethodNotAllowed(w, http.MethodGet)
	case parts[0] == "matches" && len(parts) == 1 && r.Method == http.MethodPost:
		s.previewTopicMatches(w, r, caller)
	case parts[0] == "library" && len(parts) == 1 && r.Method == http.MethodPost:
		s.createTopic(w, r, caller)
	case parts[0] == "library" && len(parts) == 2 && r.Method == http.MethodPost:
		s.editTopic(w, r, caller, parts[1])
	case parts[0] == "library" && len(parts) == 3 && parts[2] == "history" && r.Method == http.MethodGet:
		s.serveTopicHistory(w, r, caller, parts[1])
	case parts[0] == "library" && len(parts) == 3 && parts[2] == "rooms" && r.Method == http.MethodGet:
		s.serveTopicRooms(w, r, caller, parts[1])
	case parts[0] == "library" && len(parts) == 4 && parts[2] == "history" && r.Method == http.MethodPost:
		s.redactTopicRevision(w, r, caller, parts[1], parts[3])
	case parts[0] == "library":
		writeMethodNotAllowed(w, "GET, POST")
	default:
		if !s.routeTopicReview(w, r, caller, parts) {
			http.NotFound(w, r)
		}
	}
}

// topicsOn refuses a write while topic suggestions are off.
func (s *annotationService) topicsOn(w http.ResponseWriter, r *http.Request) bool {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "disabled"})
		return false
	}
	return true
}

func (s *annotationService) serveTopicLibrary(w http.ResponseWriter, r *http.Request, caller string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	t := s.rt.topics
	reason := t.modelPaused(r.Context())
	library, err := t.libraryViews(r.Context(), scope.visible)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	out := map[string]any{"enabled": true, "ready": reason == "", "library": library}
	if reason != "" {
		out["reason"] = reason
	}
	writeJSON(w, http.StatusOK, out)
}

// libraryViews renders the library with counts over the visible set only.
func (t *topicsService) libraryViews(ctx context.Context, visible []string) ([]topicView, error) {
	rows, err := t.store.library(ctx)
	if err != nil {
		return nil, err
	}
	counts, checked, err := t.store.libraryUsage(ctx, visible, "")
	if err != nil {
		return nil, err
	}
	// Without the versions no definition is ready: every topic shows as
	// preparing, as it is while the model is missing.
	versions, err := t.currentVersions(ctx)
	if err != nil && ctx.Err() == nil {
		t.logf("topics: library: %v", err)
	}
	ready, err := t.store.readyDefinitions(ctx, versions)
	if err != nil {
		return nil, err
	}
	out := make([]topicView, 0, len(rows))
	for _, row := range rows {
		v := topicViewOf(row)
		c := counts[row.TagID]
		v.Usage = c.usage
		if row.Status == topicStatusActive {
			v.Preparing = !ready[row.DefinitionSHA]
			v.DefinitionTooLong = v.Preparing && t.definitionTooLong(row.DefinitionSHA)
			// "Very common" asks whether a definition is too general. A starter
			// such as Wrapping up belongs on most meetings.
			v.Broad = v.Starter == nil && checked > 0 && float64(c.usage.Pending+c.confirmed) > topicBroadShare*float64(checked)
		}
		out = append(out, v)
	}
	return out, nil
}

// topicRequest is the body of a library write.
type topicRequest struct {
	RequestID      string  `json:"requestId"`
	ExpectRevision *int    `json:"expectRevision"`
	Label          *string `json:"label"`
	Definition     *string `json:"definition"`
	Color          *string `json:"color"`
	Icon           *string `json:"icon"`
	Status         *string `json:"status"`
	FromTagID      string  `json:"fromTagId"`
	// Separate: a retired topic owns this label, and the person chose a new
	// topic over restoring it.
	Separate bool `json:"separate"`
}

// maxTopicBodyBytes bounds the body of a topic write: a definition is at most
// maxTopicDefinitionRunes, and the largest body, a passage selection, names
// at most maxAnnotateOps ranges.
const maxTopicBodyBytes = 64 << 10

// readTopicRequest decodes a topic write's body, strictly.
func readTopicRequest(w http.ResponseWriter, r *http.Request, into any) bool {
	return readStrictJSONBody(w, r, maxTopicBodyBytes, into)
}

// checkTopicRequest validates the fields a write sets.
func checkTopicRequest(in topicRequest) string {
	if in.RequestID == "" || !annotateOpIDPattern.MatchString(in.RequestID) {
		return "requestId is required"
	}
	if refusal := checkTagEdit(tagEdit{Label: in.Label, Color: in.Color, Icon: in.Icon}); refusal != "" {
		return refusal
	}
	if in.Definition != nil {
		if n := utf8.RuneCountInString(strings.TrimSpace(*in.Definition)); n == 0 || n > maxTopicDefinitionRunes {
			return fmt.Sprintf("definition must be 1-%d characters", maxTopicDefinitionRunes)
		}
	}
	if in.Status != nil && *in.Status != topicStatusActive && *in.Status != topicStatusRetired {
		return "status must be active or retired"
	}
	return ""
}

// replayLibraryWrite answers a library write whose request id was used: the
// topic it wrote, as it stands now (receipts keep no topic text, so a
// redaction cannot be read back through one). See replayTopicWrite.
func replayLibraryWrite(ctx context.Context, q topicQuerier, caller, requestID, hash string) error {
	return replayTopicWrite(ctx, q, caller, requestID, hash, func(r topicReceipt) (*topicReplayed, error) {
		var receipt struct {
			TagID string `json:"tagId"`
		}
		_ = json.Unmarshal(r.Response, &receipt)
		row, exists, err := topicByID(ctx, q, receipt.TagID)
		if err != nil {
			return nil, err
		}
		if !exists {
			return &topicReplayed{status: http.StatusNotFound, body: map[string]string{"error": "not-found"}}, nil
		}
		return &topicReplayed{status: http.StatusOK, body: map[string]any{"topic": topicViewOf(row), "replayed": true}}, nil
	})
}

func topicRequestHash(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// insertLibraryReceipt stores a library write's answer: the topic's id.
func insertLibraryReceipt(ctx context.Context, tx *sql.Tx, caller, requestID, hash, tagID string, now int64) error {
	response, _ := json.Marshal(map[string]string{"tagId": tagID})
	return insertTopicReceipt(ctx, tx, caller, requestID, hash, "", response, now)
}

// topicEditsThisHour counts a person's writes of the last hour that change
// what is suggested: creates, definition edits, retirements and restores. A
// redacted event counts too, whatever it was, so redaction cannot reset the
// count.
func topicEditsThisHour(ctx context.Context, tx *sql.Tx, actor string, now int64) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_library_event WHERE actor=? AND at>?
 AND (redacted_at IS NOT NULL OR json_extract(change_json,'$.kind') IN ('create','definition','retire','restore'))`, actor, now-topicLimitWindow).Scan(&n)
	return n, err
}

// topicChangesThisHour counts every library write a person made in the last
// hour.
func topicChangesThisHour(ctx context.Context, tx *sql.Tx, actor string, now int64) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_library_event WHERE actor=? AND at>?`, actor, now-topicLimitWindow).Scan(&n)
	return n, err
}

func appendTopicEvent(ctx context.Context, tx *sql.Tx, tagID string, revision int, actor string, at int64, change topicChange) error {
	raw, _ := json.Marshal(change)
	_, err := tx.ExecContext(ctx, `INSERT INTO topic_library_event(tag_id,revision,actor,at,change_json) VALUES(?,?,?,?,?)`, tagID, revision, actor, at, raw)
	return err
}

// topicError is a refusal with a code the UI acts on.
type topicError struct {
	status int
	code   string
	body   map[string]any
}

func (e *topicError) Error() string { return e.code }

// permanent says whether a decision refused this way is refused again on a
// retry: the meeting's marks are unresolved, or the suggestion or topic is no
// longer open to a decision. Any other refusal may pass on a retry.
func (e *topicError) permanent() bool {
	switch e.code {
	case "marks-unresolved", "not-pending", "already-decided", "topic-retired":
		return true
	}
	return false
}

func refuseTopic(status int, code string) *topicError {
	return &topicError{status: status, code: code, body: map[string]any{"error": code}}
}

// with adds a field the UI needs to act on the refusal, such as the topic
// that holds a label.
func (e *topicError) with(key string, value any) *topicError {
	e.body[key] = value
	return e
}

// topicsUnavailableMessage answers a topic route whose own store failed.
const topicsUnavailableMessage = "topic suggestions could not be read or saved; try again shortly"

// topicFailed answers a failure of the topic store, or of anything else a
// topic route needs but the tag index: logged with its cause, answered 502.
func (s *annotationService) topicFailed(w http.ResponseWriter, caller string, err error) {
	s.logf("annotations topics: caller=%s: %v", caller, err)
	writeJSONError(w, http.StatusBadGateway, topicsUnavailableMessage)
}

// namespaceFailed answers a failed read of the tag namespace: 503 while the
// tag index finishes its first rebuild, a tag-index failure otherwise.
func (s *annotationService) namespaceFailed(w http.ResponseWriter, caller string, err error) {
	if errors.Is(err, errAnnotationIndexBuilding) {
		writeJSONError(w, http.StatusServiceUnavailable, "the tag index is preparing; try again shortly")
		return
	}
	s.tagIndexFailed(w, caller, err)
}

func (s *annotationService) writeTopicFailure(w http.ResponseWriter, caller string, err error) {
	var refusal *topicError
	switch {
	case errors.As(err, &refusal):
		writeJSON(w, refusal.status, refusal.body)
	case errors.As(err, new(*topicReplayed)):
		var replay *topicReplayed
		errors.As(err, &replay)
		writeJSON(w, replay.status, replay.body)
	case errors.Is(err, errAnnotationIndexBuilding):
		writeJSONError(w, http.StatusServiceUnavailable, "the tag index is preparing; try again shortly")
	default:
		s.topicFailed(w, caller, err)
	}
}

func (s *annotationService) createTopic(w http.ResponseWriter, r *http.Request, caller string) {
	var in topicRequest
	if !readTopicRequest(w, r, &in) {
		return
	}
	if in.Label == nil || in.Definition == nil {
		writeJSONError(w, http.StatusBadRequest, "label and definition are required")
		return
	}
	if refusal := checkTopicRequest(in); refusal != "" {
		writeJSONError(w, http.StatusBadRequest, refusal)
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
	label, definition := strings.TrimSpace(*in.Label), strings.TrimSpace(*in.Definition)
	hash := topicRequestHash("create", label, definition, in.Color, in.Icon, in.FromTagID, in.Separate)
	if err := replayLibraryWrite(ctx, t.store.db, caller, in.RequestID, hash); err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	// The library never adopts an id the caller cannot see: same label, two
	// ids across access groups, rather than a label leaked across them.
	if _, err := scope.store.Namespace(ctx); err != nil {
		s.namespaceFailed(w, caller, err)
		return
	}
	tagID, origin := "", "manual"
	if in.FromTagID != "" {
		visible, err := scope.store.TagVisible(ctx, in.FromTagID, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		if !visible {
			http.NotFound(w, r)
			return
		}
		// Describing a tag keeps its name: no job renames the files here,
		// so another label would give one tag id two names.
		var named bool
		if err := scope.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM annotation_tag WHERE tag_id=? AND label_folded=? AND opus_name IN (SELECT value FROM json_each(?)))`,
			in.FromTagID, foldTagLabel(label), namesJSON(scope.visible)).Scan(&named); err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		if !named {
			writeJSONError(w, http.StatusBadRequest, "label differs from the tag's")
			return
		}
		tagID, origin = in.FromTagID, "tag"
	} else {
		id, found, err := scope.store.ResolveLabel(ctx, label, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		if found {
			tagID, origin = id, "tag"
		}
	}
	if t.libraryBeforeResolve != nil {
		t.libraryBeforeResolve()
	}
	tagID, minted, err := newTopicID(ctx, t.store.db, tagID, in.Separate)
	if err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	if minted {
		origin = "manual"
	}
	var view topicView
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		if err := replayLibraryWrite(ctx, tx, caller, in.RequestID, hash); err != nil {
			return err
		}
		if !minted {
			// Checked here, after the replay: the adopted tag may be a
			// topic, or a concurrent create or merge may make it one.
			if err := refuseTopicID(ctx, tx, tagID); err != nil {
				return err
			}
		}
		now := t.store.unix()
		if err := insertLibraryTopic(ctx, tx, caller, now, libraryInsert{TagID: tagID, Label: label, Definition: definition, Color: in.Color, Icon: in.Icon, Origin: origin, Separate: in.Separate}); err != nil {
			return err
		}
		row, _, err := topicByID(ctx, tx, tagID)
		if err != nil {
			return err
		}
		view = topicViewOf(row)
		view.Preparing = true
		return insertLibraryReceipt(ctx, tx, caller, in.RequestID, hash, tagID, now)
	})
	if err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	t.wakeUp()
	writeJSON(w, http.StatusOK, map[string]any{"topic": t.withUsage(ctx, view, scope.visible)})
}

// libraryInsert is a new library topic.
type libraryInsert struct {
	TagID, Label, Definition string
	Color, Icon              *string
	Origin, ProposalID       string
	// Separate: the person chose a new topic over restoring a retired one
	// of this name.
	Separate bool
}

// insertLibraryTopic adds a topic inside tx, under the library's rules: the
// hourly limit, the 200-topic cap, one active topic per label, and no new
// topic under a retired one's name unless it is meant as a separate topic. It
// queues the topic's rescore in the same transaction.
func insertLibraryTopic(ctx context.Context, tx *sql.Tx, caller string, now int64, in libraryInsert) error {
	// The limit is a person's. Cassini installs a whole library version
	// at once, and a refusal there would stop the reconciler.
	if !strings.HasPrefix(in.Origin, starterOrigin) {
		if edits, err := topicEditsThisHour(ctx, tx, caller, now); err != nil {
			return err
		} else if edits >= maxTopicEditsPerHour {
			return refuseTopic(http.StatusTooManyRequests, "rate-limited")
		}
	}
	if err := refuseFullLibrary(ctx, tx); err != nil {
		return err
	}
	if owner, taken, err := activeLabelOwner(ctx, tx, in.Label, ""); err != nil {
		return err
	} else if taken {
		return refuseTopic(http.StatusConflict, "label-taken").with("tagId", owner)
	}
	if !in.Separate {
		// A retired topic of this name keeps the rejections people made for
		// it. Whatever tags the caller's own files carry, the choice is to
		// restore it or to say the new topic is a separate one.
		var retired string
		if err := tx.QueryRowContext(ctx, `SELECT tag_id FROM topic_library WHERE label_folded=? AND status='retired' ORDER BY updated_at DESC,tag_id LIMIT 1`, foldTagLabel(in.Label)).Scan(&retired); err == nil {
			return refuseTopic(http.StatusConflict, "topic-retired").with("tagId", retired)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var proposal any
	if in.ProposalID != "" {
		proposal = in.ProposalID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,color,icon,status,origin,proposal_id,revision,created_by,created_at,updated_by,updated_at)
 VALUES(?,?,?,?,?,?,?,'active',?,?,1,?,?,?,?)`, in.TagID, in.Label, foldTagLabel(in.Label), in.Definition, topicTextSHA(in.Definition), in.Color, in.Icon, in.Origin, proposal, caller, now, caller, now); err != nil {
		return err
	}
	if err := appendTopicEvent(ctx, tx, in.TagID, 1, caller, now, topicChange{Kind: "create", Label: in.Label, Definition: in.Definition, Color: in.Color, Icon: in.Icon, Status: topicStatusActive}); err != nil {
		return err
	}
	if err := markProposalRoomsDirtyTx(ctx, tx, now); err != nil {
		return err
	}
	return addRescoreTx(ctx, tx, in.TagID)
}

// newTopicID is the id a new topic takes. candidate is a tag the caller can
// see by the topic's label ("" for none): adopted, so one label keeps one id,
// except over a retired topic the person chose to keep apart from
// (separate). Otherwise, and with no candidate, the id is new (minted).
//
// An adopted id may be a library topic already; it is not refused here. The
// write refuses it with refuseTopicID inside its transaction, after the
// request's replay check, so that a retried request whose first try made
// that topic is answered as a replay, not as label-taken.
func newTopicID(ctx context.Context, q topicQuerier, candidate string, separate bool) (id string, minted bool, err error) {
	if candidate != "" {
		existing, exists, err := topicByID(ctx, q, candidate)
		if err != nil {
			return "", false, err
		}
		if !exists || !separate || existing.Status != topicStatusRetired {
			return candidate, false, nil
		}
	}
	if id, err = ann.NewAnnotationTagID(); err != nil {
		return "", false, err
	}
	return id, true, nil
}

// refuseTopicID refuses a new topic under an id that is already a library
// topic's.
func refuseTopicID(ctx context.Context, q topicQuerier, id string) error {
	existing, exists, err := topicByID(ctx, q, id)
	if err != nil || !exists {
		return err
	}
	return topicIDRefusal(existing)
}

// topicIDRefusal refuses a new topic under an existing topic's id, naming
// it: label-taken while it is active, topic-retired (restore it, or make a
// separate topic) once retired.
func topicIDRefusal(existing topicLibraryRow) *topicError {
	if existing.Status == topicStatusActive {
		return refuseTopic(http.StatusConflict, "label-taken").with("tagId", existing.TagID)
	}
	return refuseTopic(http.StatusConflict, "topic-retired").with("tagId", existing.TagID)
}

// activeTopicCount is how many library topics are active.
func activeTopicCount(ctx context.Context, q topicQuerier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM topic_library WHERE status='active'`).Scan(&n)
	return n, err
}

// refuseFullLibrary refuses another active topic once maxActiveTopics are.
func refuseFullLibrary(ctx context.Context, q topicQuerier) error {
	active, err := activeTopicCount(ctx, q)
	if err != nil {
		return err
	}
	if active >= maxActiveTopics {
		return refuseTopic(http.StatusConflict, "library-full").with("limit", maxActiveTopics)
	}
	return nil
}

// activeLabelOwner is the active topic, other than except, that holds label.
func activeLabelOwner(ctx context.Context, q topicQuerier, label, except string) (owner string, taken bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT tag_id FROM topic_library WHERE label_folded=? AND status='active' AND tag_id!=?`, foldTagLabel(label), except).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return owner, err == nil, err
}

func topicViewOf(row topicLibraryRow) topicView {
	return topicView{TagID: row.TagID, Label: row.Label, Definition: row.Definition, Color: row.Color, Icon: row.Icon, Status: row.Status,
		MergedInto: row.MergedInto, Revision: row.Revision, UpdatedAt: time.Unix(row.UpdatedAt, 0).UTC().Format(time.RFC3339),
		Starter: starterViewOf(row)}
}

func (s *annotationService) editTopic(w http.ResponseWriter, r *http.Request, caller, tagID string) {
	var in topicRequest
	if !readTopicRequest(w, r, &in) {
		return
	}
	if refusal := checkTopicRequest(in); refusal != "" {
		writeJSONError(w, http.StatusBadRequest, refusal)
		return
	}
	if in.ExpectRevision == nil {
		writeJSONError(w, http.StatusBadRequest, "expectRevision is required")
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
	hash := topicRequestHash("edit", tagID, in)
	if err := replayLibraryWrite(ctx, t.store.db, caller, in.RequestID, hash); err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	// A new name or look is also written into the caller's own files, as
	// the Tag manager does: check now what would stop that, before anything
	// is saved.
	current, exists, err := topicByID(ctx, t.store.db, tagID)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}
	renaming := in.Label != nil && strings.TrimSpace(*in.Label) != current.Label
	restyling := (in.Color != nil && !sameStringPtr(in.Color, current.Color)) || (in.Icon != nil && !sameStringPtr(in.Icon, current.Icon))
	carriers := 0
	if renaming || restyling {
		names, err := scope.store.tagCarriers(ctx, tagID, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		carriers = len(names)
		if carriers > 0 && s.jobs.running(caller) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "busy"})
			return
		}
	}
	if renaming {
		// Another tag on the caller's meetings already has this name.
		owner, taken, err := scope.store.labelOwner(ctx, strings.TrimSpace(*in.Label), tagID, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, caller, err)
			return
		}
		if taken {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "label-exists", "tagId": owner})
			return
		}
	}
	var before, after topicLibraryRow
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		if err := replayLibraryWrite(ctx, tx, caller, in.RequestID, hash); err != nil {
			return err
		}
		row, exists, err := topicByID(ctx, tx, tagID)
		if err != nil {
			return err
		}
		if !exists {
			return refuseTopic(http.StatusNotFound, "not-found")
		}
		if row.Revision != *in.ExpectRevision {
			return refuseTopic(http.StatusConflict, "revision-conflict").with("topic", topicViewOf(row))
		}
		now := t.store.unix()
		var kind string
		var rescore bool
		before = row
		after, kind, rescore = planTopicEdit(row, in)
		if kind == "" {
			return insertLibraryReceipt(ctx, tx, caller, in.RequestID, hash, tagID, now)
		}
		if rescore || after.Status != row.Status {
			if edits, err := topicEditsThisHour(ctx, tx, caller, now); err != nil {
				return err
			} else if edits >= maxTopicEditsPerHour {
				return refuseTopic(http.StatusTooManyRequests, "rate-limited")
			}
		}
		if changes, err := topicChangesThisHour(ctx, tx, caller, now); err != nil {
			return err
		} else if changes >= maxTopicChangesPerHour {
			return refuseTopic(http.StatusTooManyRequests, "rate-limited")
		}
		if after.Status == topicStatusActive {
			if owner, taken, err := activeLabelOwner(ctx, tx, after.Label, tagID); err != nil {
				return err
			} else if taken {
				return refuseTopic(http.StatusConflict, "label-taken").with("tagId", owner)
			}
			if row.Status == topicStatusRetired {
				if err := refuseFullLibrary(ctx, tx); err != nil {
					return err
				}
			}
		}
		after.Revision = row.Revision + 1
		after.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `UPDATE topic_library SET label=?,label_folded=?,definition=?,definition_sha=?,color=?,icon=?,status=?,merged_into=?,revision=?,updated_by=?,updated_at=? WHERE tag_id=?`,
			after.Label, foldTagLabel(after.Label), after.Definition, after.DefinitionSHA, after.Color, after.Icon, after.Status, after.MergedInto, after.Revision, caller, now, tagID); err != nil {
			return err
		}
		if err := appendTopicEvent(ctx, tx, tagID, after.Revision, caller, now, topicChange{Kind: kind, Label: after.Label, Definition: after.Definition, Color: after.Color, Icon: after.Icon, Status: after.Status}); err != nil {
			return err
		}
		if after.Status == topicStatusRetired && row.Status == topicStatusActive {
			// Retired: its pending suggestions go; verdicts and marks stay.
			if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE tag_id=? AND state=?`, topicSuggestionWithdrawn, now, tagID, topicSuggestionPending); err != nil {
				return err
			}
		}
		if rescore {
			if err := addRescoreTx(ctx, tx, tagID); err != nil {
				return err
			}
		}
		if rescore || after.Status != row.Status {
			if err := markProposalRoomsDirtyTx(ctx, tx, now); err != nil {
				return err
			}
		}
		return insertLibraryReceipt(ctx, tx, caller, in.RequestID, hash, tagID, now)
	})
	if err != nil {
		s.writeTopicFailure(w, caller, err)
		return
	}
	var job *tagJob
	rewritten := true
	if after.Revision != before.Revision && carriers > 0 && (after.Label != before.Label || !sameStringPtr(after.Color, before.Color) || !sameStringPtr(after.Icon, before.Icon)) {
		job, rewritten = s.restyleLibraryTag(ctx, scope, before, after)
	}
	t.wakeUp()
	body := map[string]any{"topic": t.withUsage(ctx, topicViewOf(after), scope.visible), "job": anonymousTagJob(job)}
	if !rewritten {
		// The topic is saved, but the caller's recordings still show the old
		// name or look: the job that rewrites them did not start. Changing
		// the tag again in the Tag manager rewrites them.
		body["filesUnchanged"] = true
	}
	writeJSON(w, http.StatusOK, body)
}

// planTopicEdit is a library topic after an edit: in's fields that differ
// from row, with the revision and time left to the caller. kind is the
// history event the edit is ("" when nothing changes): "definition" when the
// definition changes, else the last of edit (a new name, colour or icon),
// retire or restore. rescore says whether the topic must be scored again: a
// new definition, or a restore.
func planTopicEdit(row topicLibraryRow, in topicRequest) (after topicLibraryRow, kind string, rescore bool) {
	after = row
	if in.Label != nil && strings.TrimSpace(*in.Label) != row.Label {
		after.Label = strings.TrimSpace(*in.Label)
		kind = "edit"
	}
	if in.Color != nil && !sameStringPtr(in.Color, row.Color) {
		after.Color = in.Color
		kind = "edit"
	}
	if in.Icon != nil && !sameStringPtr(in.Icon, row.Icon) {
		after.Icon = in.Icon
		kind = "edit"
	}
	if in.Definition != nil && strings.TrimSpace(*in.Definition) != row.Definition {
		after.Definition = strings.TrimSpace(*in.Definition)
		after.DefinitionSHA = topicTextSHA(after.Definition)
		kind = "definition"
		rescore = true
	}
	if in.Status != nil && *in.Status != row.Status {
		after.Status = *in.Status
		if after.Status == topicStatusRetired {
			kind = "retire"
		} else {
			kind = "restore"
			after.MergedInto = nil
			rescore = true
		}
		if after.Definition != row.Definition {
			kind = "definition"
		}
	}
	return after, kind, rescore
}

// anonymousTagJob is a job without its actor: library responses serve no
// user ids.
func anonymousTagJob(job *tagJob) *tagJob {
	if job == nil {
		return nil
	}
	copied := *job
	copied.Actor = ""
	return &copied
}

func sameStringPtr(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// restyleLibraryTag starts the Tag manager's relabel and restyle job over the
// caller's recordings carrying the tag; nil when there are none. rewritten is
// false when there are some and the job did not start.
func (s *annotationService) restyleLibraryTag(ctx context.Context, scope tagScope, before, after topicLibraryRow) (job *tagJob, rewritten bool) {
	targets, err := scope.store.tagCarriers(ctx, after.TagID, scope.visible)
	if err != nil {
		s.logf("topics: library edit of %s did not start a tag job: %v", after.TagID, err)
		return nil, false
	}
	if len(targets) == 0 {
		return nil, true
	}
	ops := []any{}
	kind := tagJobRestyle
	if after.Label != before.Label {
		kind = tagJobRename
		ops = append(ops, map[string]any{"op": "relabel", "tagId": after.TagID, "label": after.Label})
	}
	if !sameStringPtr(after.Color, before.Color) || !sameStringPtr(after.Icon, before.Icon) {
		op := map[string]any{"op": "restyle", "tagId": after.TagID}
		if after.Color != nil {
			op["color"] = *after.Color
		}
		if after.Icon != nil {
			op["icon"] = *after.Icon
		}
		ops = append(ops, op)
	}
	job, _, message := s.startTagJobFor(ctx, scope, tagJob{Kind: kind, TagID: after.TagID}, map[string]any{"ops": ops})
	if job == nil {
		s.logf("topics: library edit of %s did not start a tag job: %s", after.TagID, message)
	}
	return job, job != nil
}

// topicRevisionView is one revision as the history serves it.
type topicRevisionView struct {
	Revision   int     `json:"revision"`
	Kind       string  `json:"kind"`
	Label      *string `json:"label,omitempty"`
	Definition *string `json:"definition,omitempty"`
	At         string  `json:"at"`
	Redacted   bool    `json:"redacted"`
	CanRedact  bool    `json:"canRedact"`
	// ByCassini marks a revision the starter library made: installing the
	// topic, or moving an unedited starter to a newer wording.
	ByCassini bool `json:"byCassini,omitempty"`
}

type topicEventRow struct {
	id       int64
	revision int
	actor    string
	at       int64
	change   topicChange
	redacted bool
}

// topicEvents reads a topic's events, oldest first: the newest limit of
// those before revision before, or all of them when limit is 0 (and every
// revision when before is 0).
func (s *topicsStore) topicEvents(ctx context.Context, tagID string, before, limit int) ([]topicEventRow, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,revision,actor,at,change_json,redacted_at IS NOT NULL FROM topic_library_event
 WHERE tag_id=?1 AND (?2<=0 OR revision<?2) ORDER BY revision DESC,id DESC LIMIT ?3`, tagID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []topicEventRow
	for rows.Next() {
		var e topicEventRow
		var raw []byte
		if err := rows.Scan(&e.id, &e.revision, &e.actor, &e.at, &raw, &e.redacted); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &e.change)
		out = append(out, e)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

func (s *annotationService) serveTopicHistory(w http.ResponseWriter, r *http.Request, caller, tagID string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	if _, ok := s.resolveTagScope(w, r, caller); !ok {
		return
	}
	t := s.rt.topics
	row, exists, err := topicByID(r.Context(), t.store.db, tagID)
	if err != nil || !exists {
		if err != nil {
			s.topicFailed(w, caller, err)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	// One page, newest revisions first in the asking: ?before=<revision>
	// reads the page before the one that answered "earlier".
	before, _ := strconv.Atoi(r.URL.Query().Get("before"))
	events, err := t.store.topicEvents(r.Context(), tagID, before, topicHistoryPage+1)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	earlier := 0
	if len(events) > topicHistoryPage {
		events = events[1:]
		earlier = events[0].revision
	}
	admin := false
	adminKnown := false
	out := []topicRevisionView{}
	for _, e := range events {
		v := topicRevisionView{Revision: e.revision, Kind: e.change.Kind, At: time.Unix(e.at, 0).UTC().Format(time.RFC3339), Redacted: e.redacted, ByCassini: e.actor == starterAuthor}
		if !e.redacted {
			label, definition := e.change.Label, e.change.Definition
			v.Label, v.Definition = &label, &definition
			if slices.Contains(e.change.Scrubbed, "label") {
				v.Label = nil
			}
			if slices.Contains(e.change.Scrubbed, "definition") {
				v.Definition = nil
			}
			if e.revision != row.Revision {
				if e.actor == caller {
					v.CanRedact = true
				} else {
					if !adminKnown {
						admin, adminKnown = s.isAdmin(r.Context(), caller), true
					}
					v.CanRedact = admin
				}
			}
		}
		out = append(out, v)
	}
	body := map[string]any{"revisions": out}
	if earlier > 0 {
		body["earlier"] = earlier
	}
	writeJSON(w, http.StatusOK, body)
}

// isAdmin says whether the caller is a Nextcloud administrator, by the probe
// the setup uses: only an admin may list the admin group.
func (s *annotationService) isAdmin(ctx context.Context, caller string) bool {
	if s.isAdminFn != nil {
		return s.isAdminFn(ctx, caller)
	}
	status, _, err := s.exapp.apiGetAs(ctx, &http.Client{Timeout: 10 * time.Second}, caller, withFormatJSON(s.exapp.ocsURL("/cloud/groups/admin")))
	return err == nil && status >= 200 && status < 300
}

func (s *annotationService) redactTopicRevision(w http.ResponseWriter, r *http.Request, caller, tagID, revisionText string) {
	var in struct {
		RequestID string `json:"requestId"`
		Action    string `json:"action"`
	}
	if !readTopicRequest(w, r, &in) {
		return
	}
	revision, err := strconv.Atoi(revisionText)
	if err != nil || in.Action != "redact" || !annotateOpIDPattern.MatchString(in.RequestID) {
		writeJSONError(w, http.StatusBadRequest, "send {requestId, action: \"redact\"} to a revision number")
		return
	}
	if !s.topicsOn(w, r) {
		return
	}
	if _, ok := s.resolveTagScope(w, r, caller); !ok {
		return
	}
	ctx := r.Context()
	t := s.rt.topics
	events, err := t.store.topicEvents(ctx, tagID, 0, 0)
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	row, exists, err := topicByID(ctx, t.store.db, tagID)
	if err != nil || !exists {
		if err != nil {
			s.topicFailed(w, caller, err)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if revision == row.Revision {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "current-revision"})
		return
	}
	var authors []string
	for _, e := range events {
		if e.revision == revision {
			authors = append(authors, e.actor)
		}
	}
	if len(authors) == 0 {
		http.NotFound(w, r)
		return
	}
	if !slices.Contains(authors, caller) && !s.isAdmin(ctx, caller) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not-allowed"})
		return
	}
	// The redacted text may have been copied into later revisions (a rename
	// keeps the definition). Every copy that is not the topic's current text
	// goes too; current text is the topic's own, and is edited instead.
	var redacted topicChange
	for _, e := range events {
		if e.revision == revision && !e.redacted {
			redacted = e.change
		}
	}
	scrubLabel := redacted.Label != "" && redacted.Label != row.Label
	scrubDefinition := redacted.Definition != "" && redacted.Definition != row.Definition
	now := t.store.unix()
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		tombstone, _ := json.Marshal(topicChange{Kind: "redacted"})
		if _, err := tx.ExecContext(ctx, `UPDATE topic_library_event SET change_json=?,redacted_by=?,redacted_at=? WHERE tag_id=? AND revision=? AND redacted_at IS NULL`,
			tombstone, caller, now, tagID, revision); err != nil {
			return err
		}
		for _, e := range events {
			if e.revision == revision || e.redacted || e.revision == row.Revision {
				continue
			}
			change := e.change
			touched := false
			if scrubLabel && change.Label == redacted.Label {
				change.Label, change.Scrubbed, touched = "", append(change.Scrubbed, "label"), true
			}
			if scrubDefinition && change.Definition == redacted.Definition {
				change.Definition, change.Scrubbed, touched = "", append(change.Scrubbed, "definition"), true
			}
			if !touched {
				continue
			}
			raw, _ := json.Marshal(change)
			if _, err := tx.ExecContext(ctx, `UPDATE topic_library_event SET change_json=? WHERE id=?`, raw, e.id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.topicFailed(w, caller, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": topicRevisionView{Revision: revision, Kind: "redacted", Redacted: true}})
}

// serveTopicRooms names the rooms of the caller's meetings that carry a tag,
// for the editor's warning before a tag from one private room is described
// for everyone.
func (s *annotationService) serveTopicRooms(w http.ResponseWriter, r *http.Request, caller, tagID string) {
	if !s.rt.topicSuggestionsOn(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	carriers, err := scope.store.tagCarriers(r.Context(), tagID, scope.visible)
	if err != nil {
		s.tagIndexFailed(w, caller, err)
		return
	}
	carrying := map[string]bool{}
	for _, name := range carriers {
		carrying[name] = true
	}
	rooms := map[string]string{}
	for _, entry := range scope.entries {
		if carrying[entry.opusName] {
			key := entry.roomID
			if key == "" {
				key = entry.roomName
			}
			rooms[key] = entry.roomName
		}
	}
	names := make([]string, 0, len(rooms))
	for _, name := range rooms {
		if name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	writeJSON(w, http.StatusOK, map[string]any{"rooms": names, "roomCount": len(rooms)})
}

// libraryOn: the library shapes tagging only while topic suggestions are on.
func (s *annotationService) libraryOn(ctx context.Context) bool {
	return s.rt.topics != nil && s.rt.topicSuggestionsOn(ctx)
}

// libraryActive says whether id is an active library topic.
func (s *annotationService) libraryActive(ctx context.Context, id string) (bool, error) {
	if !s.libraryOn(ctx) {
		return false, nil
	}
	row, exists, err := topicByID(ctx, s.rt.topics.store.db, id)
	return exists && row.Status == topicStatusActive, err
}

// libraryTagByLabel is the active library topic with this label.
func (s *annotationService) libraryTagByLabel(ctx context.Context, label string) (string, bool, error) {
	if !s.libraryOn(ctx) {
		return "", false, nil
	}
	row, found, err := s.rt.topics.store.activeTopicByLabel(ctx, label)
	return row.TagID, found, err
}

// libraryTagAppearance gives a library topic its library label, colour and
// icon when a file gets it for the first time.
func (s *annotationService) libraryTagAppearance(ctx context.Context, batch *ann.Batch) error {
	if !s.libraryOn(ctx) {
		return nil
	}
	rows, err := s.rt.topics.store.library(ctx)
	if err != nil {
		return err
	}
	if batch.InitialTags == nil {
		batch.InitialTags = map[string]ann.AnnotationTag{}
	}
	for _, row := range rows {
		if row.Status != topicStatusActive {
			continue
		}
		// The library's label; its colour and icon only where it has one, so
		// a topic described without a colour keeps the tag's own.
		tag, known := batch.InitialTags[row.TagID]
		tag.ID, tag.Label = row.TagID, row.Label
		if row.Color != nil {
			tag.Color = row.Color
		}
		if row.Icon != nil {
			tag.Icon = row.Icon
		}
		// A tag new to the caller takes the look the person picked for it,
		// where the library has none: an initial tag is never restyled by
		// the batch's styles.
		if !known {
			for _, style := range batch.TagStyles {
				if foldTagLabel(style.Label) != foldTagLabel(row.Label) {
					continue
				}
				if tag.Color == nil && style.Color != "" {
					color := style.Color
					tag.Color = &color
				}
				if tag.Icon == nil {
					tag.Icon = style.Icon
				}
				break
			}
		}
		if tag.Icon == nil && !known {
			empty := ""
			tag.Icon = &empty
		}
		batch.InitialTags[row.TagID] = tag
	}
	return nil
}

// libraryFollowTagEdit updates a library topic before the Tag manager's
// rename or restyle job rewrites files, so later confirms use the new label
// and colour. A label another active topic holds is refused. When the
// library changed, undo takes the change back, history row included: it is
// for a job that then does not start, so the files and the library keep one
// name. The undo moves the revision on rather than back, because a reader may
// have seen the changed topic under the new revision, and an edit made
// against that revision must not match a later, different topic. The restored
// text is recorded again under that new revision, credited as the topic row
// is, so the history's current revision is always the topic's own: the
// history and redaction routes keep it from being redacted. undo is nil when
// nothing changed.
func (t *topicsService) libraryFollowTagEdit(ctx context.Context, tagID, caller string, label, color, icon *string) (undo func(context.Context) error, err error) {
	err = t.store.inTx(ctx, func(tx *sql.Tx) error {
		row, exists, err := topicByID(ctx, tx, tagID)
		if err != nil || !exists {
			return err
		}
		if caller == starterAuthor {
			return refuseTopic(http.StatusForbidden, "not-allowed")
		}
		after := row
		if label != nil {
			after.Label = strings.TrimSpace(*label)
		}
		if color != nil {
			after.Color = color
		}
		if icon != nil {
			after.Icon = icon
		}
		if after.Label == row.Label && sameStringPtr(after.Color, row.Color) && sameStringPtr(after.Icon, row.Icon) {
			return nil
		}
		if row.Status == topicStatusActive && after.Label != row.Label {
			if owner, taken, err := activeLabelOwner(ctx, tx, after.Label, tagID); err != nil {
				return err
			} else if taken {
				return refuseTopic(http.StatusConflict, "label-exists").with("tagId", owner)
			}
		}
		now := t.store.unix()
		// A rename here is a library write like one from the topic editor,
		// with the same hourly limit.
		if changes, err := topicChangesThisHour(ctx, tx, caller, now); err != nil {
			return err
		} else if changes >= maxTopicChangesPerHour {
			return refuseTopic(http.StatusTooManyRequests, "rate-limited")
		}
		var updatedBy string
		if err := tx.QueryRowContext(ctx, `SELECT updated_by FROM topic_library WHERE tag_id=?`, tagID).Scan(&updatedBy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topic_library SET label=?,label_folded=?,color=?,icon=?,revision=revision+1,updated_by=?,updated_at=? WHERE tag_id=?`,
			after.Label, foldTagLabel(after.Label), after.Color, after.Icon, caller, now, tagID); err != nil {
			return err
		}
		if err := appendTopicEvent(ctx, tx, tagID, row.Revision+1, caller, now, topicChange{Kind: "edit", Label: after.Label, Definition: after.Definition, Color: after.Color, Icon: after.Icon, Status: row.Status}); err != nil {
			return err
		}
		undo = func(ctx context.Context) error {
			return t.store.inTx(ctx, func(tx *sql.Tx) error {
				// Only while this edit is the topic's latest: a later one
				// was made on top of it and stands.
				res, err := tx.ExecContext(ctx, `UPDATE topic_library SET label=?,label_folded=?,color=?,icon=?,revision=?,updated_by=?,updated_at=? WHERE tag_id=? AND revision=?`,
					row.Label, foldTagLabel(row.Label), row.Color, row.Icon, row.Revision+2, updatedBy, row.UpdatedAt, tagID, row.Revision+1)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return nil
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM topic_library_event WHERE tag_id=? AND revision=?`, tagID, row.Revision+1); err != nil {
					return err
				}
				return appendTopicEvent(ctx, tx, tagID, row.Revision+2, updatedBy, row.UpdatedAt, topicChange{Kind: "edit", Label: row.Label, Definition: row.Definition, Color: row.Color, Icon: row.Icon, Status: row.Status})
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return undo, nil
}

// libraryMergeRefusal refuses, before the Tag manager starts a merge of from,
// a merge the library would have to follow under starterAuthor's name: from
// is an active topic and the caller's id is starterAuthor (see routeTopics).
func (t *topicsService) libraryMergeRefusal(ctx context.Context, from, caller string) error {
	if caller != starterAuthor {
		return nil
	}
	source, exists, err := topicByID(ctx, t.store.db, from)
	if err != nil || !exists || source.Status != topicStatusActive {
		return err
	}
	return refuseTopic(http.StatusForbidden, "not-allowed")
}

// libraryFollowMerge applies a Tag manager merge of from into into, when from
// is an active topic: from is retired into into, its pending suggestions
// withdrawn, its definition given to into when into has none, and its
// rejections copied to into where into has no verdict (a merge says the two
// mean the same). into is rescored. The merge rewrote only the caller's
// recordings (visible), so rejections are copied on those alone, as the
// caller's: on a meeting the caller cannot read, nothing is decided for the
// people who can. A retired topic's leftover tag merges as any plain tag
// does, and the library is not touched.
func (t *topicsService) libraryFollowMerge(ctx context.Context, from, into, intoLabel, caller string, visible []string) error {
	rescore := false
	err := t.store.inTx(ctx, func(tx *sql.Tx) error {
		source, exists, err := topicByID(ctx, tx, from)
		if err != nil || !exists || source.Status != topicStatusActive {
			return err
		}
		if caller == starterAuthor {
			return refuseTopic(http.StatusForbidden, "not-allowed")
		}
		now := t.store.unix()
		if _, err := tx.ExecContext(ctx, `UPDATE topic_library SET status='retired',merged_into=?,revision=revision+1,updated_by=?,updated_at=? WHERE tag_id=?`, into, caller, now, from); err != nil {
			return err
		}
		if err := appendTopicEvent(ctx, tx, from, source.Revision+1, caller, now, topicChange{Kind: "merge", Label: source.Label, Definition: source.Definition, Color: source.Color, Icon: source.Icon, Status: topicStatusRetired}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE tag_id=? AND state=?`, topicSuggestionWithdrawn, now, from, topicSuggestionPending); err != nil {
			return err
		}
		if err := markProposalRoomsDirtyTx(ctx, tx, now); err != nil {
			return err
		}
		target, targetExists, err := topicByID(ctx, tx, into)
		if err != nil {
			return err
		}
		if !targetExists {
			// The library is full: into stays undescribed.
			if active, err := activeTopicCount(ctx, tx); err != nil || active >= maxActiveTopics {
				return err
			}
			// A new topic rescores the archive, so it counts in the caller's
			// hour as a create does. Past the limit into stays undescribed.
			if edits, err := topicEditsThisHour(ctx, tx, caller, now); err != nil {
				return err
			} else if edits >= maxTopicEditsPerHour {
				return nil
			}
			label := strings.TrimSpace(intoLabel)
			var owner string
			if err := tx.QueryRowContext(ctx, `SELECT tag_id FROM topic_library WHERE label_folded=? AND tag_id<>? LIMIT 1`, foldTagLabel(label), from).Scan(&owner); err == nil {
				// Another topic holds the label, active or retired; into stays
				// undescribed, so a later restore of the retired one is not
				// refused for a second topic of its name. The source just
				// retired may share the label: it gives into its definition.
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			// A starter still on Cassini's wording stays one under its new
			// tag: the cue rules follow the origin.
			origin := "tag"
			if currentStarter(source.Origin, source.DefinitionSHA) != nil {
				origin = source.Origin
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO topic_library(tag_id,label,label_folded,definition,definition_sha,color,icon,status,origin,revision,created_by,created_at,updated_by,updated_at)
 VALUES(?,?,?,?,?,NULL,NULL,'active',?,1,?,?,?,?)`, into, label, foldTagLabel(label), source.Definition, source.DefinitionSHA, origin, caller, now, caller, now); err != nil {
				return err
			}
			if err := appendTopicEvent(ctx, tx, into, 1, caller, now, topicChange{Kind: "create", Label: label, Definition: source.Definition, Status: topicStatusActive}); err != nil {
				return err
			}
		} else if target.Status != topicStatusActive {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_verdict(opus_name,tag_id,verdict,source,actor_id,at,payload_sha256,definition_sha,scorer_key,rule,support_words,peak,min_margin)
 SELECT opus_name,?1,verdict,?6,?2,?3,payload_sha256,definition_sha,scorer_key,rule,support_words,peak,min_margin FROM topic_verdict
 WHERE tag_id=?4 AND verdict=?7 AND opus_name IN (SELECT value FROM json_each(?5)) ON CONFLICT(opus_name,tag_id) DO NOTHING`,
			into, caller, now, from, namesJSON(visible), topicVerdictSourceMerge, topicVerdictRejected); err != nil {
			return err
		}
		// A copied rejection decides into's suggestion on that meeting.
		if _, err := tx.ExecContext(ctx, `UPDATE topic_suggestion SET state=?,updated_at=? WHERE tag_id=? AND state=?
 AND EXISTS(SELECT 1 FROM topic_verdict v WHERE v.opus_name=topic_suggestion.opus_name AND v.tag_id=topic_suggestion.tag_id)`, topicSuggestionDecided, now, into, topicSuggestionPending); err != nil {
			return err
		}
		rescore = true
		return addRescoreTx(ctx, tx, into)
	})
	if err == nil && rescore {
		t.wakeUp()
	}
	return err
}
