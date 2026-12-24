package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"zirmeto-operator/internal/operator/appapi"
)

// The HTTP surface has one job the run path does not: to be honest about what
// went wrong without saying anything about what the caller may not see. So the
// tests below are mostly about status codes — which of 400, 404, 409 and 502
// each refusal is, and that none of them can be told apart from the answer a
// caller with no access would get.

// fakeInsightStore is the run store as the handlers use it. A fake rather than
// SQLite because none of these cases is about persistence: they are about which
// answer a request gets, and a store that can be told to be busy or absent
// exercises them directly.
type fakeInsightStore struct {
	mu      sync.Mutex
	runs    map[string]InsightRun
	order   []string
	created []InsightRun
	// begun counts BeginAttempt calls: a create claims its own attempt in the
	// background and a retry claims it inside the request, and only a count can
	// tell which door a run came through.
	begun int
	// listErr, getErr and beginErr force the failure paths.
	listErr  error
	getErr   error
	beginErr error
	// finishFailures is how many FinishAttempt calls fail before one succeeds;
	// finished counts every call, so the retry can be asserted.
	finishFailures int
	finished       int
}

func (f *fakeInsightStore) status(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[id].Status
}

func (f *fakeInsightStore) claims() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.begun
}

func newFakeInsightStore(runs ...InsightRun) *fakeInsightStore {
	store := &fakeInsightStore{runs: map[string]InsightRun{}}
	for _, run := range runs {
		store.runs[run.ID] = run
		store.order = append(store.order, run.ID)
	}
	return store
}

func (f *fakeInsightStore) CreateRun(_ context.Context, run InsightRun) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Mirrors the real store: a created run is queued at attempt 1 whatever the
	// caller set, because no attempt has happened yet.
	run.Status = insightStatusQueued
	run.AttemptNumber = 1
	f.created = append(f.created, run)
	f.runs[run.ID] = run
	f.order = append([]string{run.ID}, f.order...)
	return nil
}

