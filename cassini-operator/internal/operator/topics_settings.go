package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ADMIN settings and status for topic suggestions
// (docs/proposals/automatic-tagging, "ADMIN routes"). Status is content-free:
// work counts and reasons, never suggestion or verdict counts.

const maxTopicThreads = 16

// topicsLockedMessage refuses a change while the preview is locked.
const topicsLockedMessage = "Topic suggestions are locked on this server. Run cassini-operator topics-preview on inside the Cassini container first."

// topicsStatus is GET operator/settings/topics.
type topicsStatus struct {
	Enabled bool `json:"enabled"`
	Threads int  `json:"threads"`
	// Available is false where topic suggestions cannot run at all.
	Available bool `json:"available"`
	// Ready: the embedding model is installed and passed its check.
	Ready bool `json:"ready"`
	// Reason is why the worker is not running now, "" when it is.
	Reason        string `json:"reason,omitempty"`
	ModelRevision string `json:"modelRevision,omitempty"`
	ScorerVersion int    `json:"scorerVersion"`
	EnabledAt     string `json:"enabledAt,omitempty"`
	// BackfillSince is "all", a date, or "" when no past meeting was queued.
	BackfillSince string `json:"backfillSince,omitempty"`
	// Counts are topic_meeting rows by state; Unavailable by reason.
	Counts               map[string]int    `json:"counts"`
	Unavailable          map[string]int    `json:"unavailable"`
	OldestWaitingSeconds int64             `json:"oldestWaitingSeconds"`
	Blocked              []topicBlockedRow `json:"blocked"`
	VectorsBytes         int64             `json:"vectorsBytes"`
	Worker               topicsWorkerStats `json:"worker"`
	// Audit is the library's recent edits with who made them: admins only.
	Audit                   []topicAuditRow `json:"audit"`
	EstimateSecondsPerCheck int             `json:"estimateSecondsPerMeeting"`
}

type topicAuditRow struct {
	TagID    string `json:"tagId"`
	Revision int    `json:"revision"`
	Kind     string `json:"kind"`
	Actor    string `json:"actor"`
	At       string `json:"at"`
	Redacted bool   `json:"redacted"`
}

type topicBlockedRow struct {
	Meeting string `json:"meeting"`
	Reason  string `json:"reason"`
	Error   string `json:"error,omitempty"`
}

func (rt *Runtime) topicsSettingsHandler(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/settings/topics"), "/")
	// Locked, Settings must find no card to show: reads are 404 and changes
	// are refused.
	if !rt.topicsUnlocked(r.Context()) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
		} else {
			writeJSONError(w, http.StatusConflict, topicsLockedMessage)
		}
		return
	}
	switch {
	case path == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, rt.topicsStatus(r.Context()))
	case path == "" && r.Method == http.MethodPut:
		rt.putTopicSettings(w, r)
	case path == "":
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPut)
	case path == "backfill" && r.Method == http.MethodPost:
		rt.postTopicBackfill(w, r)
	case path == "retry" && r.Method == http.MethodPost:
		rt.postTopicRetry(w, r)
	case path == "backfill" || path == "retry":
		writeMethodNotAllowed(w, http.MethodPost)
	default:
		http.NotFound(w, r)
	}
}

