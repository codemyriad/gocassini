package operator

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	ann "cassini-annotations"
)

// Changing a tag across the meetings the caller can read (D-746): its colour
// and icon, which are the installation's and apply at once, and the rename,
// merge and delete that rewrite each of those recordings carrying it. A rewrite
// is the caller's one background job, each file on commitAndRecord, the app's
// own write path. As everywhere under annotations/, a tag none of the caller's
// meetings carries is answered exactly as one that does not exist.

const (
	maxTagChangeBodyBytes = 4 << 10

	tagJobRename  = "rename"
	tagJobRestyle = "restyle"
	tagJobMerge   = "merge"
	tagJobDelete  = "delete"

	tagJobRunning     = "running"
	tagJobFinished    = "finished"
	tagJobInterrupted = "interrupted"
)

type tagJobFailure struct {
	Meeting string `json:"meeting"`
	Error   string `json:"error"`
}

// tagJob is persisted with its targets so interrupted work resumes on restart.
type tagJob struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	TagID         string          `json:"tagId"`
	Into          string          `json:"into,omitempty"`
	Actor         string          `json:"actor"`
	State         string          `json:"state"`
	Total         int             `json:"total"`
	Done          int             `json:"done"`
	Failed        []tagJobFailure `json:"failed"`
	StartedAtUTC  string          `json:"startedAtUtc"`
	FinishedAtUTC string          `json:"finishedAtUtc,omitempty"`
}

// tagJobs is each caller's current or last job, one running per caller.
// Different callers' jobs run side by side; the meeting lock serialises their
// writes to one recording.
//
// A job being saved is held in pending and becomes its caller's last job only
// once the save commits. Until then the last job stays where everything else
// finds it: the job endpoint, and retention scrubbing a retired meeting's
// title out of it. A save that fails therefore has nothing to put back.
type tagJobs struct {
	mu      sync.Mutex
	last    map[string]*tagJob
	pending map[string]*tagJob
}

func (j *tagJobs) snapshot(caller string) *tagJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	job := j.last[caller]
	if job == nil {
		return nil
	}
	copied := *job
	copied.Failed = append([]tagJobFailure{}, job.Failed...)
	return &copied
}

// running says whether the caller has a job running or one being saved.
func (j *tagJobs) running(caller string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	job := j.last[caller]
	return j.pending[caller] != nil || (job != nil && job.State == tagJobRunning)
}

// start makes job its actor's current one, unless theirs is still running.
func (j *tagJobs) start(job *tagJob) bool {
	if !j.reserve(job) {
		return false
	}
	j.install(job)
	return true
}

// reserve holds the actor's one job slot for job while it is saved, unless
// the actor already has a job running or being saved. The actor's last job
// stays in place; install or release ends the reservation.
func (j *tagJobs) reserve(job *tagJob) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if current := j.last[job.Actor]; j.pending[job.Actor] != nil || (current != nil && current.State == tagJobRunning) {
		return false
	}
	if j.pending == nil {
		j.pending = map[string]*tagJob{}
	}
	j.pending[job.Actor] = job
	return true
}

// install makes a reserved job, now saved, its actor's last job.
func (j *tagJobs) install(job *tagJob) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.pending[job.Actor] != job {
		return
	}
	delete(j.pending, job.Actor)
	if j.last == nil {
		j.last = map[string]*tagJob{}
	}
	j.last[job.Actor] = job
}

// release gives up a reserved job that was never saved or run: the actor's
// last job is still the one before it.
func (j *tagJobs) release(job *tagJob) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.pending[job.Actor] == job {
		delete(j.pending, job.Actor)
	}
}

func (j *tagJobs) progress(job *tagJob, failure *tagJobFailure) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job.Done++
	if failure != nil {
		job.Failed = append(job.Failed, *failure)
	}
}

func (j *tagJobs) finish(job *tagJob, state string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job.State, job.FinishedAtUTC = state, time.Now().UTC().Format(time.RFC3339)
}

// tagScope is what a change may touch: the caller's readable meetings.
type tagScope struct {
	store   *annotationStore
	caller  string
	entries []catalogHydration
	visible []string
}

