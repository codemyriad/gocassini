package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"zirmeto-operator/internal/operator/appapi"
)

// GET /status is the admin doctor endpoint (D-363): it answers "is this
// actually installed, proxied, configured, and ready for Talk" without shell
// access. Through the AppAPI proxy it is ADMIN-ACL'd by the
// ^operator\/status\/?$ route in appinfo/info.xml. It reports version/image
// tag, the effective device/model the next build will use and whether that
// device is actually usable,
// Talk backend config presence (booleans only — never secret values), and
// DB/storage health. No check loads a model or transcribes audio. CUDA
// readiness may invoke `nvidia-smi`, so it is singleflighted and cached for a
// short TTL; the record doctor subprocess remains opt-in via /healthz.

const (
	envSTTDevice       = "CASSINI_STT_DEVICE"
	envSTTModel        = "CASSINI_STT_MODEL"
	envSTTCUDACapable  = "CASSINI_STT_CUDA_CAPABLE"
	envNativeBuildInfo = "CASSINI_NATIVE_BUILDINFO"

	envTalkSignalingInternalSecret = "CASSINI_TALK_SIGNALING_INTERNAL_SECRET"

	// signalingInternalSecretHint is the single actionable message shown to
	// admins when the Talk signaling internal secret is missing. It is the one
	// required input for invisible HPB-internal recording — it cannot be
	// auto-provisioned (unlike the recording secret), because an invisible
	// internal signaling client authenticates with the server's shared
	// internalsecret. Surfaced both at startup (run.go) and in /status so the
	// admin learns of it before a recording fails.
	signalingInternalSecretHint = "Talk recording needs CASSINI_TALK_SIGNALING_INTERNAL_SECRET " +
		"(the Talk signaling server's [clients] internalsecret). On Nextcloud AIO, read it with " +
		"`docker exec nextcloud-aio-talk printenv INTERNAL_SECRET`; on a standalone HPB it is the " +
		"[clients] internalsecret in the signaling server config. Save it in Zirmeto → Operator → Doctor → High Performance Backend, or set it in the External Apps deploy " +
		"options, or with `occ app_api:app:register <app> <daemon> --env " +
		"CASSINI_TALK_SIGNALING_INTERNAL_SECRET=<value>`. See docs/exapp-install.md."

	// recordHealthProbeTTL/Timeout throttle the deep /healthz?check=record
	// doctor exec: the endpoint is unauthenticated, so probes are
	// singleflighted, cached briefly, and exec-bounded (D-376).
	recordHealthProbeTTL     = 15 * time.Second
	recordHealthProbeTimeout = 30 * time.Second
	computeReadinessProbeTTL = 10 * time.Second
)

type statusResponse struct {
	Scheduling statusScheduling `json:"scheduling"`
	OK         bool             `json:"ok"`
	// Version is APP_VERSION as injected by AppAPI from the manifest. CI
	// enforces that releases pin info.xml's <image-tag> to the same value,
	// so it doubles as the image tag.
	Version     string        `json:"version,omitempty"`
	ImageTag    string        `json:"image_tag,omitempty"`
	VCSRevision string        `json:"vcs_revision,omitempty"`
	STT         statusSTT     `json:"stt"`
	Talk        statusTalk    `json:"talk"`
	DB          statusCheck   `json:"db"`
	Storage     statusStorage `json:"storage"`
	// RecordingsAccess reports whether the Nextcloud substrate that makes
	// recordings per-participant readable is actually there (D-554). It is the
	// last recorded outcome of provisioning, not a live probe.
	RecordingsAccess statusRecordingsAccess `json:"recordings_access"`
	// RecordedAtMigration is whether past recordings' delivered files still
	// need recordedAtUtc written into them, how far an administrator-started
	// rewrite has got, and what a rewrite does in Nextcloud
	// (recorded_at_migration.go). Informational: it never affects OK.
	RecordedAtMigration recordedAtMigrationStatus `json:"recorded_at_migration"`
	// Topics is topic suggestions' work state, content-free; absent where
	// they cannot run.
	Topics *statusTopics `json:"topics,omitempty"`
}