func (f *fakeInsightStore) GetRun(_ context.Context, id string) (InsightRun, error) {
	if f.getErr != nil {
		return InsightRun{}, f.getErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok {
		return InsightRun{}, sql.ErrNoRows
	}
	return run, nil
}

func (f *fakeInsightStore) ListRuns(_ context.Context, createdBy string) ([]InsightRun, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	runs := []InsightRun{}
	for _, id := range f.order {
		if run := f.runs[id]; run.CreatedBy == createdBy {
			runs = append(runs, run)
		}
	}
	return runs, nil
}

func (f *fakeInsightStore) RenameRun(_ context.Context, id, name string) (InsightRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok {
		return InsightRun{}, sql.ErrNoRows
	}
	run.Name = name
	f.runs[id] = run
	return run, nil
}

func (f *fakeInsightStore) DeleteRun(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok {
		return sql.ErrNoRows
	}
	if run.Status != insightStatusSucceeded && run.Status != insightStatusFailed {
		return errInsightRunBusy
	}
	delete(f.runs, id)
	return nil
}

func (f *fakeInsightStore) BeginAttempt(_ context.Context, id string) (InsightRun, error) {
	if f.beginErr != nil {
		return InsightRun{}, f.beginErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Counted, because "which door claimed this attempt" is the whole of the
	// create/retry difference and a status alone cannot tell them apart.
	f.begun++
	run, ok := f.runs[id]
	if !ok {
		return InsightRun{}, sql.ErrNoRows
	}
	if run.Status != insightStatusQueued && run.Status != insightStatusFailed {
		return InsightRun{}, errInsightRunBusy
	}
	if run.Status == insightStatusFailed {
		run.AttemptNumber++
	}
	run.Status = insightStatusRunning
	run.Provider, run.Model, run.DocumentPath, run.Error, run.Reason = "", "", "", "", ""
	f.runs[id] = run
	return run, nil
}

func (f *fakeInsightStore) ResumeAttempt(_ context.Context, id string, attempt int) (InsightRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok {
		return InsightRun{}, sql.ErrNoRows
	}
	if run.Status != insightStatusRunning || run.AttemptNumber != attempt {
		return InsightRun{}, errInsightRunNotRunning
	}
	return run, nil
}

func (f *fakeInsightStore) FinishAttempt(_ context.Context, id string, outcome InsightOutcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished++
	if f.finishFailures > 0 {
		f.finishFailures--
		return errors.New("database is locked")
	}
	run, ok := f.runs[id]
	if !ok {
		return sql.ErrNoRows
	}
	run.Status = outcome.Status
	run.Provider, run.Model, run.DocumentPath, run.Error = outcome.Provider, outcome.Model, outcome.DocumentPath, outcome.Error
	run.Reason = insightReasonOf(run.Status, run.Error)
	f.runs[id] = run
	return nil
}

// insightRegistryZirmeto answers `zirmeto-nc insight workflows --json` with two
// workflows: one that asks its own question and one that needs the caller's, so
// both halves of the question rule can be exercised.
const insightRegistryJSON = `[` +
	`{"id":"summarise","version":"v0","sha256":"aaaa","name":"Meeting summary",` +
	`"description":"One document per meeting.","origin":"Built in","instruction":"Summarise these meetings."},` +
	`{"id":"ask","version":"v0","sha256":"bbbb","name":"Ask your own",` +
	`"description":"An answer to your question.","origin":"Built in","instruction":"Answer this: {{QUESTION}}"},` +
	`{"id":"roto","version":"","sha256":"","name":"roto","description":"","origin":"Custom","instruction":"",` +
	`"error":"the front matter needs a version"}` +
	`]`

func insightRegistryZirmeto(t *testing.T) string {
	t.Helper()
	return writeFakeZirmeto(t, `if [ "$1 $2" = "insight workflows" ]; then
  printf '%s' '`+insightRegistryJSON+`'
  exit 0
fi
exit 9
`)
}

type insightHandlerHarness struct {
	service *insightService
	store   *fakeInsightStore
	dav     *insightDAV
	// launched records the runs the handlers started, so the background half is
	// asserted without running it.
	launched []string
}

func newInsightHandlerHarness(t *testing.T, runs ...InsightRun) *insightHandlerHarness {
	t.Helper()
	dav := newInsightDAV(t, insightTestCatalog, "MEETING1.opus", "MEETING2.opus")
	store := newFakeInsightStore(runs...)
	service, _ := insightTestService(t, dav.server.URL, insightRegistryZirmeto(t), store)
	harness := &insightHandlerHarness{service: service, store: store, dav: dav}
	service.launchFn = func(id string, _ int) { harness.launched = append(harness.launched, id) }
	return harness
}

func (h *insightHandlerHarness) do(t *testing.T, method, target, caller, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if caller != "" {
		req = req.WithContext(appapi.WithUserID(req.Context(), caller))
	}
	mux := http.NewServeMux()
	h.service.register(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

// Every refusal that is the caller's to fix is a 400, decided before anything
// reaches Nextcloud, and each one says what was wrong.
func TestCreateInsightRefusesABadRequestBeforeTouchingNextcloud(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"no meetings", `{"meetingIds":[]}`, "at least one meeting"},
		{"too many meetings", `{"meetingIds":` + manyMeetingIDs(maxInsightMeetings+1) + `}`, "at most"},
		{"a path in an id", `{"meetingIds":["../secret"]}`, "characters a meeting id cannot contain"},
		{"the same meeting twice", `{"meetingIds":["MEETING1","MEETING1"]}`, "more than once"},
		{"an unknown workflow", `{"meetingIds":["MEETING1"],"workflow":"decisions"}`, "no workflow called"},
		{"an unknown workflow says what there is", `{"meetingIds":["MEETING1"],"workflow":"decisions"}`, "this deployment ships summarise, ask"},
		{"a custom template that cannot run", `{"meetingIds":["MEETING1"],"workflow":"roto"}`, "cannot run: the front matter needs a version"},
		{"a workflow id of the wrong shape", `{"meetingIds":["MEETING1"],"workflow":"a b/c"}`, "not a workflow id"},
		{"a question no workflow slot holds", `{"meetingIds":["MEETING1"],"question":"why?"}`, "takes none of yours"},
		{"a workflow with no question", `{"meetingIds":["MEETING1"],"workflow":"ask"}`, "needs a question"},
		{"a field nobody declared", `{"meetingIds":["MEETING1"],"timestamps":true}`, "could not be read"},
		{"a name over the limit", `{"meetingIds":["MEETING1"],"name":"` + strings.Repeat("é", maxInsightNameRunes+1) + `"}`, "a name is at most"},
		{"a name with a control character", `{"meetingIds":["MEETING1"],"name":"line\nbreak"}`, "control characters"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newInsightHandlerHarness(t)
			w := harness.do(t, http.MethodPost, "/insights", "alice", testCase.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400 (%s)", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), testCase.want) {
				t.Errorf("body = %s, want it to mention %q", w.Body.String(), testCase.want)
			}
			if len(harness.store.created) != 0 {
				t.Error("a refused request still created a run")
			}
			if harness.dav.requestCount() != 0 {
				t.Errorf("a refused request made %d Nextcloud calls; a bad request must cost none", harness.dav.requestCount())
			}
		})
	}
}

func manyMeetingIDs(n int) string {
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		ids = append(ids, "MEETING"+strconv.Itoa(i))
	}
	encoded, _ := json.Marshal(ids)
	return string(encoded)
}

// A meeting outside the caller's readable set answers exactly as one that does
// not exist. A recording you may not read must never reveal that it exists, and
// a run that named it would.
func TestCreateInsightAnswers404ForAMeetingTheCallerMayNotRead(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1","SECRET"]}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404 (%s)", w.Code, w.Body.String())
	}
	if len(harness.store.created) != 0 {
		t.Error("a run was created for a meeting the caller may not read")
	}
}

