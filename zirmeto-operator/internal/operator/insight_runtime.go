package operator

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Insights: one question asked of several meetings, answered by the model this
// deployment is configured with, and kept in the requester's own Nextcloud
// Files (D-700).
//
// # The identity walk, which decides the whole shape
//
// A browser reaches a declared USER route, so AppAPI has verified who is asking
// and appapi.UserID(ctx) names them. Nothing below that point carries the
// caller: a recorder subprocess runs as the container's process user, and the
// operator holds no app password for the caller and cannot mint one. So the
// operator does what published/meetings-context already does — it fetches each
// recording ITSELF, as the caller, over WebDAV, and hands the child a file path.
// Nextcloud enforces the per-file ACL on every one of those fetches, which is
// why a run can only ever be assembled out of meetings the requester could
// already read, and why granting them the answer asserts nothing new.
//
// The model call is the one hop with no user on it at all: it uses the
// instance's stored key, so an insight is attributable to the deployment and
// never to the person who asked for it. That belongs in docs/privacy.md rather
// than being left to be discovered.
//
// # Why the answer is 201 and not the document
//
// A local model over five meetings takes minutes. Holding the connection for
// that turns every insight into a proxy timeout, so the run record exists before
// its content does: create, answer `queued`, and do the work on a goroutine. The
// status vocabulary and the `ins_` id scheme are fixed in zirmeto's
// internal/insight package doc; they are re-expressed below because this module
// cannot import that one, and nothing here invents a second version of either.
//
// # Where the document lands, and where it must not
//
// The requester's own Nextcloud home, under ncInsightsRoot. Correct ownership by
// construction — the person who asked owns the file, Nextcloud's own share UI
// works on it, and there is no ACL arithmetic to get wrong.
//
// Insight files stay in the requester's home. Recordings stay in the private
// `zirmeto` account's archive, under a different root and owner.
const (
	// insightsURLPath is where the routes are mounted, matching the
	// ^insights\/… block in appinfo/info.xml. Their own prefix rather than a
	// corner of published/, because create and retry are the app's first
	// mutating USER routes and `^published\/.+$` is declared GET,HEAD — a POST
	// hidden inside a GET declaration is exactly the change nobody would read.
	insightsURLPath = "/insights"

	// ncInsightsRoot is the folder an insight is delivered into, relative to the
	// requester's own WebDAV home. Deliberately not a child of
	// recordings root; see the note above.
	ncInsightsRoot = "Zirmeto Insights"
)

const (
	// maxInsightMeetings caps how many meetings one insight may name. It is the
	// context bundle's own cap because the cost is the same staging work, and
	// because a bundle that overruns every model's context window is not made
	// answerable by the model call that follows it.
	maxInsightMeetings = maxContextMeetings

	// maxInsightRequestBytes bounds the create body. It carries ids, a workflow
	// name and a question — kilobytes — so this is generous, and it exists so an
	// unbounded POST cannot be read into memory.
	maxInsightRequestBytes = 64 << 10

	// maxInsightQuestionRunes bounds a freeform question. Long enough for a
	// paragraph of framing, short enough that the question cannot become the
	// context.
	maxInsightQuestionRunes = 2000

	// maxInsightNameRunes bounds an insight's name. A title, not a sentence:
	// long enough for "Weekly sync · Design, 4 meetings, 28 Sep – 12 Oct 2026",
	// short enough to sit on one card line and in a file name.
	maxInsightNameRunes = 120

	// maxInsightFileNameBytes caps the part of a delivered file name taken from
	// the insight's name. Bytes, not runes: Nextcloud's file name validator and
	// ext4 count UTF-8 bytes (250 and 255), and 84 CJK characters are already
	// 252 of them. 200 leaves room for a "-5" suffix and ".md" under either.
	maxInsightFileNameBytes = 200

	// maxInsightDocumentBytes bounds what one run may produce. An insight is
	// prose over a handful of meetings; four megabytes is orders of magnitude
	// past that, and the bound is a refusal rather than a truncation — half an
	// answer with nothing in the bytes saying so is worse than no answer.
	maxInsightDocumentBytes = 4 << 20

	// maxInsightRecordBytes bounds the run record the child writes beside the
	// document. It is a fixed-shape JSON object of a few kilobytes.
	maxInsightRecordBytes = 1 << 20

	// insightRunTimeout is the backstop for one attempt: staging, one
	// `meetings context`, one `insight run`. It is NOT the model's leash — each
	// endpoint carries its own TimeoutSec (D-696) because a CPU-bound local model
	// is legitimately slow — it is the bound past which a child has stopped
	// making progress and is holding a slot and a staging directory.
	insightRunTimeout = 60 * time.Minute

	// insightStageTimeout bounds the preparation half on its own, so a Nextcloud
	// outage fails in minutes instead of eating the whole run budget before the
	// model is ever asked.
	insightStageTimeout = 10 * time.Minute

	// insightFinishTimeout bounds the one write that records how an attempt
	// ended. It runs on a context detached from the attempt's, because a run that
	// timed out must still be able to say that it timed out.
	insightFinishTimeout = 30 * time.Second

	// insightFinishTries is how many times that write is attempted, and
	// insightFinishBackoff the pause before the second (doubled before the
	// third). Enough to ride out a busy database; short enough that a card is
	// not left saying `running` for long after the run ended.
	insightFinishTries   = 3
	insightFinishBackoff = 2 * time.Second

	// maxConcurrentInsightRuns bounds how many runs may hold a staging directory
	// and a pair of subprocesses at once. Runs past it stay `queued`, which is
	// what the status word means; the alternative is an unbounded number of
	// whole-archive downloads started by one afternoon's clicking.
	maxConcurrentInsightRuns = 2

	// maxInsightDeliveryAttempts bounds the search for a free file name in the
	// requester's folder, per base name tried (see deliver). A run id is unique,
	// so a taken unnamed file means one put there out of band; a handful of
	// suffixes covers that without ever overwriting anything.
	maxInsightDeliveryAttempts = 5
)

