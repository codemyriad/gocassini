package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"cassini-operator/internal/operator/appapi"

	"github.com/oklog/ulid/v2"
)

// The imports HTTP surface (D-828): the Import tab's backend.
//
// The browser stages each dropped file into the CALLER'S OWN Files over
// Nextcloud's WebDAV (`.CassiniImports/<name>`), then POSTs only small
// JSON here — staged paths plus the sharing selection — keeping the operator
// API's small-body invariant. The worker pulls each staged file server-side AS
// THE CALLER, so a request can only ever name files its own author can read,
// and removes the staged copy once the import lands.
//
// Like insights, the surface is per-user: a job is listed, read, canceled and
// retried only by its creator (404 for anyone else), while the delivered
// meeting itself is shared state governed by the archive's shares.

const importsURLPath = "/imports"

// importStagingDir is the staging folder the viewer uploads into, inside the
// caller's own Files. Hidden by the leading dot, like any app staging area.
const importStagingDir = ".CassiniImports"

// maxImportUploadBytes bounds one staged recording. Multi-hour meetings at the
// D-850 encode sizes reach the hundreds of MB; 4 GiB is far above any real
// meeting while still refusing an unbounded disk write.
const maxImportUploadBytes = int64(4) << 30

const maxImportRequestBytes = 64 << 10

// importBatchLimit bounds one submit. The dialog imports a handful of files; a
// larger drop arrives as several batches.
const importBatchLimit = 50

type importService struct {
	rt     *Runtime
	exapp  ExAppConfig
	logger *log.Logger
	// importer owns the ingest; the service owns fetching staged bytes and the
	// durable job rows around it.
	importer *meetingImporter
	// client fetches staged files as the caller. No overall timeout: bodies
	// stream and each pull runs under the worker's own context.
	client *http.Client

	// mu guards the three maps below and nothing else: which jobs are running
	// (and how to cancel each), which callers have a worker draining their
	// queue, and the disk space promised to running imports. It is never held across a Nextcloud request, so a slow Nextcloud
	// for one caller cannot stall every other caller's poll.
	mu sync.Mutex
	// running maps a running job's id to the cancel for its run.
	running map[string]context.CancelFunc
	// userWorkers holds the callers whose queue has a worker. Each caller gets
	// one worker, which runs their imports one at a time in the order they
	// were queued, so one person's imports never wait behind another's (#509).
	userWorkers map[string]bool
	// diskReserved maps a running import's id to the work-volume bytes it
	// may use (importDiskNeed). A new import starts only if the free space
	// covers these, its own need and importDiskReserve.
	diskReserved map[string]int64
	// diskWaiting is the line of imports waiting for disk space, in the
	// order they started waiting. Each import leaves room for every one ahead
	// of it, so a stream of small imports cannot keep a large one waiting
	// forever. The first in line competes only with running imports, so the
	// line cannot jam: with nothing running, it runs or fails.
	diskWaiting map[string]importDiskWaiter
	diskWaitSeq uint64
	// diskNeverFitsSince is when each import waiting outside the line was
	// first found unable to fit even once running imports finish.
	diskNeverFitsSince map[string]time.Time
	// importSlots bounds how many imports run at once across all callers. A
	// slot is held for the whole import, not just the download: the staged
	// copy (up to maxImportUploadBytes) stays on the work volume, and the
	// validating `cassini publish` writes a second one, until the import
	// settles. Waiters are served in arrival order. The limit is the
	// administrator's setting, shared with the runtime, which changes it
	// live (import_settings.go). Nil means unbounded (handler-only tests).
	importSlots *importSlotPool
	// perform runs one import; nil means performImport. A seam for tests.
	perform func(ctx context.Context, job ImportJob) (meetingImportResult, error)
	// userLocks serializes one caller's staging work — registering uploads,
	// confirming them, removing files, sweeping the folder — so two tabs cannot
	// race on one folder, while callers stay independent of each other.
	userLocks keyedLocks
	// shareRetries backs off a completion pass that keeps failing for an
	// import, by import ID; guarded by mu. Lost on restart, which only
	// starts the tries over.
	shareRetries map[string]shareCompletionRetry
	// inspectRetries backs off expired-upload DAV checks that failed
	// transiently, by import ID, and settles them after uploadInspectMaxTries;
	// userInspectCooldown gives a caller's staging lock a breather after a slow
	// inspection so background reconciliation cannot starve live heartbeats.
	// Both are guarded by mu.
	inspectRetries      map[string]uploadInspectRetry
	userInspectCooldown map[string]time.Time
	// watchers is who has asked for their imports lately: they are watching,
	// and are not notified (#523). notificationsOff remembers that AppAPI said
	// the Notifications app is disabled, so it is logged once.
	watchers         importWatchers
	notificationsOff atomic.Bool
}

// defaultMaxConcurrentImports is how many imports run at once across all
// callers until an administrator saves another number in Settings ›
// Storage › Imports (import_settings.go). Each running import holds its
// staged file (up to maxImportUploadBytes) and the validation copy on the work
// volume, which recordings share.
const defaultMaxConcurrentImports = 3

// A staged-file download is abandoned when less than importFetchMinProgress
// arrives within importFetchIdleTimeout: a Nextcloud that stalls, or trickles
// a byte at a time, would otherwise hold an import slot until someone cancels.
// importFetchIdlePoll is how often the download's progress is checked.
var (
	importFetchIdleTimeout       = 2 * time.Minute
	importFetchMinProgress int64 = 64 << 10
	importFetchIdlePoll          = 5 * time.Second
)

// importTimeLimit bounds one import from its claim to its delivery, so that
// no step — the download, `cassini publish`, the upload to Nextcloud, sharing
// — can hold an import slot indefinitely. The indexing that follows has its
// own bound, importIndexTimeout. It grows with the file:
// a base allowance plus the time to move the file several times (fetch,
// publish copy, upload) at a slow 1 MiB/s. A 4 GiB file gets about 3h50m.
// A variable so tests can shorten it.
var importTimeLimit = func(job ImportJob) time.Duration {
	if job.Kind == importKindAudio {
		// An upload also waits for recordings and is transcribed, which
		// takes hours on a CPU for a long recording; its build has its own
		// bound by the recording's length (#505).
		return importAudioTimeLimit
	}
	const base = 30 * time.Minute
	const bytesPerSecond = 1 << 20
	const passes = 3
	size := job.ExpectedBytes
	if size <= 0 || size > maxImportUploadBytes {
		size = maxImportUploadBytes
	}
	return base + time.Duration(passes*size/bytesPerSecond)*time.Second
}

// importAudioTimeLimit bounds an audio upload from its claim to its delivery.
const importAudioTimeLimit = 48 * time.Hour

// Claims that cannot be written back off from importClaimRetryMin, doubling
// to importClaimRetryMax, so a broken database is not retried every second.
var (
	importClaimRetryMin = time.Second
	importClaimRetryMax = time.Minute
)

