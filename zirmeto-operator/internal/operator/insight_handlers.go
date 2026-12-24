package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"zirmeto-operator/internal/operator/appapi"
)

// The insight HTTP surface (D-700):
//
//	POST insights                 create a run          201 {run}
//	GET  insights                 list the caller's     200 {"insights":[{run}, …]}
//	GET  insights/<id>            one run + document    200 {run, "document": "…"}
//	POST insights/<id>/retry      retry a failed run    200 {run} · 409 if busy
//	POST insights/<id>/name       rename a run          200 {run}
//	POST insights/<id>/delete     delete a finished run 204 · 409 if busy
//
// Mounted on the ROOT mux beside /published/, not under the operator's
// BasePath, because they are their own top-level prefix in appinfo/info.xml.
// They are the app's first mutating USER routes, and that is precisely why they
// are not folded into `^published\/.+$`, which is declared GET,HEAD: a POST
// hidden inside a GET declaration is the change a reviewer would not see.
//
// # What each status code means, and what none of them may leak
//
//   - 400 — a request that could not be run as asked: no meetings, too many, a
//     malformed id, an unknown workflow, a question a workflow has no slot for.
//     Decided before anything reaches Nextcloud, so a bad request costs no
//     downloads and can never half-run.
//   - 404 — a meeting or a run the caller may not read, indistinguishable from
//     one that does not exist. This is the archive's standing rule (D-521): a
//     recording you may not read must never reveal that it exists, and the run
//     that names it inherits that.
//   - 409 — a retry against a run that is not failed, or a delete against one
//     that is queued or running. BeginAttempt is the lock,
//     so of two retries pressed at once one attempt starts and one is refused.
//   - 502 — a failed scan, or a request with no verified caller identity. The
//     second means the AppAPI middleware did not run: answering "you may read
//     nothing" would be a claim about a caller nobody identified, and 404 would
//     say the meetings do not exist. Both are lies an outage can tell for ever.
//     A scan that failed reaches here as an EMPTY readable set rather than as an
//     error — serveFilteredCatalog fails closed by design — so a request that
//     names meetings and finds NOTHING readable is answered as the outage it
//     almost certainly is, not as a denial. Somebody generating from a list they
//     have just browsed cannot legitimately have zero readable meetings, and
//     "one of these is not available to you" is a claim about a permission
//     change that a transient PROPFIND failure has no business making.
//
// A failure is never an empty 200. Every one of these routes would otherwise
// have a shape — an empty list, a run with no document — that reads as a fact
// about the archive rather than as a fault.

// insightCreateRequest is the create body. Everything in it is checked before
// the first call to Nextcloud.
type insightCreateRequest struct {
	MeetingIDs []string `json:"meetingIds"`
	// Workflow is optional: an absent one falls back to the configured insight
	// template and then to the shipped default. The set of ids lives in the
	// recorder, so the operator resolves this against what
	// `zirmeto-nc insight workflows --json` prints rather than a list of its own.
	Workflow string `json:"workflow"`
	// Question is the caller's own text, for a workflow that takes one. Refused
	// both ways: given to a workflow with no slot for it, it would be silently
	// dropped, and withheld from one that needs it, the prompt would go out with
	// its placeholder still in it.
	Question string `json:"question"`
	// Provider and Model are the endpoint the asker chose in Prepare. Both
	// optional: absent means "whatever this deployment is configured with",
	// which is what a caller with no picker sends and what every run made
	// before the picker existed reads as.
	//
	// A named provider must be one this deployment has registered — refused, not
	// ignored, because a run that quietly answered on a different endpoint than
	// the one somebody picked is the failure this field exists to prevent. The
	// model is free text: the registry of models belongs to the endpoint, and an
	// id from a newer catalogue must still be sendable.
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Name is what the asker calls this insight. Optional: empty means no name,
	// and the viewer titles the run by its question or workflow as before.
	Name string `json:"name"`
}

// insightRenameRequest is the rename body. An empty name clears it.
type insightRenameRequest struct {
	Name string `json:"name"`
}