func TestCreateInsightAnswers404WhenCallerHasNoShares(t *testing.T) {
	dav := newInsightDAV(t, insightTestCatalog)
	store := newFakeInsightStore()
	service, _ := insightTestService(t, dav.server.URL, insightRegistryZirmeto(t), store)
	harness := &insightHandlerHarness{service: service, store: store, dav: dav}
	service.launchFn = func(id string, _ int) { harness.launched = append(harness.launched, id) }

	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1"]}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404 for a healthy empty share list (%s)", w.Code, w.Body.String())
	}
	if len(harness.store.created) != 0 {
		t.Error("a run was created for a meeting the caller cannot read")
	}
	if len(harness.launched) != 0 {
		t.Error("an attempt was started for a meeting the caller cannot read")
	}
}

func TestCreateInsightAnswers502WhenShareLookupFails(t *testing.T) {
	srv := newFailingSharesServer(t)
	store := newFakeInsightStore()
	service, _ := insightTestService(t, srv.URL, insightRegistryZirmeto(t), store)
	harness := &insightHandlerHarness{service: service, store: store}
	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1"]}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("code = %d, want 502 for a failed share lookup (%s)", w.Code, w.Body.String())
	}
	if len(store.created) != 0 {
		t.Error("a run was created during a share lookup failure")
	}
}

// No verified identity means the AppAPI middleware did not run. Neither "you may
// read nothing" nor "it does not exist" is true, and both are lies an outage can
// tell for ever.
func TestInsightRoutesRefuseARequestWithNoCallerIdentity(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	for _, target := range []string{"/insights", "/insights/ins_0123456789abcdef"} {
		w := harness.do(t, http.MethodGet, target, "", "")
		if w.Code != http.StatusBadGateway {
			t.Errorf("GET %s code = %d, want 502", target, w.Code)
		}
	}
}

func TestCreateInsightAnswersAQueuedRunAtOnce(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING2","MEETING1"]}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("code = %d, want 201 (%s)", w.Code, w.Body.String())
	}
	var run InsightRun
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode the created run: %v (%s)", err, w.Body.String())
	}
	if run.Status != insightStatusQueued {
		t.Errorf("status = %q, want queued: the card has to appear before the answer does", run.Status)
	}
	if run.ID != "ins_0123456789abcdef" || run.CreatedBy != "alice" || run.AttemptNumber != 1 {
		t.Errorf("run = %+v", run)
	}
	// The workflow triple travels with the run: a document that cannot say which
	// prompt version and which bytes made it is a claim with no way to check it.
	if run.WorkflowID != "summarise" || run.WorkflowVersion != "v0" || run.WorkflowSHA256 != "aaaa" {
		t.Errorf("workflow = %s/%s/%s, want the registry's own triple", run.WorkflowID, run.WorkflowVersion, run.WorkflowSHA256)
	}
	if len(run.MeetingIDs) != 2 || run.MeetingIDs[0] != "MEETING2" {
		t.Errorf("meetingIds = %v, want the caller's own order", run.MeetingIDs)
	}
	if len(run.RoomIDs) != 2 || run.RoomIDs[0] != "rm_11bb22cc33dd44ee" {
		t.Errorf("roomIds = %v, want the rooms in first-appearance order", run.RoomIDs)
	}
	if len(harness.launched) != 1 || harness.launched[0] != run.ID {
		t.Errorf("launched = %v, want the created run started in the background", harness.launched)
	}
}

// An absent workflow falls back to the endpoint's configured template before the
// shipped default, so an administrator's choice is what an unqualified Generate
// actually runs.
func TestCreateInsightFallsBackToTheConfiguredTemplate(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	llm := harness.service.rt.currentLLMSettings()
	llm.Insight = LLMStep{Enabled: true, Provider: "local", Template: "ask"}
	harness.service.rt.setLLMSettings(llm)

	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1"],"question":"what changed?"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("code = %d, want 201 (%s)", w.Code, w.Body.String())
	}
	var run InsightRun
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if run.WorkflowID != "ask" {
		t.Errorf("workflowId = %q, want the configured insight template", run.WorkflowID)
	}
	if run.Question != "what changed?" {
		t.Errorf("question = %q", run.Question)
	}
}

// A configured insight template that cannot run does not refuse an
// unqualified create: the run gets the default the Generate card is shown
// (defaultInsightWorkflow), the built-in summary.
func TestCreateInsightWithAConfiguredTemplateThatCannotRunUsesTheAdvertisedDefault(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	llm := harness.service.rt.currentLLMSettings()
	llm.Insight = LLMStep{Enabled: true, Provider: "local", Template: "missing"}
	harness.service.rt.setLLMSettings(llm)

	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("code = %d, want 201 (%s)", w.Code, w.Body.String())
	}
	var run InsightRun
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if run.WorkflowID != defaultInsightWorkflowID {
		t.Errorf("workflowId = %q, want %q", run.WorkflowID, defaultInsightWorkflowID)
	}
}