// insightQuestionPlaceholder is the token a workflow carries where a caller's
// own question goes (insight.QuestionPlaceholder in the recorder). The operator
// cannot import it — separate modules — so it matches the literal against the
// instruction the registry prints, exactly as settings_workflows.go mirrors the
// rest of that JSON rather than relaying it.
const insightQuestionPlaceholder = "{{QUESTION}}"

// The status vocabulary, fixed in zirmeto's internal/insight package doc and
// re-expressed here because zirmeto-operator cannot import that module. These
// four words are the wire values the API serves AND the values insight_store.go
// persists — one declaration, because a status the database holds and a status
// the app has a card for that were allowed to drift would be a run nobody can
// render. There is deliberately no fifth.
const (
	insightStatusQueued    = "queued"
	insightStatusRunning   = "running"
	insightStatusSucceeded = "succeeded"
	insightStatusFailed    = "failed"
)

// newInsightRunID mints a run id in the scheme internal/insight fixes: "ins_"
// and sixteen lowercase hex characters, random rather than derived from the
// inputs, so two deliberate runs over the same meetings are two insights and
// never silently one. The id is stable across attempts, which is why it cannot
// encode the attempt.
func newInsightRunID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("mint an insight id: %w", err)
	}
	return "ins_" + hex.EncodeToString(buf[:]), nil
}

// isInsightRunID reports whether id has the shape this service mints. Checked
// before any lookup, so a malformed id is refused without a database round trip
// and nothing a caller typed reaches a file name unvalidated.
func isInsightRunID(id string) bool {
	const prefix = "ins_"
	if len(id) != len(prefix)+16 || !strings.HasPrefix(id, prefix) {
		return false
	}
	for _, c := range id[len(prefix):] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// insightRunStore is what the run path needs of the run store (D-720). An
// interface rather than the concrete type so this half is testable without a
// database: every failure mode here is a denial, a timeout or a child's exit
// code, and none of them is easier to provoke through SQLite.
type insightRunStore interface {
	CreateRun(ctx context.Context, run InsightRun) error
	GetRun(ctx context.Context, id string) (InsightRun, error)
	ListRuns(ctx context.Context, createdBy string) ([]InsightRun, error)
	RenameRun(ctx context.Context, id, name string) (InsightRun, error)
	DeleteRun(ctx context.Context, id string) error
	BeginAttempt(ctx context.Context, id string) (InsightRun, error)
	ResumeAttempt(ctx context.Context, id string, attempt int) (InsightRun, error)
	FinishAttempt(ctx context.Context, id string, outcome InsightOutcome) error
}

// insightService is the whole feature: the HTTP surface, the staging, the two
// child invocations and the delivery.
//
// It holds the Runtime for the store, the LLM policy and the lifecycle context,
// and the ExAppConfig for the WebDAV primitives — the same split
// published/meetings-context has, where the ExApp config decides access and the
// operator does the work.
type insightService struct {
	rt     *Runtime
	exapp  ExAppConfig
	store  insightRunStore
	client *http.Client
	logger *log.Logger
	// slots bounds concurrent runs. Buffered and never closed: a send is the
	// claim, the deferred receive is the release.
	slots chan struct{}
	// now and newID are the two values that would otherwise make every run
	// unreproducible. Tests pin them; production gets the real thing.
	now   func() time.Time
	newID func() (string, error)
	// launchFn starts one attempt. In production it spawns the goroutine that
	// does the work; it is a seam for the same reason buildJobFn is one — a
	// handler's job is the answer it gives, and driving a whole run through it
	// to check a status code would leave the status codes tested through a
	// subprocess and the subprocess tested through nothing.
	//
	// attempt is the attempt number the caller already claimed, or 0 when the
	// launch is to claim one itself (see launch).
	launchFn func(id string, attempt int)
	// finishBackoff is the pause between tries at recording an outcome. A
	// field so a test of the retry does not wait on it.
	finishBackoff time.Duration
}

// newInsightService returns the service, or nil when this deployment cannot run
// an insight at all.
//
// Nil rather than a surface that always fails, exactly as meetingsContextHandler
// decides: outside an AppAPI deployment there is no caller to stage as, under the
// local sink there is no Nextcloud to stage from or deliver into, and with no CLI
// there is nothing to run. In each case the routes are simply not mounted, which
// is the same answer the rest of the app gives there.
func newInsightService(rt *Runtime, exapp ExAppConfig, logger *log.Logger) *insightService {
	if rt == nil || rt.store == nil || !exapp.appAPIActive() || exapp.PublishSink != publishSinkNextcloudFiles {
		return nil
	}
	if strings.TrimSpace(rt.cfg.ZirmetoBin) == "" {
		if logger != nil {
			logger.Printf("insights: no zirmeto binary configured — %s is not served", insightsURLPath)
		}
		return nil
	}
	service := &insightService{
		rt:    rt,
		exapp: exapp,
		// The run store D-720 owns. Constructed here rather than hung on the
		// Runtime so the run path has exactly one place that knows the concrete
		// type; the crash reconciliation it needs happens inside its own reads.
		store: newInsightStore(rt.store),
		// Same client shape as the read proxy: no overall timeout, because the
		// staging bodies stream and each run's own context governs; a hung
		// upstream is bounded on headers.
		client: &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: ncFilesProxyHeadersTTL}},
		logger: logger,
		slots:  make(chan struct{}, maxConcurrentInsightRuns),
		now:    func() time.Time { return time.Now().UTC() },
		newID:  newInsightRunID,

		finishBackoff: insightFinishBackoff,
	}
	service.launchFn = func(id string, attempt int) { go service.launch(id, attempt) }
	return service
}