type statusTopics struct {
	Enabled bool           `json:"enabled"`
	Paused  string         `json:"paused,omitempty"`
	Counts  map[string]int `json:"counts"`
}

// statusRecordingsAccess answers "can this deployment actually restrict a
// recording to its participants". A missing group folder does not stop the
// operator answering requests — it stops anyone seeing their recordings — so
// it has to be asked for rather than noticed.
type statusRecordingsAccess struct {
	// Applicable is false for a standalone operator, which serves no recordings
	// from Nextcloud Files and cannot be broken for want of a substrate.
	Applicable bool `json:"applicable"`
	// PublishSink is reported because an ExApp pinned to the local sink keeps
	// its archive off Nextcloud, which makes a provisioned substrate inert
	// rather than wrong.
	PublishSink string `json:"publish_sink,omitempty"`
	// State is provisioned / degraded / unavailable / not_applicable / unknown
	// (D-585). OK is kept alongside it, derived, so anything that already reads
	// the boolean keeps working.
	State string `json:"state"`
	OK    bool   `json:"ok"`
	// Step names the provisioning step that stopped, in a stable machine-readable
	// form a monitor or a test can key on: "nextcloud_probe", "owner_account",
	// "private_archive", "sharing_api".
	Step   string `json:"step,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Cause is the same failure said in one plain sentence, with no command, no
	// path and no enum name in it (D-759, storage_causes.go). Detail stays as it
	// was: it is the sentence to act on, and it is what the details block of a
	// notice shows. This is what the notice OPENS with, so the first thing an
	// administrator reads is what is wrong rather than which step recorded it.
	// Empty when this build has no sentence for the step.
	Cause string `json:"cause,omitempty"`
	// AdminUser is the account provisioning resolved and acted as. Empty when
	// no administrator could be resolved (Step "nextcloud_probe").
	AdminUser string `json:"admin_user,omitempty"`
	Warning   string `json:"warning,omitempty"`
	// Direct shares are the only recording model. Root names the owner archive.
	Mode      string `json:"mode,omitempty"`
	Root      string `json:"root,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
	// SharingPolicy is whether Nextcloud's sharing settings let Zirmeto share
	// recordings (D-885): the Recording sharing row, for a monitor. Absent
	// until a preflight has evaluated it.
	SharingPolicy *statusSharingPolicy `json:"sharing_policy,omitempty"`
}