func TestListInsightsServesOnlyTheCallersOwn(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}, CreatedAt: time.Now()},
		InsightRun{ID: "ins_00000000000000b2", CreatedBy: "bob", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}, CreatedAt: time.Now()},
	)
	w := harness.do(t, http.MethodGet, "/insights", "alice", "")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var response insightListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(response.Insights) != 1 || response.Insights[0].ID != "ins_00000000000000a1" {
		t.Errorf("insights = %+v, want only alice's", response.Insights)
	}

	// An empty list is an answer, and it must not be the shape a failure takes.
	empty := harness.do(t, http.MethodGet, "/insights", "carol", "")
	if !strings.Contains(empty.Body.String(), `"insights":[]`) {
		t.Errorf("body = %s, want an empty list rather than null", empty.Body.String())
	}
}

func TestListInsightsAnswers502WhenTheStoreCannotBeRead(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	harness.store.listErr = sql.ErrConnDone
	w := harness.do(t, http.MethodGet, "/insights", "alice", "")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("code = %d, want 502: an empty list would say this caller has no insights", w.Code)
	}
}

// Somebody else's run answers exactly as one that does not exist. A run names
// the meetings it was built from, so a 403 would say both that it exists and
// that it is not yours.
func TestReadInsightHidesAnotherCallersRun(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000b2", CreatedBy: "bob", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}},
	)
	mine := harness.do(t, http.MethodGet, "/insights/ins_00000000000000b2", "bob", "")
	if mine.Code != http.StatusOK {
		t.Fatalf("the owner got %d (%s)", mine.Code, mine.Body.String())
	}
	theirs := harness.do(t, http.MethodGet, "/insights/ins_00000000000000b2", "alice", "")
	absent := harness.do(t, http.MethodGet, "/insights/ins_0000000000000fff", "alice", "")
	if theirs.Code != http.StatusNotFound || absent.Code != http.StatusNotFound {
		t.Errorf("another caller's run = %d, an absent one = %d; both must be 404", theirs.Code, absent.Code)
	}
}

// A succeeded run serves its document beside itself, read back out of the
// requester's own files as them — so a file they have since deleted answers as
// gone rather than as bytes the operator happened to keep, and the run is still
// served rather than turned into a failure it is not.
func TestReadInsightServesTheDocumentFromTheCallersOwnFiles(t *testing.T) {
	const relPath = ncInsightsRoot + "/2026-09-03-summarise-ins_00000000000000a1.md"
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
			MeetingIDs: []string{"MEETING1"}, DocumentPath: relPath,
		},
	)
	harness.dav.holdDocument("alice/"+relPath, "# What was decided\n")

	w := harness.do(t, http.MethodGet, "/insights/ins_00000000000000a1", "alice", "")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var response insightDetailResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if response.ID != "ins_00000000000000a1" || response.Document != "# What was decided\n" {
		t.Errorf("response = %+v, want the run and its document", response)
	}

	// The requester moved it. The run still succeeded, and saying otherwise would
	// rewrite history over a file they own.
	harness.dav.dropDocument("alice/" + relPath)
	gone := harness.do(t, http.MethodGet, "/insights/ins_00000000000000a1", "alice", "")
	if gone.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", gone.Code)
	}
	if err := json.Unmarshal(gone.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if response.Status != insightStatusSucceeded || response.Document != "" {
		t.Errorf("response = %+v, want the run still succeeded with no document", response)
	}
}

func TestReadInsightRefusesAnIDOfTheWrongShape(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	w := harness.do(t, http.MethodGet, "/insights/not-an-id", "alice", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", w.Code)
	}
}

// The status is the lock, so a retry against a run that is not failed is a
// refusal and never a second attempt against one document path.
func TestRetryIsRefusedWhileTheRunIsStillGoing(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusRunning, MeetingIDs: []string{"MEETING1"}},
		InsightRun{ID: "ins_00000000000000a2", CreatedBy: "alice", Status: insightStatusQueued, MeetingIDs: []string{"MEETING1"}},
		InsightRun{ID: "ins_00000000000000a3", CreatedBy: "alice", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}},
	)
	for _, id := range []string{"ins_00000000000000a1", "ins_00000000000000a2", "ins_00000000000000a3"} {
		w := harness.do(t, http.MethodPost, "/insights/"+id+"/retry", "alice", "")
		if w.Code != http.StatusConflict {
			t.Errorf("retry of %s = %d, want 409 (%s)", id, w.Code, w.Body.String())
		}
	}
	// The three refusals are one status code and not one sentence: a succeeded
	// run is not running, and saying it is would have somebody wait for an
	// answer they already have.
	answered := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a3/retry", "alice", "")
	if strings.Contains(answered.Body.String(), "already running") {
		t.Errorf("a succeeded run was refused as running: %s", answered.Body.String())
	}
	if len(harness.launched) != 0 {
		t.Errorf("a refused retry still started a run: %v", harness.launched)
	}
}