// --- the run path ------------------------------------------------------------

// launch performs one attempt in the background.
//
// TWO CONTEXTS, deliberately different. The work runs under rt.ctx — the
// operator's lifecycle — and never under the request's, because the request is
// long gone by the time the model answers and a browser that navigated away must
// not cancel a run somebody asked for. rt.ctx is what stops a run outliving the
// operator: on shutdown it is cancelled and every child dies with its process
// group.
//
// attempt says whether a handler already took the attempt, and which. A retry
// claims inside the request, because BeginAttempt is the lock that makes its
// 409 exact, and passes the attempt number it was given; a create answers
// 201/queued and passes 0 to claim here, which is what lets a run wait for a
// slot under the status word that describes it.
func (s *insightService) launch(id string, attempt int) {
	select {
	case s.slots <- struct{}{}:
	case <-s.rt.ctx.Done():
		return
	}
	defer func() { <-s.slots }()

	run, err := s.claim(id, attempt)
	if err != nil {
		// A busy run is not an error here: another attempt holds it, and the one
		// thing this goroutine must not do is run a second one beside it. Nor is
		// a claimed attempt the row has moved on from — see claim.
		if !errors.Is(err, errInsightRunBusy) && !errors.Is(err, errInsightRunNotRunning) {
			s.logf("insights: claim run=%s: %v", id, err)
		}
		return
	}

	ctx, cancel := context.WithTimeout(s.rt.ctx, insightRunTimeout)
	defer cancel()
	outcome := s.perform(ctx, run)

	s.recordOutcome(ctx, id, outcome)
}

// recordOutcome writes how the attempt ended, and does not give up on the first
// failure.
//
// Detached from the attempt's context on purpose: a run that was cancelled or
// timed out has to be able to record that it was, and it cannot do that through
// the context that just expired. Retried, because the write is the one thing
// standing between a finished run and a card that says `running` until the
// sweep fails it an hour later with a message about a restart that never
// happened — and because a SQLite busy or a transient I/O error is exactly the
// kind of failure a second try clears. Still bounded: each try has its own
// timeout, the backoff is short, and a row nothing could write is repaired by
// the store's own sweep. errInsightRunNotRunning is not retried: the row moved
// on, and writing over it would be the double-run this file guards against.
//
// If it still fails, the document path is logged at error level: a succeeded
// run whose outcome was never written has delivered a document the card will
// never link to, and the path is the only way to find it (D-740).
func (s *insightService) recordOutcome(ctx context.Context, id string, outcome InsightOutcome) {
	var err error
	for try := 1; try <= insightFinishTries; try++ {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), insightFinishTimeout)
		err = s.store.FinishAttempt(finishCtx, id, outcome)
		finishCancel()
		if err == nil || errors.Is(err, errInsightRunNotRunning) || errors.Is(err, sql.ErrNoRows) {
			break
		}
		if try < insightFinishTries {
			s.logf("insights: record the outcome of run=%s (try %d of %d): %v", id, try, insightFinishTries, err)
			select {
			case <-time.After(s.finishBackoff * time.Duration(try)):
			case <-s.rt.ctx.Done():
				// The operator is going; the sweep will find this row.
			}
		}
	}
	if err != nil {
		s.logf("ERROR: insights: the outcome of run=%s could not be recorded (%s, document=%q): %v", id, outcome.Status, outcome.DocumentPath, err)
	}
}

// claim takes the attempt this launch is to run, or re-asserts the one a handler
// already took.
//
// The claimed path is a compare-and-swap and not a read, on purpose. Between the
// retry handler's BeginAttempt and this goroutine getting a slot, the row can
// move: the store's sweep fails a `running` row that has not been written to in
// over an hour, and a person who sees it failed can retry it again — which
// begins attempt N+1 and launches a second goroutine. A plain read here would
// let both proceed, and one run would be attempted twice at once. ResumeAttempt
// succeeds only for a row still running at exactly the attempt this launch was
// handed, and touches its timestamp so the sweep sees the wait as progress.
func (s *insightService) claim(id string, attempt int) (InsightRun, error) {
	if attempt > 0 {
		run, err := s.store.ResumeAttempt(s.rt.ctx, id, attempt)
		if errors.Is(err, errInsightRunNotRunning) {
			s.logf("insights: run=%s attempt=%d was claimed but the row has moved on; not running it", id, attempt)
		}
		return run, err
	}
	return s.store.BeginAttempt(s.rt.ctx, id)
}