// insightDetailResponse is one run with the document it produced. The document
// is read back out of the requester's own files as them, so a file they have
// since moved or deleted answers as gone rather than as bytes the operator
// happened to keep.
type insightDetailResponse struct {
	InsightRun
	Document string `json:"document"`
}

type insightListResponse struct {
	Insights []InsightRun `json:"insights"`
}

// register mounts the six operations on the root mux. Two patterns, because
// Go's ServeMux resolves "/insights" and "/insights/" separately and the
// manifest declares both the bare and the trailing-slash form of each route.
func (s *insightService) register(root *http.ServeMux) {
	root.HandleFunc(insightsURLPath, insightNoStore(s.serveCollection))
	root.HandleFunc(insightsURLPath+"/", insightNoStore(s.serveItem))
}

// insightNoStore stamps every insight answer uncacheable, the same way the
// archive's own per-caller reads do (writeCatalogJSON in webdav_acl.go,
// serveMeetingsContext in published_context.go). Either reason alone would be
// enough. These bodies are per-caller — one URL, a different answer for every
// account — so anything between the browser and here that keyed a cache on the
// path would hand one person another's runs. And a run is POLLED: a cached
// `GET insights/<id>` keeps answering `queued` for as long as the entry lives,
// which is a card that never finishes for a run that did.
func insightNoStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func (s *insightService) serveCollection(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.caller(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.list(w, r, caller)
	case http.MethodPost:
		s.create(w, r, caller)
	default:
		writeMethodNotAllowed(w, "GET, POST")
	}
}

// serveItem routes the four per-run paths. The trailing-slash form of the
// collection lands here too — AppAPI's `^insights\/?$` matches it — so it is
// forwarded rather than treated as a run whose id is empty.
func (s *insightService) serveItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, insightsURLPath), "/")
	if rest == "" {
		s.serveCollection(w, r)
		return
	}
	caller, ok := s.caller(w, r)
	if !ok {
		return
	}
	id, action, _ := strings.Cut(rest, "/")
	if !isInsightRunID(id) {
		// A malformed id names nothing, and saying so is not a disclosure: it is
		// a statement about the id, not about what exists.
		writeJSONError(w, http.StatusBadRequest, "that is not an insight id")
		return
	}
	switch action {
	case "":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		s.read(w, r, caller, id)
	case "retry":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.retry(w, r, caller, id)
	case "name":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.rename(w, r, caller, id)
	case "delete":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.delete(w, r, caller, id)
	default:
		http.NotFound(w, r)
	}
}

// caller resolves the verified identity, or refuses. These routes are USER-gated
// by the manifest, so an absent identity means the AppAPI middleware did not run
// — an outage, not an answer (D-701).
func (s *insightService) caller(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller := appapi.UserID(r.Context())
	if caller == "" {
		s.logf("insights: missing caller identity on %s %s — refusing to answer", r.Method, r.URL.Path)
		writeJSONError(w, http.StatusBadGateway, "no verified caller identity")
		return "", false
	}
	return caller, true
}

// --- POST insights -------------------------------------------------------------