// importDiskReserve is left free on the work volume for recordings: an import
// never starts if it could take the volume below it. Recordings write there
// too, and a full disk breaks a live recording.
var importDiskReserve int64 = 5 << 30

// importDiskNeverFitsAfter is how long an import may keep looking unable to
// fit, even once running imports finish, before it fails while others still
// run. One reading can be wrong, taken while another import's files were
// being deleted or before the filesystem returned their space; readings
// that agree over this long are not. Without it, on a server that is never
// idle, such an import would wait forever, and so would every later import
// of the same person. A variable so tests can shorten it.
var importDiskNeverFitsAfter = 30 * time.Second

// importDiskFree reports the bytes an unprivileged writer can still use on
// the filesystem holding path. A variable so tests can set the disk.
var importDiskFree = func(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// importDiskHeld is what imports have written to the work volume so far:
// the files under every `.import-*` folder in dir, where fetches land and
// the importer stages. Their space comes back when the imports settle. A file
// linked under two names counts twice, which errs towards waiting.
var importDiskHeld = measureImportDiskHeld

func measureImportDiskHeld(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var held int64
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".import-") {
			continue
		}
		err := filepath.WalkDir(filepath.Join(dir, e.Name()), func(_ string, d os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil // an import settled while it was being counted
			}
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				info, err := d.Info()
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				if err != nil {
					return err
				}
				held += info.Size()
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	return held, nil
}

// importDiskNeed is what one import may write to the work volume at its peak:
// the staged file it downloads plus the copy the validating `cassini publish`
// writes, which the importer deletes as soon as it has read the catalog.
// Delivery adds nothing: the file is hard-linked under its new name, and the
// check that Nextcloud holds what was uploaded hashes the read-back as it
// arrives (davHashFile). A size it was not told is taken as the largest
// allowed.
//
// An audio upload instead keeps the upload until it is converted, then the
// build's input (at most maxAudioBuildInputBytes), the uncompressed mix the
// build writes beside it (about 4 GB for the longest recording allowed) and
// the meeting itself: the upload plus importAudioWorkBytes covers them.
func importDiskNeed(job ImportJob) int64 {
	size := job.ExpectedBytes
	if size <= 0 || size > maxImportUploadBytes {
		size = maxImportUploadBytes
	}
	if job.Kind == importKindAudio {
		return size + importAudioWorkBytes
	}
	return 2 * size
}

// importAudioWorkBytes is the work space an audio upload's build may use
// beyond the upload itself.
const importAudioWorkBytes = int64(8) << 30

// importDiskVerdict is whether an import's disk need fits right now.
type importDiskVerdict int

const (
	importDiskFits importDiskVerdict = iota
	// importDiskWait: it does not fit, but running imports hold space that
	// comes back when they settle.
	importDiskWait
	// importDiskShort: it does not fit even with nothing else importing.
	importDiskShort
)

// reserveImportDisk promises the job its disk need if the free space covers
// it on top of what running imports were promised and importDiskReserve. The
// promise is conservative: a running import's bytes already on disk count
// twice, once as used and once as promised. If the free space cannot be read
// the import goes ahead, logged, rather than stopping every import on a
// failed check.
func (s *importService) reserveImportDisk(job ImportJob) (release func(), verdict importDiskVerdict, detail string) {
	need := importDiskNeed(job)
	scratch := rtWorkScratchDir(s.rt.cfg.WorkRoot)
	free, err := importDiskFree(scratch)
	held, heldErr := importDiskHeld(scratch)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.logf("import %s: free disk space unknown (%v); importing anyway", job.ID, err)
	} else {
		var promised, ahead int64
		for _, n := range s.diskReserved {
			promised += n
		}
		// Room is left for every import ahead in the line: all of it for one
		// not in the line yet, which would join at the back.
		own, inLine := s.diskWaiting[job.ID]
		for id, w := range s.diskWaiting {
			if id != job.ID && (!inLine || w.seq < own.seq) {
				ahead += w.need
			}
		}
		if free-promised-ahead-importDiskReserve < need {
			detail = fmt.Sprintf("it needs %s, and %s is free, of which %s is kept for recordings", formatGiB(need), formatGiB(free), formatGiB(importDiskReserve))
			if promised > 0 || ahead > 0 {
				detail += fmt.Sprintf(", %s is in use by other imports and %s is held for imports ahead of it", formatGiB(promised), formatGiB(ahead))
				// What running imports have written comes back when they
				// settle. If even that would not make it fit, it waits outside
				// the line, so no other import has to leave room for it, and
				// fails once nothing else runs or once that has held for
				// importDiskNeverFitsAfter. One reading alone never fails it:
				// free space and the files are read a moment apart, and a
				// filesystem may return space after a delete.
				if heldErr != nil {
					s.logf("import %s: disk held by imports unknown (%v)", job.ID, heldErr)
					held = promised
				}
				if free+held-importDiskReserve < need {
					delete(s.diskWaiting, job.ID)
					since, seen := s.diskNeverFitsSince[job.ID]
					if !seen {
						if s.diskNeverFitsSince == nil {
							s.diskNeverFitsSince = map[string]time.Time{}
						}
						s.diskNeverFitsSince[job.ID] = time.Now()
					} else if time.Since(since) >= importDiskNeverFitsAfter {
						delete(s.diskNeverFitsSince, job.ID)
						return nil, importDiskShort, detail + fmt.Sprintf("; it would not fit even once they finish, and has not for %s", time.Since(since).Round(time.Second))
					}
					return nil, importDiskWait, detail + "; it would not fit even once they finish, so it waits outside the line"
				}
				delete(s.diskNeverFitsSince, job.ID)
				if !inLine {
					if s.diskWaiting == nil {
						s.diskWaiting = map[string]importDiskWaiter{}
					}
					s.diskWaitSeq++
					s.diskWaiting[job.ID] = importDiskWaiter{need: need, seq: s.diskWaitSeq}
				}
				return nil, importDiskWait, detail
			}
			delete(s.diskWaiting, job.ID)
			delete(s.diskNeverFitsSince, job.ID)
			return nil, importDiskShort, detail
		}
	}
	delete(s.diskWaiting, job.ID)
	delete(s.diskNeverFitsSince, job.ID)
	if s.diskReserved == nil {
		s.diskReserved = map[string]int64{}
	}
	s.diskReserved[job.ID] = need
	return func() {
		s.mu.Lock()
		delete(s.diskReserved, job.ID)
		s.mu.Unlock()
	}, importDiskFits, ""
}

// importDiskShortMessage is what the person importing reads when the server
// cannot take their file. How much space the server has is not theirs to see.
const importDiskShortMessage = "This file is too big to import right now. Please contact your administrator."