// perform does one attempt and says how it ended. It never returns an error:
// every way this can fail is a fact about the run that the person who asked has
// to be able to read off the card, so it comes back as an outcome — a reason
// token from insight_reasons.go — rather than as something a caller must decide
// how to render. What the app says for each token is the app's own.
func (s *insightService) perform(ctx context.Context, run InsightRun) InsightOutcome {
	// The endpoint this attempt will reach, read now rather than after the fact.
	// The run row records which of the configured providers answered — never its
	// URL, which is ADMIN-only on the settings surface and must not become
	// USER-readable here.
	provider := s.endpointFor(run)

	staging, err := os.MkdirTemp("", "zirmeto-insight-*")
	if err != nil {
		s.logf("insights: create staging directory for run=%s: %v", run.ID, err)
		return insightFailure(insightReasonStagingFailed)
	}
	// Every path, including a cancelled one: the directory holds whole
	// recordings, and one leaked per abandoned run is an archive on the ExApp
	// volume outside the access model.
	defer os.RemoveAll(staging)

	bundlePath, outcome, ok := s.stageBundle(ctx, staging, run)
	if !ok {
		return outcome
	}

	documentPath, recordPath, outcome, ok := s.runWorkflow(ctx, staging, run, bundlePath, provider)
	if !ok {
		outcome.Provider = provider.id
		return outcome
	}

	model := provider.model
	if recorded := s.readRunRecord(recordPath, run.ID); recorded != "" {
		// What actually answered beats what was configured: an endpoint with no
		// model pinned resolves one in the recorder, and the run row has to name
		// the one that produced these bytes.
		model = recorded
	}

	delivered, fileID, err := s.deliver(ctx, run, documentPath)
	if err != nil {
		s.logf("insights: deliver run=%s for caller=%s: %v", run.ID, run.CreatedBy, err)
		return InsightOutcome{
			Status:   insightStatusFailed,
			Provider: provider.id,
			Model:    model,
			Error:    insightReasonDeliverFailed,
		}
	}
	return InsightOutcome{
		Status:         insightStatusSucceeded,
		Provider:       provider.id,
		Model:          model,
		DocumentPath:   delivered,
		DocumentFileID: fileID,
	}
}

// stageBundle downloads the run's meetings as the requester and renders them
// into one zirmeto.meetings.context.v1 bundle on disk.
//
// Access is re-resolved on every attempt rather than trusted from the create: a
// retry can be minutes or days later, and a meeting the requester could read then
// and cannot read now has to drop out here rather than be handed to a model.
func (s *insightService) stageBundle(ctx context.Context, staging string, run InsightRun) (string, InsightOutcome, bool) {
	ctx, cancel := context.WithTimeout(ctx, insightStageTimeout)
	defer cancel()

	readable, catalog, ok := s.exapp.readableMeetingsForCaller(ctx, s.client, run.CreatedBy, s.logger)
	if !ok {
		s.logf("insights: run=%s caller=%s meeting list could not be read", run.ID, run.CreatedBy)
		return "", insightFailure(insightReasonCatalogFailed), false
	}
	if len(readable) == 0 {
		return "", insightFailure(insightReasonMeetingUnavailable), false
	}

	catalogPath := filepath.Join(staging, "catalog.json")
	if err := os.WriteFile(catalogPath, catalog, 0o600); err != nil {
		s.logf("insights: stage catalog for run=%s: %v", run.ID, err)
		return "", insightFailure(insightReasonStagingFailed), false
	}

	budget := int64(maxContextStagedBytes)
	staged := make([]string, 0, len(run.MeetingIDs))
	for _, id := range run.MeetingIDs {
		source, permitted := readable[id]
		if !permitted {
			// Denied and absent are one answer everywhere else in this archive and
			// they are one answer here: the run says the meeting is unavailable to
			// it, and the log says which case it was.
			s.logf("insights: run=%s caller=%s asked for id=%s, which is not in their readable set", run.ID, run.CreatedBy, id)
			return "", insightFailure(insightReasonMeetingUnavailable), false
		}
		destPath := filepath.Join(staging, id+meetingExtension(source))
		status, err := s.exapp.stageMeetingForContext(ctx, s.client, run.CreatedBy, source, destPath, &budget)
		switch {
		case err == nil:
		case status == http.StatusNotFound || status == http.StatusUnauthorized || status == http.StatusForbidden:
			s.logf("insights: run=%s caller=%s denied id=%s at fetch -> %d", run.ID, run.CreatedBy, id, status)
			return "", insightFailure(insightReasonMeetingUnavailable), false
		default:
			s.logf("insights: run=%s stage id=%s for caller=%s: %v", run.ID, id, run.CreatedBy, err)
			return "", insightFailure(insightReasonDownloadFailed), false
		}
		staged = append(staged, destPath)
	}

	bundlePath := filepath.Join(staging, "context.json")
	args := append([]string{"meetings", "context", "--local", "--catalog", catalogPath, "--json"}, staged...)
	// The bundle is the same document published/meetings-context serves over the
	// same recordings, so it gets that endpoint's bound.
	if _, err := s.runZirmeto(ctx, args, contextChildEnv(s.rt.childEnv()), bundlePath, "context bundle", maxContextDocumentBytes, run.ID); err != nil {
		// runZirmeto has already logged the exit code and stderr.
		return "", insightFailure(insightReasonAssembleFailed), false
	}
	return bundlePath, InsightOutcome{}, true
}