func (s *insightService) create(w http.ResponseWriter, r *http.Request, caller string) {
	request, err := decodeInsightCreateRequest(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	workflow, err := s.resolveWorkflow(r, request)
	if err != nil {
		var unavailable *insightRegistryUnavailableError
		if errors.As(err, &unavailable) {
			s.logf("insights: %v", err)
			writeJSONError(w, http.StatusBadGateway, "the workflow registry could not be read")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// The first Nextcloud call, and the only access decision: the same per-caller
	// intersect the viewer's catalog goes through, so a second reader never means
	// a second access-control path.
	readable, catalog, ok := s.exapp.readableMeetingsForCaller(r.Context(), s.client, caller, s.logger)
	if !ok {
		writeJSONError(w, http.StatusBadGateway, "your meeting list could not be read from Nextcloud")
		return
	}
	if len(readable) == 0 {
		http.NotFound(w, r)
		return
	}
	for _, id := range request.MeetingIDs {
		if _, permitted := readable[id]; !permitted {
			// Denied and absent are the same answer on purpose. Logged, so an
			// operator can still tell them apart.
			s.logf("insights: caller=%s asked for meeting=%s, which is not in their readable set (served as 404)", caller, id)
			http.NotFound(w, r)
			return
		}
	}

	// Checked before anything is stored, so a request naming an endpoint this
	// deployment does not have costs nothing and cannot half-run.
	if err := s.checkRequestedEndpoint(request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	id, err := s.newID()
	if err != nil {
		s.logf("insights: %v", err)
		writeJSONError(w, http.StatusBadGateway, "the insight could not be started")
		return
	}
	run := InsightRun{
		ID:                id,
		CreatedBy:         caller,
		Status:            insightStatusQueued,
		WorkflowID:        workflow.ID,
		WorkflowVersion:   workflow.Version,
		WorkflowSHA256:    workflow.SHA256,
		MeetingIDs:        request.MeetingIDs,
		RoomIDs:           insightCatalogRooms(catalog, request.MeetingIDs),
		Question:          request.Question,
		Name:              request.Name,
		RequestedProvider: strings.TrimSpace(request.Provider),
		RequestedModel:    strings.TrimSpace(request.Model),
		AttemptNumber:     1,
		CreatedAt:         s.now(),
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		s.logf("insights: create run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "the insight could not be started")
		return
	}

	// 201 now, work later. A local model over five meetings takes minutes, and a
	// request that held the connection for that would be a proxy timeout every
	// time; the queued card is the honest answer and the only one that arrives.
	//
	// Read back rather than echoed, because the store owns the normalised row —
	// its stamps, its attempt number — and the card is going to be reconciled
	// against later reads of exactly that row.
	stored, err := s.store.GetRun(r.Context(), id)
	if err != nil {
		// The row was written; failing the response now would tell the caller
		// nothing happened while a run proceeds behind them. Answer with what was
		// asked for instead.
		s.logf("insights: read back run=%s after creating it: %v", id, err)
		stored = run
	}
	// The answer goes out BEFORE the run is started: the background attempt
	// claims the row the moment it begins, and a read racing with it would serve
	// `running` from a call whose whole contract is that it answers `queued`.
	writeJSON(w, http.StatusCreated, stored)
	s.launchFn(id, 0)
}

// decodeInsightCreateRequest validates the body completely, and refuses on the
// first thing that is wrong, before anything reaches Nextcloud.
func decodeInsightCreateRequest(w http.ResponseWriter, r *http.Request) (insightCreateRequest, error) {
	var request insightCreateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxInsightRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		// The decoder's own text names Go types and byte offsets; the card
		// prints a 400 as written.
		return request, errors.New("The request could not be read.")
	}

	ids := make([]string, 0, len(request.MeetingIDs))
	seen := make(map[string]bool, len(request.MeetingIDs))
	for _, raw := range request.MeetingIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return request, errors.New("a meeting id is empty")
		}
		if len(id) > maxContextIDLength {
			return request, fmt.Errorf("a meeting id is longer than %d characters", maxContextIDLength)
		}
		if !isPlainMeetingID(id) {
			// The id becomes a file name in the staging directory, so a path
			// separator or a dot segment is refused here rather than sanitised
			// somewhere further in.
			return request, errors.New("a meeting id contains characters a meeting id cannot contain")
		}
		if seen[id] {
			// The same meeting twice is context spent twice on one meeting while
			// reading as coverage of two; the CLI refuses it for the same reason.
			return request, fmt.Errorf("meeting %q was given more than once", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return request, errors.New("an insight needs at least one meeting")
	}
	if len(ids) > maxInsightMeetings {
		return request, fmt.Errorf("an insight covers at most %d meetings, got %d", maxInsightMeetings, len(ids))
	}
	request.MeetingIDs = ids

	request.Workflow = strings.TrimSpace(request.Workflow)
	if request.Workflow != "" && !llmTemplateIDPattern.MatchString(request.Workflow) {
		// The id ends up on a `zirmeto-nc insight run --workflow` command line, so
		// its shape is checked before the set it belongs to is even read.
		return request, errors.New("that is not a workflow id")
	}

	request.Question = strings.TrimSpace(request.Question)
	if utf8.RuneCountInString(request.Question) > maxInsightQuestionRunes {
		return request, fmt.Errorf("a question is at most %d characters", maxInsightQuestionRunes)
	}

	name, err := normaliseInsightName(request.Name)
	if err != nil {
		return request, err
	}
	request.Name = name
	return request, nil
}

// normaliseInsightName trims a name and refuses one that cannot be a title.
// Control characters are refused rather than stripped: a name is printed on a
// card and becomes a file name, and silently editing what somebody typed would
// leave them a title they did not write. So are the bidirectional controls,
// which reorder what a title shows, and a name with nothing visible in it —
// zero-width characters only — which rendered as a blank title that nothing
// could search for and delivered under the dated file name without a word.
// Other invisible format characters stay: the joiner inside an emoji sequence
// and the non-joiner inside a Persian word are part of what was typed.
func normaliseInsightName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if utf8.RuneCountInString(name) > maxInsightNameRunes {
		return "", fmt.Errorf("a name is at most %d characters", maxInsightNameRunes)
	}
	if strings.IndexFunc(name, isInsightNameControl) >= 0 {
		return "", errors.New("a name cannot contain control characters")
	}
	if name != "" && strings.IndexFunc(name, isVisibleRune) < 0 {
		return "", errors.New("a name needs at least one visible character")
	}
	return name, nil
}

// isInsightNameControl is what a name is refused for: a control character, or
// one of the bidirectional format characters (U+061C, U+200E, U+200F,
// U+202A–U+202E, U+2066–U+2069) that reorder the text around them.
func isInsightNameControl(r rune) bool {
	switch {
	case unicode.IsControl(r):
		return true
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// isVisibleRune is a rune a title can be seen by: neither whitespace nor one
// of the invisible characters the file name drops (isInvisibleRune).
func isVisibleRune(r rune) bool {
	return !unicode.IsSpace(r) && !isInvisibleRune(r)
}

// insightRegistryUnavailableError separates "this deployment does not ship that
// workflow" (the caller's problem, 400) from "this deployment cannot say what it
// ships" (ours, 502). Collapsing the two would send somebody looking for a
// missing feature during an outage.
type insightRegistryUnavailableError struct{ err error }

func (e *insightRegistryUnavailableError) Error() string {
	return fmt.Sprintf("the workflow registry could not be read: %v", e.err)
}

func (e *insightRegistryUnavailableError) Unwrap() error { return e.err }

// resolveWorkflow decides which prompt this run sends, SERVER-side.
//
// What the request named, refused when it cannot run; else the default
// defaultInsightWorkflow picks, the same one the USER listing advertises: the
// configured insight template when it can run, else the built-in summary. The
// registry lives in the recorder — the operator cannot import it and must not
// keep a second copy of the set — so the candidate is resolved against what
// `zirmeto-nc insight workflows --json` prints, which is the same list the
// settings panel shows.
//
// The run row has to carry a concrete id, version and content hash — a
// document that cannot say which prompt made it is a claim with no way to
// check it — so the default has to resolve to a real entry at create time.
func (s *insightService) resolveWorkflow(r *http.Request, request insightCreateRequest) (workflowView, error) {
	entries, err := s.rt.readWorkflowRegistry(r.Context())
	if err != nil {
		return workflowView{}, &insightRegistryUnavailableError{err: err}
	}

	var chosen workflowView
	if wanted := request.Workflow; wanted != "" {
		found := false
		problem := ""
		for _, entry := range entries {
			if entry.ID != wanted {
				continue
			}
			// A custom file can share a built-in's id and be listed broken
			// beside it; the runnable one is the one that answers to the id.
			if !entry.runnable() {
				problem = entry.Error
				continue
			}
			chosen, found = entry, true
			break
		}
		if !found && problem != "" {
			return workflowView{}, fmt.Errorf("the template %q cannot run: %s", wanted, problem)
		}
		if !found {
			ids := make([]string, 0, len(entries))
			for _, entry := range entries {
				if entry.runnable() {
					ids = append(ids, entry.ID)
				}
			}
			return workflowView{}, fmt.Errorf("no workflow called %q; this deployment ships %s", wanted, strings.Join(ids, ", "))
		}
	} else {
		configured := strings.TrimSpace(s.rt.currentLLMSettings().Insight.Template)
		var ok bool
		chosen, ok = defaultInsightWorkflow(entries, configured)
		if !ok {
			return workflowView{}, &insightRegistryUnavailableError{err: errors.New("this deployment ships no workflows")}
		}
		if configured != "" && chosen.ID != configured {
			s.rt.logger.Printf("insight: the configured insight template %q cannot run; this run uses %q", configured, chosen.ID)
		}
	}

	// A question is refused both ways rather than dropped or defaulted. The
	// instruction is the spliced prompt itself, so the placeholder's presence in
	// it is the same fact insight.Run checks — read off the bytes rather than off
	// a flag somebody has to remember to set.
	takesQuestion := strings.Contains(chosen.Instruction, insightQuestionPlaceholder)
	switch {
	case request.Question != "" && !takesQuestion:
		return workflowView{}, fmt.Errorf("the %q workflow asks its own question, so it takes none of yours", chosen.ID)
	case request.Question == "" && takesQuestion:
		return workflowView{}, fmt.Errorf("the %q workflow needs a question to ask", chosen.ID)
	}
	return chosen, nil
}

// checkRequestedEndpoint refuses an endpoint this deployment cannot reach.
//
// Named and unknown is a 400 rather than a silent fall back to the configured
// one: somebody picked an endpoint, and answering on a different one — then
// recording that different one on the run — would be the product doing
// something other than what it was asked, in the one place where which third
// party sees the transcripts is the question.
//
// A model is never checked against the endpoint's catalogue. That list is the
// endpoint's, it can change under us, and a model id it has not published yet
// is still one the endpoint may accept — so the bound is length, and the
// endpoint's own refusal is the answer.
func (s *insightService) checkRequestedEndpoint(request insightCreateRequest) error {
	provider := strings.TrimSpace(request.Provider)
	model := strings.TrimSpace(request.Model)
	if utf8.RuneCountInString(model) > maxLLMFieldRunes {
		return fmt.Errorf("that model name is longer than %d characters", maxLLMFieldRunes)
	}
	if provider == "" {
		if model != "" {
			// A model with no endpoint to send it to. Refused rather than
			// applied to whatever the deployment resolves, which would be a
			// model chosen for one endpoint arriving at another.
			return errors.New("a model was chosen with no provider to run it on")
		}
		return nil
	}
	for _, candidate := range s.rt.currentLLMSettings().Providers {
		if candidate.ID == provider {
			return nil
		}
	}
	return fmt.Errorf("no AI provider called %q is configured on this deployment", provider)
}

// --- GET insights ---------------------------------------------------------------

func (s *insightService) list(w http.ResponseWriter, r *http.Request, caller string) {
	runs, err := s.store.ListRuns(r.Context(), caller)
	if err != nil {
		s.logf("insights: list runs for caller=%s: %v", caller, err)
		writeJSONError(w, http.StatusBadGateway, "your insights could not be read")
		return
	}
	if runs == nil {
		// "This caller has no insights" and "the read failed" must not be the
		// same shape on the wire.
		runs = []InsightRun{}
	}
	writeJSON(w, http.StatusOK, insightListResponse{Insights: runs})
}

// --- GET insights/<id> ------------------------------------------------------------

func (s *insightService) read(w http.ResponseWriter, r *http.Request, caller, id string) {
	run, ok := s.ownRun(w, r, caller, id)
	if !ok {
		return
	}
	response := insightDetailResponse{InsightRun: run}
	if run.Status == insightStatusSucceeded && strings.TrimSpace(run.DocumentPath) != "" {
		document, err := s.fetchInsightDocument(r.Context(), caller, run.DocumentPath)
		if err != nil {
			// The run succeeded and the row says so; the file is the requester's
			// own and they may have moved it. That is a fact about the document,
			// not a failure of the run, so the run is still served — with an empty
			// document. The viewer's document sheet reads an empty document on a
			// succeeded run as "no longer at documentPath", which is the only
			// honest reading: a succeeded run always has a path.
			s.logf("insights: read document for run=%s caller=%s: %v", id, caller, err)
		}
		response.Document = document
	}
	writeJSON(w, http.StatusOK, response)
}

// --- POST insights/<id>/retry -------------------------------------------------------

// retry starts another attempt at a failed run.
//
// The attempt is claimed HERE, inside the request, because BeginAttempt is the
// lock: taking it in the background goroutine would make the 409 a guess about a
// race rather than the outcome of it. Nothing about the request is re-read — the
// workflow, the meetings, the question and the endpoint the asker CHOSE are
// fixed. The run path replays that choice (RequestedProvider) and falls back to
// the deployment's configured endpoint only where the request named nothing or
// named an endpoint since removed (see endpointFor), which is what keeps
// "configure an endpoint, then retry" a fix for "no provider configured".
func (s *insightService) retry(w http.ResponseWriter, r *http.Request, caller, id string) {
	existing, ok := s.ownRun(w, r, caller, id)
	if !ok {
		return
	}
	if existing.Status != insightStatusFailed {
		// Retry is defined only for a run that failed. BeginAttempt would happily
		// claim a queued one — that is how a create's own goroutine claims it —
		// so the refusal is here, and BeginAttempt below remains the lock that
		// settles two retries pressed at once.
		//
		// Two refusals, not one sentence for both: a succeeded run is not
		// running, and telling somebody it is would have them wait for an answer
		// they already have. Both are 409, because both mean "the state you are
		// retrying is not the state this run is in".
		message := "This insight is already running."
		if existing.Status == insightStatusSucceeded {
			message = "This insight already has an answer. Ask again to run it a second time."
		}
		writeJSONError(w, http.StatusConflict, message)
		return
	}
	if existing.Reason == insightReasonTemplateChanged {
		// A retry re-runs the stored request, template hash included, so it
		// would be refused for the same reason every time. Running today's
		// template instead would put it under the provenance of the old one.
		writeJSONError(w, http.StatusConflict, "The template changed before this insight ran. Generate it again to use the template as it is now.")
		return
	}
	run, err := s.store.BeginAttempt(r.Context(), id)
	switch {
	case err == nil:
	case errors.Is(err, errInsightRunBusy):
		writeJSONError(w, http.StatusConflict, "This insight is already running.")
		return
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return
	default:
		s.logf("insights: retry run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "the insight could not be retried")
		return
	}
	s.launchFn(id, run.AttemptNumber)
	writeJSON(w, http.StatusOK, run)
}

// --- POST insights/<id>/name --------------------------------------------------------

// rename sets the run's name. Allowed in any status: the name is a label, and
// no attempt reads it.
func (s *insightService) rename(w http.ResponseWriter, r *http.Request, caller, id string) {
	if _, ok := s.ownRun(w, r, caller, id); !ok {
		return
	}
	var request insightRenameRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxInsightRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "The request could not be read.")
		return
	}
	name, err := normaliseInsightName(request.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	run, err := s.store.RenameRun(r.Context(), id, name)
	switch {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return
	default:
		s.logf("insights: rename run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "the insight could not be renamed")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// --- POST insights/<id>/delete ------------------------------------------------------

// delete removes a finished run and the document it delivered (#499).
//
// POST to an action path rather than DELETE on the run, as meeting delete is
// (D-861): every mutating USER route in the manifest is a POST, and the run's own
// path is declared GET.
//
// The document goes first, as the caller, so Nextcloud puts it in their trash
// bin where they can restore it. Only then does the row go: a delete that fails
// at Nextcloud leaves the insight listed and retryable, and one that fails at
// the row is retried against a document that is already gone, which
// deleteInsightDocument treats as done.
//
// A queued or running run is refused. Its attempt is about to deliver a file, and
// deleting the row underneath it would leave that file in the caller's Files
// with nothing in Zirmeto pointing at it.
func (s *insightService) delete(w http.ResponseWriter, r *http.Request, caller, id string) {
	run, ok := s.ownRun(w, r, caller, id)
	if !ok {
		return
	}
	if run.Status != insightStatusSucceeded && run.Status != insightStatusFailed {
		writeJSONError(w, http.StatusConflict, "This insight is still running. Delete it once it has finished.")
		return
	}
	if err := s.deleteInsightDocument(r.Context(), run); err != nil {
		s.logf("insights: delete document of run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "the insight's document could not be deleted from your files")
		return
	}
	err := s.store.DeleteRun(r.Context(), id)
	switch {
	case err == nil:
	case errors.Is(err, errInsightRunBusy):
		writeJSONError(w, http.StatusConflict, "This insight is still running. Delete it once it has finished.")
		return
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return
	default:
		s.logf("insights: delete run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "the insight could not be deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteInsightDocument removes the run's delivered document from the caller's
// own files, as them.
//
// The path is the one the run wrote, but the caller owns that folder and may
// have moved the document away and put something else under its name. Where the
// run kept the file id (D-792), the file at the path is checked against it, and
// a different file is left alone: deleting an insight must never delete a file
// it did not write. A run delivered before the id was kept (before 0.2.0) has
// only its path to go on, which cannot tell its document from a file the caller
// later saved under the same name, so its file is left in place and only the
// insight goes; the caller can still delete the document from Files.
//
// The check and the DELETE are two requests by path. A file swapped in between
// them would be deleted; that window is the length of one round trip, and the
// DELETE goes to the caller's trash bin, so it is accepted rather than closed.
//
// A document that is no longer at its path counts as deleted. The insight is
// what the caller asked to remove, and a file they already moved is theirs.
func (s *insightService) deleteInsightDocument(ctx context.Context, run InsightRun) error {
	relPath := strings.TrimSpace(run.DocumentPath)
	if relPath == "" {
		return nil
	}
	// The operator only ever delivers into its own folder (see deliver). A path
	// outside it is not one this run wrote, whatever the row says.
	// Cleaned first, so a ".." cannot climb out of the folder after the prefix
	// has matched.
	if path.Clean(relPath) != relPath || !strings.HasPrefix(relPath, ncInsightsRoot+"/") {
		return fmt.Errorf("document path %q is outside %s", relPath, ncInsightsRoot)
	}
	wantID := strings.TrimSpace(run.DocumentFileID)
	if wantID == "" {
		s.logf("insights: run=%s predates document file ids; leaving %s in caller=%s's files", run.ID, relPath, run.CreatedBy)
		return nil
	}
	leaf, err := s.exapp.davPropfindLeafState(ctx, s.client, run.CreatedBy, relPath)
	if err != nil {
		return err
	}
	if !leaf.Exists {
		return nil
	}
	if leaf.FileID == 0 {
		// Nextcloud did not say which file this is, so it cannot be told
		// apart from somebody else's. Refusing keeps the insight listed and
		// the delete retryable, rather than dropping the row and leaving the
		// document behind with nothing pointing at it.
		return fmt.Errorf("PROPFIND %s returned no file id", relPath)
	}
	if strconv.FormatInt(leaf.FileID, 10) != wantID {
		s.logf("insights: run=%s document path %s now holds a different file (id %d, run wrote %s); leaving it in caller=%s's files", run.ID, relPath, leaf.FileID, wantID, run.CreatedBy)
		return nil
	}
	return s.exapp.davDeleteUserFile(ctx, s.client, run.CreatedBy, relPath)
}

// ownRun loads a run the caller may see.
//
// Absent and somebody else's are one answer. A run names the meetings it was
// built from, so an id that answered 403 for another account's run would say
// both that it exists and that it is not yours — which is more than the archive
// tells anyone about a recording.
func (s *insightService) ownRun(w http.ResponseWriter, r *http.Request, caller, id string) (InsightRun, bool) {
	run, err := s.store.GetRun(r.Context(), id)
	switch {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return InsightRun{}, false
	default:
		s.logf("insights: read run=%s for caller=%s: %v", id, caller, err)
		writeJSONError(w, http.StatusBadGateway, "that insight could not be read")
		return InsightRun{}, false
	}
	if run.CreatedBy != caller {
		s.logf("insights: caller=%s asked for run=%s, which belongs to somebody else (served as 404)", caller, id)
		http.NotFound(w, r)
		return InsightRun{}, false
	}
	return run, true
}