// resolveTagScope checks the Nextcloud readership used by both tag management
// and the shared topic library. Each operation then checks its target in that scope.
func (s *annotationService) resolveTagScope(w http.ResponseWriter, r *http.Request, caller string) (tagScope, bool) {
	store := s.rt.annotationReads()
	if store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, tagIndexUnavailableMessage)
		return tagScope{}, false
	}
	entries, ok := s.exapp.resolveVisibleMeetings(r.Context(), w, s.client, caller, s.logger, "annotations")
	if !ok {
		return tagScope{}, false
	}
	visible := visibleOpusNames(entries)
	if len(visible) == 0 {
		http.NotFound(w, r)
		return tagScope{}, false
	}
	return tagScope{store: store, caller: caller, entries: entries, visible: visible}, true
}

// tagEdit is the body of POST annotations/tags/<id>.
type tagEdit struct {
	Label *string `json:"label"`
	Color *string `json:"color"`
	Icon  *string `json:"icon"`
}

// routeTags serves annotations/tags and everything under it.
func (s *annotationService) routeTags(w http.ResponseWriter, r *http.Request, caller, rest string) {
	tagID, action, _ := strings.Cut(rest, "/")
	switch {
	case rest == "":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		s.serveTags(w, r, caller)
	case rest == "job" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]*tagJob{"job": s.jobs.snapshot(caller)})
	case r.Method != http.MethodPost:
		writeMethodNotAllowed(w, http.MethodPost)
	case !annotateOpIDPattern.MatchString(tagID) || strings.Contains(action, "/"):
		http.NotFound(w, r)
	default:
		s.changeTag(w, r, caller, tagID, action)
	}
}

// changeTag answers POST annotations/tags/<id>, /merge and /delete. The body is
// judged before Nextcloud is asked anything.
func (s *annotationService) changeTag(w http.ResponseWriter, r *http.Request, caller, tagID, action string) {
	var edit tagEdit
	var merge struct {
		Into string `json:"into"`
	}
	var body any
	switch action {
	case "":
		body = &edit
	case "merge":
		body = &merge
	case "delete":
		body = &struct{}{}
	default:
		http.NotFound(w, r)
		return
	}
	if !readStrictJSONBody(w, r, maxTagChangeBodyBytes, body) {
		return
	}
	if action == "merge" && merge.Into == "" {
		writeJSONError(w, http.StatusBadRequest, "into is required")
		return
	}
	if refusal := checkTagEdit(edit); refusal != "" {
		writeJSONError(w, http.StatusBadRequest, refusal)
		return
	}
	scope, ok := s.resolveTagScope(w, r, caller)
	if !ok {
		return
	}
	tags, err := scope.store.Vocabulary(r.Context(), scope.visible)
	if err != nil {
		s.tagIndexFailed(w, caller, err)
		return
	}
	tag, found := findTag(tags, tagID)
	if !found {
		http.NotFound(w, r)
		return
	}
	var job *tagJob
	switch action {
	case "":
		s.editTag(w, r, scope, tag, edit)
		return
	case "merge":
		into, found := findTag(tags, merge.Into)
		if !found {
			http.NotFound(w, r)
			return
		}
		if into.TagID == tag.TagID {
			writeJSONError(w, http.StatusBadRequest, "a tag cannot be merged into itself")
			return
		}
		if s.rt.topics != nil {
			if err := s.rt.topics.libraryMergeRefusal(r.Context(), tag.TagID, scope.caller); err != nil {
				var refusal *topicError
				if errors.As(err, &refusal) {
					writeJSON(w, refusal.status, refusal.body)
				} else {
					s.tagIndexFailed(w, scope.caller, err)
				}
				return
			}
		}
		job = s.startTagJob(w, r, scope, tagJob{Kind: tagJobMerge, TagID: tag.TagID, Into: into.TagID},
			map[string]any{"op": "merge-tag", "tagId": tag.TagID, "into": map[string]string{"id": into.TagID, "label": into.Label}})
		if job != nil && s.rt.topics != nil {
			if err := s.rt.topics.libraryFollowMerge(r.Context(), tag.TagID, into.TagID, into.Label, scope.caller, scope.visible); err != nil {
				s.logf("topics: library merge of %s into %s: %v", tag.TagID, into.TagID, err)
			}
		}
	case "delete":
		job = s.startTagJob(w, r, scope, tagJob{Kind: tagJobDelete, TagID: tag.TagID},
			map[string]any{"op": "unmark-tag", "tagId": tag.TagID})
	}
	if job != nil {
		writeJSON(w, http.StatusAccepted, map[string]*tagJob{"job": job})
	}
}