func TestRetryStartsAnotherAttemptOnAFailedRun(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed,
			MeetingIDs: []string{"MEETING1"}, AttemptNumber: 1,
			Provider: "gone", Model: "gone", Error: insightReasonNoProvider, Reason: insightReasonNoProvider,
		},
	)
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/retry", "alice", "")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var run InsightRun
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if run.Status != insightStatusRunning || run.AttemptNumber != 2 {
		t.Errorf("run = %s attempt %d, want running attempt 2", run.Status, run.AttemptNumber)
	}
	// The previous attempt's endpoint must not survive: the next one re-resolves
	// from current settings, and a stale provider on the card would describe a
	// run that is no longer happening.
	if run.Provider != "" || run.Model != "" || run.Error != "" || run.Reason != "" {
		t.Errorf("run still carries the last attempt: provider=%q model=%q error=%q reason=%q", run.Provider, run.Model, run.Error, run.Reason)
	}
	if len(harness.launched) != 1 {
		t.Errorf("launched = %v, want one attempt", harness.launched)
	}
	// Somebody else's failed run is still a 404, before the lock is even reached.
	other := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/retry", "bob", "")
	if other.Code != http.StatusNotFound {
		t.Errorf("another caller's retry = %d, want 404", other.Code)
	}
}

// A run refused because its template changed carries the old template's hash,
// and a retry re-runs exactly that, so it is refused rather than started to fail
// the same way again.
func TestRetryIsRefusedForARunWhoseTemplateChanged(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed,
			MeetingIDs: []string{"MEETING1"}, AttemptNumber: 1,
			Error: insightReasonTemplateChanged, Reason: insightReasonTemplateChanged,
		},
	)
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/retry", "alice", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("code = %d, want 409 (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Generate it again") {
		t.Errorf("the refusal does not say what to do: %s", w.Body.String())
	}
	if len(harness.launched) != 0 {
		t.Errorf("a refused retry still started a run: %v", harness.launched)
	}
}

func TestInsightRoutesRefuseTheWrongMethod(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed, MeetingIDs: []string{"MEETING1"}},
	)
	cases := []struct{ method, target string }{
		{http.MethodDelete, "/insights"},
		{http.MethodPost, "/insights/ins_00000000000000a1"},
		{http.MethodGet, "/insights/ins_00000000000000a1/retry"},
	}
	for _, testCase := range cases {
		w := harness.do(t, testCase.method, testCase.target, "alice", "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", testCase.method, testCase.target, w.Code)
		}
	}
	if unknown := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/rerun", "alice", ""); unknown.Code != http.StatusNotFound {
		t.Errorf("an undeclared sub-path = %d, want 404", unknown.Code)
	}
}

// The trailing-slash form is what AppAPI's `^insights\/?$` also matches, so it
// has to reach the collection rather than be read as a run with an empty id.
func TestInsightCollectionAnswersWithOrWithoutATrailingSlash(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	for _, target := range []string{"/insights", "/insights/"} {
		w := harness.do(t, http.MethodGet, target, "alice", "")
		if w.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200 (%s)", target, w.Code, w.Body.String())
		}
	}
}

// A failed run is served with `reason`, the token the app turns into words,
// and `error` carries the same token for one release (D-749). Neither is a
// sentence: the wording is the app's, and a sentence stored on the row would
// outlive the release that wrote it.
func TestAFailedRunIsServedWithItsReasonToken(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed,
			MeetingIDs: []string{"MEETING1"}, AttemptNumber: 1, Error: insightReasonNoProvider, Reason: insightReasonNoProvider,
		},
	)
	w := harness.do(t, http.MethodGet, "/insights/ins_00000000000000a1", "alice", "")
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d (%s)", w.Code, w.Body.String())
	}
	var served map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &served); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if served["reason"] != insightReasonNoProvider || served["error"] != insightReasonNoProvider {
		t.Errorf("reason=%v error=%v, want both %q", served["reason"], served["error"], insightReasonNoProvider)
	}
}

// Every insight answer is uncacheable, the way the archive's other per-caller
// reads are. Two failures ride on this one header, and the second is the one
// that would survive every other test on this file: these bodies are per-caller
// under a single URL, and a run is polled — a cached `GET insights/<id>` keeps
// answering `queued` for as long as the entry lives, so the card never finishes
// for a run that did.
func TestInsightAnswersAreNeverCached(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed,
			MeetingIDs: []string{"MEETING1"}, AttemptNumber: 1, Error: insightReasonNoProvider, Reason: insightReasonNoProvider,
		},
	)
	cases := []struct{ method, target, body string }{
		{http.MethodGet, "/insights", ""},
		{http.MethodGet, "/insights/ins_00000000000000a1", ""},
		{http.MethodPost, "/insights", `{"meetingIds":["MEETING1"]}`},
		{http.MethodPost, "/insights/ins_00000000000000a1/retry", ""},
		// A refusal must not be cached either: a 404 held for an hour would
		// outlive the run that fixed it.
		{http.MethodGet, "/insights/ins_0000000000000bad", ""},
	}
	for _, testCase := range cases {
		w := harness.do(t, testCase.method, testCase.target, "alice", testCase.body)
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s %s Cache-Control = %q, want no-store", testCase.method, testCase.target, got)
		}
	}
}