type statusSharingPolicy struct {
	State   string `json:"state"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// ShareableGroups are the groups Zirmeto can share through while Nextcloud
	// restricts sharing to group members.
	ShareableGroups []string `json:"shareable_groups,omitempty"`
	CheckedAt       string   `json:"checked_at,omitempty"`
}

type statusSTT struct {
	Device       string `json:"device"`
	Quality      string `json:"quality"`
	ModelID      string `json:"model_id,omitempty"`
	DeviceUsable bool   `json:"device_usable"`
	Detail       string `json:"detail,omitempty"`
	// RuntimeSupportsModel is whether the native sherpa runtime can run the
	// selected model (Parakeet Ultra: the 2.0.1 C API plus the joiner-size TDT
	// detection); absent when the model needs no runtime marker or the probe
	// could not tell.
	RuntimeSupportsModel *bool  `json:"runtime_supports_model,omitempty"`
	Warning              string `json:"warning,omitempty"`
}

type statusTalk struct {
	SecretConfigured                  bool `json:"secret_configured"`
	SignalingInternalSecretConfigured bool `json:"signaling_internal_secret_configured"`
	BackendURLOverrideConfigured      bool `json:"backend_url_override_configured"`
	// SecretSource is where the recording secret came from ("env" | "generated"
	// | "unset"), so an admin can tell a self-generated secret (D-447) from one
	// they injected. Never the secret value itself.
	SecretSource string `json:"secret_source,omitempty"`
	// RecordingBackendURL is the recording_servers server value to register in
	// spreed (the AppAPI proxy base for this ExApp), derived from NEXTCLOUD_URL.
	// Not a secret; empty on standalone/dev deploys where it cannot be derived.
	RecordingBackendURL string `json:"recording_backend_url,omitempty"`
	// SignalingInternalSecretHint is set only when the internal secret is
	// missing: an actionable message telling the admin how to find and set it.
	// Empty when configured, so a healthy status stays quiet.
	SignalingInternalSecretHint string `json:"signaling_internal_secret_hint,omitempty"`
}

// signalingInternalSecretConfigured reports whether the Talk signaling internal
// secret (required for invisible HPB-internal recording) is set.
func (rt *Runtime) signalingInternalSecretConfigured() bool {
	secret, _ := rt.signalingSecret()
	return secret != ""
}

const (
	// The id doctor gives its speech-runtime check. A contract between the two
	// modules, and — unlike the prose markers this replaces — one that cannot
	// be broken by an editing pass.
	speechRuntimeCheckID = "speech.runtime"
)

// probeSpeechRuntime reports whether the active sherpa runtime can run the
// model (doctor's speech.runtime check). It prefers
// probing the recorder binary directly (which evaluates sherpa.GetVersion()),
// falling back to buildinfo metadata if the binary is absent or unexecutable.
// Probing is cached across requests so repeated /status polling does not fork
// doctor subprocesses.
//
// The answer is per model: Parakeet Ultra needs a runtime marker the 110M
// model does not, so a runtime can run one and not the other.
func (rt *Runtime) probeSpeechRuntime(model string) (known bool, ok bool) {
	if rt.speechRuntimeProbe != nil {
		return rt.speechRuntimeProbe()
	}
	bin := strings.TrimSpace(rt.cfg.ZirmetoBin)
	rt.speechRuntimeMu.Lock()
	defer rt.speechRuntimeMu.Unlock()
	// Coalesce concurrent callers and cache unknown results too. Retry after
	// a short TTL so a repaired binary/runtime is detected without a restart.
	if rt.speechRuntimeBin == bin && rt.speechRuntimeModel == model && time.Since(rt.speechRuntimeChecked) < 30*time.Second {
		return rt.speechRuntimeKnown, rt.speechRuntimeOK
	}
	known, ok = rt.doProbeSpeechRuntime(bin, model)
	rt.speechRuntimeBin = bin
	rt.speechRuntimeModel = model
	rt.speechRuntimeKnown = known
	rt.speechRuntimeOK = ok
	rt.speechRuntimeChecked = time.Now()
	return known, ok
}

// doProbeSpeechRuntime asks doctor, which runs with the operator's child
// environment and so checks the selected model, and falls back to the native
// build-info version string checked against this model's markers.
func (rt *Runtime) doProbeSpeechRuntime(bin, model string) (known bool, ok bool) {
	if bin != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// --json, so this reads a CHECK BY ID rather than grepping a sentence.
		//
		// It used to substring-match speechEngineRefActiveMarker against
		// doctor's prose. Those marker constants are declared once in the
		// recorder and again here, in a separate Go module, with nothing
		// enforcing that the two copies agree — so rewording one doctor summary
		// silently cost this probe its answer, with no test and no compile
		// error to catch it (D-798).
		//
		// The id is stable by contract; the summary is free to be reworded.
		cmd := exec.CommandContext(ctx, bin, "doctor", "--target", "build", "--json")
		cmd.WaitDelay = 500 * time.Millisecond
		cmd.Env = rt.childEnv()
		if out, err := cmd.Output(); err == nil || len(out) > 0 {
			var checks []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			if err := json.Unmarshal(out, &checks); err != nil {
				// Left unknown, but not unsaid: a doctor whose document does
				// not parse is a broken contract between the two modules, and
				// silence here would look exactly like "runtime cannot run it".
				rt.logger.Printf("WARNING: could not read doctor --json while probing the speech runtime: %v", err)
			} else {
				for _, check := range checks {
					if check.ID != speechRuntimeCheckID {
						continue
					}
					// warn is how doctor reports a runtime that cannot run
					// the model; ok means it can. Anything else is a doctor
					// this operator does not understand, and is left unknown
					// rather than guessed at.
					switch check.Status {
					case "ok":
						return true, true
					case "warn":
						return true, false
					}
				}
			}
		}
	}
	path := os.Getenv(envNativeBuildInfo)
	if path == "" {
		path = "/opt/zirmeto/lib/zirmeto-native-buildinfo.txt"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return true, runtimeRunsModel(model, string(data))
}

// speechRuntimeWarning says what a runtime that cannot run the selected model
// means: the recorder refuses to load it, so builds fail to transcribe. A
// model with markers (Parakeet Ultra) needs the Zirmeto runtime; any other
// needs only the 2.0.1 C API, which a stock 2.0.1 library has too.
func speechRuntimeWarning(model string) string {
	if modelNeedsRuntimeMarkers(model) {
		name := model
		if strings.Contains(model, "ultra") {
			name = "Parakeet Ultra"
		}
		return name + " needs the Zirmeto sherpa runtime 2.0.1 (sherpa-onnx-go-*/v2 v2.0.1-cassini.1) or later (a stock or older runtime was found); builds with this model will fail to transcribe"
	}
	return model + " needs sherpa runtime 2.0.1 or later (sherpa-onnx-go-*/v2 v2.0.1-cassini.1 ships it; an older runtime was found); builds with this model will fail to transcribe"
}

type statusCheck struct {
	OK     bool   `json:"ok"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type statusStorage struct {
	WorkRoot statusCheck `json:"work_root"`
	SiteRoot statusCheck `json:"site_root"`
}

func (rt *Runtime) statusHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/status" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}

	settings := rt.currentSettings()
	effective := rt.effectiveFor(settings)
	usable, detail := rt.effectiveComputeStatus(settings, effective.Device)
	resp := statusResponse{
		Topics:      rt.topicsStatusBlock(r.Context(), settings.TopicSuggestions.Enabled),
		Scheduling:  rt.schedulingStatus(),
		Version:     strings.TrimSpace(os.Getenv(envAppVersion)),
		VCSRevision: buildVCSRevision(),
		STT: statusSTT{
			Device:       effective.Device,
			Quality:      effective.Quality,
			ModelID:      effective.Model,
			DeviceUsable: usable,
			Detail:       detail,
		},
		Talk: statusTalk{
			SecretConfigured:                  strings.TrimSpace(rt.cfg.TalkSharedSecret) != "",
			SignalingInternalSecretConfigured: rt.signalingInternalSecretConfigured(),
			BackendURLOverrideConfigured:      strings.TrimSpace(rt.cfg.TalkBackendURL) != "",
			SecretSource:                      rt.cfg.TalkSecretSource,
			RecordingBackendURL:               rt.cfg.TalkRecordingBackendURL,
		},
		Storage: statusStorage{
			WorkRoot: storagePathCheck(rt.cfg.WorkRoot),
			SiteRoot: storagePathCheck(rt.cfg.SiteRoot),
		},
		// The RESOLVED sink, not the configured one. cfg.PublishSink is the raw
		// selection and is empty on an ExApp that did not set it — reporting it
		// through publishSinkNameOrDefault would say `local` for a deployment
		// actually delivering to Nextcloud Files, which is exactly backwards for
		// the field an admin uses to decide whether a substrate is expected.
		RecordingsAccess: ncAccessSubstrate.snapshot(rt.resolvedPublishSinkName()),
	}
	if !resp.Talk.SignalingInternalSecretConfigured {
		resp.Talk.SignalingInternalSecretHint = signalingInternalSecretHint
	}
	if isSpeechModel(effective.Model) {
		if known, ok := rt.probeSpeechRuntime(effective.Model); known {
			resp.STT.RuntimeSupportsModel = &ok
			if !ok {
				resp.STT.Warning = speechRuntimeWarning(effective.Model)
			}
		}
	}
	resp.RecordedAtMigration = rt.recordedAtMigrationStatus(r.Context())
	resp.ImageTag = resp.Version
	resp.DB = statusCheck{OK: true, Path: rt.cfg.DBPath}
	if err := rt.store.Ping(r.Context()); err != nil {
		resp.DB.OK = false
		resp.DB.Detail = err.Error()
	}
	// The substrate counts toward health only where it applies. An ExApp whose
	// group folder does not exist is genuinely broken and should say 503; a
	// standalone dev operator must not go 503 for a Nextcloud it never had.
	// Optional speech processing never blocks audio recording or publication.
	resp.OK = resp.DB.OK && resp.Storage.WorkRoot.OK &&
		resp.Storage.SiteRoot.OK && resp.RecordingsAccess.OK

	status := http.StatusOK
	if !resp.OK {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// setupResponse is the USER-readable half of /status: whether this deployment
// can serve recordings at all, and — since D-722 — which of the two AI-backed
// capabilities are configured. Never any of the detail behind either.
//
// /status is ADMIN through the proxy, which is right — it carries the version,
// the resolved administrator, the storage paths and every step name. But that
// left the person who is NOT an administrator with no way to find out that the
// app they are looking at was never finished, and the viewer answered the only
// question they could ask — "show me the meetings" — with `HTTP 502`. Naming a
// misconfiguration is not a privilege: a user who can see that Zirmeto is not
// set up can go and tell someone who can fix it, which is the entire remedy
// available to them.
//
// So this reports the same verdict in the same words, with none of the detail:
// the state, whether it is working, and two booleans for what is configured. No
// step, no administrator, no paths, no versions, no endpoint, no model, no key —
// nothing an unprivileged caller could not have guessed from the app failing in
// front of them.
type setupResponse struct {
	RecordingState string `json:"recording_state,omitempty"`
	// OK is false whenever recordings cannot be served, for any reason.
	OK bool `json:"ok"`
	// State is the recordings_access state verbatim (provisioned / degraded /
	// unavailable / not_applicable / unknown) so the UI branches on the same
	// vocabulary the admin-facing report and the docs already use.
	State string `json:"state"`
	// The public audience hint names the single direct-share model.
	Mode string `json:"mode"`
	// Audience is which share audience the operator is configured to use:
	// "participants" (everyone in the Talk room, the default) or "attendees"
	// (only the people Talk reports in the call). It is public because the
	// viewer's audience chip must say the same thing to every reader.
	Audience string `json:"audience"`
	// Cause is why recordings cannot be served, in one plain sentence (D-759).
	// Empty whenever they can, and empty whenever the honest cause cannot be
	// told without naming an account, a path or an app — the same rule the rest
	// of this struct follows. storage_causes.go holds the table and decides
	// which causes are safe to say here; this route repeats one and adds
	// nothing.
	//
	// A non-administrator is not being asked to fix anything. What the sentence
	// buys them is the difference between "the app is broken" and "somebody is
	// going to have to switch something back on", which is what they will pass
	// on to whoever can act.
	Cause string `json:"cause"`
	// Features is the readiness signal behind every "not configured yet" state
	// in the app (D-722). It rides here rather than on a route of its own
	// because a NEW route only reaches AppAPI at registration time, and whether
	// an in-place upgrade refreshes route declarations is unverified
	// (docs/exapp-update-constraints.md §5a) — a field on an already-declared
	// route costs nothing.
	Features setupFeatures `json:"features"`
	// Sharing is the caller's own view of recording shares (D-885): what is
	// waiting for their acceptance and what could not be shared with them.
	// Computed for the caller alone, by reads that run as them; see
	// pending_shares.go. It rides here for the same reason Features does.
	Sharing setupSharing `json:"sharing"`
}

// setupFeatures answers the two questions every unconfigured state reduces to:
// does an AI endpoint exist at all, and is the summarise step switched on. Both
// are already computed for the admin settings view; the point of repeating them
// here is that /settings/llm is ADMIN, so until now nobody but an administrator
// could find out why the product was quiet about summaries.
//
// One bit each, and deliberately no more: no URL, no model, no key, nothing an
// unprivileged caller could not have inferred from a meeting that never got a
// summary. docs/privacy.md promises nothing leaves this deployment without an
// endpoint configured — a claim the person relying on it should be able to
// check, which takes exactly these two booleans.
type setupFeatures struct {
	// Summaries is true when a recording will be summarised: the step is
	// enabled AND still resolves to a provider. A step pointed at a deleted
	// endpoint is off, whatever it says it is.
	Summaries bool `json:"summaries"`
	// Insights is true when a question asked of a set of meetings will reach an
	// endpoint. That is a weaker condition than Summaries — an insight step
	// switched on with summarising deliberately off satisfies it — but it is
	// NOT "a provider row exists". ChildEnv strips every inherited LLM variable
	// and re-emits only the steps that resolve to a provider, so a configured
	// endpoint no step points at reaches the recorder as nothing at all and
	// `zirmeto-nc insight run` exits "no model endpoint is configured". Promising
	// insights there would have the app offer a question every answer to which
	// is an error (D-719 gave this an answer to read: the insight step falls
	// back to the summary one, so effective.insight is exactly "an insight will
	// reach an endpoint").
	Insights bool `json:"insights"`
}

// setupHandler answers GET <base>/setup for any logged-in Nextcloud user.
//
// Deliberately 200 even when OK is false. /status answers 503 because a monitor
// asking "is this healthy" wants the code; here the caller is a browser asking
// "should I warn that new recordings will fail" — above the archive, which it
// shows either way (D-849) — and it has to read the body to
// tell "Zirmeto is not set up" from "the ExApp is down" — which is exactly what
// a 503 from the proxy in front of it looks like.
func (rt *Runtime) setupHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/setup" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	access := ncAccessSubstrate.snapshot(rt.resolvedPublishSinkName())
	// Read through the same view() the ADMIN settings endpoint serves, rather
	// than off the stored struct: the two answers must not be able to drift,
	// and "the step is on" is not the same fact as "the step will run".
	llm := rt.currentLLMSettings().view()
	// no-store because the answer changes the moment an administrator
	// registers an endpoint, and AppAPI caches a proxied GET for an hour: the
	// viewer re-asks when the Prepare panel opens, and a cached "no AI
	// endpoint" would defeat that (D-749).
	w.Header().Set("Cache-Control", "no-store")
	audience := "participants"
	switch rt.currentSettings().ShareAudience {
	case shareAudienceAttendees:
		audience = "attendees"
	case shareAudienceModerators:
		audience = "moderators"
	}
	writeJSON(w, http.StatusOK, setupResponse{
		// RecordingState is this branch's own addition and is orthogonal to the
		// storage model: it says whether RECORDING is verified to work, which is
		// a different question from who may read what is recorded.
		RecordingState: rt.publicRecordingState(r.Context()),
		OK:             access.OK,
		State:          access.State,
		Mode:           "direct_shares",
		Audience:       audience,
		Cause:          storageUserCauseFor(access.Step),
		Features: setupFeatures{
			Summaries: llm.Effective.Summary != nil,
			Insights:  llm.Effective.Insight != nil,
		},
		Sharing: rt.sharingForCaller(r.Context(), appapi.UserID(r.Context())),
	})
}

// Ping verifies the job store answers queries.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		return fmt.Errorf("job store query: %w", err)
	}
	return nil
}