// runWorkflow asks the model, once, and returns the paths of the document and
// the run record the child wrote.
//
// The document goes to stdout rather than to --out so it can be capped as it is
// written: `zirmeto-nc insight run` prints the document to stdout and its notes to
// stderr, and a bound that fails the write is the difference between a loud
// refusal and a wedged child filling the ExApp volume.
func (s *insightService) runWorkflow(ctx context.Context, staging string, run InsightRun, bundlePath string, endpoint insightProviderRef) (documentPath, recordPath string, outcome InsightOutcome, ok bool) {
	documentPath = filepath.Join(staging, "insight.md")
	recordPath = filepath.Join(staging, "record.json")
	args := []string{"insight", "run", "--context", bundlePath, "--workflow", run.WorkflowID, "--record", recordPath}
	// The row recorded this hash at create time. A custom template can be
	// edited or deleted while the run waits, so the child is held to these
	// bytes and refuses (exit 6, template-changed) rather than run others
	// under this provenance.
	if sha := strings.TrimSpace(run.WorkflowSHA256); sha != "" {
		args = append(args, "--workflow-sha256", sha)
	}
	if question := strings.TrimSpace(run.Question); question != "" {
		args = append(args, "--question", question)
	}

	// No --model on the command line. The endpoint and its model reach the child
	// through its environment, built from the endpoint THIS run resolved to —
	// the one the asker picked, or the deployment's own where they picked none
	// or picked one that has since been removed. See endpointFor.
	code, err := s.runZirmeto(ctx, args, s.insightChildEnvFor(endpoint), documentPath, "insight", maxInsightDocumentBytes, run.ID)
	if err != nil {
		return "", "", insightFailure(insightExitReason(ctx, code)), false
	}
	return documentPath, recordPath, InsightOutcome{}, true
}

// deliver PUTs the document into the requester's own Nextcloud home and returns
// the path it was written to.
//
// It never overwrites: each candidate name is checked first, and a run that
// cannot find a free one fails rather than replacing bytes somebody kept. A named
// run tries its name first, and names repeat ("Weekly sync" every week), so when
// every suffix of it is taken it falls back to the dated name with the run id in
// it, which only a file placed there out of band can collide with.
func (s *insightService) deliver(ctx context.Context, run InsightRun, documentPath string) (string, string, error) {
	info, err := os.Stat(documentPath)
	if err != nil {
		return "", "", err
	}
	if info.Size() == 0 {
		// An exit 0 with no bytes would read as "these meetings say nothing",
		// which is a claim no failure is allowed to make.
		return "", "", errors.New("the insight document is empty")
	}
	for _, dir := range insightFolderChain() {
		if err := s.exapp.davMkcol(ctx, s.client, run.CreatedBy, dir); err != nil {
			return "", "", err
		}
	}
	// The name is read now, not off the snapshot the attempt began with: the
	// sheet allows a rename while the model is still answering, and the file
	// that lands minutes later has to carry the name the card shows. A row that
	// cannot be re-read keeps the name it started with rather than failing a
	// delivery the model has already been paid for.
	if s.store != nil {
		if current, err := s.store.GetRun(ctx, run.ID); err == nil {
			run.Name = current.Name
		} else {
			s.logf("insights: run=%s could not re-read its name before delivery, keeping the one it started with: %v", run.ID, err)
		}
	}
	now := s.now()
	bases := []string{insightDocumentBaseName(run, now)}
	if unnamed := insightUnnamedBaseName(run, now); unnamed != bases[0] {
		bases = append(bases, unnamed)
	}
	for i, base := range bases {
		// The first base is the insight's name where it has a usable one; the
		// last is the dated run-id name, which nothing else chooses.
		named := i == 0 && len(bases) > 1
		for attempt := 1; attempt <= maxInsightDeliveryAttempts; attempt++ {
			name := base + ".md"
			if attempt > 1 {
				name = fmt.Sprintf("%s-%d.md", base, attempt)
			}
			relPath := ncInsightsRoot + "/" + name
			taken, err := s.davExists(ctx, run.CreatedBy, relPath)
			if err != nil {
				return "", "", err
			}
			if taken {
				s.logf("insights: run=%s found %s already in caller=%s's files; it was not overwritten", run.ID, relPath, run.CreatedBy)
				continue
			}
			// Created, never replaced: the PUT carries If-None-Match, so a file
			// that appeared between the HEAD and now — two runs named alike
			// finishing together — is found rather than overwritten.
			status, fileID, err := s.exapp.davPutNewFile(ctx, s.client, run.CreatedBy, relPath, documentPath, "text/markdown; charset=utf-8")
			if err == nil {
				return relPath, fileID, nil
			}
			if errors.Is(err, errDAVExists) {
				s.logf("insights: run=%s found %s appear in caller=%s's files as it was about to write it; it was not overwritten", run.ID, relPath, run.CreatedBy)
				continue
			}
			if named && status >= 400 && status < 500 {
				// Nextcloud refused the NAME, not the write: a stem its file name
				// rules reserve, or a character its configuration forbids that
				// insightFileSafeName did not know to drop. A suffix on the same
				// stem would be refused the same way; the dated name is not. The
				// model has answered, and a file name is no reason to fail the run.
				s.logf("insights: run=%s Nextcloud refused the file name %s (%d); delivering under the dated name instead", run.ID, relPath, status)
				break
			}
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("%s already holds %d files named like this insight", ncInsightsRoot, len(bases)*maxInsightDeliveryAttempts)
}

// insightFolderChain is the collections that must exist before the PUT, outermost
// first. MKCOL creates one level at a time, and ncInsightsRoot is allowed to be a
// nested path so that constant can change without this changing.
func insightFolderChain() []string {
	parts := strings.Split(strings.Trim(ncInsightsRoot, "/"), "/")
	chain := make([]string, 0, len(parts))
	for i := range parts {
		chain = append(chain, strings.Join(parts[:i+1], "/"))
	}
	return chain
}

// insightDocumentBaseName names the file the requester will see in their own
// files. A named run takes its name, because the Files app is where people look
// for it again and the name is what they will remember. An unnamed one, or one
// whose name has nothing filename-safe left in it, is the day it was asked for,
// what was asked, and the run it came from.
//
// The name is read once, at delivery (deliver re-reads the row for it):
// renaming an insight later does not move a file the requester may already
// have moved, shared or renamed themselves.
func insightDocumentBaseName(run InsightRun, now time.Time) string {
	if name := insightFileSafeName(run.Name); name != "" {
		return name
	}
	return insightUnnamedBaseName(run, now)
}

// insightUnnamedBaseName is the dated name with the run id in it. The run id is
// what makes it unique and what ties the file back to the card.
func insightUnnamedBaseName(run InsightRun, now time.Time) string {
	workflow := strings.TrimSpace(run.WorkflowID)
	if workflow == "" {
		workflow = "insight"
	}
	return fmt.Sprintf("%s-%s-%s", now.UTC().Format("2006-01-02"), workflow, run.ID)
}

// insightFileSafeName turns a name into something every client of the
// requester's files can hold: none of the characters Windows refuses in a file
// name — which a Nextcloud with Windows-compatible names enforced refuses too,
// and a question mark is on that list, so a question is never a file name as
// typed — no control or invisible format characters, whitespace collapsed to
// single spaces, no leading dot (a hidden file) and no trailing dot or space
// (dropped by Windows, so the name on disk would not be the one chosen). Capped
// in bytes so that a suffix and ".md" still fit inside any file system's name
// limit. A stem Windows reserves whatever the extension (CON, AUX, COM1, ...)
// is "" — the dated name is used — because that Nextcloud refuses it too, and
// deliver has no way to make "aux" writable.
func insightFileSafeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune(`/\:*?"<>|`, r):
			return ' '
		case isInvisibleRune(r):
			return -1
		}
		return r
	}, name)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = strings.TrimSpace(truncateUTF8(cleaned, maxInsightFileNameBytes))
	cleaned = strings.TrimRight(strings.TrimLeft(cleaned, ". "), ". ")
	if isReservedFileStem(cleaned) {
		return ""
	}
	return cleaned
}