func (rt *Runtime) topicsStatus(ctx context.Context) topicsStatus {
	settings := rt.currentSettings().TopicSuggestions
	st := topicsStatus{Enabled: settings.Enabled, Threads: settings.Threads, ScorerVersion: topicsScorerVersion,
		Counts: map[string]int{}, Unavailable: map[string]int{}, Blocked: []topicBlockedRow{}, Audit: []topicAuditRow{}, EstimateSecondsPerCheck: topicSecondsPerMeeting}
	s := rt.topics
	if s == nil {
		st.Reason = "unavailable"
		return st
	}
	st.Available = true
	modelReason := s.modelPaused(ctx)
	st.Ready = modelReason == ""
	if settings.Enabled {
		// A worker-wide hold stops the worker as surely as the model does.
		st.Reason = modelReason
		if st.Reason == "" {
			st.Reason = s.held()
		}
	}
	if v, err := s.currentVersions(ctx); err == nil {
		st.ModelRevision = v.ModelRevision
	}
	st.EnabledAt, _ = s.store.meta(ctx, topicMetaEnabledAt)
	st.BackfillSince, _ = s.store.meta(ctx, topicMetaBackfillSince)
	// Status answers with what it could read; what it could not goes to the
	// log.
	counts, err := s.store.stateCounts(ctx)
	if err != nil {
		s.logf("status: count meetings: %v", err)
	}
	for _, c := range counts {
		st.Counts[c.state] += c.n
		if c.state == topicStateUnavailable {
			st.Unavailable[c.reason] += c.n
		}
	}
	var oldest *int64
	if err := s.store.db.QueryRowContext(ctx, `SELECT MIN(queued_at) FROM topic_meeting WHERE state IN (?,?)`, topicStateQueued, topicStateRunning).Scan(&oldest); err != nil {
		s.logf("status: oldest waiting meeting: %v", err)
	} else if oldest != nil {
		st.OldestWaitingSeconds = max(s.store.now().Unix()-*oldest, 0)
	}
	blocked, err := queryTopicRows(ctx, s.store.db, func(scan func(...any) error) (topicBlockedRow, error) {
		var b topicBlockedRow
		err := scan(&b.Meeting, &b.Reason, &b.Error)
		return b, err
	}, `SELECT opus_name,reason,last_error FROM topic_meeting WHERE state=? ORDER BY finished_at DESC LIMIT 100`, topicStateBlocked)
	if err != nil {
		s.logf("status: blocked meetings: %v", err)
	}
	st.Blocked = append(st.Blocked, blocked...)
	audit, err := queryTopicRows(ctx, s.store.db, func(scan func(...any) error) (topicAuditRow, error) {
		var a topicAuditRow
		var at int64
		err := scan(&a.TagID, &a.Revision, &a.Kind, &a.Actor, &at, &a.Redacted)
		a.At = time.Unix(at, 0).UTC().Format(time.RFC3339)
		return a, err
	}, `SELECT tag_id,revision,COALESCE(json_extract(change_json,'$.kind'),''),actor,at,redacted_at IS NOT NULL FROM topic_library_event ORDER BY id DESC LIMIT 50`)
	if err != nil {
		s.logf("status: library audit: %v", err)
	}
	st.Audit = append(st.Audit, audit...)
	st.VectorsBytes = s.vectors.size()
	st.Worker = s.workerStatus()
	return st
}

func readTopicJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
		return false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, into); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid request JSON: %v", err))
		return false
	}
	return true
}

func (rt *Runtime) putTopicSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
		Threads *int  `json:"threads"`
	}
	if !readTopicJSON(w, r, &in) {
		return
	}
	s := rt.topics
	if s == nil {
		writeJSONError(w, http.StatusConflict, rt.topicsUnavailableMessage())
		return
	}
	if !rt.saveTopicSettings(w, r, s, in.Enabled, in.Threads) {
		return
	}
	s.tryNow()
	writeJSON(w, http.StatusOK, rt.topicsStatus(r.Context()))
}

// saveTopicSettings applies and saves a topic settings change; false when it
// wrote an error answer.
func (rt *Runtime) saveTopicSettings(w http.ResponseWriter, r *http.Request, s *topicsService, enabled *bool, threads *int) bool {
	// Serialise with every other settings writer. The answer is built after
	// the lock is released: it runs the CLI, and every settings writer waits
	// on this lock.
	rt.settingsWriteMu.Lock()
	defer rt.settingsWriteMu.Unlock()
	current := rt.currentSettings()
	updated := current
	if threads != nil {
		if *threads < 0 || *threads > maxTopicThreads {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("threads must be 0 (default) to %d", maxTopicThreads))
			return false
		}
		updated.TopicSuggestions.Threads = *threads
	}
	if enabled != nil {
		updated.TopicSuggestions.Enabled = *enabled
	}
	turningOn := updated.TopicSuggestions.Enabled && !current.TopicSuggestions.Enabled
	if turningOn {
		rt.invalidateModelInventory()
		if reason := s.pausedWithSettings(r.Context(), updated.TopicSuggestions); reason != "" {
			writeJSONError(w, http.StatusConflict, "Install the topic suggestions model and let its check pass before switching suggestions on.")
			return false
		}
	}
	if updated.TopicSuggestions.Enabled {
		if err := s.store.installStarters(r.Context()); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not prepare the starter topics")
			return false
		}
	}
	if err := Save(rt.settingsPath, updated); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("save settings: %v", err))
		return false
	}
	rt.setSettings(updated)
	if turningOn {
		if at, _ := s.store.meta(r.Context(), topicMetaEnabledAt); at == "" {
			if err := s.store.setMeta(r.Context(), topicMetaEnabledAt, nowUTCString()); err != nil {
				rt.logger.Printf("topics: record enabled_at: %v", err)
			}
		}
		// The worker reconciles at once, on its own goroutine, which
		// shutdown waits for.
		s.reconcileSoon()
	}
	return true
}