// effectiveComputeStatus validates the raw persisted override before probing
// the concrete execution device. The CUDA runtime marker gates the GPU path
// only: reporting the whole app unhealthy because the image carries no CUDA is
// what left CPU-only installs unable to transcribe at all (D-702), when CPU
// inference is a supported outcome that needs no GPU probe.
func (rt *Runtime) effectiveComputeStatus(settings STTSettings, device string) (bool, string) {
	if !settings.TranscriptionEnabled {
		return true, "Transcription is off; recordings are available as audio."
	}
	override := strings.ToLower(strings.TrimSpace(settings.DeviceOverride))
	if override == "auto" {
		override = ""
	}
	if !validDeviceOverride(override) {
		return false, fmt.Sprintf("stored device_override %q is not a device this operator can run on; select auto, cpu or cuda", settings.DeviceOverride)
	}
	if isCUDA(device) {
		if capable, detail := imageCUDACapability(); !capable {
			return false, detail
		}
	}
	// The device only. Whether the selected model can run is reported beside
	// it (readiness, /settings/models): a missing optional model must not make
	// the device look broken.
	if rt.computeReadiness != nil {
		return rt.computeReadiness.check(device)
	}
	return rt.computeProbe(device)
}

// imageCUDACapability distinguishes the portable capture image from the CUDA
// image. Hardware visibility alone is insufficient: AppAPI can silently fall
// back from an unavailable -cuda tag to the plain image while still exposing
// the daemon's NVIDIA devices. Without this marker that deployment could pass
// readiness and launch a binary which has no CUDA execution provider.
//
// Every production image sets the marker explicitly. Missing or invalid values
// fail closed: a source/dev build must opt in only when it was actually linked
// with the CUDA execution provider.
func imageCUDACapability() (bool, string) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(envSTTCUDACapable)))
	switch raw {
	case "1", "true", "yes":
		return true, ""
	case "0", "false", "no":
		return false, "the installed portable image does not bundle the CUDA inference runtime; install the matching -cuda image on a GPU deploy daemon to transcribe on the GPU"
	case "":
		return false, fmt.Sprintf("%s is not declared; refusing CUDA inference from an image that may not carry the CUDA execution provider", envSTTCUDACapable)
	default:
		return false, fmt.Sprintf("invalid %s=%q; refusing CUDA inference from an image that may not carry the CUDA execution provider", envSTTCUDACapable, os.Getenv(envSTTCUDACapable))
	}
}