// What kind of failure a failed import is, so the Import sheet can say it in
// the reader's language and say what to do (#510). Each comes with an error
// the operator words itself, and is read back from that error rather than
// stored: importFailureCode. The text stays for Details and the log; any other
// failure has no code and is shown as a plain "couldn't import".
const (
	importFailDiskShort   = "disk_short"   // the work disk cannot take the file now: ask an administrator
	importFailStalled     = "stalled"      // the download from the person's Files stalled: retry
	importFailTimedOut    = "timed_out"    // the import ran past its time limit: retry
	importFailInvalidFile = "invalid_file" // the file is not a valid Cassini meeting file

	// The fixed start of each error a code is read from. Reword one only
	// together with importFailureCode; TestImportFailureCodes pins them.
	importStalledPrefix  = "the download from your Files stalled"
	importTimedOutPrefix = "the import did not finish within"
	importInvalidPrefix  = "not a valid portable meeting"
)

// importFailureCode reads a failed import's error for its code, or "".
func importFailureCode(errText string) string {
	switch {
	case errText == importDiskShortMessage:
		return importFailDiskShort
	case strings.HasPrefix(errText, importStalledPrefix):
		return importFailStalled
	case strings.HasPrefix(errText, importTimedOutPrefix):
		return importFailTimedOut
	case strings.HasPrefix(errText, importInvalidPrefix), errText == errNotPortableMeeting.Error():
		return importFailInvalidFile
	case errText == importDuplicateMessage:
		return importFailDuplicate
	case errText == importDuplicateHiddenMessage:
		return importFailDuplicateHidden
	}
	return ""
}

// Refusals a person can meet in the Import sheet carry a code beside the
// English error, so the app can word them in the reader's language (#510).
// The sheet falls back to the English for any other refusal.
const (
	importRefusalBusy          = "import_busy"            // try again in a moment
	importRefusalTimedOut      = "import_timed_out"       // Nextcloud or staging timed out; check the list or try again
	importRefusalTooLarge      = "import_too_large"       // over the size setting; carries max_file_bytes
	importRefusalAddAgain      = "import_add_again"       // the upload cannot be used: add the file again
	importRefusalUploading     = "import_uploading"       // the file is still uploading or importing
	importRefusalCancelTooLate = "import_cancel_too_late" // the meeting is already added and shared
)

// writeImportRefusal answers with the error and its code, in the shape
// writeCodedJSONError uses. It does not call that: doctor_catalog_test reads
// every writeCodedJSONError code as one the operator panel words, and these
// are worded by the Import sheet instead.
func writeImportRefusal(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "error_code": code})
}

func isImportTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var statusErr davStatusError
	return errors.As(err, &statusErr) && (statusErr.status == http.StatusGatewayTimeout || statusErr.status == http.StatusRequestTimeout)
}

// writeImportError logs the raw failure for the administrator and answers the
// caller without leaking raw Go context or internal URL errors into the sheet.
func (s *importService) writeImportError(w http.ResponseWriter, what string, err error) {
	s.logf("imports: %s: %v", what, err)
	if isImportTimeout(err) {
		writeImportRefusal(w, http.StatusGatewayTimeout, importRefusalTimedOut, "Cassini timed out waiting for the server; check Recent imports or try again in a moment")
		return
	}
	writeJSONError(w, http.StatusInternalServerError, "Cassini could not finish that import request; try again in a moment")
}

// importDiskWaiter is one import's place in the line for disk space.
type importDiskWaiter struct {
	need int64
	seq  uint64
}

// formatGiB renders a byte count for a person: "1.5 GiB".
func formatGiB(n int64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/float64(1<<30))
}

// importRunOutcome is what runImportJob did with a job.
type importRunOutcome int

const (
	// importNotStarted: the row was no longer queued (canceled, or settled by
	// another path) or could not be read. Nothing to retry here.
	importNotStarted importRunOutcome = iota
	// importClaimFailed: the row is still queued but the claim could not be
	// written, so the import did not run. Retry later.
	importClaimFailed
	// importDeferred: the row is still queued because the disk cannot take
	// it until running imports settle. Retry later.
	importDeferred
	// importSettled: the job ran, or its wait for a slot ended, and its row
	// says so (or the operator is shutting down).
	importSettled
)

// isRunning reports whether a worker is on this job right now.
func (s *importService) isRunning(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.running[id]
	return ok
}

// runningIDs is a snapshot of the jobs workers are on.
func (s *importService) runningIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]bool, len(s.running))
	for id := range s.running {
		ids[id] = true
	}
	return ids
}

var errStagingBusy = errors.New("staging is busy")

// withUserLock runs fn holding the caller's staging lock. Waiting for the lock
// is bounded separately from the work inside it, so waiting behind another
// request never leaves fn with only milliseconds for its WebDAV and DB calls.
func (s *importService) withUserLock(ctx context.Context, user string, fn func(ctx context.Context) error) error {
	lockCtx, cancelLock := context.WithTimeout(ctx, stagingLockTimeout)
	release, err := s.userLocks.acquire(lockCtx, user)
	cancelLock()
	if err != nil {
		return fmt.Errorf("%w for %s: %w", errStagingBusy, user, err)
	}
	defer release()
	opCtx, cancelOp := context.WithTimeout(ctx, stagingOpTimeout)
	defer cancelOp()
	return fn(opCtx)
}

// newImportService wires the Import surface, or reports (nil) that it cannot be
// served: no AppAPI identity, no Nextcloud archive, or no CLI to validate with.
// A route that always fails is worse than a route that is not there.
func newImportService(rt *Runtime, exapp ExAppConfig, logger *log.Logger) *importService {
	if rt == nil || rt.store == nil || !exapp.appAPIActive() || exapp.PublishSink != publishSinkNextcloudFiles {
		return nil
	}
	if strings.TrimSpace(rt.cfg.CassiniBin) == "" {
		if logger != nil {
			logger.Printf("imports: no cassini binary configured — %s is not served", importsURLPath)
		}
		return nil
	}
	slots := rt.importSlots
	if slots == nil {
		slots = newImportSlotPool(defaultMaxConcurrentImports)
	}
	service := &importService{
		rt:          rt,
		exapp:       exapp,
		logger:      logger,
		importer:    newMeetingImporter(rt.cfg, exapp, rt, logger),
		client:      &http.Client{Transport: importTransport(ncFilesProxyHeadersTTL, false)},
		importSlots: slots,
	}
	if logger != nil {
		logger.Printf("imports: up to %d run at once", slots.limitNow())
	}
	service.startWorker()
	service.startStagingGC()
	service.startShareCompletion()
	return service
}

func (s *importService) register(root *http.ServeMux) {
	root.HandleFunc(importsURLPath, insightNoStore(s.serveCollection))
	root.HandleFunc(importsURLPath+"/", insightNoStore(s.serveItem))
}

