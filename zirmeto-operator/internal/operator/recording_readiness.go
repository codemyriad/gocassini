package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var errRecordingSetup = errors.New("recording setup incomplete")

const readinessTTL = 5 * time.Minute

type readinessCheck struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// Params are the values Message embeds, so the app can word the message in
	// its reader's language from Code and these (D-921), falling back to
	// Message, which stays English for logs, the support bundle and older apps.
	// Where one code has several sentences, `variant` says which; a code that
	// has one sentence and embeds nothing sends none. Values are strings,
	// numbers or lists of strings. Never mutated in place: rows are copied by
	// value and would share the map, so a change assigns a new one.
	Params readinessParams `json:"params,omitempty"`
	// Action is a verb the panel renders as a button. It answers "where do I go
	// to fix this", and only inside the app.
	Action string `json:"action,omitempty"`
	// Steps are the remedy for a check that is not ok, in words (D-798 R0.1).
	// Where the operator can perform the remedy, Repair below carries it and the
	// panel offers a button instead.
	//
	// Action cannot carry this. Plenty of remedies are not a place to navigate
	// to — they are a command to run on a host the app cannot reach, or a
	// sentence naming what to look at. Leaving those in the message told a
	// reader what was wrong and not what to do, which is the failure the
	// existing SetupNotice was built to avoid for storage faults.
	Steps []readinessStep `json:"steps,omitempty"`
	// Repair names something the operator can do about this check ITSELF, which
	// the panel renders as a button, instead of printing a shell line for an
	// administrator to go and run.
	Repair       string `json:"repair,omitempty"`
	Running      bool   `json:"running,omitempty"`
	RepairFailed bool   `json:"repair_failed,omitempty"`
	// Checkable says a probe establishes THIS row, so it can be re-checked on
	// its own. Sent rather than worked out again in the panel: the mapping from
	// row to probe is readinessScopeFor's, and a second copy in TypeScript
	// drifts into a spinner for a probe that never runs, or a button the server
	// refuses.
	Checkable bool `json:"checkable,omitempty"`
	// Docs is where to read about this check, for a fault the operator cannot
	// repair and should not pretend to instruct. A stable URL, not a procedure.
	Docs string `json:"docs,omitempty"`
	// Which probe establishes this row. Rows sharing one are refreshed together
	// by a single check, whichever of them asked for it.
	Probe     string `json:"probe,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
	// Unshared is, on the Recording sharing row, what is currently unshared
	// across the archive (D-885): published meetings Nextcloud would not
	// share with everyone, as a count the panel renders under the message.
	// Carried in every state of that row, because a setting fixed today
	// leaves yesterday's meetings unshared until they are re-shared.
	Unshared *unsharedSummary `json:"unshared,omitempty"`
	// ShareLimited is, on the same row and over the same meetings, how many
	// still have recipients held back by Nextcloud's limit on new shares.
	// Those are not counted as unshared: a re-share reaches them.
	ShareLimited *shareLimitedSummary `json:"share_limited,omitempty"`
}

// readinessStep mirrors SetupNoticeStep, deliberately: the app already renders
// that shape for storage faults, with the commands behind a disclosure so an
// administrator who just wants the button never reads a command line.
//
// ID is stable, so the app can word the step in its reader's language (D-921),
// with Params for the values Label embeds; Label stays the English. Every ID
// the operator and the recorder can send is listed in
// cassini-app/src/operator/doctorCatalog.json (doctor_catalog_test.go).
type readinessStep struct {
	ID       string          `json:"id,omitempty"`
	Label    string          `json:"label"`
	Commands []string        `json:"commands,omitempty"`
	Params   readinessParams `json:"params,omitempty"`
}

// readinessParams are the values a check's message or a step's label embeds.
type readinessParams map[string]any

type recordingSetupState struct {
	InternalSecret string `json:"internal_secret,omitempty"`
	TestRoomURL    string `json:"test_room_url,omitempty"`
	// Who the conversation belongs to, and therefore who can start a recording
	// in it. Stored because Talk will not tell us cheaply, and because a test
	// armed by a different administrator needs a room of their own.
	TestRoomOwner      string `json:"test_room_owner,omitempty"`
	TestStartedAt      string `json:"test_started_at,omitempty"`
	PlaybackJobID      string `json:"playback_job_id,omitempty"`
	PlaybackVerifiedAt string `json:"playback_verified_at,omitempty"`
}

type recordingSetup struct {
	mu         sync.Mutex
	checkMu    sync.Mutex
	loaded     bool
	loadFailed bool
	state      recordingSetupState
	checks     []readinessCheck
	checkedAt  time.Time
	// talkRuns counts Talk probes whose findings were stored. A setup edit
	// clears checks and checkedAt but leaves this alone, which is how the
	// startup retry tells somebody's check from an edit.
	talkRuns   uint64
	hostChecks []readinessCheck
	// probedAt is when each scope last ran, for coalescing duplicate clicks.
	probedAt  map[string]time.Time
	inboundAt time.Time
	probe     func(context.Context, string) ([]readinessCheck, error)
}

type readinessTest struct {
	StartedAt          string `json:"started_at,omitempty"`
	JobID              string `json:"job_id,omitempty"`
	Stage              string `json:"stage,omitempty"`
	State              string `json:"state"`
	Published          bool   `json:"published"`
	PlaybackVerifiedAt string `json:"playback_verified_at,omitempty"`
	ViewerURL          string `json:"viewer_url,omitempty"`
}

type readinessResponse struct {
	State string `json:"state"`
	// RecordingState excludes optional processing and archive findings.
	RecordingState   string           `json:"recording_state"`
	Checks           []readinessCheck `json:"checks"`
	SecretConfigured bool             `json:"secret_configured"`
	SecretSource     string           `json:"secret_source"`
	TestRoomURL      string           `json:"test_room_url"`
	// TestRoomMine says the test conversation belongs to the administrator who
	// asked, and so that Talk will let them start a recording in it.
	//
	// Sent as an answer rather than an owner id because only the request knows
	// who is asking: the panel has no identity of its own, and another
	// administrator's user id is not the panel's business.
	TestRoomMine bool          `json:"test_room_mine"`
	Test         readinessTest `json:"test"`
}

func (rt *Runtime) recordingSetupPath() string {
	return filepath.Join(filepath.Dir(rt.cfg.DBPath), "recording-setup.json")
}

// Caller holds mu. A corrupt store remains an actionable failure, never a
// silent reset of credentials or evidence.
func (rt *Runtime) loadRecordingSetupLocked() {
	s := &rt.recordingSetup
	if s.loaded {
		return
	}
	s.loaded = true
	raw, err := os.ReadFile(rt.recordingSetupPath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || json.Unmarshal(raw, &s.state) != nil {
		s.loadFailed = true
		s.state = recordingSetupState{}
	}
}

func (rt *Runtime) saveRecordingSetupLocked(next recordingSetupState) error {
	path := rt.recordingSetupPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, raw, 0o600); err != nil {
		return err
	}
	rt.recordingSetup.state = next
	rt.recordingSetup.loadFailed = false
	return nil
}

func (rt *Runtime) signalingSecret() (string, string) {
	if secret := strings.TrimSpace(os.Getenv(envTalkSignalingInternalSecret)); secret != "" {
		return secret, "env"
	}
	rt.recordingSetup.mu.Lock()
	defer rt.recordingSetup.mu.Unlock()
	rt.loadRecordingSetupLocked()
	if rt.recordingSetup.state.InternalSecret != "" {
		return rt.recordingSetup.state.InternalSecret, "setup"
	}
	return "", "unset"
}

// The pasted URL supplies the public identity for HPB. OCS probes use the deployment's
// trusted backend, never a host supplied through this API. This supports public
// URLs when AppAPI uses an internal address. The pasted host is never dialed.
func (rt *Runtime) readinessBackendURL() string {
	base := strings.TrimSpace(rt.cfg.TalkBackendURL)
	if base == "" {
		base = strings.TrimSpace(os.Getenv(envNextcloudURL))
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return strings.TrimRight(base, "/")
}

func testRoomToken(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "call" {
		return ""
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	token := parts[len(parts)-1]
	for _, c := range token {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return ""
		}
	}
	return token
}

// appAPIProxyPath is how AppAPI addresses an ExApp through Nextcloud. A URL
// containing it points at Cassini, never at Talk.
const appAPIProxyPath = "/apps/app_api/proxy/"

// talkBackendMisconfigured reports why the configured Talk backend URL cannot
// be one, or "" when it is fine.
//
// CASSINI_TALK_BACKEND_URL is the base the operator calls Talk on. Talk's OWN
// recording configuration needs the opposite direction — the AppAPI proxy URL
// where Talk reaches Cassini — and the two are easy to swap, because both are
// "the Talk backend URL" in conversation.
//
// Swapped, every Talk request goes through the proxy to Cassini itself,
// Nextcloud answers with an HTML 404, nothing parses as OCS, and the probe
// reports "Could not read Talk settings. Check Nextcloud connectivity and TLS"
// — a true sentence whose remedy is a dead end, because connectivity and TLS
// are fine and the request was simply sent to the wrong service. Diagnosed once
// on the demo, from the outside, at the cost of an afternoon.
//
// A path alone is not the tell: Nextcloud legitimately lives under a
// subdirectory. Addressing an ExApp through AppAPI is.
func (rt *Runtime) talkBackendMisconfigured() string {
	_, message := rt.talkBackendURLProblem()
	return message
}

// talkBackendURLProblem is talkBackendMisconfigured with params naming which
// of its two sentences it is, for the app to word (D-921).
func (rt *Runtime) talkBackendURLProblem() (params readinessParams, message string) {
	raw := strings.TrimSpace(rt.cfg.TalkBackendURL)
	if raw == "" {
		return nil, ""
	}
	if u, err := url.Parse(raw); err == nil && strings.Contains(u.Path, appAPIProxyPath) {
		return readinessParams{"variant": "app_api_proxy"}, "Cassini's configured Talk backend URL addresses Cassini's own AppAPI proxy, so requests for Talk's settings never reach Talk. Clear CASSINI_TALK_BACKEND_URL unless a deployment genuinely needs an override; Talk sends the correct backend URL with each recording request."
	}
	if rt.readinessBackendURL() == "" {
		return readinessParams{"variant": "not_a_base_url"}, "Cassini's configured Talk backend URL is not a usable base URL. It must be a plain http(s) URL with no query or fragment. Clear CASSINI_TALK_BACKEND_URL unless a deployment genuinely needs an override."
	}
	return nil, ""
}

func (rt *Runtime) validTestRoom(raw string) bool {
	return rt.readinessBackendURL() != "" && testRoomToken(raw) != ""
}

func (rt *Runtime) connectionProbeArgs(room string) ([]string, error) {
	base, token := rt.readinessBackendURL(), testRoomToken(room)
	if base == "" || token == "" {
		return nil, errors.New("invalid diagnostic target")
	}
	return []string{"talk-check", "--call", room, "--connect-url", base}, nil
}

func (rt *Runtime) runConnectionProbe(ctx context.Context, room string) ([]readinessCheck, error) {
	args, err := rt.connectionProbeArgs(room)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, rt.cfg.CassiniBin, args...)
	cmd.Env = rt.recordChildEnv()
	// Probe output is a small JSON document; upstream protocol logs stay out of
	// both responses and operator logs because they may contain private details.
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var checks []readinessCheck
	if err := json.Unmarshal(out, &checks); err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return nil, errors.New("empty probe")
	}
	for _, c := range checks {
		if readinessStateRank[c.State] == 0 && c.State != "passed" {
			// Every state the ladder knows, including warn — a probe that TRIED
			// and could not reach something has a finding, not an absence, and
			// rejecting warn here is what forced those outcomes to report
			// themselves as "not verified" (D-798).
			return nil, errors.New("invalid probe state")
		}
	}
	return checks, nil
}

// Host checks, from the recorder (D-798 V2).
//
// Mirrors runConnectionProbe deliberately: same boundary, same discipline —
// stderr discarded because upstream output is not ours to relay, states
// validated on entry, an empty document treated as an error rather than as "no
// problems found". The recorder's own host is the operator's host in the ExApp
// image, so these findings describe the machine this API is served from.
//
// doctor speaks ok/warn/fail. Mapped here at the edge:
//
//	ok    -> passed
//	warn  -> warn        the media host is impaired but still usable
//	fail  -> needs_action
//
// This target checks the media host needed for recording and publication.
// Optional speech-model readiness has its own processing row.
func (rt *Runtime) runDoctorProbe(ctx context.Context) ([]readinessCheck, error) {
	bin := strings.TrimSpace(rt.cfg.CassiniBin)
	if bin == "" {
		return nil, errors.New("no recorder binary configured")
	}
	cmd := exec.CommandContext(ctx, bin, "doctor", "--target", "media", "--json")
	cmd.WaitDelay = 500 * time.Millisecond
	// Doctor checks its working directory for writability and free space.
	// Use the recording volume, which can differ from the image's CWD.
	if rt.cfg.WorkRoot != "" {
		cmd.Dir = filepath.Dir(rt.cfg.WorkRoot)
	}
	// Doctor checks media tools and disk space. It needs the recorder's runtime
	// configuration, but not AppAPI impersonation or Talk credentials.
	cmd.Env = withoutEnv(rt.childEnv(), operatorOnlySecretEnv())
	cmd.Stderr = io.Discard
	// A non-zero exit is how doctor reports `fail`, so the document is still
	// what matters — read it whenever there is one.
	out, err := cmd.Output()
	if len(out) == 0 {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("empty doctor output")
	}
	var reported []struct {
		ID      string          `json:"id"`
		Status  string          `json:"status"`
		Summary string          `json:"summary"`
		Advice  string          `json:"advice"`
		Params  readinessParams `json:"params"`
	}
	if err := json.Unmarshal(out, &reported); err != nil {
		return nil, err
	}
	if len(reported) == 0 {
		return nil, errors.New("doctor reported no checks")
	}
	byID := make(map[string]readinessCheck, len(reported))
	for _, r := range reported {
		state := ""
		switch r.Status {
		case "ok":
			state = "passed"
		case "warn":
			state = "warn"
		case "fail":
			state = "needs_action"
		default:
			// A doctor this operator does not understand is not evidence that
			// the host is healthy.
			return nil, fmt.Errorf("unknown doctor status %q", r.Status)
		}
		if strings.TrimSpace(r.ID) == "" {
			return nil, errors.New("doctor check with no id")
		}
		check := readinessCheck{
			ID:      "host." + r.ID,
			State:   state,
			Code:    r.ID,
			Message: r.Summary,
			Params:  r.Params,
		}
		// doctor's advice is already the remedy in prose. It becomes a step
		// rather than being appended to the summary, so the message stays the
		// finding and the step stays the fix.
		if state != "passed" && strings.TrimSpace(r.Advice) != "" {
			check.Steps = []readinessStep{hostAdviceStep(r.ID, r.Params, r.Advice)}
		}
		byID[r.ID] = check
	}
	return hostChecklistRows(byID), nil
}

// hostChecklistRows is the small set the checklist shows, out of everything
// doctor reports.
//
// doctor keeps all of it: it is a standalone host diagnostic and its text is a
// shipped format, and ffmpeg or a filling disk is exactly what someone wants
// from a terminal. The panel is a different audience with a different question
// — "is there something here I can act on" — and free space, ffprobe and the
// rest answered it with rows nobody ever acted on.
//
// Surfacing them only when they warn or fail was tried and reverted: a row that
// appears exactly when an administrator can do nothing useful about it is the
// version of this the review removed, not a milder one. If a filling disk should
// raise something, it should raise a row that says what to do about it — not
// ffprobe's presence, reported to somebody who has never heard of ffprobe.
//
// workdir and workdir.writable are one fact to a reader: whether Cassini can
// use its recording volume. They are reported separately because they fail for
// different reasons, which matters to doctor and not to this list, so they
// collapse into one row carrying the worse of the two.
// hostChecklistRowIDs is the host rows the panel shows, in order. Declared once
// so the unchecked placeholder and the probed result cannot disagree about which
// rows exist.
var hostChecklistRowIDs = []string{"host.workdir", "host.tmpdir.writable"}

func hostChecklistRows(byID map[string]readinessCheck) []readinessCheck {
	var rows []readinessCheck
	if row, ok := worseOf(byID["workdir"], byID["workdir.writable"]); ok {
		row.ID, row.Code = "host.workdir", "workdir"
		rows = append(rows, row)
	}
	if row, ok := byID["tmpdir.writable"]; ok {
		row.Code = "tmpdir.writable"
		rows = append(rows, row)
	}
	return rows
}

// hostAdviceStep is doctor's advice as a step, with an id for the app to word
// it by (D-921). The id follows from which finding doctor made; advice for a
// finding the panel does not show, or from a doctor that sent no variant,
// keeps no id and stays English.
func hostAdviceStep(doctorID string, params readinessParams, advice string) readinessStep {
	variant, _ := params["variant"].(string)
	path := readinessParams{"path": params["path"]}
	switch {
	case variant == "not_accessible":
		return readinessStep{ID: "create_directory", Label: advice, Params: path}
	case variant == "not_a_directory":
		return readinessStep{ID: "replace_with_directory", Label: advice, Params: path}
	case variant == "not_writable" && doctorID == "workdir.writable":
		return readinessStep{ID: "fix_workdir_permissions", Label: advice}
	case variant == "not_writable" && doctorID == "tmpdir.writable":
		return readinessStep{ID: "fix_tmpdir", Label: advice}
	}
	return readinessStep{Label: advice}
}

// worseOf returns whichever check reports the worse news, so a collapsed row
// never reads better than its worst half. An absent check is not evidence of
// health, so it simply yields to the one that is present.
func worseOf(a, b readinessCheck) (readinessCheck, bool) {
	switch {
	case a.ID == "" && b.ID == "":
		return readinessCheck{}, false
	case a.ID == "":
		return b, true
	case b.ID == "":
		return a, true
	}
	if readinessStateRank[b.State] > readinessStateRank[a.State] {
		return b, true
	}
	return a, true
}

// Coalesce concurrent checks and put a ceiling on network/process work. GET
// reports cached host and connection findings; only startup and explicit
// checks launch these probes. Aged findings keep their verdict and timestamp.
func (rt *Runtime) checkRecordingReadiness(ctx context.Context) {
	rt.checkRecordingReadinessScoped(ctx, allReadinessScopes())
}

// checkRecordingReadinessScoped runs the probes the scope names, and only those.
//
// Coalesce concurrent checks and put a ceiling on network/process work. GET
// reports cached findings; only an explicit check launches these probes. Aged
// findings keep their verdict and timestamp.
//
// Each probe is coalesced under its own name rather than one window over the
// whole run, so retrying the host does not silently skip a storage check
// somebody asked for a second later.
func (rt *Runtime) checkRecordingReadinessScoped(ctx context.Context, scope readinessScope) {
	if scope.empty() {
		return
	}
	s := &rt.recordingSetup
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	rt.runReadinessProbesLocked(ctx, scope)
}

// runReadinessProbesLocked is checkRecordingReadinessScoped's body. Caller
// holds checkMu.
func (rt *Runtime) runReadinessProbesLocked(ctx context.Context, scope readinessScope) {
	s := &rt.recordingSetup
	s.mu.Lock()
	rt.loadRecordingSetupLocked()
	room, probe := s.state.TestRoomURL, s.probe
	s.mu.Unlock()
	if probe == nil {
		probe = rt.runConnectionProbe
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	started := time.Now()

	if scope.storage && rt.resolvedPublishSinkName() == publishSinkNextcloudFiles && s.beginProbe("storage", started) {
		if cfg, err := LoadExAppConfig(); err == nil && cfg.Active {
			cfg.preflightDirectShares(ctx, rt.logger)
		}
	}

	if scope.host && s.beginProbe("host", started) {
		// Probe the media host once per explicit check and retain its verdict
		// with the time it was checked.
		hostCtx, hostCancel := context.WithTimeout(ctx, 3*time.Second)
		host, hostErr := rt.runDoctorProbe(hostCtx)
		hostCancel()
		hostAt := time.Now().UTC().Format(time.RFC3339)
		if hostErr != nil {
			host = []readinessCheck{{
				ID: "host", State: "warn", Code: "host_checks_unavailable",
				Message: "Cassini could not check disk space and ffmpeg on the recording volume.",
				Action:  "recheck",
				Steps:   []readinessStep{{ID: "check_media_host", Label: "Check the recorder's media tools and its recording volume, then run the checks again"}},
			}}
		}
		for i := range host {
			host[i].CheckedAt = hostAt
		}
		s.mu.Lock()
		s.hostChecks = host
		s.mu.Unlock()
	}

	if scope.talk && s.beginProbe("talk", started) {
		var checks []readinessCheck
		var roomErr error
		if strings.TrimSpace(rt.cfg.TalkSharedSecret) != "" && rt.talkBackendMisconfigured() == "" && !rt.validTestRoom(room) {
			// The connection check needs a room token. It used to refuse until
			// somebody pasted a room URL into a form, which is the one piece of
			// configuration Cassini can do for itself. Created once and kept,
			// so the test recording below reuses the same conversation.
			if created, createdOwner, err := rt.ensureTestRoom(ctx, room, s.state.TestRoomOwner, ""); err == nil {
				s.mu.Lock()
				next := s.state
				next.TestRoomURL = created
				// Cassini's own provisioning user, when the check made this
				// room itself. Recorded rather than blanked: it is the truth,
				// it still does not match the administrator reading the panel,
				// and it is what lets the room's continued existence be
				// checked below.
				next.TestRoomOwner = createdOwner
				if err := rt.saveRecordingSetupLocked(next); err != nil {
					rt.logger.Printf("ERROR: could not persist the created test room: %v", err)
				}
				s.mu.Unlock()
				room = created
			} else {
				roomErr = err
				rt.logger.Printf("ERROR: could not create a test room for the connection check: %v", err)
			}
		}
		if roomErr != nil {
			checks = append(checks, readinessCheck{
				ID: "talk.discovery", State: "needs_action", Code: "test_room_unavailable",
				Message: "Cassini could not create the conversation it checks the connection with. Check that Talk is installed and that Cassini's account may create conversations.",
				Steps:   []readinessStep{{ID: "enable_talk", Label: "Confirm the Talk app is enabled, then run this check again"}},
			})
		} else if strings.TrimSpace(rt.cfg.TalkSharedSecret) != "" && rt.validTestRoom(room) && rt.talkBackendMisconfigured() == "" {
			var err error
			checks, err = probe(ctx, room)
			if err != nil {
				checks = []readinessCheck{{ID: "talk.discovery", State: "not_verified", Code: "probe_failed", Message: "The connection check did not finish. Check the recorder installation and connectivity, then retry.", Action: "recheck"}}
			}
		}
		// Talk's own signaling mode, read from capabilities. The probe learns the
		// same fact from Talk's recording settings, which needs the recording
		// credential AND a test room — so without this, a deployment failing
		// either never discovers it has no HPB, the one fault that stops
		// recording outright. Appended only when the probe did not get far
		// enough to report it itself.
		if hpb := rt.hpbFinding(ctx); hpb != nil {
			found := false
			for _, c := range checks {
				if c.ID == "talk.hpb" {
					found = true
				}
			}
			if !found {
				checks = append(checks, *hpb)
			}
		}
		// A room Cassini made can be deleted — by an administrator tidying up,
		// or with the whole Talk database. Nothing about the stored URL changes
		// when that happens: it still parses, so validTestRoom still accepts
		// it, and every future check fails against a conversation that is gone
		// with no way back. Forgetting it is what lets the next check make a
		// new one.
		gone := roomIsGone(checks)
		// The probe only reports a missing room when it got far enough to read
		// Talk's recording settings, which needs a High Performance Backend. A
		// room deleted while there was none was therefore never noticed: the
		// panel went on offering a link to it, and arming re-armed the test
		// against a conversation that no longer existed. Asking Talk directly
		// costs one OCS read and does not care about signaling.
		if !gone && !scope.keepTestRoom && rt.validTestRoom(room) {
			s.mu.Lock()
			owner := s.state.TestRoomOwner
			s.mu.Unlock()
			missing, err := rt.testRoomMissing(ctx, room, owner)
			if err != nil {
				rt.logger.Printf("ERROR: could not confirm the test room still exists: %v", err)
			}
			gone = missing
		}
		if gone && !scope.keepTestRoom {
			s.mu.Lock()
			next := s.state
			next.TestRoomURL = ""
			next.TestRoomOwner = ""
			if err := rt.saveRecordingSetupLocked(next); err != nil {
				rt.logger.Printf("ERROR: could not forget the missing test room: %v", err)
			}
			s.mu.Unlock()
			room = ""
		}
		now := time.Now().UTC()
		for i := range checks {
			checks[i].CheckedAt = now.Format(time.RFC3339)
		}
		s.mu.Lock()
		// A configuration edit while the probe was running invalidates its
		// answer. `room` is re-read above when this probe created one, so a
		// self-created room does not look like somebody else's edit.
		if s.state.TestRoomURL == room {
			s.checks = checks
			s.checkedAt = now
			s.talkRuns++
		}
		s.mu.Unlock()
	}

	if scope.archive && s.beginProbe("archive", started) {
		// Listing the archive is a PROPFIND and reading the index is
		// O(archive + index), so it belongs behind an explicit check rather
		// than on the route the panel loads to render.
		rt.recordArchiveCoverage(ctx)
	}
}

func (rt *Runtime) readiness(ctx context.Context) readinessResponse {
	return rt.readinessWithOptional(ctx, true)
}

// The public setup route needs only RecordingState. Optional transcription and
// archive coverage cannot affect that verdict, so ordinary users do not run
// those diagnostics whenever they open the app.
func (rt *Runtime) readinessWithOptional(ctx context.Context, includeOptional bool) readinessResponse {
	secret, source := rt.signalingSecret()
	s := &rt.recordingSetup
	s.mu.Lock()
	rt.loadRecordingSetupLocked()
	state, failed, checkedAt := s.state, s.loadFailed, s.checkedAt
	probes := append([]readinessCheck(nil), s.checks...)
	host := append([]readinessCheck(nil), s.hostChecks...)
	s.mu.Unlock()
	resp := readinessResponse{State: "passed", Checks: []readinessCheck{}, SecretConfigured: secret != "", SecretSource: source, TestRoomURL: state.TestRoomURL}
	add := func(id, state, code, message, action string) {
		resp.Checks = append(resp.Checks, readinessCheck{ID: id, State: state, Code: code, Message: message, Action: action})
	}
	// addWithSteps is for a remedy the app cannot perform on the reader's
	// behalf: a command on a host it cannot reach, or a thing to go and look at.
	addWithSteps := func(id, state, code, message, action string, steps ...readinessStep) {
		resp.Checks = append(resp.Checks, readinessCheck{
			ID: id, State: state, Code: code, Message: message, Action: action, Steps: steps,
		})
	}
	if failed {
		addWithSteps("configuration", "needs_action", "setup_store_unreadable",
			"Cassini could not read its saved recording setup, so its Talk credentials cannot be confirmed.",
			"repair_configuration",
			readinessStep{ID: "restore_setup_store", Label: "Check that Cassini's persistent volume is mounted and writable, then restore recording-setup.json from a backup if it is missing"},
			readinessStep{ID: "reenable_app", Label: "Disable and re-enable Cassini in Nextcloud, which re-runs its setup"})
	}
	access := ncAccessSubstrate.snapshot(rt.resolvedPublishSinkName())
	// Parsed only to tell "a check has run" from "none has". How OLD it is rides
	// on CheckedAt in the response, not on a branch here.
	_, storageTimeErr := time.Parse(time.RFC3339, access.CheckedAt)
	if apiOff, ok := shareAPIDisabledFinding(access); ok {
		// Storage stopped at the share API and the sharing settings say why.
		// The Recording sharing row waits on this one, so this row carries
		// the setting's name and the way out.
		addWithSteps("storage", "needs_action", apiOff.Code, apiOff.Message, "recheck", apiOff.Steps...)
		resp.Checks[len(resp.Checks)-1].Params = apiOff.Params
		resp.Checks[len(resp.Checks)-1].CheckedAt = access.CheckedAt
	} else if !access.Applicable {
		add("storage", "not_verified", "storage_not_probed", "The Nextcloud storage check does not apply to this publish destination. Verify storage with a test recording.", "test_recording")
	} else if ncAccessSubstrate.recordingRefusal() != "" {
		add("storage", "needs_action", "storage_admission_blocked", "Cassini currently blocks recording on its stored storage status. Review the storage details below and check again after repairing them.", "setup_storage")
	} else if storageTimeErr != nil {
		// No parseable timestamp means no storage check has ever run here — an
		// absence, not a verdict (D-798). Age is a separate matter: the branches
		// below report what the last check FOUND and carry CheckedAt so a reader
		// can see how old it is. Expiring a passing check into "not verified"
		// made the resting state of an idle panel indistinguishable from a
		// problem, because nothing re-probes on its own (readiness is a read;
		// only checkRecordingReadiness probes).
		//
		// Safe because this panel reports rather than authorises: admission is
		// decided separately by ncAccessSubstrate.recordingRefusal(), checked
		// above and not bounded by this TTL.
		add("storage", "not_verified", "storage_not_checked", "Nextcloud storage has not been checked yet.", "recheck")
	} else if access.OK {
		// Says what was established, in the reader's terms. "The Nextcloud
		// storage preflight passed" named an internal routine and no fact: the
		// row is green, and a reader still cannot tell what is now known to
		// work. What this check actually proves is the publish destination —
		// the account exists, its recordings folder was created over WebDAV, and
		// the sharing API answers for it — so say that.
		//
		// It no longer ends with "a test recording verifies publication and
		// playback" either. That sentence was this row apologising for what it
		// could not establish, back when no test recording could be run at all.
		// The Test recording row says it now, where a reader can act on it.
		resp.Checks = append(resp.Checks, readinessCheck{ID: "storage", State: "passed", Code: "storage_ready", Message: "Cassini can store recordings in Nextcloud: its own account exists, its recordings folder is writable, and Nextcloud's sharing API answers. Whether its shares are accepted is the Recording sharing check.", CheckedAt: access.CheckedAt})
	} else {
		// Not "below": the button leaves this panel for the Storage section, so
		// a reader told to look down the page looks in the wrong place.
		resp.Checks = append(resp.Checks, readinessCheck{ID: "storage", State: "needs_action", Code: "storage_incomplete", Message: "Cassini cannot store or share recordings in Nextcloud yet. The storage details name the step that failed.", Action: "setup_storage", CheckedAt: access.CheckedAt})
	}
	if access.Applicable {
		// Whether Nextcloud's sharing settings let those shares be made at all
		// (D-885). Waits on the storage row while that one needs attention.
		row := sharingPolicyRow(ncAccessSubstrate.sharingPolicyFinding())
		row.Unshared = rt.unsharedSummaryForRow(ctx)
		row.ShareLimited = rt.shareLimitedSummaryForRow(ctx)
		resp.Checks = append(resp.Checks, row)
	}
	if strings.TrimSpace(rt.cfg.TalkSharedSecret) == "" {
		addWithSteps("talk.handoff", "needs_action", "recording_secret_missing",
			"Cassini has no recording secret. It creates one when it starts and keeps it on its data volume, and that did not succeed.", "",
			readinessStep{ID: "check_data_volume_secret", Label: "Check that Cassini's data volume is mounted and writable: the secret is saved next to its database"},
			readinessStep{ID: "restart_app_new_secret", Label: "Then restart Cassini by disabling and re-enabling it in Nextcloud's apps, which creates the secret again"},
			readinessStep{ID: "set_recording_secret", Label: "Or set one yourself in `CASSINI_TALK_RECORDING_SECRET`, in Cassini's deploy options. A secret set there always wins"})
	}
	if params, refusal := rt.talkBackendURLProblem(); refusal != "" {
		// Ahead of the room check: no room can make this work, and "choose a
		// test room" would send a reader to fix the one thing that is fine.
		add("talk.discovery", "needs_action", "talk_backend_url_invalid", refusal, "")
		resp.Checks[len(resp.Checks)-1].Params = params
	} else if len(probes) == 0 {
		// The message this replaces named both cases — "Previous results have
		// expired OR this process restarted" — while treating them as one. They
		// are different facts: no probe result at all is an absence, whereas an
		// aged one is a finding that happens to be old. Probe results are
		// in-memory only, so a restart genuinely leaves nothing established.
		add("talk.discovery", "not_verified", "connection_not_checked", "The Talk connection has not been checked yet.", "recheck")
	} else {
		// Stamped with when the probe ran, so its age travels with the verdict
		// instead of replacing it.
		probedAt := checkedAt.UTC().Format(time.RFC3339)
		for _, probe := range probes {
			probe.CheckedAt = probedAt
			resp.Checks = append(resp.Checks, probe)
		}
	}
	// The backend row ALWAYS appears. It is the one check that decides whether
	// recording can work at all, and it was the only row with no way to say
	// "nobody has established this": every other row has one — host_not_checked,
	// storage_not_checked, connection_not_checked — while this one simply was
	// not rendered.
	//
	// So it disappeared, and did so at the worst times. Probe findings live in
	// memory only, so a restart leaves none until a check runs; each check
	// replaces the whole set, so one run that cannot establish the backend
	// erases what the last run knew; and the probe reports no backend row at all
	// when it stops earlier in the chain. A reader watching the most important
	// check come and go cannot tell which of those happened — and the rows that
	// depend on it quietly stopped waiting for it, because there was nothing
	// there to wait for.
	if !hasReadinessRow(resp.Checks, "talk.hpb") {
		add("talk.hpb", "not_verified", "hpb_not_checked",
			"Whether Talk has a High Performance Backend has not been established yet, and Cassini can only record through one.",
			"recheck")
	}
	// The credential belongs to that same row. It used to have one of its own,
	// which could only ever report whether a value had been SAVED — and did so
	// as "Passed", on an install where nothing had tried to use it.
	if !failed {
		for i := range resp.Checks {
			if resp.Checks[i].ID == "talk.hpb" {
				mergeCredentialIntoBackend(&resp.Checks[i], secret, source)
			}
		}
	}
	if includeOptional {
		resp.Checks = append(resp.Checks, rt.lastArchiveCoverage())
	}

	// Host findings lead so a full disk can explain a storage failure. GET
	// never launches the media doctor subprocess.
	if len(host) == 0 {
		// The SAME rows a check produces, unchecked — not one row standing in
		// for them. A placeholder with its own id renamed itself on the first
		// check: "Recording host" became "Recording volume" and "Temporary
		// space", which reads as a row changing identity rather than a verdict
		// arriving. A row keeps its name and changes its state; that is the
		// whole point of the ladder.
		host = make([]readinessCheck, 0, len(hostChecklistRowIDs))
		for _, id := range hostChecklistRowIDs {
			host = append(host, readinessCheck{
				ID: id, State: "not_verified", Code: "host_not_checked",
				Message: "Not checked yet.", Action: "recheck",
			})
		}
	}
	resp.Checks = append(host, resp.Checks...)
	resp.Test = rt.readinessTest(ctx, state)
	// Before suppression, so the test row waits on its chain like any other.
	resp.Checks = append(resp.Checks, rt.testRecordingRow(resp.Test))
	sortReadinessRows(resp.Checks)
	suppressBlockedRows(resp.Checks)
	for i := range resp.Checks {
		// A blocked row is not checkable. A probe behind it exists, but running
		// it cannot succeed while its prerequisite is unmet, so offering a
		// Check button invites a reader to press something that will fail.
		resp.Checks[i].Checkable = resp.Checks[i].Code != "check_blocked" &&
			!readinessScopeFor([]string{resp.Checks[i].ID}).empty()
		if resp.Checks[i].Checkable {
			resp.Checks[i].Probe = probeNameFor(resp.Checks[i].ID)
		}
	}
	resp.State = worstReadinessState(verdictRows(resp.Checks))
	resp.RecordingState = recordingCapabilityState(resp.Checks)
	return resp
}

// Optional processing and archive coverage deserve their own findings, but
// cannot turn a working audio recorder into a reported recording failure.
func recordingCapabilityState(checks []readinessCheck) string {
	core := make([]readinessCheck, 0, len(checks))
	for _, check := range checks {
		if check.ID == "processing" || strings.HasPrefix(check.ID, "archive.") {
			continue
		}
		// The test is evidence, not a dependency. An install whose every check
		// passes can record; that nobody has yet chosen to prove it by hand
		// must not report the instance as unverified.
		if check.ID == "test" {
			continue
		}
		core = append(core, check)
	}
	return worstReadinessState(core)
}

func hasReadinessRow(checks []readinessCheck, id string) bool {
	for _, check := range checks {
		if check.ID == id {
			return true
		}
	}
	return false
}

// verdictRows are the rows that may lower the instance's verdict.
//
// The test recording is evidence somebody chose to gather, so its ABSENCE says
// nothing about the instance: counting it would leave a fully passing install
// permanently reading "needs verification", with nothing an administrator could
// do about it short of recording something by hand. A test that actually FAILED
// is different — that is a finding, and it counts.
func verdictRows(checks []readinessCheck) []readinessCheck {
	rows := make([]readinessCheck, 0, len(checks))
	for _, check := range checks {
		if check.ID == "test" && check.State != "needs_action" {
			continue
		}
		rows = append(rows, check)
	}
	return rows
}

// worstReadinessState is the instance's worst news, ordered by how much it
// costs to ignore.
//
// `warn` sits between passed and needs_action: something is impaired but the
// thing still works, so it must neither be swallowed into "passed" nor promoted
// into a blocking failure. `not_verified` ranks below warn — nothing has been
// established, which is not the same as having found a problem.
// readinessRowOrder is the order the checklist reads in, declared rather than
// left to whichever order the assembling code happened to append in — which put
// the signaling credential ABOVE the backend it authenticates to, so a reader
// met the credential first and the reason it was not needed second.
//
// The talk rows are a dependency chain: a backend has to exist, then it needs
// its credential, then the connection can be verified. Host findings still lead,
// because a full disk explains a storage failure below it.
var readinessRowOrder = []string{
	"configuration",
	"host", "host.workdir", "host.tmpdir.writable",
	"storage",
	"storage.sharing",
	"talk.hpb",
	"talk.discovery",
	"talk.handoff",
	"test",
	"archive.search",
}

// sortReadinessRows orders in place, stably, leaving any id the list does not
// know at the end in the order it arrived — a new check appears rather than
// disappearing because nobody added it here.
func sortReadinessRows(checks []readinessCheck) {
	rank := func(id string) int {
		for i, known := range readinessRowOrder {
			if known == id {
				return i
			}
		}
		return len(readinessRowOrder)
	}
	sort.SliceStable(checks, func(i, j int) bool {
		return rank(checks[i].ID) < rank(checks[j].ID)
	})
}

// readinessStateRank orders the states by how much it costs to ignore them.
// One table, because two copies would eventually disagree about whether warn
// outranks not_verified.
var readinessStateRank = map[string]int{"passed": 0, "not_verified": 1, "warn": 2, "needs_action": 3}

func worstReadinessState(checks []readinessCheck) string {
	worst := "passed"
	rank := readinessStateRank
	for _, c := range checks {
		if rank[c.State] > rank[worst] {
			worst = c.State
		}
	}
	return worst
}

func (rt *Runtime) readinessTest(ctx context.Context, setup recordingSetupState) readinessTest {
	result := readinessTest{StartedAt: setup.TestStartedAt, State: "not_started"}
	if setup.TestStartedAt == "" || rt.store == nil {
		return result
	}
	result.State = "waiting_for_talk"
	u, _ := url.Parse(setup.TestRoomURL)
	if u == nil {
		return result
	}
	token := filepath.Base(u.Path)
	var id string
	// Only jobs started through Talk count. An operator-created job bypasses
	// the very handoff this exercise verifies. Pin the first job after arming.
	err := rt.store.db.QueryRowContext(ctx, `SELECT id FROM jobs WHERE room_token=? AND talk_binding IS NOT NULL AND created_at>=? ORDER BY created_at,id LIMIT 1`, token, setup.TestStartedAt).Scan(&id)
	if err != nil {
		return result
	}
	job, err := rt.store.GetJob(ctx, id)
	if err != nil {
		return result
	}
	result.JobID, result.Stage, result.State = id, job.Stage, job.State
	result.Published = job.State == "succeeded" && job.PublishFinishedAt != nil && job.CompletedAt != nil
	if result.Published {
		// Browse is an authenticated application route, never the local artifact path.
		result.ViewerURL = "#meeting=" + url.QueryEscape(id)
		if setup.PlaybackJobID == id {
			result.PlaybackVerifiedAt = setup.PlaybackVerifiedAt
		}
	}
	return result
}

// adminReadiness is the readiness an administrator's own request answers with.
//
// The acting user is only knowable from the request, so the ownership of the
// test room is resolved here rather than inside readiness(), which several
// callers share and which has no request to read.
func (rt *Runtime) adminReadiness(r *http.Request) readinessResponse {
	resp := rt.readiness(r.Context())
	resp.TestRoomMine = rt.testRoomMine(actingUser(r))
	return resp
}

func (rt *Runtime) readinessHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.URL.Path == "/health" && r.Method == http.MethodGet:
	case r.URL.Path == "/health/check" && r.Method == http.MethodPost:
		// No body, or no `only`, runs every probe — what "Run all checks" sends.
		// A body naming rows runs just the probes behind them, so retrying one
		// row costs one probe instead of a whole-archive PROPFIND and a Talk
		// round trip.
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<10))
		if readErr != nil {
			writeJSONError(w, http.StatusBadRequest, "unreadable check request")
			return
		}
		scope := allReadinessScopes()
		if len(bytes.TrimSpace(raw)) > 0 {
			var body struct {
				Only []string `json:"only"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				writeJSONError(w, http.StatusBadRequest, "unreadable check request")
				return
			}
			if len(body.Only) > 0 {
				scope = readinessScopeFor(body.Only)
				if scope.empty() {
					// Refused rather than widened: a button that quietly does
					// far more than it says is worse than one that does not work.
					writeJSONError(w, http.StatusBadRequest, "no requested check is established by a probe")
					return
				}
			}
		}
		rt.checkRecordingReadinessScoped(r.Context(), scope)
	case r.URL.Path == "/health/repair" && r.Method == http.MethodPost:
		// Starts work and reports the checklist as it stands. The run outlives
		// the request — a backfill crosses the whole archive — so the row says
		// it is running and the next read tells you how it went.
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "unreadable repair request")
			return
		}
		switch body.Action {
		case repairBackfillSearch:
			if !rt.canBackfillSearch() {
				writeCodedJSONError(w, http.StatusBadRequest, "reindex_unavailable", "Search re-indexing is available only for Nextcloud recording archives.")
				return
			}
			rt.startSearchBackfill()
		default:
			writeJSONError(w, http.StatusBadRequest, "unsupported repair action")
			return
		}
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "unsupported health operation")
		return
	}
	writeJSON(w, http.StatusOK, rt.adminReadiness(r))
}