// probeComputeDevice reports whether the configured STT device is usable plus
// an actionable detail message. The CUDA probe checks driver/device-node
// visibility and may run `nvidia-smi -L`; callers cache it so polling cannot
// fan out subprocesses. It never loads a model or transcribes audio (D-363).
func probeComputeDevice(device string) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(device)) {
	case "", "cpu", "auto":
		// The transcribe stack resolves "auto" to cpu; nothing to probe.
		return true, "cpu inference (no GPU required)"
	case "cuda":
		return probeCUDADevice()
	default:
		return false, fmt.Sprintf("unknown CASSINI_STT_DEVICE %q (expected cpu or cuda)", device)
	}
}

func probeCUDADevice() (bool, string) {
	_, driverErr := os.Stat("/proc/driver/nvidia/version")
	deviceNodes, _ := filepath.Glob("/dev/nvidia*")
	if driverErr != nil && len(deviceNodes) == 0 {
		return false, "CASSINI_STT_DEVICE=cuda but no NVIDIA driver (/proc/driver/nvidia/version) or device nodes (/dev/nvidia*) are visible — run the container with GPU access (docker --gpus all, or an AppAPI deploy daemon with the nvidia runtime), or clear device_override=cuda to transcribe on the CPU"
	}
	smi, err := exec.LookPath("nvidia-smi")
	if err != nil {
		// Readiness must not promise what admission will refuse: the resource
		// governor reads free VRAM through nvidia-smi and declines to launch a
		// CUDA build without a trustworthy reading, so an image that cannot run
		// nvidia-smi is not ready for CUDA however visible the driver is.
		return false, "CASSINI_STT_DEVICE=cuda but nvidia-smi is not installed in this image, so free VRAM cannot be measured and no CUDA build will be admitted; install the matching -cuda image, or clear device_override=cuda to transcribe on the CPU"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, smi, "-L").Output()
	if err != nil {
		return false, fmt.Sprintf("CASSINI_STT_DEVICE=cuda but `nvidia-smi -L` failed: %v — the GPU is not usable from this container; fix GPU access, or clear device_override=cuda to transcribe on the CPU", err)
	}
	gpus := strings.TrimSpace(string(out))
	if gpus == "" {
		return false, "CASSINI_STT_DEVICE=cuda but `nvidia-smi -L` lists no GPUs — the GPU is not usable from this container; fix GPU access, or clear device_override=cuda to transcribe on the CPU"
	}
	if line, _, found := strings.Cut(gpus, "\n"); found {
		gpus = line + " (+more)"
	}
	return true, "cuda: " + gpus
}