// isInvisibleRune is a control character (Cc) or an invisible format character
// (Cf: zero-width spaces and joiners, bidirectional marks, the byte order mark).
// A file name drops them all; the name validator refuses a name made only of
// them (isVisibleRune).
func isInvisibleRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// truncateUTF8 cuts s to at most limit bytes, on a rune boundary.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// windowsReservedStem is the set of base names Windows refuses whatever the
// extension, as Nextcloud's forbidden_filename_basenames lists them, superscript
// digits included. Nextcloud matches the part before the FIRST dot, so
// "Con.fidential.md" is refused as "con" is.
var windowsReservedStem = regexp.MustCompile(`(?i)^(?:con|prn|aux|nul|(?:com|lpt)[0-9¹²³])$`)

func isReservedFileStem(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	return windowsReservedStem.MatchString(strings.TrimSpace(stem))
}

// davExists reports whether relPath is already a file in userID's home. A HEAD
// rather than a GET: the answer is the status line, and the body would be a
// document this run has no business reading.
func (s *insightService) davExists(ctx context.Context, userID, relPath string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.exapp.davFileURL(userID, relPath), nil)
	if err != nil {
		return false, err
	}
	s.exapp.setAppAPIDAVHeadersForUser(req, userID)
	resp, err := s.client.Do(req)
	if err != nil {
		return false, err
	}
	defer drainClose(resp.Body)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return true, nil
	default:
		// Anything else is an answer this cannot interpret, and reading an
		// uninterpretable answer as "free" is how a file gets overwritten.
		return false, fmt.Errorf("HEAD %s -> %d", relPath, resp.StatusCode)
	}
}

// fetchInsightDocument reads a delivered insight back out of the requester's own
// files, as them, so GET insights/<id> serves the document beside the run and a
// file the requester has since deleted answers as gone rather than as bytes the
// operator happened to keep.
//
// Deliberately NOT davGetBytes, which reads up to 64 MiB into memory before
// anything looks at the size. The file is the caller's own and they may replace
// it with anything: a run whose document has been overwritten with a large file,
// read concurrently, would allocate that much per in-flight request, and this
// route has no concurrency bound of its own (`slots` bounds runs, not reads).
// The operator is the container's main process, so an OOM here takes the
// recorder supervisor with it. The bound has to be on the READ, not on what the
// read produced.
//
// One byte past the cap, the way stageMeetingForContext draws down its budget:
// exhaustion is then detectable rather than a silent truncation that would serve
// half an answer with nothing in the bytes saying so.
func (s *insightService) fetchInsightDocument(ctx context.Context, caller, relPath string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.exapp.davFileURL(caller, relPath), nil)
	if err != nil {
		return "", err
	}
	s.exapp.setAppAPIDAVHeadersForUser(req, caller)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer drainClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET %s -> %d", relPath, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInsightDocumentBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(body)) > maxInsightDocumentBytes {
		return "", fmt.Errorf("%s exceeds the %d MiB an insight may be", relPath, maxInsightDocumentBytes>>20)
	}
	return string(body), nil
}