func (s *importService) serveCollection(w http.ResponseWriter, r *http.Request) {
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

func (s *importService) serveItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, importsURLPath), "/")
	if rest == "" {
		s.serveCollection(w, r)
		return
	}
	caller, ok := s.caller(w, r)
	if !ok {
		return
	}
	if rest == "staging/clear" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.reconcileUploads(r.Context(), caller)
		if err := s.clearUserStaging(r.Context(), caller); err != nil {
			if errors.Is(err, errStagingBusy) {
				writeImportRefusal(w, http.StatusServiceUnavailable, importRefusalBusy, "staging is busy; try again")
				return
			}
			s.writeImportError(w, "clear staging for "+caller, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"accepted": true})
		return
	}
	if rest == "duplicates" {
		s.serveDuplicates(w, r, caller)
		return
	}
	if rest == "ask-access" {
		s.serveAccessRequest(w, r, caller)
		return
	}
	id, action, _ := strings.Cut(rest, "/")
	job, ok := s.ownJob(w, r, caller, id)
	if !ok {
		return
	}
	switch action {
	case "":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		writeJSON(w, http.StatusOK, job)
	case "heartbeat", "staged", "upload-failed", "remove":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.stagingAction(w, r, job, action)
	case "cancel":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.cancel(w, r, job)
	case "retry":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		s.retry(w, r, job)
	default:
		http.NotFound(w, r)
	}
}

func (s *importService) caller(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller := appapi.UserID(r.Context())
	if caller == "" {
		s.logf("imports: missing caller identity on %s %s — refusing to answer", r.Method, r.URL.Path)
		writeJSONError(w, http.StatusBadGateway, "no verified caller identity")
		return "", false
	}
	return caller, true
}

// ownJob answers 404 for an id that does not exist OR belongs to someone else —
// the same non-disclosure every insights/<id> route makes.
func (s *importService) ownJob(w http.ResponseWriter, r *http.Request, caller, id string) (ImportJob, bool) {
	job, ok, err := s.rt.store.ImportJob(r.Context(), id)
	if err != nil {
		s.writeImportError(w, "read job "+id, err)
		return ImportJob{}, false
	}
	if !ok || job.CreatedBy != caller {
		http.NotFound(w, r)
		return ImportJob{}, false
	}
	return job, true
}

func (s *importService) list(w http.ResponseWriter, r *http.Request, caller string) {
	s.watchers.saw(caller)
	jobs, err := s.rt.store.ImportJobsFor(r.Context(), caller)
	if err != nil {
		s.writeImportError(w, "list imports", err)
		return
	}
	if s.reconcileDueUploads(r.Context(), caller, jobs) {
		jobs, err = s.rt.store.ImportJobsFor(r.Context(), caller)
		if err != nil {
			s.writeImportError(w, "list imports after upload reconciliation", err)
			return
		}
	}
	setImportQueuePositions(jobs, s.runningIDs())
	// The size limit rides along so the browser can skip a file that is too
	// large before uploading it.
	writeJSON(w, http.StatusOK, map[string]any{"imports": jobs, "max_file_bytes": s.rt.importMaxFileBytes()})
}

// importCreateRequest serves two calls. With prepare, it REGISTERS uploads: one
// row per file, with the source name, the expected size and the sharing the
// importer chose — that choice is final from here on. Without prepare, it
// SUBMITS registered uploads whose bytes have landed: a file then names only
// its staged path, and any sharing in the body is refused rather than silently
// ignored, so no client can believe submit decides it.
type importCreateRequest struct {
	Prepare bool `json:"prepare"`
	Files   []struct {
		ExpectedBytes int64             `json:"expectedBytes"`
		StagedPath    string            `json:"stagedPath"`
		SourceName    string            `json:"sourceName"`
		Share         bool              `json:"share"`
		Audience      []importPrincipal `json:"audience"`
		// Kind is "meeting" (the default) or "audio" (#505). An audio upload
		// also carries the title and start the person entered; the start is
		// RFC 3339 UTC and may be left out.
		Kind       string `json:"kind"`
		Title      string `json:"title"`
		RecordedAt string `json:"recordedAt"`
	} `json:"files"`
}

// audioUploadFields checks what an audio upload says about its meeting: a
// title (required, as the meeting is named by it) and, optionally, when it
// started. A portable meeting carries both in its file and may send neither.
func audioUploadFields(kind, title, recordedAt string) (string, string, string, error) {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = importKindMeeting
	}
	title, recordedAt = strings.TrimSpace(title), strings.TrimSpace(recordedAt)
	switch kind {
	case importKindMeeting:
		if title != "" || recordedAt != "" {
			return "", "", "", fmt.Errorf("a title and start are given only for an audio upload")
		}
		return kind, "", "", nil
	case importKindAudio:
	default:
		return "", "", "", fmt.Errorf("unknown import kind %q", kind)
	}
	if title == "" {
		return "", "", "", fmt.Errorf("an audio upload needs a title")
	}
	if len(title) > maxAudioTitleBytes || !utf8.ValidString(title) || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return "", "", "", fmt.Errorf("the title must be plain text of at most %d bytes", maxAudioTitleBytes)
	}
	if recordedAt != "" {
		at, err := time.Parse(time.RFC3339, recordedAt)
		if err != nil || !strings.HasSuffix(recordedAt, "Z") {
			return "", "", "", fmt.Errorf("the start must be RFC 3339 UTC, such as 2026-03-11T09:30:00Z")
		}
		// A day of slack for clocks; a meeting from next week is a typo.
		if at.After(time.Now().Add(24 * time.Hour)) {
			return "", "", "", fmt.Errorf("the start is in the future")
		}
		recordedAt = at.UTC().Format(time.RFC3339)
	}
	return kind, title, recordedAt, nil
}