// logComputeDeviceStatus logs the effective STT device once at startup. A CUDA
// image that cannot see a GPU still says so loudly even though builds now
// proceed on the CPU: the fallback is legitimate but an order of magnitude
// slower, and an operator who deployed the -cuda image on a GPU daemon wants to
// know their GPU went missing (D-363, D-702).
func (rt *Runtime) logComputeDeviceStatus() {
	settings := rt.currentSettings()
	effective := rt.effectiveFor(settings)
	device := effective.Device
	usable, detail := rt.effectiveComputeStatus(settings, device)
	if !usable {
		rt.logger.Printf("ERROR: stt_device %s is not usable: %s", device, detail)
		return
	}
	rt.logger.Printf("stt_device -> %s quality=%s model=%s (%s)", device, effective.Quality, effective.Model, detail)
	if !isCUDA(device) {
		if capable, _ := imageCUDACapability(); capable {
			rt.logger.Printf("WARNING: this image carries the CUDA inference runtime but no NVIDIA device is visible; " +
				"builds will run on the CPU until GPU access is restored")
		}
	}
}

// storagePathCheck verifies a data root exists (creating it if needed) and is
// writable, via a throwaway probe file.
func storagePathCheck(path string) statusCheck {
	check := statusCheck{Path: path}
	if strings.TrimSpace(path) == "" {
		check.Detail = "path is not configured"
		return check
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		check.Detail = err.Error()
		return check
	}
	probe := filepath.Join(path, ".zirmeto-status-probe")
	if err := os.WriteFile(probe, []byte("ok\n"), 0o644); err != nil {
		check.Detail = fmt.Sprintf("not writable: %v", err)
		return check
	}
	_ = os.Remove(probe)
	check.OK = true
	return check
}