// --- the children -------------------------------------------------------------

// runZirmeto runs one CLI verb, writing its stdout to outPath under a hard byte
// cap, and returns the child's exit code.
//
// Staged to a file rather than streamed anywhere, because the child's exit code
// is only known after its last byte: anything that committed to an answer before
// finding out the run failed would turn a failure into a successful empty one.
func (s *insightService) runZirmeto(ctx context.Context, args, env []string, outPath, what string, maxBytes int64, runID string) (int, error) {
	out, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	var stderr truncatingBuffer
	stderr.remaining = 8 << 10

	cmd := exec.CommandContext(ctx, s.rt.cfg.ZirmetoBin, args...)
	// what names the thing being bounded, because the two verbs this spawns are
	// capped at very different sizes and a refusal that named the other one's
	// cap would be a diagnostic pointing at the wrong number.
	cmd.Stdout = newCappedWriter(out, what, maxBytes)
	cmd.Stderr = &stderr
	cmd.Env = env
	// Kill the whole process group on cancel so the ffprobe grandchildren the
	// reader spawns do not outlive an abandoned run.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	runErr := cmd.Run()
	if closeErr := out.Close(); runErr == nil {
		runErr = closeErr
	}
	if runErr == nil {
		return 0, nil
	}
	code := -1
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		code = exitErr.ExitCode()
	}
	// The verb and the exit code, never the whole argv: a caller's own question
	// travels on that command line, and a run's log line is not the place for it.
	s.logf("insights: run=%s zirmeto %s exit=%d: %v: %s", runID, strings.Join(args[:2], " "), code, runErr, strings.TrimSpace(stderr.buf.String()))
	return code, runErr
}

// insightChildEnv is what `zirmeto-nc insight run` receives: the operator's own
// environment with the STT and LLM policies applied — it needs the LLM
// credentials, which is the whole point of the call — minus the operator's own
// secrets, which no `zirmeto` verb reads and which a child has no business being
// able to spend.
//
// APP_SECRET matters most: it is the AppAPI shared secret, and a process holding
// it can act as ANY Nextcloud account. Handing it to a child that only has to
// read three staged files would make every insight run a full impersonation
// capability for the length of the run.
func (s *insightService) insightChildEnv() []string {
	return withoutEnv(s.rt.childEnv(), operatorOnlySecretEnv())
}

// contextChildEnv is what `zirmeto-nc meetings context` receives: the same, and
// every LLM variable as well. That child reads local files and prints a
// document; it never calls a model, so an endpoint credential in its environment
// could only ever be a credential in one more place.
//
// A free function over its base environment because the SAME child is spawned
// from two places — here, and published/meetings-context, which builds the
// identical bundle over the identical staged recordings. Two spawns of one
// command must not be able to run with two different environments.
func contextChildEnv(base []string) []string {
	drop := operatorOnlySecretEnv()
	for name := range inheritedLLMEnv() {
		drop[name] = true
	}
	return withoutEnv(base, drop)
}

// operatorOnlySecretEnv names the credentials that belong to the operator and to
// nothing it spawns for an insight.
func operatorOnlySecretEnv() map[string]bool {
	return map[string]bool{
		envAppSecret:                    true,
		"CASSINI_TALK_RECORDING_SECRET": true,
		"TALK_RECORDING_SECRET":         true,
		envTalkSignalingInternalSecret:  true,
		"CASSINI_OPERATOR_API_TOKEN":    true,
	}
}

// withoutEnv removes the named variables from a KEY=VALUE environment.
//
// A denylist rather than an allowlist on purpose: PATH, HOME, TMPDIR and the
// loader's own variables are what make the child able to run at all, and an
// allowlist that forgets one fails as a mystery instead of as a missing
// credential.
func withoutEnv(env []string, drop map[string]bool) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if drop[key] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// --- what settings and the child said -----------------------------------------

// insightProviderRef is the endpoint an attempt resolved to, as the run row may
// record it: the provider's id and model, never its base URL. The URL is served
// only on the ADMIN settings surface, and a USER-readable run must not be the
// way it becomes public.
type insightProviderRef struct {
	id    string
	model string
}

// endpointFor is the endpoint an attempt at this run will reach.
//
// The run's OWN request wins: somebody picked an endpoint in Prepare, and a
// retry of their insight is a retry of the thing they asked for — not of
// whatever the deployment happens to be pointed at by the time they press it.
// That is the reversal of D-720 §4, and it is deliberate: §4 was written when
// nobody could choose, so re-resolving could only ever be an improvement. Now
// it would silently answer a different question.
//
// It falls back to the configured endpoint in exactly two cases, and both are
// "the request named nothing this deployment still has":
//
//   - no provider was named at all — every run made before the picker existed,
//     and any caller who sent none;
//   - the named provider has since been removed, so there is nothing to honour.
//
// The fallback is what keeps "configure an endpoint, then retry" a fix.
func (s *insightService) endpointFor(run InsightRun) insightProviderRef {
	settings := s.rt.currentLLMSettings()
	if id := strings.TrimSpace(run.RequestedProvider); id != "" {
		for _, p := range settings.Providers {
			if p.ID == id {
				return insightProviderRef{id: p.ID, model: strings.TrimSpace(run.RequestedModel)}
			}
		}
		s.logf("insights: run=%s asked for provider=%s, which is no longer configured; falling back to this deployment's endpoint", run.ID, id)
	}
	step := settings.view().Effective.Insight
	if step == nil {
		return insightProviderRef{}
	}
	return insightProviderRef{id: step.Provider, model: step.Model}
}