func (s *importService) create(w http.ResponseWriter, r *http.Request, caller string) {
	var request importCreateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImportRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid import request")
		return
	}
	if len(request.Files) == 0 || len(request.Files) > importBatchLimit {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("an import names between 1 and %d staged files", importBatchLimit))
		return
	}
	batchID := ulid.Make().String()
	jobs := make([]ImportJob, 0, len(request.Files))
	for _, file := range request.Files {
		staged, err := sanitizeStagedImportPath(file.StagedPath)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !request.Prepare && (file.Share || len(file.Audience) > 0 || file.ExpectedBytes != 0 || strings.TrimSpace(file.SourceName) != "" ||
			file.Kind != "" || file.Title != "" || file.RecordedAt != "") {
			writeJSONError(w, http.StatusBadRequest, "sharing and what the file is are decided when the upload is registered; a submit names only staged paths")
			return
		}
		kind, audioTitle, audioRecordedAt, err := audioUploadFields(file.Kind, file.Title, file.RecordedAt)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		sharing := importAudience{Share: file.Share}
		if file.Share {
			for _, principal := range file.Audience {
				kind := strings.TrimSpace(principal.Type)
				id := strings.TrimSpace(principal.ID)
				if _, ok := shareTypeForPrincipal(kind); !ok || id == "" {
					writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid share recipient %q %q", principal.Type, principal.ID))
					return
				}
				sharing.Audience = append(sharing.Audience, importPrincipal{Type: kind, ID: id, Label: strings.TrimSpace(principal.Label)})
			}
		}
		sourceName := strings.TrimSpace(file.SourceName)
		if sourceName == "" {
			sourceName = path.Base(staged)
		}
		if limit := s.rt.importMaxFileBytes(); request.Prepare && file.ExpectedBytes > limit {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":          fmt.Sprintf("%s is larger than %d MiB, the most this server imports", sourceName, limit>>20),
				"error_code":     importRefusalTooLarge,
				"max_file_bytes": limit,
			})
			return
		}
		if request.Prepare && file.ExpectedBytes <= 0 {
			writeJSONError(w, http.StatusBadRequest, "an upload must not be empty")
			return
		}
		state, stagingState := "", ""
		if request.Prepare {
			state, stagingState = importStateUploading, "pending"
		}
		jobs = append(jobs, ImportJob{
			Origin: "upload", State: state, StagingState: stagingState, ExpectedBytes: file.ExpectedBytes,
			ID: ulid.Make().String(), BatchID: batchID, CreatedBy: caller,
			SourceName: sourceName, StagedPath: staged, Sharing: sharing,
			Kind: kind, AudioTitle: audioTitle, AudioRecordedAtUTC: audioRecordedAt,
		})
	}
	lockErr := s.withUserLock(r.Context(), caller, func(ctx context.Context) error {
		if request.Prepare {
			for _, job := range jobs {
				taken, err := s.rt.store.HasImportJobForPath(ctx, caller, job.StagedPath)
				if err != nil {
					s.writeImportError(w, "check staged path "+job.StagedPath, err)
					return nil
				}
				if taken {
					writeImportRefusal(w, 409, importRefusalAddAgain, "staging path already belongs to an upload; add the file again")
					return nil
				}
			}
			if err := s.rt.store.CreateImportJobs(ctx, jobs); err != nil {
				s.writeImportError(w, "create import jobs", err)
				return nil
			}
		} else {
			// A submit queues what prepare registered, with the sharing that was
			// chosen then. Nothing is created here: a path without a registered
			// upload is a client that skipped prepare, not a file to import.
			existing, err := s.rt.store.ImportJobsFor(ctx, caller)
			if err != nil {
				s.writeImportError(w, "list existing imports for submit", err)
				return nil
			}
			for i := range jobs {
				found := false
				for _, old := range existing {
					if old.StagedPath != jobs[i].StagedPath {
						continue
					}
					found = true
					if old.State == importStateUploading || old.State == importStateUploadFailed {
						writeImportRefusal(w, 409, importRefusalAddAgain, "upload is not complete")
						return nil
					}
					if old.State == importStateStaged && (old.ClearedAt != "" || old.StagingState == "removed" || (old.ExpectedBytes > 0 && old.StagingState != "present")) {
						writeImportRefusal(w, 409, importRefusalAddAgain, "staged file was removed; upload the file again")
						return nil
					}
					jobs[i] = old
					break
				}
				if !found {
					writeImportRefusal(w, 409, importRefusalAddAgain, fmt.Sprintf("no registered upload at %s; add the file again", jobs[i].StagedPath))
					return nil
				}
			}
			for i := range jobs {
				if jobs[i].State != importStateStaged {
					// Already queued, running or settled — the submit is a
					// repeat, answered with the row as it is.
					continue
				}
				queued, updatedAt, err := s.rt.store.retryImportJob(ctx, jobs[i].ID)
				if err != nil {
					s.writeImportError(w, "queue staged import "+jobs[i].ID, err)
					return nil
				}
				if queued {
					jobs[i].State = importStateQueued
					jobs[i].Phase = ""
					jobs[i].Error = ""
					jobs[i].ErrorCode = ""
					jobs[i].UpdatedAt = updatedAt
					continue
				}
				current, ok, readErr := s.rt.store.ImportJob(ctx, jobs[i].ID)
				if readErr != nil {
					s.writeImportError(w, "read staged import after no-op queue "+jobs[i].ID, readErr)
					return nil
				}
				if !ok {
					writeImportRefusal(w, 409, importRefusalAddAgain, "staged file was removed; upload the file again")
					return nil
				}
				// Another tab may have queued and finished the import meanwhile,
				// removing its spent staging file as part of completion.
				if current.State != importStateStaged && current.State != importStateUploading && current.State != importStateUploadFailed {
					jobs[i] = current
					continue
				}
				if current.ClearedAt != "" || current.StagingState == "removed" || (current.ExpectedBytes > 0 && current.StagingState != "present") {
					writeImportRefusal(w, 409, importRefusalAddAgain, "staged file was removed; upload the file again")
					return nil
				}
				jobs[i] = current
			}
		}
		// The mutation has committed; read back on a fresh detached deadline
		// and fall back to the in-memory rows so a late timeout never reports
		// a queued or registered upload as failed.
		readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancelRead()
		response := jobs
		if created, err := s.rt.store.ImportJobsFor(readCtx, caller); err != nil {
			s.logf("imports: read back batch %s after commit: %v", batchID, err)
		} else {
			byID := make(map[string]ImportJob, len(created))
			for _, job := range created {
				byID[job.ID] = job
			}
			response = make([]ImportJob, 0, len(jobs))
			for _, job := range jobs {
				if fresh, ok := byID[job.ID]; ok {
					response = append(response, fresh)
				} else {
					response = append(response, job)
				}
			}
		}
		// 202, not 201 with a Location: under AppAPI a Location header turns into a
		// 302 out of the proxy (see modelsHandler), and the dialog polls the
		// collection anyway.
		writeJSON(w, http.StatusAccepted, map[string]any{"batchId": batchID, "imports": response})
		return nil
	})
	if lockErr != nil {
		writeImportRefusal(w, http.StatusServiceUnavailable, importRefusalBusy, "staging is busy; try again")
	}
}