// buildVCSRevision returns the embedded git revision when the binary was
// built from a checkout, or "" (e.g. tests).
func buildVCSRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}

// ttlProbe coalesces concurrent runs of an expensive check (singleflight) and
// caches the result for a short TTL. The deep /healthz?check=record path uses
// it so the unauthenticated endpoint cannot fan out doctor subprocesses
// (D-376).
type ttlProbe struct {
	ttl time.Duration
	run func() error

	mu       sync.Mutex
	inflight chan struct{}
	at       time.Time
	err      error
}

// computeStatusProbe is a device-keyed value form of ttlProbe. Device changes
// invalidate the cached result immediately; concurrent status requests for the
// same device share one nvidia-smi-backed probe.
type computeStatusProbe struct {
	ttl time.Duration
	run func(device string) (usable bool, detail string)

	mu       sync.Mutex
	inflight chan struct{}
	device   string
	at       time.Time
	usable   bool
	detail   string
}

func newComputeStatusProbe(ttl time.Duration, run func(string) (bool, string)) *computeStatusProbe {
	return &computeStatusProbe{ttl: ttl, run: run}
}

func (p *computeStatusProbe) check(device string) (bool, string) {
	p.mu.Lock()
	for {
		if p.device == device && !p.at.IsZero() && time.Since(p.at) < p.ttl {
			usable, detail := p.usable, p.detail
			p.mu.Unlock()
			return usable, detail
		}
		if p.inflight == nil {
			break
		}
		wait := p.inflight
		p.mu.Unlock()
		<-wait
		p.mu.Lock()
	}
	done := make(chan struct{})
	p.inflight = done
	p.mu.Unlock()

	usable, detail := p.run(device)

	p.mu.Lock()
	p.device = device
	p.usable = usable
	p.detail = detail
	p.at = time.Now()
	p.inflight = nil
	close(done)
	p.mu.Unlock()
	return usable, detail
}