// editTag rewrites a changed label, colour or icon across the caller's visible
// recordings. Appearance is deliberately per recording rather than a central
// value that can override an archived document.
func (s *annotationService) editTag(w http.ResponseWriter, r *http.Request, scope tagScope, tag tagVocabularyEntry, edit tagEdit) {
	rename := ""
	if edit.Label != nil {
		// Judged per recording, not by the vocabulary's one label, so running a
		// partly failed rename again still reaches the recordings it missed.
		stale, err := scope.store.tagLabelledOtherwise(r.Context(), tag.TagID, strings.TrimSpace(*edit.Label), scope.visible)
		if err != nil {
			s.tagIndexFailed(w, scope.caller, err)
			return
		}
		if stale {
			rename = strings.TrimSpace(*edit.Label)
		}
	}
	restyle := false
	if edit.Color != nil || edit.Icon != nil {
		var err error
		restyle, err = scope.store.tagStyledOtherwise(r.Context(), tag.TagID, edit.Color, edit.Icon, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, scope.caller, err)
			return
		}
	}
	if rename != "" {
		// Among the caller's meetings only: a wider check would say the label
		// is in use somewhere they cannot read (design doc §3).
		owner, taken, err := scope.store.labelOwner(r.Context(), rename, tag.TagID, scope.visible)
		if err != nil {
			s.tagIndexFailed(w, scope.caller, err)
			return
		}
		if taken {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "label-exists", "tagId": owner})
			return
		}
	}
	if (rename != "" || restyle) && s.jobs.running(scope.caller) {
		writeJSONError(w, http.StatusConflict, "busy")
		return
	}
	// A library topic follows in the transaction that saves the job, before
	// the job runs, so later confirms write the new label and colour. The
	// library and the job are saved together or not at all: a job that does
	// not start leaves the library exactly as it was.
	var followLibrary func(context.Context, *sql.Tx) error
	if (rename != "" || restyle) && s.rt.topics != nil {
		var label *string
		if rename != "" {
			label = &rename
		}
		var color, icon *string
		if restyle {
			color, icon = edit.Color, edit.Icon
		}
		followLibrary = func(ctx context.Context, tx *sql.Tx) error {
			return s.rt.topics.libraryFollowTagEdit(ctx, tx, tag.TagID, scope.caller, label, color, icon)
		}
	}
	var job *tagJob
	if rename != "" || restyle {
		ops := make([]any, 0, 2)
		kind := tagJobRestyle
		if rename != "" {
			kind = tagJobRename
			ops = append(ops, map[string]any{"op": "relabel", "tagId": tag.TagID, "label": rename})
			tag.Label = rename
		}
		if restyle {
			op := map[string]any{"op": "restyle", "tagId": tag.TagID}
			if edit.Color != nil {
				op["color"] = *edit.Color
				tag.Color = *edit.Color
			}
			if edit.Icon != nil {
				op["icon"] = *edit.Icon
				tag.Icon = *edit.Icon
			}
			ops = append(ops, op)
		}
		started, status, message, err := s.startTagJobWith(r.Context(), scope, tagJob{Kind: kind, TagID: tag.TagID}, map[string]any{"ops": ops}, followLibrary)
		if started == nil {
			var refusal *topicError
			switch {
			case errors.As(err, &refusal):
				writeJSON(w, refusal.status, refusal.body)
			case err != nil:
				s.tagIndexFailed(w, scope.caller, err)
			default:
				writeJSONError(w, status, message)
			}
			return
		}
		job = started
	}
	writeJSON(w, http.StatusOK, map[string]any{"tag": tag, "job": job})
}