// topicsUnavailableMessage says why topic suggestions cannot run here at all.
func (rt *Runtime) topicsUnavailableMessage() string {
	if rt.topicsOpenErr != nil {
		return "Topic suggestions cannot run: the topic vectors file could not be opened. The operator log has the reason."
	}
	return "Topic suggestions need Cassini running as a Nextcloud app with its annotations store."
}

// pausedWithSettings is paused for settings not saved yet.
func (s *topicsService) pausedWithSettings(ctx context.Context, settings topicSettings) string {
	if !settings.Enabled {
		return "disabled"
	}
	return s.modelPaused(ctx)
}

func (rt *Runtime) postTopicBackfill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Since string `json:"since"`
		Limit int    `json:"limit"`
	}
	if !readTopicJSON(w, r, &in) {
		return
	}
	if in.Limit < 0 {
		writeJSONError(w, http.StatusBadRequest, "limit must be zero or positive")
		return
	}
	since, err := parseTopicSince(in.Since)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s := rt.topics
	if s == nil || !rt.topicSuggestionsOn(r.Context()) {
		writeJSONError(w, http.StatusConflict, "Switch topic suggestions on first.")
		return
	}
	if s.targets == nil {
		writeJSONError(w, http.StatusConflict, "Past meetings can only be checked when Cassini runs as a Nextcloud app.")
		return
	}
	targets, err := s.targets(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("read the recordings archive: %v", err))
		return
	}
	result, err := queueTopicBackfill(r.Context(), s.store, rt.store, targets, since, in.Limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.wakeUp()
	writeJSON(w, http.StatusOK, result)
}

func (rt *Runtime) postTopicRetry(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Meetings []string `json:"meetings"`
	}
	if !readTopicJSON(w, r, &in) {
		return
	}
	s := rt.topics
	if s == nil {
		writeJSONError(w, http.StatusConflict, "Topic suggestions are not available here.")
		return
	}
	n, err := s.store.retryBlocked(r.Context(), in.Meetings)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.tryNow()
	writeJSON(w, http.StatusOK, map[string]int64{"retried": n})
}

// topicsStatusBlock is the short topics block of operator/status: the same
// content-free counts, without asking the CLI anything. Locked, there is none.
func (rt *Runtime) topicsStatusBlock(ctx context.Context, enabled bool) *statusTopics {
	s := rt.topics
	if s == nil || !rt.topicsUnlocked(ctx) {
		return nil
	}
	block := &statusTopics{Enabled: enabled, Counts: map[string]int{}}
	s.statsMu.Lock()
	block.Paused = s.stats.Paused
	s.statsMu.Unlock()
	counts, err := s.store.stateCounts(ctx)
	if err != nil {
		s.logf("status: count meetings: %v", err)
	}
	for _, c := range counts {
		block.Counts[c.state] += c.n
	}
	return block
}

// topicStateCount is how many topic_meeting rows have a state and reason.
type topicStateCount struct {
	state, reason string
	n             int
}

// stateCounts counts the topic_meeting rows by state and reason.
func (s *topicsStore) stateCounts(ctx context.Context) ([]topicStateCount, error) {
	return queryTopicRows(ctx, s.db, func(scan func(...any) error) (topicStateCount, error) {
		var c topicStateCount
		err := scan(&c.state, &c.reason, &c.n)
		return c, err
	}, `SELECT state,reason,COUNT(*) FROM topic_meeting GROUP BY state,reason`)
}