func (rt *Runtime) recordingSetupHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPut {
		writeJSONError(w, 405, "method not allowed")
		return
	}
	var body struct {
		InternalSecret *string `json:"internal_secret"`
		TestRoomURL    *string `json:"test_room_url"`
		Action         string  `json:"action"`
		JobID          string  `json:"job_id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
		writeJSONError(w, 400, "invalid recording setup")
		return
	}
	if body.InternalSecret != nil && strings.TrimSpace(os.Getenv(envTalkSignalingInternalSecret)) != "" {
		writeCodedJSONError(w, 409, "secret_managed_by_deployment", "The internal secret is managed by deployment configuration.")
		return
	}
	if body.TestRoomURL != nil && !rt.validTestRoom(strings.TrimSpace(*body.TestRoomURL)) {
		writeCodedJSONError(w, 400, "test_room_url_invalid", "Use a Talk room URL without query parameters. Configure NEXTCLOUD_URL or the Talk backend URL on the server first.")
		return
	}
	if body.Action != "" && body.Action != "arm_test" && body.Action != "confirm_playback" {
		writeJSONError(w, 400, "unknown setup action")
		return
	}
	s := &rt.recordingSetup
	// Serialize edits with probes so a changed credential cannot inherit an old pass.
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.mu.Lock()
	rt.loadRecordingSetupLocked()
	if s.loadFailed {
		s.mu.Unlock()
		writeCodedJSONError(w, 409, "setup_store_needs_restore", "Restore the saved recording setup before making changes.")
		return
	}
	next := s.state
	if body.InternalSecret != nil {
		next.InternalSecret = strings.TrimSpace(*body.InternalSecret)
	}
	if body.TestRoomURL != nil && next.TestRoomURL != strings.TrimSpace(*body.TestRoomURL) {
		next.TestRoomURL = strings.TrimSpace(*body.TestRoomURL)
		next.TestStartedAt = ""
		next.PlaybackJobID = ""
		next.PlaybackVerifiedAt = ""
	}
	if body.Action == "arm_test" {
		// Make one rather than demanding one. The room is the only thing this
		// test ever needed configured, and Cassini can create it — in the name
		// of whoever pressed the button, because Talk's Start recording action
		// belongs to a conversation's moderators and a room created by
		// Cassini's own account leaves an administrator unable to record in it.
		//
		// Unless this request named a room. A caller who supplies one has
		// chosen it deliberately — the installed-ExApp e2e arms the test
		// against the private conversation it is about to record in — and
		// replacing it would point the test at a different room and quietly
		// invalidate what the caller was measuring.
		owner := actingUser(r)
		supplied := body.TestRoomURL != nil && strings.TrimSpace(*body.TestRoomURL) != ""
		if !supplied && (!rt.validTestRoom(next.TestRoomURL) || (owner != "" && next.TestRoomOwner != owner)) {
			created, createdOwner, err := rt.ensureTestRoom(r.Context(), next.TestRoomURL, next.TestRoomOwner, owner)
			if err != nil {
				s.mu.Unlock()
				rt.logger.Printf("ERROR: could not prepare a test room: %v", err)
				writeCodedJSONError(w, 502, "test_room_create_failed", "Cassini could not create a test room in Talk. Check that Talk is installed and reachable, then try again.")
				return
			}
			next.TestRoomURL = created
			next.TestRoomOwner = createdOwner
		} else if supplied {
			// Whose room it is, is unknown — so do not claim it is the
			// caller's, or the next arming would reuse a room they may not be
			// able to moderate.
			next.TestRoomOwner = ""
		}
		next.TestStartedAt = nowUTCString()
		next.PlaybackJobID = ""
		next.PlaybackVerifiedAt = ""
	}
	if body.Action == "confirm_playback" {
		// checkMu keeps setup edits serialized; the database need not block
		// incoming Talk requests or credential reads on mu.
		s.mu.Unlock()
		test := rt.readinessTest(r.Context(), next)
		s.mu.Lock()
		if !test.Published || body.JobID == "" || test.JobID != body.JobID {
			s.mu.Unlock()
			writeCodedJSONError(w, 409, "test_not_published", "The selected Talk test recording has not finished publishing.")
			return
		}
		next.PlaybackJobID = body.JobID
		next.PlaybackVerifiedAt = nowUTCString()
	}
	if err := rt.saveRecordingSetupLocked(next); err != nil {
		s.mu.Unlock()
		writeCodedJSONError(w, 500, "setup_save_failed", "Could not save recording setup on the persistent volume.")
		return
	}
	if body.InternalSecret != nil || body.TestRoomURL != nil {
		s.checkedAt = time.Time{}
		s.checks = nil
		s.inboundAt = time.Time{}
		delete(s.probedAt, "talk")
	}
	s.mu.Unlock()
	writeJSON(w, 200, rt.adminReadiness(r))
}

// Used by both manual and Talk-backed recording admission. Expired or missing
// network evidence is not a permanent veto; the recorder validates on connect.
func (rt *Runtime) recordingConfigurationRefusal(req TriggerRequest) string {
	if req.TalkAuthMode != talkAuthModeHPBInternal {
		return ""
	}
	if refusal := ncAccessSubstrate.recordingRefusal(); refusal != "" {
		return refusal
	}
	secret, _ := rt.signalingSecret()
	rt.recordingSetup.mu.Lock()
	unreadable := rt.recordingSetup.loadFailed
	rt.recordingSetup.mu.Unlock()
	if unreadable && secret == "" {
		return "Cassini could not read its saved recording setup. Ask an administrator to restore recording-setup.json and restart Cassini."
	}
	if secret == "" {
		return "Talk recording needs its signaling internal secret. Open Cassini → Operator → Doctor to configure it."
	}
	if strings.TrimSpace(rt.cfg.TalkSharedSecret) == "" {
		return "Talk recording credentials are unavailable. Open Cassini → Operator → Doctor."
	}
	// Diagnostic results are advisory: the administrator may have repaired
	// Nextcloud or HPB since the probe. The recorder validates the live path.

	return ""
}

// Public callers receive one coarse state. No network calls, account names,
// room URLs, secret source, job ids, or diagnostic details leave this boundary.
func (rt *Runtime) publicRecordingState(ctx context.Context) string {
	// An optional model or an incomplete search index cannot make playable
	// audio appear broken to everyone who opens the app.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return rt.readinessWithOptional(ctx, false).RecordingState
}