// startTagJob starts op over each of the caller's recordings carrying the tag,
// or answers why not and returns nil.
func (s *annotationService) startTagJob(w http.ResponseWriter, r *http.Request, scope tagScope, job tagJob, op any) *tagJob {
	started, status, message := s.startTagJobFor(r.Context(), scope, job, op)
	if started == nil {
		writeJSONError(w, status, message)
	}
	return started
}

// startTagJobFor starts the job, or says why not with a status and message.
func (s *annotationService) startTagJobFor(ctx context.Context, scope tagScope, job tagJob, op any) (*tagJob, int, string) {
	started, status, message, _ := s.startTagJobWith(ctx, scope, job, op, nil)
	return started, status, message
}

// startTagJobWith is startTagJobFor that also runs follow, when not nil, in
// the transaction that saves the job. When follow fails nothing is saved, the
// job does not start, and its error is returned.
func (s *annotationService) startTagJobWith(ctx context.Context, scope tagScope, job tagJob, op any, follow func(context.Context, *sql.Tx) error) (*tagJob, int, string, error) {
	targets, err := scope.store.tagCarriers(ctx, job.TagID, scope.visible)
	if err != nil {
		s.logf("annotations: tag index failed for %s: %v", scope.caller, err)
		return nil, http.StatusBadGateway, tagIndexUnreadableMessage, nil
	}
	raw, err := json.Marshal(op)
	if err == nil {
		job.ID, err = newTagJobID()
	}
	if err != nil {
		s.logf("annotations: start a %s job: %v", job.Kind, err)
		return nil, http.StatusInternalServerError, "the job could not be started", nil
	}
	job.Actor, job.State, job.Total, job.Failed = scope.caller, tagJobRunning, len(targets), []tagJobFailure{}
	job.StartedAtUTC = time.Now().UTC().Format(time.RFC3339)
	if !s.jobs.reserve(&job) {
		return nil, http.StatusConflict, "busy", nil
	}
	titles := make(map[string]string, len(scope.entries))
	for _, entry := range scope.entries {
		titles[entry.opusName] = entry.title
	}
	var followErr error
	// The topics and the jobs share the annotations database, so one
	// transaction holds both writes. The job is always saved in a transaction,
	// so that the titles of meetings retired since they were captured are
	// dropped under the same write lock as the retention scrub takes.
	err = s.rt.annotationReads().inTx(s.rt.ctx, func(tx *sql.Tx) error {
		if follow != nil {
			if followErr = follow(s.rt.ctx, tx); followErr != nil {
				return followErr
			}
		}
		if err := s.dropRetiredTitles(s.rt.ctx, titles); err != nil {
			return err
		}
		return persistTagJobIn(s.rt.ctx, tx, &job, targets, raw, titles)
	})
	if err != nil {
		// Never saved and never run: the caller's last job is still the one
		// before it, not one that looks interrupted but has nothing to resume.
		s.jobs.release(&job)
		if followErr != nil {
			return nil, 0, "", followErr
		}
		s.logf("annotations: save a %s job: %v", job.Kind, err)
		return nil, 503, "could not save tag job", nil
	}
	s.jobs.install(&job)
	s.background(func() { s.runTagJob(&job, targets, raw, titles) })
	return s.jobs.snapshot(scope.caller), 0, "", nil
}