func (s *importService) cancel(w http.ResponseWriter, r *http.Request, job ImportJob) {
	if job.isCLI() {
		writeJSONError(w, http.StatusConflict, importCLIRecovery)
		return
	}
	if job.State == importStateUploading {
		writeImportRefusal(w, 409, importRefusalUploading, "upload is still active")
		return
	}
	if importStateTerminal(job.State) {
		writeJSON(w, http.StatusOK, job)
		return
	}
	if job.State == importStateIndexing {
		writeImportRefusal(w, http.StatusConflict, importRefusalCancelTooLate, "the meeting has already been added and shared; it can no longer be canceled")
		return
	}
	if err := s.rt.store.CancelImportJob(r.Context(), job.ID); err != nil {
		s.writeImportError(w, "cancel import "+job.ID, err)
		return
	}
	s.mu.Lock()
	if cancelRun := s.running[job.ID]; cancelRun != nil {
		cancelRun()
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
}

func (s *importService) retry(w http.ResponseWriter, r *http.Request, job ImportJob) {
	current, ok, err := s.rt.store.ImportJob(r.Context(), job.ID)
	if err != nil {
		s.writeImportError(w, "read import for retry "+job.ID, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	job = current
	if job.isCLI() {
		writeJSONError(w, http.StatusConflict, importCLIRecovery)
		return
	}
	if job.State != importStateFailed && job.State != importStateCanceled && job.State != importStateStaged &&
		job.State != importStateUploading && job.State != importStateUploadFailed {
		// Already queued, running or done (even if completion already deleted
		// its spent staging file).
		writeJSON(w, http.StatusOK, job)
		return
	}
	if job.ClearedAt != "" || job.StagingState == "removed" || (job.ExpectedBytes > 0 && job.StagingState != "present") {
		writeImportRefusal(w, 409, importRefusalAddAgain, "staged file was removed; upload the file again")
		return
	}
	if job.State != importStateFailed && job.State != importStateCanceled && job.State != importStateStaged {
		writeJSON(w, http.StatusOK, job)
		return
	}
	// A cancel lands on the row before the worker has let go of the job; a
	// retry in that window would be claimed by the dying run's bookkeeping.
	if s.isRunning(job.ID) {
		writeImportRefusal(w, http.StatusConflict, importRefusalBusy, "cancellation is still finishing; retry in a moment")
		return
	}
	queued, _, err := s.rt.store.retryImportJob(r.Context(), job.ID)
	if err != nil {
		s.writeImportError(w, "retry import "+job.ID, err)
		return
	}
	if !queued {
		after, ok, readErr := s.rt.store.ImportJob(r.Context(), job.ID)
		if readErr != nil {
			s.writeImportError(w, "read import after no-op retry "+job.ID, readErr)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if after.State != importStateFailed && after.State != importStateCanceled && after.State != importStateStaged &&
			after.State != importStateUploading && after.State != importStateUploadFailed {
			writeJSON(w, http.StatusOK, after)
			return
		}
		if after.ClearedAt != "" || after.StagingState == "removed" || (after.ExpectedBytes > 0 && after.StagingState != "present") {
			writeImportRefusal(w, 409, importRefusalAddAgain, "staged file was removed; upload the file again")
			return
		}
		writeJSON(w, http.StatusOK, after)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
}

// sanitizeStagedImportPath accepts only a file directly inside the caller's
// import staging folder. The pull runs as the caller, so this is tidiness and
// legibility, not the access control — that is Nextcloud's.
func sanitizeStagedImportPath(raw string) (string, error) {
	staged := strings.TrimPrefix(strings.TrimSpace(raw), "/")
	dir, name := path.Split(staged)
	if strings.Trim(dir, "/") != importStagingDir || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\\x00\r\n") {
		return "", fmt.Errorf("staged files live directly in %s/", importStagingDir)
	}
	return importStagingDir + "/" + name, nil
}

// --- the worker ---------------------------------------------------------------

func (s *importService) startWorker() {
	rt := s.rt
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		// Uploaded imports resume after process death. Interrupted CLI imports
		// become failures with local-source recovery guidance; the web worker
		// cannot fetch those files. Terminal rows stay terminal.
		if n, err := rt.store.RequeueUnfinishedImports(rt.ctx); err != nil {
			s.logf("import job recovery: %v", err)
		} else if n > 0 {
			s.logf("import job recovery: re-queued %d interrupted import(s)", n)
		}
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			if rt.ctx.Err() != nil {
				return
			}
			s.dispatch()
			select {
			case <-rt.ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

// shareCompletionEvery is how often the completion pass looks for imported
// meetings still waiting to be shared; it runs only while Nextcloud's limit on
// new shares is not holding (ncShareLimit).
var shareCompletionEvery = time.Minute

// startShareCompletion finishes the shares Nextcloud's limit on new shares
// held back when imports were added (#484): once the limit allows, it shares
// each such meeting with those still waiting, oldest import first, and stops
// the pass as soon as the limit holds again. Nobody has to press anything,
// and the importer's row says who is still waiting meanwhile.
func (s *importService) startShareCompletion() {
	rt := s.rt
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		tick := time.NewTicker(shareCompletionEvery)
		defer tick.Stop()
		for {
			select {
			case <-rt.ctx.Done():
				return
			case <-tick.C:
			}
			s.completeWaitingShares(rt.ctx)
		}
	}()
}

// A completion that fails for another reason than the limit (the meeting's
// file moved in Files, Nextcloud answering 5xx) is tried again later and
// later, and given up after shareCompletionTries: those still waiting are then
// recorded as not shared, with the error, so the row stops saying "waiting"
// and nobody spends the share budget on it every minute.
const shareCompletionTries = 8

// shareCompletionBackoff is how long a completion that failed waits before
// its next try: twice as long each time, from shareCompletionEvery, at most an
// hour.
func shareCompletionBackoff(fails int) time.Duration {
	wait := shareCompletionEvery << min(fails, 6)
	return min(wait, time.Hour)
}

type shareCompletionRetry struct {
	fails int
	next  time.Time
}

// completeWaitingShares is one completion pass.
func (s *importService) completeWaitingShares(ctx context.Context) {
	if ncShareLimit.holding() {
		return
	}
	jobs, err := s.rt.store.ImportsWaitingToShare(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.logf("imports: list meetings waiting to be shared: %v", err)
		}
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		retry := s.shareRetries[job.ID]
		s.mu.Unlock()
		if time.Now().Before(retry.next) {
			continue
		}
		waiting, refused, err := s.importer.completeShares(ctx, job)
		if err != nil {
			retry.fails++
			if retry.fails < shareCompletionTries {
				retry.next = time.Now().Add(shareCompletionBackoff(retry.fails))
				s.mu.Lock()
				if s.shareRetries == nil {
					s.shareRetries = map[string]shareCompletionRetry{}
				}
				s.shareRetries[job.ID] = retry
				s.mu.Unlock()
				s.logf("import %s: finish sharing (try %d of %d): %v", job.ID, retry.fails, shareCompletionTries, err)
				continue
			}
			s.logf("import %s: finish sharing failed %d times, giving up: %v", job.ID, retry.fails, err)
			waiting, refused = nil, nil
			for _, principal := range job.Sharing.Waiting {
				refused = append(refused, skippedShare{Type: principal.Type, ID: principal.ID, Reason: "Cassini could not share it: " + err.Error()})
			}
		}
		s.mu.Lock()
		delete(s.shareRetries, job.ID)
		s.mu.Unlock()
		if err := s.rt.store.RecordImportShares(context.Background(), job.ID, waiting, refused); err != nil {
			s.logf("import %s: record sharing: %v", job.ID, err)
			continue
		}
		s.logf("import %s: finished sharing with %d, %d still waiting, %d refused", job.ID, len(job.Sharing.Waiting)-len(waiting)-len(refused), len(waiting), len(refused))
		if len(waiting) > 0 {
			// The limit holds again: the rest wait for the next window.
			return
		}
	}
}

// dispatch gives every caller with queued imports a worker, unless they
// already have one. It runs on the dispatcher goroutine, which holds a
// workerWG count of its own, so adding to the group here is safe.
func (s *importService) dispatch() {
	rt := s.rt
	creators, err := rt.store.queuedImportCreators(rt.ctx)
	if err != nil {
		if rt.ctx.Err() == nil {
			s.logf("import dispatcher: %v", err)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.userWorkers == nil {
		s.userWorkers = map[string]bool{}
	}
	for _, user := range creators {
		if s.userWorkers[user] {
			continue
		}
		s.userWorkers[user] = true
		rt.workerWG.Add(1)
		go s.drainUser(user)
	}
}

// drainUser runs one caller's queued imports, oldest first by when they were
// first queued (a retried import keeps its place), until none are left. A job
// queued after it gives up is picked up by the next dispatch.
func (s *importService) drainUser(user string) {
	rt := s.rt
	defer rt.workerWG.Done()
	defer func() {
		s.mu.Lock()
		delete(s.userWorkers, user)
		s.mu.Unlock()
	}()
	// A job this worker left waiting for disk space stops holding space back
	// from others once the worker moves on from it, whatever the reason.
	var waitingID string
	defer func() { s.stopDiskWait(waitingID) }()
	backoff := importClaimRetryMin
	// wait keeps this worker, so the dispatcher does not start another one a
	// second later, and backs off before the next attempt.
	wait := func() bool {
		select {
		case <-rt.ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, importClaimRetryMax)
		return true
	}
	for rt.ctx.Err() == nil {
		job, ok, err := rt.store.nextQueuedImportFor(rt.ctx, user)
		if err != nil {
			if rt.ctx.Err() != nil {
				return
			}
			s.logf("import worker for %s: %v; trying again in %s", user, err, backoff)
			if !wait() {
				return
			}
			continue
		}
		if !ok {
			return
		}
		if waitingID != job.ID {
			s.stopDiskWait(waitingID)
			waitingID = ""
		}
		outcome := s.runImportJob(job)
		if outcome == importDeferred {
			waitingID = job.ID
		} else {
			s.stopDiskWait(job.ID)
			waitingID = ""
		}
		switch outcome {
		case importNotStarted:
			// The job moved on before this worker claimed it (a cancel), or
			// could not be read: the next dispatch looks again.
			return
		case importClaimFailed, importDeferred:
			s.logf("import %s: trying again in %s", job.ID, backoff)
			if !wait() {
				return
			}
		default:
			backoff = importClaimRetryMin
		}
	}
}

// stopDiskWait drops a job's hold on disk space it was waiting for.
func (s *importService) stopDiskWait(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.diskWaiting, id)
	delete(s.diskNeverFitsSince, id)
	s.mu.Unlock()
}

// runImportJob takes one queued job through a slot to a settled state, and
// reports what became of it.
func (s *importService) runImportJob(job ImportJob) importRunOutcome {
	rt := s.rt
	ctx, cancel := context.WithCancel(rt.ctx)
	defer cancel()
	// Read and register under the lock. cancel() writes the row first and then
	// takes the lock to find the run, so a cancel either lands before this read
	// (and the job is not started) or finds the run registered here (and stops
	// it). The read is one indexed row; holding the lock across it is the price
	// of that ordering.
	s.mu.Lock()
	current, ok, err := rt.store.ImportJob(ctx, job.ID)
	if err != nil || !ok || current.State != importStateQueued {
		s.mu.Unlock()
		if err != nil {
			s.logf("import %s: read before start: %v", job.ID, err)
		}
		return importNotStarted
	}
	if s.running == nil {
		s.running = map[string]context.CancelFunc{}
	}
	s.running[job.ID] = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, job.ID)
		s.mu.Unlock()
	}()

	// Wait for one of the shared slots. The row stays queued meanwhile, so
	// the sheet keeps saying the import is waiting.
	release, err := s.acquireImportSlot(ctx)
	if err != nil {
		s.settleInterrupted(job)
		return importSettled
	}
	defer release()
	// Promise the import its disk space before anything is written. Short of
	// space while other imports run, it gives back its slot and waits for
	// them; short with nothing else running, waiting would not help.
	releaseDisk, verdict, detail := s.reserveImportDisk(job)
	switch verdict {
	case importDiskWait:
		s.logf("import %s: waiting for disk space: %s", job.ID, detail)
		return importDeferred
	case importDiskShort:
		// The sizes are for the administrator's log; the person importing
		// learns only what they can act on.
		s.logf("import %s (%s): not enough free disk space: %s", job.ID, job.SourceName, detail)
		s.saveState(job.ID, importStateFailed, "", importDiskShortMessage)
		s.notifySettled(job, false, importDiskShortMessage)
		return importSettled
	}
	defer releaseDisk()
	// Claim: move the row off queued. If that cannot be written, do not run
	// the import: the row still says queued, and nothing would say otherwise.
	if err := s.setState(job.ID, importStateFetching, "fetching", ""); err != nil {
		s.logf("import %s: claim: %v", job.ID, err)
		return importClaimFailed
	}

	perform := s.perform
	if perform == nil {
		perform = s.performImport
	}
	limit := importTimeLimit(job)
	errTooLong := fmt.Errorf("%s %s", importTimedOutPrefix, limit.Round(time.Minute))
	runCtx, cancelRun := context.WithTimeoutCause(ctx, limit, errTooLong)
	defer cancelRun()
	result, err := perform(runCtx, job)
	// A run that returned a result has put the meeting in Nextcloud: a
	// cancel or shutdown that arrived meanwhile came too late to stop it, so
	// the import is recorded as done rather than canceled or queued again.
	if err != nil && ctx.Err() != nil {
		s.settleInterrupted(job)
		return importSettled
	}
	if err != nil && runCtx.Err() != nil && errors.Is(context.Cause(runCtx), errTooLong) {
		// Its own time limit, not a cancel: a verdict the person can retry.
		// Only a failure is reworded: an import whose last, best-effort step
		// ran out of time still landed, and is recorded as done.
		err = errTooLong
	}
	if err != nil {
		s.logf("import %s (%s): %v", job.ID, job.SourceName, err)
		// Written before the failure, so a failed duplicate never shows
		// without the meeting it duplicates.
		if err := rt.store.SetImportJobDuplicate(context.Background(), job.ID, asDuplicateImport(err)); err != nil {
			s.logf("import %s: record the meeting it duplicates: %v", job.ID, err)
		}
		s.saveState(job.ID, importStateFailed, "", err.Error())
		s.notifySettled(job, false, err.Error())
		return importSettled
	}
	if err := rt.store.SetImportJobProvenance(context.Background(), job.ID, result.Format, result.ContentID, result.SourceRoomID, result.CreatedAtUTC, result.RecordedAtLocal); err != nil {
		s.logf("import %s: persist provenance: %v", job.ID, err)
	}
	// Who is still waiting is written before the row is done, so a done row
	// never shows everyone shared with for a moment; the completion pass
	// reads done rows only.
	// Written every time, empty too, so a re-run after a restart replaces what
	// an interrupted run recorded. Not written, the row is left undone, like a
	// failed outcome below: the startup requeue re-runs the import, which is
	// idempotent, rather than a done row silently dropping who is waiting.
	waiting, refused := deferredShares(result.NotSharedWith), refusedShares(result.NotSharedWith)
	if err := rt.store.RecordImportShares(context.Background(), job.ID, waiting, refused); err != nil {
		s.logf("import %s: record who is not shared with yet: %v", job.ID, err)
		return importSettled
	}
	if err := rt.store.SetImportJobOutcome(context.Background(), job.ID, result.DeliveredName, result.FileID, result.ImportedAtUTC); err != nil {
		s.logf("import %s: persist outcome: %v", job.ID, err)
		return importSettled
	}
	s.logf("import succeeded id=%s source=%q delivered=%s file_id=%d shared_with=%d not_shared_with=%d waiting_for_share_limit=%d searchable=%t",
		job.ID, job.SourceName, result.DeliveredName, result.FileID, result.SharedWith, len(refused), len(waiting), result.SearchIndexed)
	s.notifySettled(job, true, "")
	// The staged copy is spent. Best effort: a leftover costs the caller some
	// quota and is theirs to see; it never fails a landed import.
	if err := s.exapp.davDeleteUserFile(context.Background(), s.client, job.CreatedBy, job.StagedPath); err != nil {
		s.logf("import %s: staged copy not removed (%v)", job.ID, err)
	} else if err := rt.store.MarkImportStagingRemoved(context.Background(), job.ID); err != nil {
		s.logf("import %s: record staged copy removed: %v", job.ID, err)
	}
	return importSettled
}

// settleInterrupted records a run that stopped because its context ended.
// Operator shutdown is not a verdict: the row goes back to queued for the
// recovery requeue. A user cancel has already written the row, and the guard
// inside SetImportJobState keeps any late write from resurrecting it.
func (s *importService) settleInterrupted(job ImportJob) {
	if s.rt.ctx.Err() != nil {
		s.saveState(job.ID, importStateQueued, "", "")
	}
}

// acquireImportSlot waits for one of the shared import slots.
func (s *importService) acquireImportSlot(ctx context.Context) (func(), error) {
	if s.importSlots == nil {
		return func() {}, nil
	}
	return s.importSlots.acquire(ctx)
}

// fetchStaged downloads the caller's staged file to local, abandoning the
// download when less than importFetchMinProgress arrives within
// importFetchIdleTimeout.
func (s *importService) fetchStaged(ctx context.Context, job ImportJob, local string) error {
	idleTimeout, minProgress, poll := importFetchIdleTimeout, importFetchMinProgress, importFetchIdlePoll
	fetchCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	errStalled := fmt.Errorf("%s: less than %d KiB arrived in %s", importStalledPrefix, minProgress>>10, idleTimeout)
	done := make(chan struct{})
	watched := make(chan struct{})
	// Stop the watchdog and wait for it, so it never outlives the download.
	defer func() {
		close(done)
		<-watched
	}()
	go func() {
		defer close(watched)
		// The file appears once headers arrive (those have their own timeout)
		// and grows as the body streams in. Progress counts only once the file
		// has grown by minProgress since the window began.
		var windowSize int64
		windowStart := time.Now()
		tick := time.NewTicker(poll)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-fetchCtx.Done():
				return
			case <-tick.C:
			}
			var size int64
			if info, err := os.Stat(local); err == nil {
				size = info.Size()
			}
			if size-windowSize >= minProgress {
				windowSize, windowStart = size, time.Now()
				continue
			}
			if time.Since(windowStart) >= idleTimeout {
				cancel(errStalled)
				return
			}
		}
	}()
	// The disk promise and the time limit were sized for the declared size,
	// so a staged file replaced by a larger one after it was confirmed is
	// refused rather than downloaded.
	limit := maxImportUploadBytes
	if job.ExpectedBytes > 0 && job.ExpectedBytes < limit {
		limit = job.ExpectedBytes
	}
	_, written, status, err := s.exapp.davDownloadFile(fetchCtx, s.client, job.CreatedBy, job.StagedPath, local, limit)
	if err == nil {
		return nil
	}
	if written > limit {
		return fmt.Errorf("the staged file %s changed after it was uploaded; upload it again", job.StagedPath)
	}
	if errors.Is(context.Cause(fetchCtx), errStalled) && ctx.Err() == nil {
		return errStalled
	}
	if status == http.StatusNotFound {
		return fmt.Errorf("the staged file %s is no longer in your Files", job.StagedPath)
	}
	return fmt.Errorf("fetch the staged file: %w", err)
}

func (s *importService) performImport(ctx context.Context, job ImportJob) (meetingImportResult, error) {
	if job.isCLI() {
		return meetingImportResult{}, fmt.Errorf("%s", importCLIRecovery)
	}
	staging, err := os.MkdirTemp(rtWorkScratchDir(s.rt.cfg.WorkRoot), ".import-fetch-")
	if err != nil {
		return meetingImportResult{}, err
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			s.logf("import %s: remove scratch: %v", job.ID, err)
		}
	}()
	local := filepath.Join(staging, "staged")
	if err := s.fetchStaged(ctx, job, local); err != nil {
		return meetingImportResult{}, err
	}
	audience := make([]sharePrincipal, 0, len(job.Sharing.Audience))
	if job.Sharing.Share {
		for _, principal := range job.Sharing.Audience {
			audience = append(audience, sharePrincipal{Type: principal.Type, ID: principal.ID})
		}
	}
	req := meetingImportRequest{ImportID: job.ID, CreatedBy: job.CreatedBy, LocalPath: local, Audience: audience}
	report := func(state, phase string) { s.saveState(job.ID, state, phase, "") }
	if job.Kind == importKindAudio {
		return s.importer.runAudio(ctx, req, job.AudioTitle, job.AudioRecordedAtUTC, report)
	}
	return s.importer.run(ctx, req, report)
}

func (s *importService) setState(id, state, phase, errText string) error {
	return s.rt.store.SetImportJobState(context.Background(), id, state, phase, errText)
}

// saveState is setState where the caller cannot act on a failure: it is
// logged, never dropped silently. A stale state is corrected by the next
// write or by the startup requeue.
func (s *importService) saveState(id, state, phase, errText string) {
	if err := s.setState(id, state, phase, errText); err != nil {
		s.logf("import %s: save state %s: %v", id, state, err)
	}
}

func (s *importService) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}

// rtWorkScratchDir is where import fetches land: beside the pipeline's own
// scratch, on the volume sized for recordings.
func rtWorkScratchDir(workRoot string) string {
	return workRoot
}