// The asker names an endpoint this deployment does not have. Refused, not
// quietly answered on a different one: which third party sees the transcripts
// is the one question this field exists to answer.
func TestCreateRefusesAnEndpointThisDeploymentDoesNotHave(t *testing.T) {
	rt := &Runtime{}
	rt.setLLMSettings(LLMSettings{Providers: []LLMProvider{{ID: "hosted", BaseURL: openRouterBaseURL}}})
	s := &insightService{rt: rt}

	if err := s.checkRequestedEndpoint(insightCreateRequest{Provider: "hosted"}); err != nil {
		t.Fatalf("a configured provider was refused: %v", err)
	}
	err := s.checkRequestedEndpoint(insightCreateRequest{Provider: "nope"})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want a refusal naming the unknown provider", err)
	}
}

// A model with no endpoint to send it to is refused rather than applied to
// whatever the deployment resolves: a model chosen for one endpoint arriving at
// another is the combination that produces a confident wrong answer.
func TestCreateRefusesAModelWithNoProvider(t *testing.T) {
	rt := &Runtime{}
	rt.setLLMSettings(LLMSettings{Providers: []LLMProvider{{ID: "hosted", BaseURL: openRouterBaseURL}}})
	s := &insightService{rt: rt}

	if err := s.checkRequestedEndpoint(insightCreateRequest{Model: "claude"}); err == nil {
		t.Fatal("a model with no provider was accepted")
	}
	// And naming neither is the ordinary case: the deployment's own endpoint.
	if err := s.checkRequestedEndpoint(insightCreateRequest{}); err != nil {
		t.Fatalf("naming no endpoint was refused: %v", err)
	}
}

// The name is stored as asked, trimmed. A name of exactly the limit in
// multi-byte characters is a name, not an over-long one: the bound is on what a
// person typed, not on its encoding.
func TestCreateInsightStoresItsName(t *testing.T) {
	harness := newInsightHandlerHarness(t)
	name := strings.Repeat("é", maxInsightNameRunes)
	w := harness.do(t, http.MethodPost, "/insights", "alice", `{"meetingIds":["MEETING1"],"name":"  `+name+`  "}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("code = %d, want 201 (%s)", w.Code, w.Body.String())
	}
	if len(harness.store.created) != 1 || harness.store.created[0].Name != name {
		t.Errorf("created = %+v, want the trimmed name stored", harness.store.created)
	}
}

func TestRenameInsightAnswersTheRunWithItsNewName(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusRunning, Name: "summarise", MeetingIDs: []string{"MEETING1"}},
	)
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/name", "alice", `{"name":"  Design sync, Oct  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var run InsightRun
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode the renamed run: %v (%s)", err, w.Body.String())
	}
	if run.Name != "Design sync, Oct" || run.ID != "ins_00000000000000a1" {
		t.Errorf("run = %+v, want the trimmed name on the same run", run)
	}
	// A running attempt reads nothing from the name, so a rename neither waits
	// for it nor starts another.
	if harness.store.status("ins_00000000000000a1") != insightStatusRunning || harness.store.claims() != 0 || len(harness.launched) != 0 {
		t.Error("a rename touched the run's attempt")
	}
}

// The joiner inside an emoji sequence is an invisible format character and
// part of what was typed; refusing every such character would refuse the name.
func TestRenameInsightKeepsTheJoinersInsideWhatWasTyped(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded, Name: "Old", MeetingIDs: []string{"MEETING1"}},
	)
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/name", "alice", `{"name":"Team \ud83d\udc69\u200d\ud83d\udcbb sync"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if got := harness.store.runs["ins_00000000000000a1"].Name; got != "Team \U0001F469\u200D\U0001F4BB sync" {
		t.Errorf("name = %q, want the sequence kept whole", got)
	}
}

func TestRenameInsightWithAnEmptyNameClearsIt(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded, Name: "Old", MeetingIDs: []string{"MEETING1"}},
	)
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/name", "alice", `{"name":"   "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if got := harness.store.runs["ins_00000000000000a1"].Name; got != "" {
		t.Errorf("name = %q, want it cleared", got)
	}
}

// Somebody else's run answers exactly as an absent one, for a rename as for a
// read: the id must not confirm that the run exists.
func TestRenameInsightHidesAnotherCallersRun(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000b2", CreatedBy: "bob", Status: insightStatusSucceeded, Name: "Bob's", MeetingIDs: []string{"MEETING1"}},
	)
	theirs := harness.do(t, http.MethodPost, "/insights/ins_00000000000000b2/name", "alice", `{"name":"Mine now"}`)
	absent := harness.do(t, http.MethodPost, "/insights/ins_0000000000000fff/name", "alice", `{"name":"Mine now"}`)
	if theirs.Code != http.StatusNotFound || absent.Code != http.StatusNotFound {
		t.Errorf("another caller's run = %d, an absent one = %d; both must be 404", theirs.Code, absent.Code)
	}
	if got := harness.store.runs["ins_00000000000000b2"].Name; got != "Bob's" {
		t.Errorf("name = %q, want another caller's rename refused", got)
	}
}