// runTagJob applies op to each recording in turn, as the job's actor. A
// failure is recorded and the job goes on.
func (s *annotationService) runTagJob(job *tagJob, targets []string, op json.RawMessage, titles map[string]string) {
	// The process's context, not the request's: the job outlives the POST.
	base := s.rt.ctx
	ops := []json.RawMessage{op} // Jobs written before D-793 held one op directly.
	var batch struct {
		Ops []json.RawMessage `json:"ops"`
	}
	if json.Unmarshal(op, &batch) == nil && batch.Ops != nil {
		ops = batch.Ops
	}
	request := annotateWriteRequest{Ops: ops, ActorKind: "person", OperationID: job.ID, Accepted: true}
	state := tagJobFinished
	for _, name := range targets[job.Done:] {
		if base.Err() != nil {
			state = tagJobInterrupted
			break
		}
		ctx, cancel := context.WithTimeout(base, annotateRequestTimeout)
		sum := sha256.Sum256([]byte(job.ID + "/" + name))
		request.RequestID = hex.EncodeToString(sum[:])
		goneReason := s.exapp.retiredMeetingReasonByID(ctx, meetingIDFromAnnotationsKey(name))
		rel, err := s.exapp.recipientRecordingPath(ctx, s.client, job.Actor, name, s.exapp.meetingMetadata)
		if err == nil {
			_, err = s.commitAndRecord(ctx, name, name, rel, nil, job.Actor, request)
		}
		cancel()
		if err != nil && base.Err() != nil {
			// Shutdown is not a completed target failure. Keep its cursor so
			// restart retries it; the receipt covers an ambiguous commit.
			state = tagJobInterrupted
			break
		}
		var failure *tagJobFailure
		if err != nil {
			s.logf("annotations: %s job %s: %s: %v", job.Kind, job.ID, name, err)
			failure = &tagJobFailure{Meeting: cmp.Or(titles[name], name), Error: tagJobError(err)}
			if goneReason != "" {
				failure.Meeting = name
				failure.Error = goneReason
			}
		}
		release, lockErr := annotationMutationLocks.acquire(base, s.rt.annotationReads().path)
		if lockErr != nil {
			return
		}
		if reason := s.exapp.retiredMeetingReasonByID(base, meetingIDFromAnnotationsKey(name)); failure != nil && reason != "" {
			failure.Meeting = name
			failure.Error = reason
		}
		s.jobs.progress(job, failure)
		err = s.updateTagJob(job)
		release()
		if err != nil {
			s.logf("annotations: persist tag progress: %v", err)
			return
		}
	}
	release, err := annotationMutationLocks.acquire(context.WithoutCancel(base), s.rt.annotationReads().path)
	if err != nil {
		return
	}
	defer release()
	s.jobs.finish(job, state)
	_ = s.updateTagJob(job)
}

// tagJobError is the public text the meetings POST would answer, never the
// logged cause.
func tagJobError(err error) string {
	var failure *annotateFailure
	switch {
	case errors.As(err, &failure) && failure.status == http.StatusNotFound:
		return "the recording is not in Files"
	case failure != nil && failure.public != "":
		return failure.public
	}
	return "the recording could not be rewritten"
}

func (s *annotationService) tagIndexFailed(w http.ResponseWriter, caller string, err error) {
	s.logf("annotations tags: caller=%s: %v", caller, err)
	writeJSONError(w, http.StatusBadGateway, tagIndexUnreadableMessage)
}

func findTag(tags []tagVocabularyEntry, tagID string) (tagVocabularyEntry, bool) {
	for _, tag := range tags {
		if tag.TagID == tagID {
			return tag, true
		}
	}
	return tagVocabularyEntry{}, false
}

// readStrictJSONBody decodes one JSON object of at most limit bytes
// strictly: a field a route does not know, or anything after the object, is
// refused. No body is an empty object.
func readStrictJSONBody(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeJSONError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return false
	case err != nil:
		writeJSONError(w, http.StatusBadRequest, "the request body could not be read")
		return false
	case len(bytes.TrimSpace(raw)) == 0:
		return true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "the body must be a JSON object with only the documented fields")
		return false
	}
	return true
}

// checkTagEdit refuses a colour, icon or label no tag may have. The label rule
// is the format's, checked once here rather than by the CLI once per file.
func checkTagEdit(edit tagEdit) string {
	switch {
	case edit.Color != nil && !ann.IsAnnotationTagColor(*edit.Color):
		return "color is not a palette colour"
	case edit.Icon != nil && !ann.IsAnnotationTagIcon(*edit.Icon):
		return "icon is not an icon id"
	case edit.Label == nil:
		return ""
	}
	label := strings.TrimSpace(*edit.Label)
	if n := utf8.RuneCountInString(label); n == 0 || n > maxTagParamRunes {
		return fmt.Sprintf("label must be 1-%d characters", maxTagParamRunes)
	}
	if strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return "label must not contain control characters"
	}
	return ""
}

// newTagJobID mints a job's id, which is also the operation id on every
// recording it rewrites.
func newTagJobID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("mint a job id: %w", err)
	}
	return "op_" + hex.EncodeToString(buf[:]), nil
}