// insightChildEnvFor is the child environment for one attempt: the operator's
// own, with the INSIGHT_* trio re-emitted from the endpoint THIS run resolved
// to rather than from the deployment policy alone.
//
// Layered over insightChildEnv rather than replacing it, so everything that
// environment already decides — the STT policy, the operator's own secrets
// being withheld — keeps deciding it, and only the endpoint moves.
//
// The SUMMARY_* set is removed as well. The recorder layers INSIGHT_* over
// SUMMARY_*, so any INSIGHT_ variable left unset would be filled in from the
// summary endpoint — a model, a leash or a token budget chosen for one host
// arriving at another. The model was the case that bit (D-740 P0): an insight
// with no model of its own ran the summary model against whichever endpoint
// the asker had picked. INSIGHT_MODEL is therefore always emitted here, from
// the run's own choice, else the chosen endpoint's default, else the model the
// insight step is configured with when that step resolves to this same
// endpoint (D-749).
func (s *insightService) insightChildEnvFor(ref insightProviderRef) []string {
	base := s.insightChildEnv()
	if ref.id == "" {
		return base
	}
	settings := s.rt.currentLLMSettings()
	var chosen *LLMProvider
	for i := range settings.Providers {
		if settings.Providers[i].ID == ref.id {
			chosen = &settings.Providers[i]
			break
		}
	}
	if chosen == nil {
		return base
	}
	model := modelFor(*chosen, ref.model)
	if model == "" {
		if step, stepModel, ok := settings.insightEndpoint(); ok && step.ID == chosen.ID {
			model = stepModel
		}
	}
	drop := map[string]bool{}
	for _, step := range []string{llmStepSummary, llmStepInsight} {
		b, k, m, t, n := llmStepEnv(step)
		drop[b], drop[k], drop[m], drop[t], drop[n] = true, true, true, true, true
	}
	out := withoutEnv(base, drop)
	baseKey, keyKey, modelKey, timeoutKey, tokensKey := llmStepEnv(llmStepInsight)
	out = append(out, baseKey+"="+chosen.BaseURL)
	if chosen.APIKey != "" {
		out = append(out, keyKey+"="+chosen.APIKey)
	}
	out = append(out, modelKey+"="+model)
	if chosen.TimeoutSec > 0 {
		out = append(out, timeoutKey+"="+strconv.Itoa(chosen.TimeoutSec))
	}
	if chosen.MaxTokens > 0 {
		out = append(out, tokensKey+"="+strconv.Itoa(chosen.MaxTokens))
	}
	return out
}

// readRunRecord returns the model named by the record the child wrote beside the
// document, or "" when there is none to read.
//
// Mirrored rather than relayed, like the workflow registry, so a deployment
// pointed at a binary printing something else records nothing rather than
// recording whatever it printed. Everything else in that record — the workflow
// triple, the context hash, the timings — is already in the document's own
// frontmatter, which is the copy that has to survive.
//
// A missing or unreadable record is not a failure: the document exists and is
// what was asked for, and the run simply cannot name the model that produced it.
func (s *insightService) readRunRecord(recordPath, runID string) string {
	info, err := os.Stat(recordPath)
	if err != nil {
		s.logf("insights: run=%s wrote no run record: %v", runID, err)
		return ""
	}
	if info.Size() > maxInsightRecordBytes {
		s.logf("insights: run=%s wrote a %d byte run record, past the %d byte cap", runID, info.Size(), maxInsightRecordBytes)
		return ""
	}
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		s.logf("insights: run=%s read the run record: %v", runID, err)
		return ""
	}
	var record struct {
		Provider struct {
			Model string `json:"model"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		s.logf("insights: run=%s decode the run record: %v", runID, err)
		return ""
	}
	return strings.TrimSpace(record.Provider.Model)
}

// --- helpers ------------------------------------------------------------------

// insightFailure is a terminal outcome carrying one reason token from
// insight_reasons.go. Nothing built here names a provider or a model, because
// these are the failures that happen before or instead of the model call.
func insightFailure(reason string) InsightOutcome {
	return InsightOutcome{Status: insightStatusFailed, Error: reason}
}

func (s *insightService) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}

// insightCatalogRooms reads the rooms the requested meetings belong to out of the
// caller's own catalog, in first-appearance order and without repeats.
//
// The run carries them because an insight over several meetings is routinely an
// insight across several rooms, and a list of meeting ids alone cannot be read by
// the person who asked for it. Empty for a meeting published before the field
// existed, which is a gap and not an error.
func insightCatalogRooms(catalog []byte, ids []string) []string {
	var document struct {
		Meetings []struct {
			ID     string `json:"id"`
			RoomID string `json:"roomId"`
		} `json:"meetings"`
	}
	out := []string{}
	if err := json.Unmarshal(catalog, &document); err != nil {
		return out
	}
	rooms := make(map[string]string, len(document.Meetings))
	for _, entry := range document.Meetings {
		if id := strings.TrimSpace(entry.ID); id != "" {
			rooms[id] = strings.TrimSpace(entry.RoomID)
		}
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		room := rooms[id]
		if room == "" || seen[room] {
			continue
		}
		seen[room] = true
		out = append(out, room)
	}
	return out
}