func newTTLProbe(ttl time.Duration, run func() error) *ttlProbe {
	return &ttlProbe{ttl: ttl, run: run}
}

// check returns the cached result while fresh; otherwise exactly one caller
// runs the probe and concurrent callers wait for that result.
func (p *ttlProbe) check() error {
	p.mu.Lock()
	for {
		if !p.at.IsZero() && time.Since(p.at) < p.ttl {
			err := p.err
			p.mu.Unlock()
			return err
		}
		if p.inflight == nil {
			break
		}
		wait := p.inflight
		p.mu.Unlock()
		<-wait
		p.mu.Lock()
	}
	done := make(chan struct{})
	p.inflight = done
	p.mu.Unlock()

	err := p.run()

	p.mu.Lock()
	p.err = err
	p.at = time.Now()
	p.inflight = nil
	close(done)
	p.mu.Unlock()
	return err
}

// resolvedPublishSinkName is the sink actually in use. The Runtime holds the
// constructed sink; cfg.PublishSink is only the raw selection, which an ExApp
// commonly leaves empty while resolving to nextcloud-files.
func (rt *Runtime) resolvedPublishSinkName() string {
	if rt.publishSink != nil {
		return rt.publishSink.Name()
	}
	return publishSinkNameOrDefault(rt.cfg.PublishSink)
}