func TestRenameInsightRefusesANameThatCannotBeATitle(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded, Name: "Kept", MeetingIDs: []string{"MEETING1"}},
	)
	for _, body := range []string{
		`{"name":"` + strings.Repeat("x", maxInsightNameRunes+1) + `"}`,
		`{"name":"tab\there"}`,
		// Zero-width only: a blank title nothing can search for.
		`{"name":"\u200b\u200d"}`,
		// A right-to-left override reverses the title on screen.
		`{"name":"\u202eevil"}`,
		`{"name":"x","extra":true}`,
		`not json`,
	} {
		w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/name", "alice", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %s: code = %d, want 400 (%s)", body, w.Code, w.Body.String())
		}
	}
	if got := harness.store.runs["ins_00000000000000a1"].Name; got != "Kept" {
		t.Errorf("name = %q, want a refused rename to change nothing", got)
	}
	if w := harness.do(t, http.MethodGet, "/insights/ins_00000000000000a1/name", "alice", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET name = %d, want 405", w.Code)
	}
}

// --- delete (#499) -------------------------------------------------------------

const deleteTestDocPath = ncInsightsRoot + "/Hiring themes.md"

// A finished insight is deleted: its document goes from the caller's own files,
// as them, and the run leaves their list.
func TestDeleteInsightRemovesTheDocumentAndTheRun(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
			MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath, DocumentFileID: "4001",
		},
	)
	harness.dav.holdDocument("alice/"+deleteTestDocPath, "# Themes\n")
	harness.dav.fileIDs["alice/"+deleteTestDocPath] = 4001

	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204 (%s)", w.Code, w.Body.String())
	}
	if got := harness.dav.deletes(); len(got) != 1 || got[0] != "alice/"+deleteTestDocPath {
		t.Errorf("deletes = %v, want the document deleted as alice", got)
	}
	if _, still := harness.store.runs["ins_00000000000000a1"]; still {
		t.Error("the run is still listed after its delete")
	}
}

// A document the caller already moved or deleted does not block deleting the
// insight: what they asked to remove is the insight.
func TestDeleteInsightWhoseDocumentIsAlreadyGone(t *testing.T) {
	for _, fileID := range []string{"4001", ""} {
		harness := newInsightHandlerHarness(t,
			InsightRun{
				ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
				MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath, DocumentFileID: fileID,
			},
		)
		w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
		if w.Code != http.StatusNoContent {
			t.Fatalf("file id %q: code = %d, want 204 (%s)", fileID, w.Code, w.Body.String())
		}
		if _, still := harness.store.runs["ins_00000000000000a1"]; still {
			t.Errorf("file id %q: the run is still listed", fileID)
		}
	}
}

// The caller owns the folder and may have put another file under the
// document's name. Deleting an insight must not delete a file it did not write.
func TestDeleteInsightLeavesADifferentFileAtTheDocumentPath(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
			MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath, DocumentFileID: "4001",
		},
	)
	harness.dav.holdDocument("alice/"+deleteTestDocPath, "my own notes\n")
	harness.dav.fileIDs["alice/"+deleteTestDocPath] = 9999

	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204 (%s)", w.Code, w.Body.String())
	}
	if got := harness.dav.deletes(); len(got) != 0 {
		t.Errorf("deletes = %v, want the unrelated file left alone", got)
	}
	if _, still := harness.store.runs["ins_00000000000000a1"]; still {
		t.Error("the run is still listed")
	}
}

// A run delivered before file ids were kept cannot tell its document from a
// file the caller later saved under the same name, so the file stays and only
// the insight goes.
func TestDeleteInsightWithoutAFileIDLeavesTheFile(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
			MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath,
		},
	)
	harness.dav.holdDocument("alice/"+deleteTestDocPath, "my own notes\n")
	harness.dav.fileIDs["alice/"+deleteTestDocPath] = 9999

	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204 (%s)", w.Code, w.Body.String())
	}
	if got := harness.dav.deletes(); len(got) != 0 {
		t.Errorf("deletes = %v, want a run without a file id to leave the file alone", got)
	}
	if _, still := harness.store.runs["ins_00000000000000a1"]; still {
		t.Error("the run is still listed")
	}
}

// A failed run has no document; deleting it touches nothing in Files.
func TestDeleteFailedInsightMakesNoFilesCall(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusFailed, MeetingIDs: []string{"MEETING1"}},
	)
	before := harness.dav.requestCount()
	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204 (%s)", w.Code, w.Body.String())
	}
	if harness.dav.requestCount() != before {
		t.Error("deleting a run with no document called Nextcloud")
	}
}

// A queued or running run is about to deliver a file; deleting it now would
// leave that file with nothing in Zirmeto pointing at it.
func TestDeleteInsightRefusesARunThatIsNotFinished(t *testing.T) {
	for _, status := range []string{insightStatusQueued, insightStatusRunning} {
		harness := newInsightHandlerHarness(t,
			InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: status, MeetingIDs: []string{"MEETING1"}},
		)
		w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
		if w.Code != http.StatusConflict {
			t.Errorf("%s: code = %d, want 409 (%s)", status, w.Code, w.Body.String())
		}
		if _, still := harness.store.runs["ins_00000000000000a1"]; !still {
			t.Errorf("%s: the run was deleted", status)
		}
	}
}

// Somebody else's run answers as an absent one, and is not touched.
func TestDeleteInsightHidesAnotherCallersRun(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000b2", CreatedBy: "bob", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}},
	)
	theirs := harness.do(t, http.MethodPost, "/insights/ins_00000000000000b2/delete", "alice", "")
	absent := harness.do(t, http.MethodPost, "/insights/ins_0000000000000fff/delete", "alice", "")
	if theirs.Code != http.StatusNotFound || absent.Code != http.StatusNotFound {
		t.Errorf("another caller's run = %d, an absent one = %d; both must be 404", theirs.Code, absent.Code)
	}
	if _, still := harness.store.runs["ins_00000000000000b2"]; !still {
		t.Error("another caller's run was deleted")
	}
}

// Nextcloud refusing the document's delete keeps the insight listed, so the
// caller can try again rather than lose track of a file still in their Files.
func TestDeleteInsightKeepsTheRunWhenTheDocumentCannotBeDeleted(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{
			ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
			MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath, DocumentFileID: "4001",
		},
	)
	harness.dav.holdDocument("alice/"+deleteTestDocPath, "# Themes\n")
	harness.dav.fileIDs["alice/"+deleteTestDocPath] = 4001
	harness.dav.failDelete = true

	w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("code = %d, want 502 (%s)", w.Code, w.Body.String())
	}
	if _, still := harness.store.runs["ins_00000000000000a1"]; !still {
		t.Error("the run was deleted although its document is still in Files")
	}
}

func TestDeleteInsightIsAPost(t *testing.T) {
	harness := newInsightHandlerHarness(t,
		InsightRun{ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded, MeetingIDs: []string{"MEETING1"}},
	)
	w := harness.do(t, http.MethodGet, "/insights/ins_00000000000000a1/delete", "alice", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("code = %d, want 405", w.Code)
	}
}

// Where Nextcloud cannot say which file sits at the document's path — no file
// id, or the PROPFIND failed — the insight stays listed and nothing is deleted:
// dropping the row would leave the document behind with nothing pointing at it.
func TestDeleteInsightKeepsTheRunWhenTheDocumentCannotBeIdentified(t *testing.T) {
	cases := map[string]func(*insightDAV){
		"no file id":      func(d *insightDAV) {},
		"PROPFIND failed": func(d *insightDAV) { d.failPropfind = true },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			harness := newInsightHandlerHarness(t,
				InsightRun{
					ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
					MeetingIDs: []string{"MEETING1"}, DocumentPath: deleteTestDocPath, DocumentFileID: "4001",
				},
			)
			harness.dav.holdDocument("alice/"+deleteTestDocPath, "# Themes\n")
			breakIt(harness.dav)

			w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
			if w.Code != http.StatusBadGateway {
				t.Fatalf("code = %d, want 502 (%s)", w.Code, w.Body.String())
			}
			if got := harness.dav.deletes(); len(got) != 0 {
				t.Errorf("deletes = %v, want nothing deleted", got)
			}
			if _, still := harness.store.runs["ins_00000000000000a1"]; !still {
				t.Error("the run was deleted although its document may still be in Files")
			}
		})
	}
}

// The operator only delivers into its own folder; a row naming a path outside
// it is not trusted to delete there.
func TestDeleteInsightRefusesADocumentPathOutsideTheInsightsFolder(t *testing.T) {
	for _, docPath := range []string{
		"Documents/taxes.md",
		ncInsightsRoot + "/../Documents/taxes.md",
		ncInsightsRoot + "/./Hiring themes.md",
	} {
		harness := newInsightHandlerHarness(t,
			InsightRun{
				ID: "ins_00000000000000a1", CreatedBy: "alice", Status: insightStatusSucceeded,
				MeetingIDs: []string{"MEETING1"}, DocumentPath: docPath, DocumentFileID: "4001",
			},
		)
		harness.dav.holdDocument("alice/Documents/taxes.md", "private\n")
		harness.dav.fileIDs["alice/Documents/taxes.md"] = 4001

		w := harness.do(t, http.MethodPost, "/insights/ins_00000000000000a1/delete", "alice", "")
		if w.Code != http.StatusBadGateway {
			t.Errorf("%s: code = %d, want 502 (%s)", docPath, w.Code, w.Body.String())
		}
		if got := harness.dav.deletes(); len(got) != 0 {
			t.Errorf("%s: deletes = %v, want nothing outside the insights folder deleted", docPath, got)
		}
	}
}
