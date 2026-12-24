package operator

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	_ "modernc.org/sqlite"

	"zirmeto-operator/internal/operator/appapi"
)

const (
	defaultBind                  = "0.0.0.0:4000"
	defaultOperatorBasePath      = "/"
	defaultRecordWorkerCount     = 1
	nextcloudTalkProvider        = "nextcloud-talk"
	talkAuthModeGuestParticipant = "guest-participant"
	talkAuthModeHPBInternal      = "hpb-internal"
	defaultTalkAuthMode          = talkAuthModeHPBInternal
)

type Config struct {
	RepoRoot         string
	BindAddr         string
	BasePath         string
	DBPath           string
	WorkRoot         string
	SiteRoot         string
	ZirmetoBin       string
	TalkSharedSecret string
	TalkBackendURL   string
	// TalkSecretSource records where TalkSharedSecret came from ("env" when
	// supplied via flag/env, "generated" when the operator self-generated and
	// persisted it, "unset" when none is available). Resolved at startup by
	// resolveTalkProvisioning (D-447); reported by /status. Not a flag.
	TalkSecretSource string
	// TalkRecordingBackendURL is the recording_servers server value to register
	// in spreed — the AppAPI proxy base for this ExApp, derived from
	// NEXTCLOUD_URL + APP_ID. Empty on standalone/dev deploys. Not a flag.
	TalkRecordingBackendURL string
	MaxRecordWorkers        int
	MaxBuildWorkers         int
	RecordingPriority       bool
	RecordingIdleGrace      time.Duration
	ProcessingPolicy        string
	ProcessingCPUReserve    float64
	ProcessingMemReserveMB  int
	// ModelCacheRoot is independent from image layers and persists in the
	// AppAPI volume (or the operator data root for standalone deployments).
	ModelCacheRoot string
	// TemplatesRoot is the directory custom insight templates live in, one
	// <id>.md file each (D-819). It sits beside the model cache on the AppAPI
	// volume, so a template survives an app update; every child that resolves
	// a workflow receives it as CASSINI_TEMPLATES_DIR.
	TemplatesRoot string
	// DisallowModelDownload forbids model-network acquisition. Local import,
	// runtime checks, activation, and audio-only operation remain available.
	DisallowModelDownload bool
	// APIToken (CASSINI_OPERATOR_API_TOKEN) optionally guards the operator
	// JSON API with bearer auth for standalone deploys; empty disables it
	// and AppAPI-authenticated requests bypass it (D-376).
	APIToken string
	// PublishSink names where published meetings go (publish_sink.go, D-533).
	// Empty means unset, which resolves to the default; a non-empty unknown
	// name is rejected at startup.
	PublishSink string
	// ArtifactRetention is a deprecated compatibility option. Known legacy
	// values are accepted but ignored; Operator → Storage owns retention.
	ArtifactRetention string
}

type Runtime struct {
	// dataOnEphemeralStorage is set once by Run before it listens: the job
	// database, work root or a local site root is on overlay or tmpfs.
	dataOnEphemeralStorage bool

	supportJournal *supportJournal
	supportGate    supportGate
	// requestLog is the operator logger without the support journal tee.
	// Per-request lines carry no diagnostic signal and would dominate it.
	requestLog        *log.Logger
	remoteRetentionMu sync.RWMutex
	remoteRetention   *annotationService
	retention         *retentionConfig
	retentionSweepMu  sync.Mutex
	modelMu           sync.Mutex
	modelCancel       context.CancelFunc
	modelJobID        string
	// recheckJobID is the job recheckEmbeddingModel queued, guarded by
	// modelMu. Its check never waits for memory or for the build gate.
	recheckJobID string
	// modelInventoryCache holds `zirmeto-nc models list` results per device;
	// see cachedModelInventory.
	modelInventoryMu    sync.Mutex
	modelInventoryCache map[string]modelInventoryEntry
	// standInCheckFailed remembers the retired models (id/revision/device)
	// whose runtime check failed when a build wanted one as a stand-in, so a
	// deferred build does not check it again on every retry. A restart, which
	// is what a runtime change takes, forgets it.
	standInMu          sync.Mutex
	standInCheckFailed map[string]bool
	// modelCheckFailed remembers the selected (non-retired) models whose own
	// runtime check failed, by the same key, until one passes. Settings names
	// a stand-in for an installed model only then: one that is merely not
	// checked yet is checked by the next build, which transcribes with it
	// when the check passes.
	modelCheckFailed map[string]bool
	recordingSetup   recordingSetup
	ctx              context.Context
	// cancel stops rt.ctx; workerWG tracks the pipeline worker goroutines
	// NewRuntime spawns (build, publish, requeue dispatch) so Shutdown can
	// await their exit instead of leaving them writing under WorkRoot.
	cancel   context.CancelFunc
	workerWG sync.WaitGroup
	store    *Store
	// searchStore is the disposable full-text index (D-623). Nil when it could
	// not be opened: search degrades, the pipeline does not.
	searchStore *searchStore
	// topics runs topic suggestions; nil where they cannot run. startTopics
	// writes it once, before the operator serves requests. The workers
	// NewRuntime starts run earlier and read it through startedTopics.
	topics   *topicsService
	topicsMu sync.Mutex
	// topicsOpenErr is why topics is nil although topic suggestions could run
	// here: the vectors file did not open.
	topicsOpenErr error
	searchRepair  searchRepairState
	// searchBackfillRun replaces runSearchBackfill (tests only);
	// searchRefillWait is the wait between two attempts of the start-up
	// refill (sleepCtx when nil).
	searchBackfillRun func() (searchBackfillReport, error)
	searchRefillWait  func(ctx context.Context, d time.Duration) bool
	// meetingContentWait is the wait between two passes of the content id
	// backfill (sleepCtx when nil).
	meetingContentWait func(ctx context.Context, d time.Duration) bool
	archiveCoverage    archiveCoverageState
	// meetingMetadata is a disposable description index. Visibility always
	// comes from the caller's current Nextcloud shares, never from these rows.
	meetingMetadata *meetingMetadataStore
	// recordedAtFiles writes recordedAtUtc back into delivered files
	// (recorded_at_files.go); nil where no file can be rewritten.
	// recordingAnchorProbe reads a run bundle's recording.mkv anchors; nil
	// means ffprobe. Tests stub it.
	recordedAtFiles      atomic.Pointer[recordedAtFileWorker]
	recordingAnchorProbe recordingAnchorProbe
	// recordedAtIndexWait is the meeting index backfill's wait between two
	// passes (sleepCtx when nil); recordedAtIndexBeforeStamp, when set (tests
	// only), runs before each entry is stamped; recordedAtBeforeRepublishStamp
	// (tests only) runs after a publish's entry is read, before it is stamped.
	recordedAtIndexWait            func(ctx context.Context, d time.Duration) bool
	recordedAtIndexBeforeStamp     func(row recordedAtIndexRow)
	recordedAtBeforeRepublishStamp func()
	// recordedAtIndexChecked is set once a meeting index pass has completed
	// since this start: from then on the needed count is the enumeration of
	// files to rewrite, not a partial one.
	recordedAtIndexChecked atomic.Bool
	// roomNameRetry backs off reconcile passes per room when its default keeps
	// failing to reach a terminal source, bounding the repeated lineage proofs
	// (full-file digest + CLI exec) for rooms that may never resolve.
	roomNameRetryMu sync.Mutex
	roomNameRetry   map[string]roomNameRetryState
	// annotations is the marks projection (D-737); nil when it could not be
	// opened, in which case writes still commit and only indexing is skipped.
	annotations annotationIndex
	// searchLimiter bounds searches per caller, because each one makes this app
	// talk to Nextcloud on the caller's behalf.
	searchLimiter *searchRateLimiter
	cfg           Config
	logger        *log.Logger
	stdout        io.Writer
	stderr        io.Writer
	recordSlots   chan struct{}
	buildQueue    chan buildTask
	sealQueue     chan sealTask
	publishQueue  chan publishTask
	events        *eventHub
	recordMu      sync.Mutex
	recordJobs    map[string]*recordProcessState
	recordWG      sync.WaitGroup

	// summaryNoticeMu orders a summary's Talk notice after the recording
	// post (#532).
	summaryNoticeMu sync.Mutex

	// eventWebhook is the delivery worker, nil while delivery is off.
	// eventWebhookMu serialises settings changes and guards the fields below.
	eventWebhook   atomic.Pointer[eventWebhook]
	eventWebhookMu sync.Mutex
	// importSlots is how many imports run at once, set from the panel and
	// applied live; importSettingsMu orders its saves (import_settings.go).
	importSlots *importSlotPool
	// importsServed is set once the import routes are mounted; without them
	// the setting is not offered.
	importsServed      bool
	importSettingsPath string
	// importMaxFileMiB is the largest file a new import may be, in MiB; 0
	// means the default (importMaxFileBytes).
	importMaxFileMiB         atomic.Int64
	importSettingsMu         sync.Mutex
	eventWebhookSettings     EventWebhookSettings
	eventWebhookSettingsPath string
	eventWebhookLoadError    string
	eventWebhookCancel       context.CancelFunc
	// eventWebhookStopped is set by Shutdown: no worker is started after it.
	eventWebhookStopped bool
	// eventOutboxPruning is set once the outbox prune loop is running.
	eventOutboxPruning bool

	// buildExecutionMu is the final admission gate around the whole build. The
	// configured worker count may exceed one, but CUDA recognizers and the RAM/
	// VRAM headroom probe are not safely reservable between concurrent workers.
	// Serializing here makes the resource check and ensuing launch atomic with
	// respect to every other build in this operator process.
	buildExecutionMu sync.Mutex
	// modelGateBusy, when set (tests only), is called each time a model job's
	// probe finds buildExecutionMu held and has to wait for it.
	modelGateBusy func()
	// speechModelCheckFailed, when set (tests only), is called with each failed
	// startup speech model check of the model worker, before it retries.
	speechModelCheckFailed func(error)
	// retiredPrunePending asks the model worker to prune retired speech models
	// (requestRetiredPrune).
	retiredPrunePending atomic.Bool
	// recordingBuildsWaiting counts recording builds blocked on
	// buildExecutionMu; an upload's build waits while any are (#505).
	recordingBuildsWaiting atomic.Int32
	priorityMu             sync.Mutex
	// priorityCancels holds the cancel of every running build, so a recording
	// that starts can stop them all where the processing policy says so.
	priorityCancels map[uint64]context.CancelCauseFunc
	// topicCancels holds the cancel of all running topic work, which a
	// recording that starts stops under every policy.
	topicCancels map[uint64]context.CancelCauseFunc
	// topicWaiting counts the topic passes beginTopicWork holds back for a
	// recording; tests wait on it.
	topicWaiting                  atomic.Int32
	priorityNext                  uint64
	lastRecordFinished            time.Time
	autoSampleAt                  time.Time
	autoCanStart, autoCanContinue bool
	autoFreeCPU                   float64
	autoFreeMemMB                 int
	talkRooms                     map[string]*talkRoomState
	talkJobs                      map[string]*talkRoomState
	recordJobFn                   func(context.Context, Job, TriggerRequest) (recordResult, error)
	buildJobFn                    func(context.Context, buildTask) (string, error)
	// buildResourceRetryDelay bounds transient RAM/VRAM retry frequency.
	// Tests shorten it; production uses defaultBuildResourceRetryDelay.
	buildResourceRetryDelay time.Duration
	// maxBuildResourceDeferrals bounds transient retry churn. Permanent
	// conditions block immediately; repeated pressure blocks at this ceiling.
	maxBuildResourceDeferrals int
	// sealJobFn packs one attempt's `.meeting` into its immutable `.opus`
	// (D-583). It is a seam for the same reason buildJobFn and publishJobFn
	// are: tests drive the pipeline without an ffmpeg subprocess.
	sealJobFn    func(context.Context, sealTask) (string, error)
	publishJobFn func(context.Context, publishTask) (string, error)
	// publishSink is where a published meeting is delivered (publish_sink.go,
	// D-533). Exactly one, selected by name; runPublishJob knows nothing about
	// the destination. Never nil — an unset name resolves to the default.
	publishSink publishSink
	// fetchTalkRoomName resolves a Talk room's display name via the
	// Nextcloud OCS API (talk_room_name.go). Nil outside AppAPI deployments;
	// tests stub it. talkRoomNameRetryGap defaults to the package constant;
	// tests shrink it.
	fetchTalkRoomName    talkRoomNameFetcher
	talkRoomNameRetryGap time.Duration
	// talkAudienceRetryGap paces the recording-audience retry ladder
	// (talk_participants.go, D-553). Zero means the package default; tests
	// shrink it.
	talkAudienceRetryGap time.Duration
	// fetchTalkParticipants resolves the room's local share recipients.
	fetchTalkParticipants talkParticipantsFetcher
	// fetchTalkAttendees resolves only the people Talk reports in the call.
	// The operator's "Share recordings with" setting chooses between them.
	fetchTalkAttendees talkParticipantsFetcher
	// fetchTalkModerators resolves only the room's owner and moderators.
	fetchTalkModerators talkParticipantsFetcher
	// recordStopAckGrace and recordStopFinalizeGrace default to the package
	// constants; tests shrink them to exercise stop enforcement quickly.
	recordStopAckGrace      time.Duration
	recordStopFinalizeGrace time.Duration
	// Talk status-callback tuning: a dedicated bounded client (a hung
	// Nextcloud connection must not stall the post-record path, D-352) and a
	// bounded retry schedule. Tests shrink them.
	talkJSONClient  *http.Client
	talkRetryDelays []time.Duration
	// requeueKick nudges the requeue dispatcher to re-scan the DB for
	// queued build/seal/publish rows the channels could not accept (D-367).
	requeueKick chan struct{}
	// sealJobTimeout bounds one `zirmeto-nc pack` run; without it a hung pack
	// wedges the seal worker forever, and nothing behind it can publish
	// (D-583). Tests shrink it.
	sealJobTimeout time.Duration
	// publishJobTimeout bounds one `zirmeto-nc publish` run; without it a hung
	// publish wedges the single publish worker forever (D-367). Tests shrink it.
	publishJobTimeout time.Duration
	// computeProbe reports whether the effective STT device is usable. It takes
	// the device selected from the current in-memory settings snapshot so
	// readiness cannot drift from the policy used by newly spawned builds.
	// Tests stub it.
	computeProbe func(device string) (usable bool, detail string)
	// speakerClock is what the speaker edits surface takes as now: when a
	// refine is queued and how long it has been waiting. Nil means time.Now;
	// tests fix it.
	speakerClock func() time.Time
	// speakerMeetingReading, when set, is called with the meeting bundle the
	// speakers surface is about to read. Tests use it to promote and prune
	// that bundle under the read.
	speakerMeetingReading func(path string)
	// speechRuntimeProbe reports whether the active sherpa runtime can run
	// the selected speech model. Tests stub it.
	speechRuntimeProbe   func() (known bool, ok bool)
	speechRuntimeMu      sync.Mutex
	speechRuntimeBin     string
	speechRuntimeModel   string
	speechRuntimeKnown   bool
	speechRuntimeOK      bool
	speechRuntimeChecked time.Time
	// computeReadiness coalesces and briefly caches the nvidia-smi-backed
	// readiness probe so status polling cannot create a subprocess storm.
	computeReadiness *computeStatusProbe
	// recordHealth throttles the deep /healthz?check=record doctor exec with
	// singleflight + a short TTL cache + an exec timeout, so the unauthenticated
	// health endpoint cannot fan out doctor subprocesses (D-376).
	recordHealth        *ttlProbe
	recordHealthTimeout time.Duration
	// settings is the operator-owned STT policy, injected into every
	// record/build/doctor subprocess. settingsMu guards in-memory reads (at job
	// spawn time) against PUT /settings writes; settingsPath is where it
	// persists, on the same volume as the DB (D-435).
	settingsMu   sync.RWMutex
	settings     STTSettings
	settingsPath string
	// settingsWriteMu serializes every read-modify-write of the STT policy
	// (PUT /settings, the retired-model migration, PUT /settings/topics), so a writer never saves a
	// copy older than another writer's. settingsMu only guards the in-memory
	// copy.
	settingsWriteMu sync.Mutex
	// LLM policy (D-696): persisted beside the STT policy, guarded the same way
	// for job-spawn reads against PUT /settings/llm writes.
	llmMu           sync.RWMutex
	llm             LLMSettings
	llmSettingsPath string
	// templatesMu serialises custom template saves and deletes (D-819): each
	// one writes a file and then re-reads the registry to check it, and two
	// interleaved would check each other's file.
	templatesMu sync.Mutex
	// workflowListing keeps the last parsed `zirmeto-nc insight workflows --json`
	// so a GET does not spawn the recorder each time (D-819).
	workflowListing workflowListingCache
	// storageUsage is an explicitly refreshed, process-local index. GET reads it
	// in constant time; only POST /storage/usage performs filesystem and WebDAV
	// traversal. storageUsageRefreshMu keeps two administrator-triggered scans
	// from running over the same archive at once.
	storageUsageMu        sync.RWMutex
	storageUsageRefreshMu sync.Mutex
	storageUsage          storageUsageResponse
	// detailedStorageUsage combines published roots with retention categories,
	// lifecycle dates and local directory totals. It refreshes independently
	// from the aggregate report.
	detailedStorageUsageMu        sync.RWMutex
	detailedStorageUsageRefreshMu sync.Mutex
	detailedStorageUsage          detailedStorageUsageResponse
	// Protected by detailedStorageUsageRefreshMu; replaced on every rebuild.
	publishedStorageDates map[storageDateKey]string
}

type TriggerRequest struct {
	ProcessingPolicy      *recordingProcessingPolicy `json:"processing_policy,omitempty"`
	RetainVideo           bool                       `json:"retain_video"`
	CaptureMode           string                     `json:"capture_mode,omitempty"`
	Platform              string                     `json:"platform"`
	BaseURL               string                     `json:"baseURL,omitempty"`
	TalkConnectURL        string                     `json:"talkConnectURL,omitempty"`
	RoomToken             string                     `json:"roomToken,omitempty"`
	URL                   string                     `json:"url,omitempty"`
	TalkAuthMode          string                     `json:"talkAuthMode"`
	GuestName             string                     `json:"guestName"`
	DurationSeconds       *int                       `json:"duration,omitempty"`
	StopWhenRoomEmpty     bool                       `json:"stopWhenRoomEmpty"`
	RoomEmptyGraceSeconds float64                    `json:"roomEmptyGrace"`
	StopWhenRoomEmptySet  bool                       `json:"-"`
	RoomEmptyGraceSet     bool                       `json:"-"`
}

type createJobResponse struct {
	ID string `json:"id"`
}

type jobDetailResponse struct {
	Availability artifactAvailability `json:"availability"`
	Job          Job                  `json:"job"`
	Attempts     []JobAttempt         `json:"attempts"`
	// RecordingFileID is the Nextcloud file id of the job's delivered
	// recording, from the meeting metadata index; 0 when it has none (D-825).
	// It is not a grant: the operator page asks Nextcloud, as the signed-in
	// admin, whether they can open it, and links to Files only if they can.
	RecordingFileID int64 `json:"recording_file_id,omitempty"`
	// Sharing is who the published meeting could not be shared with (D-885);
	// absent when no reconciliation was recorded for it.
	Sharing *jobShareOutcome `json:"sharing,omitempty"`
}

func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// A leading non-flag word selects a maintenance command instead of the
	// server. Everything else is the server with flags, as it has always been —
	// the binary's job is to be the operator, and a subcommand is the exception.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "clear-meeting-metadata":
			return runClearMeetingMetadata(ctx, args[1:], stdout, stderr)
		case "import-meeting-metadata":
			return runImportMeetingMetadata(ctx, args[1:], stdout, stderr)
		case importMeetingCommand:
			return runImportMeeting(ctx, args[1:], stdout, stderr)
		case backfillSearchCommand:
			return runBackfillSearch(ctx, args[1:], stdout, stderr)
		case backfillAnnotationsCommand:
			return runBackfillAnnotations(ctx, args[1:], stdout, stderr)
		case topicsEvalCommand:
			return runTopicsEval(ctx, args[1:], stdout, stderr)
		case backfillTopicsCommand:
			return runBackfillTopics(ctx, args[1:], stdout, stderr)
		case topicsExportCommand:
			return runTopicsExport(ctx, args[1:], stdout, stderr)
		case topicsPreviewCommand:
			return runTopicsPreview(ctx, args[1:], stdout, stderr)
		}
		// The topic commands work but are not listed here or in --help while
		// topic suggestions are an unannounced preview (README "Rollout").
		fmt.Fprintf(stderr, "unknown command %q (known commands: import-meeting-metadata, %s, %s, %s)\n",
			args[0], importMeetingCommand, backfillSearchCommand, backfillAnnotationsCommand)
		return 2
	}

	cfg, exitCode, err := loadConfig(args, stderr)
	if err != nil {
		if exitCode == 0 {
			return 0
		}
		fmt.Fprintf(stderr, "%v\n", err)
		return exitCode
	}

	exappCfg, err := LoadExAppConfig()
	if err != nil {
		fmt.Fprintf(stderr, "exapp config: %v\n", err)
		return 1
	}
	cfg.BindAddr = exappCfg.applyToBindAddr(cfg.BindAddr)

	// Take the work-root lock before anything writes to the volume, so a second
	// operator on the same root exits before it can generate a Talk secret.
	unlockRoot, err := lockWorkRoot(cfg.WorkRoot)
	if err != nil {
		fmt.Fprintf(stderr, "work root: %v\n", err)
		return 1
	}
	defer unlockRoot()
	// Then start the support journal, so every startup line below reaches
	// support bundles. requestLog stays stderr-only: NewRuntime gets the plain
	// logger and tees its own operator logger into this journal.
	journal := newSupportJournal(cfg.WorkRoot)
	stderrLog := log.New(stderr, "zirmeto-operator: ", log.LstdFlags)
	logger := log.New(io.MultiWriter(stderr, journal), stderrLog.Prefix(), stderrLog.Flags())

	// Zero-config Talk recording (D-447): generate + persist a recording secret
	// when none was supplied, and derive the backend URL to register in spreed.
	// An explicit CASSINI_TALK_RECORDING_SECRET still wins. The persisted secret
	// lives next to the DB, i.e. on the AppAPI volume, so it survives restart.
	prov := resolveTalkProvisioning(filepath.Dir(cfg.DBPath), cfg.TalkSharedSecret, exappCfg.NextcloudURL, exappCfg.AppID, logger)
	cfg.TalkSharedSecret = prov.Secret
	cfg.TalkSecretSource = prov.SecretSource
	cfg.TalkRecordingBackendURL = prov.BackendURL

	store, err := OpenStore(cfg.DBPath)
	if err != nil {
		logger.Printf("open store: %v", err)
		return 1
	}
	defer store.Close()
	interruptedAt := nowUTCString()
	interrupted, err := store.MarkIncompleteJobsInterrupted(context.Background(), interruptedAt)
	if err != nil {
		logger.Printf("mark interrupted jobs: %v", err)
		return 1
	}
	if interrupted > 0 {
		logger.Printf("startup interrupted_jobs -> %d", interrupted)
	}

	runtime := NewRuntime(ctx, store, cfg, journal, stderrLog, stdout, stderr)
	logger = runtime.logger
	if interrupted > 0 {
		runtime.emitInterruptedAtStartup(interruptedAt)
	}
	exappCfg.supportJournal = runtime.supportJournal
	exappCfg.meetingMetadata = runtime.meetingMetadata
	exappCfg.lifecycle = store
	// Conditional, so a missing store stays a nil interface rather than a
	// non-nil interface around a nil pointer.
	if annotations := runtime.annotationReads(); annotations != nil {
		exappCfg.annotationTitles = annotations
	}
	// Join tracked workers (including startup readiness) before returning or
	// closing the store; callers may release the log writers after Run exits.
	defer runtime.Shutdown()
	runtime.fetchTalkRoomName = exappCfg.talkRoomNameFetcher()
	runtime.fetchTalkParticipants = exappCfg.talkParticipantsFetcher()
	runtime.fetchTalkAttendees = exappCfg.talkAttendeesFetcher()
	runtime.fetchTalkModerators = exappCfg.talkModeratorsFetcher()
	runtime.startRoomNamesWorker()

	// Resolve the publish destination. An explicit name always wins; an unset
	// one is resolved from the deployment shape, and in an ExApp that must be
	// Nextcloud Files — defaulting an ExApp to `local` would silently keep
	// recordings on the app's own volume, which is the exact failure D-549
	// exists to prevent. Non-ExApp deployments keep the local site.
	sinkName := cfg.PublishSink
	if sinkName == "" {
		sinkName = defaultPublishSinkFor(exappCfg)
	}
	if sinkName == publishSinkNextcloudFiles {
		exappCfg.sharePaths = &recordingSharePathCache{}
	}
	sink, err := newPublishSinkFor(sinkName, cfg, exappCfg, runtime, logger)
	if err != nil {
		fmt.Fprintf(stderr, "publish sink: %v\n", err)
		return 1
	}
	runtime.publishSink = sink

	// Only a deployment that actually serves recordings from Nextcloud Files is
	// expected to have a substrate. AppAPI can also run with an ExApp deliberately
	// pinned to `local`; that escape hatch must not report an unhealthy substrate
	// for a destination it serves nothing from.
	//
	// Marked HERE rather than only inside the provisioner so a container that
	// restarts without seeing another enabled edge reports `unknown` instead of
	// passing itself off as a standalone operator with nothing to provision. That
	// makes D-541's restart-convergence gap visible; it does not close it.
	if exappCfg.appAPIActive() && sink.Name() == publishSinkNextcloudFiles {
		ncAccessSubstrate.markApplicable()
	}

	if exappCfg.appAPIActive() && sink.Name() == publishSinkNextcloudFiles {
		exappCfg.onEnabled = func(enabled bool) {
			if enabled {
				exappCfg.preflightDirectShares(runtime.ctx, logger)
			}
		}
	}
	if interrupted > 0 {
		// A restart mid-recording leaves spreed convinced the room is still
		// recording; tell it the recording failed so the room state converges
		// instead of waiting for a moderator's stop click to surface
		// RECORDING_FAILED (D-352/D-362).
		go runtime.NotifyInterruptedTalkRecordings(interruptedAt)
	}

	exappCfg.PublishedDir = cfg.SiteRoot
	exappCfg.PublishSink = sink.Name()
	// The CLI the published routes shell out to is the one loadConfig already
	// resolved and checked is executable (D-717). LoadExAppConfig only seeds it
	// from CASSINI_BIN, because it runs before that value exists; leaving the
	// seed in place would mean a deployment configured with --zirmeto-bin
	// silently does not serve published/meetings-context, and one configured
	// with a relative CASSINI_BIN serves it via a path nothing validated.
	exappCfg.ZirmetoBin = cfg.ZirmetoBin
	// Keep the full storage index warm on fixed five-minute boundaries. This is
	// started after the ExApp configuration is complete because the index may
	// read Nextcloud Files as well as local artifacts.
	runtime.startDetailedStorageUsageRebuilder(exappCfg)
	// The site root counts for support bundles only when it is the publish
	// destination; with Nextcloud Files it holds only legacy content.
	dataEphemeral := warnIfEphemeral(logger, filepath.Dir(cfg.DBPath), cfg.WorkRoot)
	siteEphemeral := warnIfEphemeral(logger, cfg.SiteRoot)
	runtime.dataOnEphemeralStorage = dataEphemeral || (siteEphemeral && sink.Name() == publishSinkLocal)

	runtime.startTopics(exappCfg, logger)
	runtime.refillReplacedSearchIndex()
	runtime.startMeetingContentBackfill(exappCfg)
	runtime.startReadableNamesPass(exappCfg)
	server := &http.Server{
		Handler:           newHTTPHandler(logger, runtime, exappCfg),
		ReadHeaderTimeout: 10 * time.Second,
	}

	listener, err := net.Listen("tcp", cfg.BindAddr)
	if err != nil {
		fmt.Fprintf(stderr, "listen %s: %v\n", cfg.BindAddr, err)
		return 1
	}
	defer listener.Close()
	// One baseline check when the container boots. Not the panel triggering
	// work on load, which is still refused. Two timed re-checks follow it, and
	// neither costs a healthy install a request: the storage-usage tick repeats
	// a storage check that ended "degraded" because Nextcloud did not answer
	// (recheckDegradedStorage), and for the first few minutes the Talk check is
	// retried while it fails for a reason a slow Nextcloud start explains
	// (retryTalkReadinessAfterStartup, readiness_retry.go).
	//
	// Removed earlier on the reading that checks should only run when asked, and
	// restored because a cold operator cannot answer the question the panel
	// exists for. Measured on the local harness after a restart: talk.hpb was
	// absent entirely, so the one fault that stops recording outright was
	// invisible, and talk.authentication reported the signaling secret as
	// REQUIRED — because "not needed, there is no backend" is derived from the
	// probe result, and there was none. A first look was not merely uninformative
	// but wrong.
	//
	// Storage runs first and once, tracked, with the configured ExAppConfig,
	// because the Talk probe acts as the administrator that check resolves
	// (D-541/D-669). The readiness run then skips storage, and it keeps the
	// saved test room: nobody is watching at boot, and Talk answers 404 for a
	// disabled Talk app as well as for a deleted room. Only an administrator's
	// Check again may forget it.
	if exappCfg.Active {
		bootCfg := exappCfg
		runtime.workerWG.Add(1)
		go func() {
			defer runtime.workerWG.Done()
			if sink.Name() == publishSinkNextcloudFiles {
				bootCfg.preflightDirectShares(runtime.ctx, logger)
			}
			scope := allReadinessScopes()
			scope.storage = false
			scope.keepTestRoom = true
			runtime.checkRecordingReadinessScoped(runtime.ctx, scope)
			// Nextcloud may still be starting: try Talk again for a few minutes
			// rather than serve a boot-time failure all day.
			runtime.retryTalkReadinessAfterStartup(runtime.ctx, scope)
		}()
	}

	fmt.Fprintf(stdout, "listening -> http://%s\n", listener.Addr().String())
	logger.Printf("base_path -> %s", cfg.BasePath)
	logger.Printf("db -> %s", cfg.DBPath)
	logger.Printf("work_root -> %s", cfg.WorkRoot)
	logger.Printf("site_root -> %s", cfg.SiteRoot)
	// Report the destination we actually constructed. cfg.PublishSink stays raw
	// (and is commonly empty in an ExApp), so applying the standalone default to
	// it here would misreport the resolved nextcloud-files sink as local.
	logger.Printf("publish_sink -> %s", sink.Name())
	if cfg.ArtifactRetention != "" {
		logger.Printf("artifact-retention / CASSINI_ARTIFACT_RETENTION is deprecated and ignored; configure Operator → Storage (default keep forever)")
	}
	if persistRoot := persistentStorageRoot(); persistRoot != "" {
		logger.Printf("app_persistent_storage -> %s", persistRoot)
	}
	logger.Printf("zirmeto_bin -> %s", cfg.ZirmetoBin)
	logger.Printf("talk_shared_secret_set -> %t (source=%s)", strings.TrimSpace(cfg.TalkSharedSecret) != "", cfg.TalkSecretSource)
	// The signaling internal secret is the one input we cannot self-provision
	// (invisible HPB-internal recording authenticates with it). Surface its
	// absence loudly at startup — not silently at record time — so an admin
	// learns of it before the first recording fails (see docs/exapp-install.md).
	if runtime.signalingInternalSecretConfigured() {
		logger.Printf("talk_signaling_internal_secret_set -> true")
	} else {
		logger.Printf("WARNING: talk_signaling_internal_secret_set -> false: %s", signalingInternalSecretHint)
	}
	if cfg.TalkRecordingBackendURL != "" {
		logger.Printf("talk_recording_backend_url -> %s", cfg.TalkRecordingBackendURL)
	}
	logger.Printf("max_record_workers -> %d", cfg.MaxRecordWorkers)
	logger.Printf("max_build_workers -> %d", cfg.MaxBuildWorkers)
	logger.Printf("operator_api_token_auth -> %t", cfg.APIToken != "")
	// A CUDA image without GPU access must fail loudly, not silently fall
	// back to CPU (D-363).
	runtime.logComputeDeviceStatus()
	if exappCfg.Active {
		logger.Printf("exapp_appapi -> active (app_id=%s app_version=%s)", exappCfg.AppID, exappCfg.AppVersion)
	} else {
		logger.Printf("exapp_appapi -> inactive (APP_SECRET unset)")
	}
	if exappCfg.ViewerDist != "" {
		logger.Printf("exapp_viewer_dist -> %s", exappCfg.ViewerDist)
	}

	serveErrCh := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- err
			return
		}
		serveErrCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(stderr, "shutdown server: %v\n", err)
			return 1
		}
		if err := <-serveErrCh; err != nil {
			fmt.Fprintf(stderr, "serve: %v\n", err)
			return 1
		}
		// The operator is the container's main process: returning while a
		// record job is still finalizing would SIGKILL the recorder
		// mid-compose and destroy the recording (D-350). In-flight stops are
		// enforced per process, so this wait is bounded.
		if !runtime.WaitForRecordJobs(recordShutdownWait) {
			logger.Printf("shutdown abandoned record jobs still running after %s", recordShutdownWait)
		}
		return 0
	case err := <-serveErrCh:
		if err != nil {
			fmt.Fprintf(stderr, "serve: %v\n", err)
			return 1
		}
		return 0
	}
}

func loadConfig(args []string, stderr io.Writer) (Config, int, error) {
	repoRoot, repoRootErr := findRepoRoot()
	if repoRootErr != nil {
		repoRoot = ""
	}

	defaultDataRoot := defaultOperatorDataRoot(repoRoot)
	defaultMaxRecordWorkers, err := parsePositiveIntEnvAny([]string{"CASSINI_MAX_RECORD_WORKERS", "MAX_RECORD_WORKERS"}, defaultRecordWorkerCount)
	if err != nil {
		return Config{}, 2, err
	}
	defaultMaxBuildWorkers, err := parsePositiveIntEnvAny([]string{"CASSINI_MAX_BUILD_WORKERS", "MAX_BUILD_WORKERS"}, defaultBuildWorkerCount)
	if err != nil {
		return Config{}, 2, err
	}

	fs := flag.NewFlagSet("zirmeto-operator", flag.ContinueOnError)
	fs.SetOutput(stderr)

	idleGrace, err := time.ParseDuration(envOrDefaultAny([]string{"CASSINI_RECORDING_IDLE_GRACE"}, "5s"))
	if err != nil {
		return Config{}, 2, fmt.Errorf("recording idle grace: %w", err)
	}
	cpuReserve, err := strconv.ParseFloat(envOrDefaultAny([]string{"CASSINI_PROCESSING_CPU_RESERVE"}, "1"), 64)
	if err != nil {
		return Config{}, 2, fmt.Errorf("processing CPU reserve: %w", err)
	}
	memReserve, err := strconv.Atoi(envOrDefaultAny([]string{"CASSINI_PROCESSING_MEM_RESERVE_MB"}, "512"))
	if err != nil {
		return Config{}, 2, fmt.Errorf("processing memory reserve: %w", err)
	}
	cfg := Config{RepoRoot: repoRoot}
	fs.StringVar(&cfg.ProcessingPolicy, "processing-policy", envOrDefaultAny([]string{"CASSINI_PROCESSING_POLICY"}, ""), "background processing policy: concurrent (default), recording-first, or auto")
	fs.Float64Var(&cfg.ProcessingCPUReserve, "processing-cpu-reserve", cpuReserve, "auto policy free CPU cores to reserve for live services")
	fs.IntVar(&cfg.ProcessingMemReserveMB, "processing-mem-reserve-mb", memReserve, "auto policy free MiB to reserve while a build runs")
	fs.BoolVar(&cfg.RecordingPriority, "recording-priority", envBool("CASSINI_RECORDING_PRIORITY"), "defer builds while recording; yield running builds to new recordings")
	fs.DurationVar(&cfg.RecordingIdleGrace, "recording-idle-grace", idleGrace, "quiet period after the last recording before background work")
	// Not flags: these describe the image the operator is running inside, not a
	// choice an invocation makes.
	cfg.DisallowModelDownload = envBool("CASSINI_DISALLOW_MODEL_DOWNLOAD")
	fs.StringVar(&cfg.BindAddr, "bind", envOrDefaultAny([]string{"CASSINI_OPERATOR_BIND_ADDR"}, defaultBind), "HTTP bind address")
	fs.StringVar(&cfg.BasePath, "base-path", envOrDefaultAny([]string{"CASSINI_OPERATOR_BASE_PATH"}, defaultOperatorBasePath), "HTTP route prefix")
	// Data path defaults are persistent-storage aware: under an AppAPI docker
	// deploy (APP_PERSISTENT_STORAGE set) paths left unset or still at their
	// baked image defaults land on the AppAPI volume instead of overlayfs.
	persistRoot := persistentStorageRoot()
	fs.StringVar(&cfg.DBPath, "db", defaultDBPath(persistRoot, defaultDataRoot), "SQLite database path")
	fs.StringVar(&cfg.WorkRoot, "work-root", exAppDataPathDefault(persistRoot,
		envOrDefaultAny([]string{"CASSINI_OPERATOR_WORK_ROOT", "WORK_ROOT"}, ""),
		imageDefaultWorkRoot, "operator/jobs",
		filepath.Join(defaultDataRoot, "jobs")), "per-job artifact root")
	fs.StringVar(&cfg.SiteRoot, "site-root", defaultSiteRoot(persistRoot, defaultDataRoot), "published site output root")
	fs.StringVar(&cfg.ModelCacheRoot, "model-cache-root", exAppDataPathDefault(persistRoot,
		envOrDefaultAny([]string{"CASSINI_CACHE_ROOT"}, ""),
		imageDefaultCacheRoot, "operator/models",
		filepath.Join(defaultDataRoot, "models")), "persistent root for installed model revisions and partial downloads")
	fs.StringVar(&cfg.TemplatesRoot, "templates-root", exAppDataPathDefault(persistRoot,
		envOrDefaultAny([]string{envTemplatesDir}, ""),
		"", "operator/templates",
		filepath.Join(defaultDataRoot, "templates")), "persistent directory of custom insight templates (<id>.md files)")
	fs.StringVar(&cfg.ZirmetoBin, "zirmeto-bin", envOrDefaultAny([]string{"CASSINI_BIN"}, defaultZirmetoBinPath(repoRoot)), "Zirmeto CLI binary path")
	fs.StringVar(&cfg.TalkSharedSecret, "talk-shared-secret", envOrDefaultAny([]string{"CASSINI_TALK_RECORDING_SECRET", "TALK_RECORDING_SECRET"}, ""), "shared secret for Talk recording backend requests")
	fs.StringVar(&cfg.TalkBackendURL, "talk-backend-url", envOrDefaultAny([]string{"CASSINI_TALK_BACKEND_URL", "TALK_BACKEND_URL"}, ""), "Nextcloud Talk base URL for operator-to-Nextcloud calls")
	fs.StringVar(&cfg.PublishSink, "sink", envOrDefaultAny([]string{"CASSINI_PUBLISH_SINK"}, ""), "where published meetings are delivered (known sinks: "+strings.Join(publishSinkNames(), ", ")+"; default "+defaultPublishSink+")")
	fs.StringVar(&cfg.ArtifactRetention, "artifact-retention", envOrDefaultAny([]string{"CASSINI_ARTIFACT_RETENTION"}, ""), "deprecated and ignored; configure Operator → Storage (default keep forever)")
	fs.IntVar(&cfg.MaxRecordWorkers, "max-record-workers", defaultMaxRecordWorkers, "maximum concurrent record workers")
	fs.IntVar(&cfg.MaxBuildWorkers, "max-build-workers", defaultMaxBuildWorkers, "maximum concurrent build workers")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Zirmeto Operator runs the V2 live-record job API and worker runtime.

Usage:
  zirmeto-operator
  zirmeto-operator --bind 0.0.0.0:4000
  zirmeto-operator --base-path /operator --db ./zirmeto-operator/runtime/jobs.sqlite3

Commands:
  `+backfillSearchCommand+`      index meetings published before the search index existed
  `+backfillAnnotationsCommand+` rebuild the tag index from the recordings' own marks
  `+importMeetingCommand+`       ingest portable meeting files into this archive
                       (validate, deliver, index, adopt retention, share;
                       see --help on the command itself)
  clear-meeting-metadata  clear derived file-ID metadata, preserving room names
  import-meeting-metadata import catalog descriptions using destination file IDs
                       into Nextcloud Files (run by hand after an update;
                       see --help on the command itself)

Flags:
`)
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return Config{}, 0, err
		}
		return Config{}, 2, err
	}
	if fs.NArg() != 0 {
		return Config{}, 2, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}

	// Env-only on purpose: a flag would leak the token into process listings.
	cfg.APIToken = strings.TrimSpace(os.Getenv("CASSINI_OPERATOR_API_TOKEN"))

	cfg.BindAddr = strings.TrimSpace(cfg.BindAddr)
	if cfg.BindAddr == "" {
		return Config{}, 2, errors.New("--bind must not be empty")
	}
	cfg.BasePath, err = normalizeBasePath(cfg.BasePath)
	if err != nil {
		return Config{}, 2, err
	}
	cfg.DBPath = resolveConfigPath(repoRoot, cfg.DBPath)
	cfg.WorkRoot = resolveConfigPath(repoRoot, cfg.WorkRoot)
	cfg.SiteRoot = resolveConfigPath(repoRoot, cfg.SiteRoot)
	cfg.ZirmetoBin = resolveConfigPath(repoRoot, cfg.ZirmetoBin)
	cfg.TalkBackendURL = strings.TrimRight(strings.TrimSpace(cfg.TalkBackendURL), "/")
	if cfg.ProcessingPolicy != "" && cfg.ProcessingPolicy != policyAuto && cfg.ProcessingPolicy != policyConcurrent && cfg.ProcessingPolicy != policyRecordingFirst {
		return Config{}, 2, fmt.Errorf("unknown processing policy %q", cfg.ProcessingPolicy)
	}
	if cfg.RecordingPriority && cfg.ProcessingPolicy != "" && cfg.ProcessingPolicy != policyRecordingFirst {
		return Config{}, 2, fmt.Errorf("recording-priority conflicts with processing-policy")
	}
	if math.IsNaN(cfg.ProcessingCPUReserve) || math.IsInf(cfg.ProcessingCPUReserve, 0) || cfg.ProcessingCPUReserve < 0 || cfg.ProcessingMemReserveMB < 0 {
		return Config{}, 2, fmt.Errorf("processing reserves must be finite and nonnegative")
	}
	if cfg.RecordingIdleGrace < 0 {
		return Config{}, 2, fmt.Errorf("recording-idle-grace must not be negative")
	}
	if cfg.MaxRecordWorkers < 1 {
		return Config{}, 2, errors.New("--max-record-workers must be >= 1")
	}
	if cfg.MaxBuildWorkers < 1 {
		return Config{}, 2, errors.New("--max-build-workers must be >= 1")
	}
	cfg.PublishSink = strings.TrimSpace(cfg.PublishSink)
	if err := validatePublishSinkName(cfg.PublishSink); err != nil {
		return Config{}, 2, err
	}
	cfg.ArtifactRetention = strings.TrimSpace(cfg.ArtifactRetention)
	if err := validateArtifactRetentionName(cfg.ArtifactRetention); err != nil {
		return Config{}, 2, err
	}
	if strings.TrimSpace(cfg.ZirmetoBin) == "" {
		return Config{}, 2, errors.New("--zirmeto-bin must not be empty")
	}
	if err := validateExecutable(cfg.ZirmetoBin); err != nil {
		return Config{}, 2, fmt.Errorf("zirmeto binary: %w", err)
	}

	return cfg, 0, nil
}

// defaultSiteRoot resolves where the published site lives when no --site-root
// is given. Shared with the backfill command (nc_backfill.go) rather than
// re-derived there: a backfill that reads a different directory than the one
// the operator writes would silently sync nothing and report success.
func defaultSiteRoot(persistRoot, dataRoot string) string {
	return exAppDataPathDefault(persistRoot,
		envOrDefaultAny([]string{"CASSINI_OPERATOR_SITE_ROOT", "SITE_ROOT"}, ""),
		imageDefaultSiteRoot, "site/published",
		filepath.Join(dataRoot, "site"))
}

// defaultDBPath is the operator job database path, shared by the server and
// one-shot maintenance commands.
func defaultDBPath(persistRoot, dataRoot string) string {
	return exAppDataPathDefault(persistRoot,
		envOrDefaultAny([]string{"CASSINI_OPERATOR_DB_PATH"}, ""),
		imageDefaultDBPath, "operator/jobs.sqlite3",
		filepath.Join(dataRoot, "jobs.sqlite3"))
}

func parsePositiveIntEnvAny(names []string, fallback int) (int, error) {
	for _, name := range names {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return 0, fmt.Errorf("parse %s: %w", name, err)
		}
		if n < 1 {
			return 0, fmt.Errorf("%s must be >= 1", name)
		}
		return n, nil
	}
	return fallback, nil
}

func envOrDefaultAny(names []string, fallback string) string {
	for _, name := range names {
		value := strings.TrimSpace(os.Getenv(name))
		if value != "" {
			return value
		}
	}
	return fallback
}

func resolveConfigPath(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if strings.TrimSpace(base) != "" {
		return filepath.Join(base, path)
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return resolved
}

func defaultOperatorDataRoot(repoRoot string) string {
	if strings.TrimSpace(repoRoot) != "" {
		return filepath.Join(repoRoot, "zirmeto-operator", "runtime")
	}
	return "/var/lib/zirmeto-operator"
}

func defaultZirmetoBinPath(repoRoot string) string {
	if strings.TrimSpace(repoRoot) != "" {
		return filepath.Join(repoRoot, "bin", "zirmeto-nc")
	}
	return "/usr/local/bin/zirmeto-nc"
}

func normalizeBasePath(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	normalized := trimmed
	if normalized == "" {
		normalized = defaultOperatorBasePath
	}
	normalized = strings.TrimRight(normalized, "/")
	if normalized == "" {
		normalized = "/"
	}
	if !strings.HasPrefix(normalized, "/") {
		return "", errors.New("--base-path must start with '/'")
	}
	return normalized, nil
}

// NewRuntime tees logger into journal for operator output. logger itself must
// write to stderr only: it becomes requestLog, which the journal never sees.
func NewRuntime(ctx context.Context, store *Store, cfg Config, journal *supportJournal, logger *log.Logger, stdout, stderr io.Writer) *Runtime {
	cleanupSupportTemps(os.TempDir(), time.Now())
	requestLog := logger
	logger = log.New(io.MultiWriter(logger.Writer(), journal), logger.Prefix(), logger.Flags())
	queueCapacity := cfg.MaxBuildWorkers * 16
	if queueCapacity < 16 {
		queueCapacity = 16
	}
	ctx, cancel := context.WithCancel(ctx)
	rt := &Runtime{
		supportJournal: journal,
		requestLog:     requestLog,
		retention:      newRetentionConfig(filepath.Join(filepath.Dir(cfg.DBPath), "retention_settings.json")),
		ctx:            ctx,
		cancel:         cancel,
		store:          store,
		cfg:            cfg,
		logger:         logger,
		stdout:         stdout,
		stderr:         stderr,
		recordSlots:    make(chan struct{}, cfg.MaxRecordWorkers),
		buildQueue:     make(chan buildTask, queueCapacity),
		sealQueue:      make(chan sealTask, queueCapacity),
		publishQueue:   make(chan publishTask, 16),
		events:         newEventHub(),
		recordJobs:     map[string]*recordProcessState{},
		talkRooms:      map[string]*talkRoomState{},
		talkJobs:       map[string]*talkRoomState{},

		recordStopAckGrace:      recordStopAckGrace,
		recordStopFinalizeGrace: recordStopFinalizeGrace,

		talkJSONClient:       &http.Client{Timeout: talkJSONRequestTimeout},
		talkRetryDelays:      talkDeliveryRetryDelays,
		talkRoomNameRetryGap: talkRoomNameRetryGap,
		talkAudienceRetryGap: talkAudienceRetryGap,

		requeueKick:               make(chan struct{}, 1),
		buildResourceRetryDelay:   defaultBuildResourceRetryDelay,
		maxBuildResourceDeferrals: defaultMaxBuildResourceDeferrals,
		sealJobTimeout:            defaultSealJobTimeout,
		publishJobTimeout:         defaultPublishJobTimeout,
		recordHealthTimeout:       recordHealthProbeTimeout,
		settingsPath:              settingsPath(cfg),
		llmSettingsPath:           llmSettingsPath(cfg),
		eventWebhookSettingsPath:  eventWebhookSettingsPath(cfg),
	}
	// The search index is disposable and nothing depends on it, so a failure to
	// open it must not take the operator down — it degrades search, and the
	// pipeline keeps publishing. Logged rather than swallowed, because a
	// permanently unopenable index would otherwise look like an archive that
	// simply never matches anything.
	rt.searchLimiter = newSearchRateLimiter()
	if searchIndex, err := openSearchStore(searchStorePath(cfg.DBPath), logger); err != nil {
		logger.Printf("search index unavailable (%v); meetings will publish but not be indexed", err)
	} else {
		searchIndex.lifecycle = store
		rt.searchStore = searchIndex
	}
	if metadata, err := openMeetingMetadataStore(meetingMetadataPath(cfg.DBPath), logger); err != nil {
		logger.Printf("meeting metadata index unavailable (%v); list metadata will need archive recovery", err)
	} else {
		metadata.lifecycle = store
		rt.meetingMetadata = metadata
	}
	// The tag index (D-737), for the same reasons. Assigned only on success: a
	// nil *annotationStore inside the interface would be a non-nil index.
	if annotationIndex, err := openAnnotationStore(sidecarPath(cfg.DBPath, annotationsStoreFilename), logger); err != nil {
		logger.Printf("durable annotations store unavailable (%v); annotation reads and writes are unavailable", err)
	} else {
		rt.annotations = annotationIndex
	}

	// Load the persisted STT policy, once: after this, memory is the truth and
	// only a save writes the file. A missing file gives the detected defaults.
	// A failure here must not take the operator down: fall back to in-memory
	// defaults so jobs still run (D-435), and keep the rejected file before a
	// save can replace it. An absent file is logged: boot is the only place
	// that state arises, and support needs to see it.
	settingsExisted := fileExists(rt.settingsPath)
	if settings, err := LoadOrInitSettingsWithMigrationReporter(rt.settingsPath, rt.reportSettingsMigration); err != nil {
		logger.Print(settingsLoadFailedMessage("stt_settings", rt.settingsPath, "running on defaults (transcription off, new recordings shared with attendees only)", "Settings", err))
		fallback := detectSettings()
		// The rejected file may have narrowed the audience; never widen who
		// sees a recording because it could not be read. A fresh install
		// (no file) keeps the room default.
		fallback.ShareAudience = shareAudienceAttendees
		rt.settings = fallback
	} else {
		rt.settings = settings
		// Unattended Talk jobs may start before anyone next opens Settings.
		if settings.TranscriptionEnabled && settings.ActiveModel == modelCohereNanoQ4KM && !settings.TranscriptStyleNoticeSeen && settings.TranscriptStyle == "" {
			logger.Print("Clean is now the default for new transcriptions. Choose Verbatim to keep the previous style. Saved transcripts stay the same.")
		}
		if !settingsExisted {
			logger.Printf("%s was not found; using detected defaults (transcription off) until an administrator saves Settings", filepath.Base(rt.settingsPath))
		}
	}
	// How many imports run at once, and how large one may be: the saved values, else the
	// defaults. Only a save in the panel writes the file.
	rt.importSettingsPath = importSettingsPath(cfg)
	saved := loadImportSettings(rt.importSettingsPath, logger)
	rt.importSlots = newImportSlotPool(saved.MaxConcurrentImports)
	rt.importMaxFileMiB.Store(int64(saved.MaxFileMiB))
	// The LLM policy: seed from the deploy env on first start; on a
	// load failure keep running on the deploy env rather than refusing to start.
	llmExisted := fileExists(rt.llmSettingsPath)
	if llm, err := LoadOrInitLLMSettings(rt.llmSettingsPath, os.Getenv); err != nil {
		logger.Print(settingsLoadFailedMessage("llm_settings", rt.llmSettingsPath, "using the deploy environment", "AI providers", err))
		rt.llm = SeedLLMSettings(os.Getenv)
	} else {
		rt.llm = llm
		if !llmExisted {
			logger.Printf("llm_settings created from the deploy environment (%s was not found)", filepath.Base(rt.llmSettingsPath))
		}
	}
	store.SetStateChangePublisher(rt.publishStateChangeEvent)
	rt.startEventWebhook()
	rt.recordJobFn = rt.executeRecordCLI
	rt.buildJobFn = rt.withSpeakerEdits(rt.executeBuildCLI)
	rt.sealJobFn = rt.executeSealCLIWithTimeout
	rt.publishJobFn = rt.executePublishCLIWithTimeout
	// The publish sink is deliberately NOT constructed here.
	//
	// It used to be, through newPublishSink — which knows only the local sink,
	// because building the Nextcloud one needs the ExApp config and the runtime
	// itself. So every correctly configured ExApp got an error here, logged a
	// self-contradictory line naming `nextcloud-files` as both unknown and
	// known, claimed it was "using local", and was then immediately overwritten
	// by the real sink a few lines into Run. Behaviour was right and the log was
	// false, which is the worst combination: it is the first line an on-call
	// reads, and it says the archive is going somewhere it is not (D-747).
	//
	// Run assigns the sink it actually constructed, via newPublishSinkFor, and
	// exits non-zero if that fails. Until then this stays nil, which both
	// readers already handle — rt.sink() defaults to the local sink and
	// resolvedPublishSinkName() renders the raw selection.
	// Keep readiness live without spawning nvidia-smi for every status request:
	// a short keyed TTL still reflects driver resets and device-policy changes.
	rt.computeProbe = probeComputeDevice
	rt.computeReadiness = newComputeStatusProbe(computeReadinessProbeTTL, func(device string) (bool, string) {
		return rt.computeProbe(device)
	})
	rt.recordHealth = newTTLProbe(recordHealthProbeTTL, func() error {
		probeCtx := rt.ctx
		if timeout := rt.recordHealthTimeout; timeout > 0 {
			var cancel context.CancelFunc
			probeCtx, cancel = context.WithTimeout(probeCtx, timeout)
			defer cancel()
		}
		return rt.runRecordDoctorContext(probeCtx)
	})
	rt.reconcilePromotionLeftovers()
	rt.recoverArtifactOperations()
	rt.reconcileArtifactDuplicatesOnStartup()
	rt.startModelWorker()
	rt.startProcessingMonitor()
	rt.startBuildWorkers()
	rt.startSealWorker()
	rt.startPublishWorker()
	rt.workerWG.Add(1)
	go rt.requeueDispatcher()
	rt.startRetentionWorker()
	rt.startMediaCleanupWorker()
	return rt
}

// Shutdown stops the pipeline worker goroutines and blocks until they have
// exited, so nothing keeps writing under WorkRoot afterwards. It does not wait
// for in-flight record jobs; that is WaitForRecordJobs. Tests must call it
// before their temp WorkRoot is removed.
//
// Every goroutine NewRuntime spawns must be registered on workerWG, or this
// promise is only partly kept. It covers the build workers, the seal worker,
// the publish worker and the requeue dispatcher — the four that write under
// WorkRoot. D-583 removed the detached `zirmeto-nc pack` goroutine this used to
// wait on separately; sealing is now one of those registered workers.
// searchDeps hands the search route the index and a live view of the operator's
// configured aliases. Reading them under the same lock every other settings
// consumer uses, so an edit is picked up without a restart.
func (rt *Runtime) searchDeps() searchDeps {
	return searchDeps{
		index:       rt.searchStore,
		metadata:    rt.meetingMetadata,
		limiter:     rt.searchLimiter,
		annotations: rt.annotationReads(),
		aliases: func() [][]string {
			rt.settingsMu.RLock()
			defer rt.settingsMu.RUnlock()
			return rt.settings.SearchAliases
		},
	}
}

// startTopics opens topic suggestions and starts their worker. Run calls it
// once the ExApp configuration is complete and before it builds the handler:
// the handler starts retirement recovery, which forgets a retired meeting's
// vectors through this service, and a request may use the worker's
// directories.
func (rt *Runtime) startTopics(exappCfg ExAppConfig, logger *log.Logger) {
	if rt.annotationReads() == nil || rt.ctx == nil {
		return
	}
	rt.topicsMu.Lock()
	defer rt.topicsMu.Unlock()
	if rt.topics != nil {
		return
	}
	exappCfg.lifecycle = rt.store
	exappCfg.meetingMetadata = rt.meetingMetadata
	service, err := openTopicsService(rt, exappCfg, logger)
	if err != nil {
		logger.Printf("topic vectors unavailable (%v); topic suggestions are off", err)
	}
	rt.topics, rt.topicsOpenErr = service, err
	if service != nil {
		service.startWorker()
	}
}

// startedTopics is rt.topics for a worker that NewRuntime started, which may
// run while startTopics writes the field.
func (rt *Runtime) startedTopics() *topicsService {
	rt.topicsMu.Lock()
	defer rt.topicsMu.Unlock()
	return rt.topics
}

func (rt *Runtime) Shutdown() {
	rt.cancel()
	rt.stopEventWebhook()
	rt.workerWG.Wait()
	// After the workers, so nothing is still writing rows when the handle goes.
	if rt.searchStore != nil {
		if err := rt.searchStore.Close(); err != nil {
			rt.logger.Printf("search index close failed: %v", err)
		}
	}
	if rt.meetingMetadata != nil {
		if err := rt.meetingMetadata.Close(); err != nil {
			rt.logger.Printf("meeting metadata index close failed: %v", err)
		}
	}
	if rt.topics != nil {
		if err := rt.topics.vectors.Close(); err != nil {
			rt.logger.Printf("topic vectors close failed: %v", err)
		}
	}
	if store := rt.annotationReads(); store != nil {
		if err := store.Close(); err != nil {
			rt.logger.Printf("annotations index close failed: %v", err)
		}
	}
}

// operatorAPIRoutes is every pattern the operator JSON API answers, in one place
// so that mounting it under base path "/" registers exactly what mounting it
// under "/operator" strips a prefix for. The two used to be separate lists, and
// the USER /ai/* routes were added to one and not the other, so the plain
// compose stack served them 404 while the ExApp image served them fine (D-740).
func operatorAPIRoutes(rt *Runtime, exappCfg ExAppConfig) []struct {
	pattern string
	handler http.Handler
} {
	return []struct {
		pattern string
		handler http.Handler
	}{
		{"/jobs", http.HandlerFunc(rt.jobsHandler)},
		{"/jobs/", http.HandlerFunc(rt.jobDetailHandler)},
		{"/summaries/missing", http.HandlerFunc(rt.missingSummariesHandler)},
		{"/events", http.HandlerFunc(rt.eventsHandler)},
		{"/status", http.HandlerFunc(rt.statusHandler)},
		{supportAdminPath, rt.supportBundleHandler(exappCfg, true)},
		{"/setup", http.HandlerFunc(rt.setupHandler)},
		// USER: accept the recording shares waiting for the caller (D-885).
		{"/shares/accept", http.HandlerFunc(rt.sharesAcceptHandler)},
		// USER: dismiss the caller's own Browse notices for recordings they
		// started that could not be published (D-885).
		{"/shares/dismiss", http.HandlerFunc(rt.sharesDismissHandler)},
		{"/ai/providers", http.HandlerFunc(rt.aiProvidersHandler)},
		// The template names every caller may pick from (D-819), USER at the
		// proxy; the instruction bytes stay on /settings/workflows (ADMIN).
		{"/insights/workflows", http.HandlerFunc(rt.insightWorkflowsHandler)},
		{"/ai/providers/", http.HandlerFunc(rt.aiProviderModelsHandler)},
		{"/settings", http.HandlerFunc(rt.settingsHandler)},
		{"/settings/models", http.HandlerFunc(rt.modelsHandler)},
		{"/settings/models/", http.HandlerFunc(rt.modelsHandler)},
		// A sibling of the /settings/ prefix rather than another branch inside
		// the LLM settings handler: the workflow registry is not LLM policy, it
		// is what the recorder ships, and an exact pattern wins over the prefix
		// (D-718).
		{"/settings/workflows", http.HandlerFunc(rt.settingsWorkflowsHandler)},
		// Before the /settings/ prefix, which would hand them to the LLM
		// settings handler (docs/proposals/automatic-tagging).
		{"/settings/topics", http.HandlerFunc(rt.topicsSettingsHandler)},
		{"/settings/topics/", http.HandlerFunc(rt.topicsSettingsHandler)},
		// One custom template, written or removed from the panel (D-819).
		{"/settings/workflows/", http.HandlerFunc(rt.settingsWorkflowHandler)},
		// The lifecycle event receiver (docs/events.md); exact, so it wins
		// over the prefix below.
		{"/settings/webhook", http.HandlerFunc(rt.eventWebhookSettingsHandler)},
		{"/settings/webhook/test", http.HandlerFunc(rt.eventWebhookTestHandler)},
		// How many imports run at once (import_settings.go); exact, so it
		// wins over the prefix below.
		{"/settings/imports", http.HandlerFunc(rt.importSettingsHandler)},
		{"/settings/", http.HandlerFunc(rt.llmSettingsHandler)},
		{"/storage/usage", exappCfg.storageUsageHandler(rt)},
		{"/storage/usage/details", exappCfg.detailedStorageUsageHandler(rt)},
		{"/storage", exappCfg.storageHandler(rt)},
		{"/storage/retention", http.HandlerFunc(rt.retentionHandler)},
		{"/storage/retention/sweep", http.HandlerFunc(rt.retentionSweepHandler)},
		{"/storage/retention/preview", http.HandlerFunc(rt.remoteRetentionPreviewHandler)},
		{"/storage/retention/operations", http.HandlerFunc(rt.remoteRetentionOperationsHandler)},
		{"/talk/provisioning", http.HandlerFunc(rt.talkProvisioningHandler)},
		// Recording readiness (D-763). Registered here rather than beside the
		// old hand-rolled list because main moved route registration into this
		// table: one place now decides both the API mux and the root mount, so
		// a route added anywhere else would be reachable through one and not
		// the other. These are the three ADMIN routes the AppAPI manifest
		// declares, and an existing registration needs its metadata refreshed
		// before they resolve.
		// Named for what it returns. It carried host, recording and archive
		// checks from D-798 V2, at which point "readiness" described a third of
		// it. Renamed while it was days old and had one caller (D-798).
		{"/health", http.HandlerFunc(rt.readinessHandler)},
		{"/health/check", http.HandlerFunc(rt.readinessHandler)},
		{"/health/repair", http.HandlerFunc(rt.readinessHandler)},
		{"/talk/setup", http.HandlerFunc(rt.recordingSetupHandler)},
		// ADMIN: start and pause rewriting recordedAtUtc into delivered
		// files; progress is on /status (recorded_at_migration.go).
		{recordedAtMigrationPath + "/", http.HandlerFunc(rt.recordedAtMigrationHandler)},
	}
}

func newHTTPHandler(logger *log.Logger, rt *Runtime, exappCfg ExAppConfig) http.Handler {
	api := http.NewServeMux()
	routes := operatorAPIRoutes(rt, exappCfg)
	patterns := make([]string, 0, len(routes))
	for _, route := range routes {
		api.Handle(route.pattern, route.handler)
		patterns = append(patterns, route.pattern)
	}

	// Optional bearer auth for the standalone job API (CASSINI_OPERATOR_API_TOKEN,
	// off by default). Requests that already passed the AppAPI middleware are
	// untouched, so an ExApp deploy may set the token for direct port access
	// without breaking the Nextcloud proxy path (D-376).
	var apiHandler http.Handler = api
	if strings.TrimSpace(rt.cfg.APIToken) != "" {
		apiHandler = requireBearerToken(strings.TrimSpace(rt.cfg.APIToken), api)
	}

	root := http.NewServeMux()
	root.Handle(supportUserPath, rt.supportBundleHandler(exappCfg, false))
	exappCfg.lifecycle = rt.store
	exappCfg.meetingMetadata = rt.meetingMetadata
	if exappCfg.appAPIActive() && exappCfg.PublishSink == publishSinkNextcloudFiles {
		root.HandleFunc("/rooms/", exappCfg.roomNameHandler)
	}
	annotations := newAnnotationService(rt, exappCfg, logger)
	rt.remoteRetentionMu.Lock()
	rt.remoteRetention = annotations
	rt.remoteRetentionMu.Unlock()
	if annotations != nil {
		if err := annotations.recoverRemoteRetentionAtStartup(rt.ctx); err != nil {
			logger.Printf("remote retention recovery: %v", err)
		}
	}
	search := rt.searchDeps()
	if annotations != nil {
		search.importAnnotations = annotations.importListedDocuments
	}
	// ExApp lifecycle + static prefixes (no-op when their env paths are unset).
	exappCfg.installRoutes(root, logger, search)
	// Insights (D-700): their own top-level prefix, mounted on the ROOT mux
	// beside /published/ rather than under BasePath, because that is where
	// appinfo/info.xml declares them — `^insights\/…`, USER, and the app's first
	// mutating routes at that level. Nil, and therefore unmounted, wherever a run
	// could not be performed at all (no AppAPI identity, no Nextcloud sink, no
	// CLI): a route that always fails is worse than a route that is not there.
	if insights := newInsightService(rt, exappCfg, logger); insights != nil {
		insights.register(root)
	}
	// Meeting imports (D-828): a sibling of insights on the ROOT mux — the
	// manifest declares `^imports\/…` at that level, USER, since any user may
	// import and the importer is always the share starter. Nil, and unmounted,
	// wherever an import could not be performed (see newImportService).
	if imports := newImportService(rt, exappCfg, logger); imports != nil {
		imports.register(root)
		rt.importsServed = true
	}
	// Tags and marks (D-737): a sibling of insights on the ROOT mux, for the same
	// reason — appinfo/info.xml declares `^annotations\/…` at that level. Nil, and
	// unmounted, wherever a mark could not be served (see newAnnotationService).
	if annotations != nil {
		rt.startInitialAnnotationBuild(exappCfg, logger)
		annotations.register(root)
		if rt.ctx != nil && rt.retention != nil {
			rt.workerWG.Add(1)
			go func() {
				defer rt.workerWG.Done()
				rt.retentionSweepMu.Lock()
				defer rt.retentionSweepMu.Unlock()
				if err := annotations.runRemoteRetention(rt.ctx, time.Now()); err != nil {
					logger.Printf("startup remote retention: %v", err)
				}
			}()
		}
		// Delivered files are rewritten through the annotation pipeline's
		// client and locks, so only where that pipeline runs.
		if files := newRecordedAtFileWorker(rt, exappCfg, annotations.client, logger); files != nil {
			rt.recordedAtFiles.Store(files)
			files.startWorkers()
		}
	}
	// Past recordings get their instant in the meeting index in the
	// background; their files are only enumerated, and rewritten by the
	// worker above once an administrator asks (recorded_at_migration.go).
	rt.startRecordedAtIndexBackfill(logger)
	// The MCP server (D-813): agents outside Zirmeto read meetings as the
	// person who connected them. A sibling of insights on the ROOT mux —
	// appinfo/info.xml declares `^mcp\/?$`, POST, USER — so it sits inside the
	// AppAPI middleware that names the caller. Nil, and unmounted, wherever no
	// caller could be named (see newMCPHandler).
	if mcp := newMCPHandler(exappCfg, search, annotations, logger); mcp != nil {
		root.Handle(mcpURLPath, mcp)
		root.Handle(mcpURLPath+"/{$}", mcp)
	}
	// Operator JSON API under BasePath ("/" or "/operator", etc).
	mountBasePathOnto(root, rt.cfg.BasePath, apiHandler, patterns)

	// /heartbeat, /healthz, and the Talk recording-backend endpoints must answer
	// without AppAPI auth headers — Talk uses its own HMAC scheme (Talk-Recording-
	// Backend/Random/Checksum) and the heartbeat / healthz probes are unauthed.
	// Mount them on an outer mux so the AppAPI middleware never sees them.
	outer := http.NewServeMux()
	outer.Handle("/heartbeat", heartbeatHandler())
	outer.HandleFunc("/healthz", rt.healthzHandler)
	outer.HandleFunc("/api/v1/welcome", rt.talkWelcomeHandler)
	outer.HandleFunc("/api/v1/room/", rt.talkRoomHandler)
	outer.Handle("/", exappCfg.wrap(root, logger))

	// Keep request lines out of the support journal. A caller-supplied logger
	// that is not the runtime's own (tests) is used as given.
	requestLog := logger
	if rt.requestLog != nil && logger == rt.logger {
		requestLog = rt.requestLog
	}
	return requestLogger(requestLog, outer)
}

// mountBasePathOnto registers the operator api mux under basePath on the given
// root mux. When basePath is "/" the API is mounted at the root, pattern by
// pattern — the root mux also serves the viewer, the published archive and the
// lifecycle routes, so the API cannot take "/" wholesale — and patterns is the
// list of what the API answers, so the root sees exactly the set it serves.
func mountBasePathOnto(root *http.ServeMux, basePath string, api http.Handler, patterns []string) {
	if basePath == "" || basePath == "/" {
		for _, pattern := range patterns {
			root.Handle(pattern, api)
		}
		return
	}
	root.Handle(basePath, http.StripPrefix(basePath, api))
	root.Handle(basePath+"/", http.StripPrefix(basePath, api))
}

// requireBearerToken guards an API handler with a static bearer token for
// standalone deployments where no AppAPI middleware fronts the operator.
// Requests carrying a verified AppAPI identity pass through untouched; token
// comparison is constant-time and the token value is never logged (D-376).
func requireBearerToken(token string, next http.Handler) http.Handler {
	expected := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if appapi.Authenticated(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		const prefix = "Bearer "
		auth := r.Header.Get("Authorization")
		if len(auth) <= len(prefix) ||
			!strings.EqualFold(auth[:len(prefix)], prefix) ||
			subtle.ConstantTimeCompare([]byte(strings.TrimSpace(auth[len(prefix):])), expected) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="zirmeto-operator"`)
			writeJSONError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// appapiUserForLog returns the AppAPI-authenticated user id for job-mutation
// log lines, or "-" when the request carried no user (standalone deploy or
// system request) (D-376).
func appapiUserForLog(r *http.Request) string {
	if user := appapi.UserID(r.Context()); user != "" {
		return user
	}
	return "-"
}

func (rt *Runtime) jobsHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/jobs" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		jobs, err := rt.store.ListJobs(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("list jobs: %v", err))
			return
		}
		rows, err := rt.store.db.QueryContext(r.Context(), `SELECT job_id FROM artifact_availability WHERE source='expired'`)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "load recording availability")
			return
		}
		expired := map[string]bool{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				break
			}
			expired[id] = true
		}
		err = errors.Join(err, rows.Err(), rows.Close())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "load recording availability")
			return
		}
		deleted, err := rt.store.deletedMeetingJobs(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "load meeting lifecycle")
			return
		}
		unshared, err := rt.store.partiallySharedJobs(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "load share outcomes")
			return
		}
		retired, err := rt.store.retiredMeetingJobs(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "load meeting lifecycle")
			return
		}
		for i := range jobs {
			jobs[i].SourceExpired = expired[jobs[i].ID]
			jobs[i].MeetingDeleted = deleted[jobs[i].ID]
			if !retired[jobs[i].ID] {
				jobs[i].UnsharedCount = unshared[jobs[i].ID]
			}
			jobs[i].MediaCleanup = rt.mediaCleanupStatus(jobs[i], jobs[i].MeetingDeleted)
		}
		rt.projectJobRoomNames(r.Context(), jobs)
		writeJSON(w, http.StatusOK, jobs)
	case http.MethodPost:
		rt.handleCreateJob(w, r)
	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

func (rt *Runtime) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	provider := strings.TrimSpace(r.URL.Query().Get("provider"))
	if provider != nextcloudTalkProvider {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("unknown provider %q", provider))
		return
	}

	requestBody, req, err := decodeTriggerRequest(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Platform != nextcloudTalkProvider {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("platform must be %q", nextcloudTalkProvider))
		return
	}
	resp, err := rt.acceptRecordJob(r.Context(), provider, requestBody, req)
	if err != nil {
		status, msg := recordAcceptError(err)
		rt.logger.Printf("reject provider=%s target=%s user=%s err=%v", provider, req.logTarget(), appapiUserForLog(r), err)
		writeJSONError(w, status, msg)
		return
	}
	rt.logger.Printf("accepted id=%s provider=%s target=%s user=%s", resp.ID, provider, req.logTarget(), appapiUserForLog(r))
	writeJSON(w, http.StatusAccepted, resp)
}

func decodeTriggerRequest(body io.ReadCloser) (string, TriggerRequest, error) {
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return "", TriggerRequest{}, fmt.Errorf("read request body: %w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", TriggerRequest{}, errors.New("request body is required")
	}
	var input triggerRequestInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", TriggerRequest{}, fmt.Errorf("invalid request JSON: %w", err)
	}
	req, err := parseTriggerRequest(input)
	if err != nil {
		return "", TriggerRequest{}, err
	}
	requestBody, err := encodeTriggerRequest(req)
	if err != nil {
		return "", TriggerRequest{}, err
	}
	return requestBody, req, nil
}

func (rt *Runtime) runRecordJob(job Job, req TriggerRequest) {
	defer rt.recordWG.Done()
	unlock := rt.store.lockArtifacts(job.ID)
	defer unlock()
	defer rt.cleanupMediaAfterStage(job.ID)
	// The record slot is freed as soon as the record subprocess exits (the
	// releaseSlot call below): post-record bookkeeping — Talk delivery with
	// its retry schedule, the build handoff — must not hold recording
	// capacity hostage (D-367). The deferred call covers early-error returns.
	releaseSlot := sync.OnceFunc(rt.releaseRecordSlot)
	defer releaseSlot()
	defer rt.clearTalkRoomJobByID(job.ID)

	// Open the stop bracket before the store publishes record/running and close
	// it only after the stage has left that state. Stoppability is answered from
	// two places — the store's stage/state and this in-memory registration — and
	// a stop is only honest if both agree. Registering after the recorder spawned
	// (and dropping the entry when it exited) left the registration strictly
	// inside the store's claim at both ends, so a stop landing in either gap was
	// refused with "job is not stoppable" against a job the API had just reported
	// as running (D-501).
	rt.registerRecordJob(job.ID)
	defer rt.unregisterRecordJob(job.ID)

	startedAt := nowUTCString()
	if err := rt.store.MarkRecordRunning(context.Background(), job.ID, startedAt); err != nil {
		rt.logger.Printf("record start update failed id=%s: %v", job.ID, err)
		return
	}
	rt.logger.Printf("record started id=%s", job.ID)
	rt.emitEvent(eventRecordingStarted, job.ID, job.CurrentAttemptNumber, map[string]any{"started_at": startedAt})

	result, err := rt.recordJobFn(rt.ctx, job, req)
	releaseSlot()
	finishedAt := nowUTCString()
	if err != nil {
		rt.logger.Printf("record failed id=%s: %v", job.ID, err)
		// A no-audio run is a failure, but "zirmeto-nc record: exit status 4"
		// says nothing to the person who pressed Record. Store the real
		// reason; the app turns it into "No audio was captured. Were all
		// participants muted?".
		failureText := err.Error()
		if result.StopReason == stopReasonNoAudio {
			failureText = "no audio captured: every participant was muted or silent"
		}
		if talkState, ok := rt.lookupTalkJobState(job.ID); ok {
			if notifyErr := rt.notifyTalkFailed(talkState); notifyErr != nil {
				rt.logger.Printf("talk failed callback failed id=%s: %v", job.ID, notifyErr)
			}
		}
		if updateErr := rt.store.MarkRecordFailed(context.Background(), job.ID, failureText, result, finishedAt); updateErr != nil {
			rt.logger.Printf("record fail update failed id=%s: %v", job.ID, updateErr)
			return
		}
		rt.emitAttemptFailure(job.ID, job.CurrentAttemptNumber, "record", failureText, false)
		return
	}
	canonicalRunPath, promoteErr := promoteRunBundle(rt.cfg.WorkRoot, result.ArtifactRunPath, job.ID)
	if promoteErr != nil {
		rt.logger.Printf("record promote failed id=%s run=%s: %v", job.ID, result.ArtifactRunPath, promoteErr)
		if failErr := rt.store.MarkRecordFailed(context.Background(), job.ID, promoteErr.Error(), result, finishedAt); failErr != nil {
			rt.logger.Printf("record promote failure update failed id=%s: %v", job.ID, failErr)
			return
		}
		rt.emitAttemptFailure(job.ID, job.CurrentAttemptNumber, "record", promoteErr.Error(), false)
		return
	}
	if updateErr := rt.store.UpdateRecordOutcome(context.Background(), job.ID, result, canonicalRunPath, finishedAt); updateErr != nil {
		rt.logger.Printf("record outcome update failed id=%s: %v", job.ID, updateErr)
		if failErr := rt.store.MarkRecordFailed(context.Background(), job.ID, updateErr.Error(), result, finishedAt); failErr != nil {
			rt.logger.Printf("record outcome failure update failed id=%s: %v", job.ID, failErr)
			return
		}
		rt.emitAttemptFailure(job.ID, job.CurrentAttemptNumber, "record", updateErr.Error(), false)
		return
	}
	if len(result.SeenParticipants) > 0 && rt.jobAudienceIncludesAttendees(job.ID) {
		// #479: the recorder saw everyone who was ever in the call, including
		// people the stop capture cannot see after the recorder left. Merge
		// that list into the saved audience before the build and publish.
		if mergeErr := rt.store.MergeJobRoomAudience(context.Background(), job.ID, result.SeenParticipants, finishedAt); mergeErr != nil {
			rt.logger.Printf("seen participants merge failed id=%s: %v", job.ID, mergeErr)
		}
	}
	rt.emitEvent(eventRecordingStopped, job.ID, job.CurrentAttemptNumber, map[string]any{"stopped_at": finishedAt, "stop_reason": strings.TrimSpace(result.StopReason)})
	rt.removeSuccessfulCaptureDuplicate(job.ID, job.CurrentAttemptNumber)
	// Tell spreed the recording stopped. Status only — the meeting itself
	// goes to Nextcloud as the published .opus, never through Talk's
	// recording store (D-551). Retried with backoff but never fails the
	// record stage: the recording is already safe in the canonical run
	// bundle, so a Nextcloud hiccup must not strand it (D-352).
	if talkState, ok := rt.lookupTalkJobState(job.ID); ok {
		// The second half of the audience capture, before the room state is
		// unbound and the token with it. Its own goroutine: the roster is not
		// read until somebody opens the settings panel, so nothing here should
		// wait on a Talk round trip to enqueue the build (D-769).
		go rt.captureRoomAudience(job.ID, talkState.Owner, talkState.RoomToken, roomAudiencePhaseStop)
		rt.reportTalkRecordingStopped(job.ID, talkState)
	}
	if err := rt.enqueueBuildJob(job.ID, job.CurrentAttemptNumber, canonicalRunPath, result.ArtifactRunPath, finishedAt); err != nil {
		rt.logger.Printf("build queue update failed id=%s: %v", job.ID, err)
		if updateErr := rt.store.MarkBuildFailed(context.Background(), job.ID, "", err.Error(), finishedAt); updateErr != nil {
			rt.logger.Printf("build queue failure update failed id=%s: %v", job.ID, updateErr)
			return
		}
		rt.emitAttemptFailure(job.ID, job.CurrentAttemptNumber, "build", err.Error(), false)
		return
	}
	rt.logger.Printf("record succeeded id=%s attempt_run=%s canonical_run=%s build_queued_at=%s stop_reason=%s", job.ID, result.ArtifactRunPath, canonicalRunPath, finishedAt, strings.TrimSpace(result.StopReason))
}

func (rt *Runtime) acceptRecordJob(ctx context.Context, provider, requestBody string, req TriggerRequest) (createJobResponse, error) {
	resp, startRecord, err := rt.prepareRecordJob(ctx, provider, requestBody, req)
	if err != nil {
		return createJobResponse{}, err
	}
	startRecord()
	return resp, nil
}

// prepareRecordJob reserves a record slot and persists the queued job but
// does not spawn the record goroutine: the returned start func does. Callers
// that must attach state the goroutine's deferred cleanup depends on — the
// Talk room binding, keyed by job ID — do so between prepare and start, so a
// fast-failing job can never race past a not-yet-bound room entry (D-364).
func (rt *Runtime) prepareRecordJob(ctx context.Context, provider, requestBody string, req TriggerRequest) (createJobResponse, func(), error) {
	if refusal := rt.recordingConfigurationRefusal(req); refusal != "" {
		return createJobResponse{}, nil, fmt.Errorf("%w: %s", errRecordingSetup, refusal)
	}
	if !rt.reserveRecordSlot() {
		return createJobResponse{}, nil, errRecordBusy
	}

	// Freeze trusted capture policy at admission; caller JSON is never consent.
	settings := rt.currentSettings()
	if err := normalizeSourceRetention(&settings); err != nil {
		rt.releaseRecordSlot()
		return createJobResponse{}, nil, fmt.Errorf("%w: %v", errRecordingSetup, err)
	}
	req.ProcessingPolicy = &recordingProcessingPolicy{MeetingFormat: settings.MeetingFormat, SourceRetention: settings.SourceRetention}
	if settings.SourceRetention == sourceDeleteAfterProcessing {
		req.ProcessingPolicy.Transcription = &settings
	}
	req.RetainVideo = settings.RetainVideo
	req.CaptureMode = "audio-only"
	if req.RetainVideo {
		req.CaptureMode = "audio-video"
	}
	var err error
	requestBody, err = encodeTriggerRequest(req)
	if err != nil {
		rt.releaseRecordSlot()
		return createJobResponse{}, nil, err
	}
	jobID := ulid.Make().String()
	now := nowUTCString()
	job := Job{
		ID:                   jobID,
		Provider:             provider,
		RequestJSON:          requestBody,
		Stage:                "record",
		State:                "queued",
		CurrentAttemptNumber: 1,
		RerunCount:           0,
		CreatedAt:            now,
		UpdatedAt:            now,
		RecordQueuedAt:       &now,
		initialStyle:         settings.effectiveStyle(),
		AudienceMode:         normalizeSavedAudience(settings.ShareAudience),
	}
	if err := rt.store.InsertQueuedJob(ctx, job); err != nil {
		rt.releaseRecordSlot()
		return createJobResponse{}, nil, fmt.Errorf("create job: %w", err)
	}

	startRecord := func() {
		rt.recordWG.Add(1)
		go rt.runRecordJob(job, req)
	}
	return createJobResponse{ID: jobID}, startRecord, nil
}

// WaitForRecordJobs blocks until in-flight record jobs — including their
// post-record bookkeeping (bundle promotion, Talk callbacks, build enqueue)
// — have finished, or the timeout elapses. Operator shutdown calls this so
// the process does not exit, SIGKILLing recorder children mid-compose, while
// a recording is still being finalized (D-350).
func (rt *Runtime) WaitForRecordJobs(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		rt.recordWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func findRepoRoot() (string, error) {
	if repoRoot := strings.TrimSpace(os.Getenv("CASSINI_REPO_ROOT")); repoRoot != "" {
		if looksLikeRepoRoot(repoRoot) {
			return repoRoot, nil
		}
		return "", fmt.Errorf("CASSINI_REPO_ROOT=%q is not a Zirmeto repo root", repoRoot)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}

	for dir := cwd; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if looksLikeRepoRoot(dir) {
			return dir, nil
		}
	}
	if looksLikeRepoRoot(cwd) {
		return cwd, nil
	}
	return "", errors.New("could not locate repo root; set CASSINI_REPO_ROOT")
}

func looksLikeRepoRoot(dir string) bool {
	if dir == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "zirmeto-go-recorder", "go.mod")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "bin", "zirmeto-nc")); err != nil {
		return false
	}
	return true
}

type Store struct {
	artifactGate         sync.RWMutex
	artifactJobs         sync.Map
	db                   *sql.DB
	stateChangePublisher stateChangePublisher
	// lockWaitBlocked, when set, is called once by a bounded wait for a
	// job's artifact lock (lockArtifactsWithin) that found the lock taken.
	// Tests use it to let go of the lock only once the wait has begun.
	lockWaitBlocked func(jobID string)
}

func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("db path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("sql open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping db: %w", err)
	}

	store := &Store{db: db}
	if err := store.ensureSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.ensureMeetingLifecycleSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.ensureRetentionSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

type Job struct {
	initialStyle   string              // admission only, persisted on job_attempts
	MediaCleanup   *mediaCleanupStatus `json:"media_cleanup,omitempty"`
	SourceExpired  bool                `json:"source_expired,omitempty"`
	MeetingDeleted bool                `json:"meeting_deleted,omitempty"`
	// UnsharedCount is how many of the room's audience a published meeting
	// could not be shared with (D-885), for the run list's flag. Who they are
	// is in the job detail.
	UnsharedCount        int    `json:"unshared_count,omitempty"`
	ID                   string `json:"id"`
	Provider             string `json:"provider"`
	RequestJSON          string `json:"request_json"`
	Stage                string `json:"stage"`
	State                string `json:"state"`
	CurrentAttemptNumber int    `json:"current_attempt_number"`
	// CurrentTriggerKind is what the current attempt does (record, rerun,
	// refine, summarize), so a reader can name its stages: a summarize's
	// build stage writes a summary and transcribes nothing.
	CurrentTriggerKind  string  `json:"current_trigger_kind"`
	RerunCount          int     `json:"rerun_count"`
	ArtifactRunPath     *string `json:"artifact_run_path"`
	ArtifactMeetingPath *string `json:"artifact_meeting_path"`
	// ArtifactOpusPath is the canonical portable meeting, current/<id>.opus,
	// promoted from the attempt the seal stage sealed. ArtifactOpusSHA256 is
	// that file's digest, which the publish worker re-checks before delivering
	// and the sink re-checks before committing the asset (D-583).
	ArtifactOpusPath    *string `json:"artifact_opus_path"`
	ArtifactOpusSHA256  *string `json:"artifact_opus_sha256"`
	ArtifactSitePath    *string `json:"artifact_site_path"`
	Error               *string `json:"error"`
	StopReason          *string `json:"stop_reason"`
	StopRequestedAt     *string `json:"stop_requested_at"`
	StopSignalSentAt    *string `json:"stop_signal_sent_at"`
	RecordExitCode      *int    `json:"record_exit_code"`
	RecordStopDetail    *string `json:"record_stop_detail"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
	RecordQueuedAt      *string `json:"record_queued_at"`
	RecordStartedAt     *string `json:"record_started_at"`
	RecordFinishedAt    *string `json:"record_finished_at"`
	BuildQueuedAt       *string `json:"build_queued_at"`
	BuildRetryNotBefore *string `json:"build_retry_not_before"`
	BuildDeferralCount  int     `json:"build_deferral_count"`
	BuildStartedAt      *string `json:"build_started_at"`
	BuildFinishedAt     *string `json:"build_finished_at"`
	SealQueuedAt        *string `json:"seal_queued_at"`
	SealStartedAt       *string `json:"seal_started_at"`
	SealFinishedAt      *string `json:"seal_finished_at"`
	PublishQueuedAt     *string `json:"publish_queued_at"`
	PublishStartedAt    *string `json:"publish_started_at"`
	PublishFinishedAt   *string `json:"publish_finished_at"`
	InterruptedAt       *string `json:"interrupted_at"`
	CompletedAt         *string `json:"completed_at"`
	// TalkBinding is the persisted Talk room binding (backend URL, token,
	// owner, actor) for jobs started through the Talk recording backend. It
	// is internal plumbing for crash-safe delivery, not API surface.
	TalkBinding *string `json:"-"`
	// TalkStoppedAt records that spreed acknowledged the stopped callback for
	// this recording (D-551 repointed it from the retired Talk upload).
	TalkStoppedAt *string `json:"talk_stopped_at"`
	// RoomToken is the Talk conversation token, promoted out of talk_binding so
	// a room-scoped query is an ordinary column read instead of a JSON parse in
	// whatever language happens to be asking (D-646). It is withheld from the
	// API for the same reason the binding is: for a public conversation the
	// token is also the link that joins it, so what leaves the operator is a
	// one-way derivation of it and never the token itself (D-622).
	RoomToken *string `json:"-"`
	// RoomName is the conversation's display name as it was when this job ran.
	// Null for a non-Talk job, and for a Talk job whose name lookup never
	// completed.
	RoomName        *string `json:"room_name"`
	RoomDisplayName string  `json:"room_display_name,omitempty"`
	// RoomAudience is who had access to the Talk room while this recording was
	// being made: a JSON array of Files share recipients (users, groups,
	// Teams), captured at record time and never re-derived (D-769).
	//
	// Withheld from the API for the same reason the binding and the token are.
	// It is a roster, it is internal plumbing for deciding a recording's
	// audience, and nothing outside the operator has a use for it.
	RoomAudience *string `json:"-"`
	// RoomAudienceAt is when that capture happened. Null means it never did —
	// a non-Talk job, a job that predates D-769, or a lookup that failed every
	// tier. An empty RoomAudience WITH a timestamp is a different state: the
	// room really had no grantable members.
	RoomAudienceAt *string `json:"-"`
	// AudienceMode is the share audience chosen when this recording started:
	// "room" (everyone in the Talk room), "attendees" (only people Talk
	// reported in the call) or "moderators" (the room's owner and moderators).
	// It is frozen here so a settings change while a
	// recording is in progress cannot alter its captures, publication,
	// re-share or label (#472 review).
	AudienceMode string `json:"audience_mode,omitempty"`
	// AudienceNotice is a run-level warning about the audience, e.g. attendee
	// mode had no saved roster and only the starter received the recording.
	AudienceNotice string `json:"audience_notice,omitempty"`
}

func (s *Store) InsertQueuedJob(ctx context.Context, job Job) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin insert job: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
INSERT INTO jobs (
  id, provider, request_json, stage, state,
  current_attempt_number, rerun_count,
  created_at, updated_at, record_queued_at, audience_mode
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.ID,
		job.Provider,
		job.RequestJSON,
		job.Stage,
		job.State,
		job.CurrentAttemptNumber,
		job.RerunCount,
		job.CreatedAt,
		job.UpdatedAt,
		stringOrNil(job.RecordQueuedAt),
		nullableString(firstNonEmpty(job.AudienceMode, shareAudienceRoom)),
	)
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}
	if deletesSourceMedia(job) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO media_cleanup(job_id) VALUES(?)`, job.ID); err != nil {
			return err
		}
	}
	if err := insertInitialAttemptTx(tx, job); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit insert job: %w", err)
	}
	s.emitStateChange(ctx, "job.created", job.ID, 1)
	return nil
}

func (s *Store) MarkRecordRunning(ctx context.Context, id, startedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record running update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET stage = ?, state = ?, updated_at = ?, record_started_at = ?
WHERE id = ?`, "record", "running", startedAt, startedAt, id)
	if err != nil {
		return fmt.Errorf("update record running: %w", err)
	}
	attemptNumber, err := currentAttemptNumberTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE job_attempts
SET stage = ?, state = ?, updated_at = ?, record_started_at = ?
WHERE job_id = ? AND attempt_number = ?`, "record", "running", startedAt, startedAt, id, attemptNumber); err != nil {
		return fmt.Errorf("update attempt record running: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit record running update: %w", err)
	}
	s.emitStateChange(ctx, "job.updated", id, attemptNumber)
	return nil
}

func (s *Store) MarkRecordStopRequested(ctx context.Context, id, requestedAt, signalSentAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin stop request update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET stop_requested_at = COALESCE(stop_requested_at, ?),
    stop_signal_sent_at = COALESCE(stop_signal_sent_at, ?),
    updated_at = ?
WHERE id = ?`, requestedAt, signalSentAt, signalSentAt, id)
	if err != nil {
		return fmt.Errorf("update record stop request: %w", err)
	}
	attemptNumber, err := currentAttemptNumberTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE job_attempts
SET stop_requested_at = COALESCE(stop_requested_at, ?),
    stop_signal_sent_at = COALESCE(stop_signal_sent_at, ?),
    updated_at = ?
WHERE job_id = ? AND attempt_number = ?`, requestedAt, signalSentAt, signalSentAt, id, attemptNumber); err != nil {
		return fmt.Errorf("update attempt stop request: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit stop request update: %w", err)
	}
	s.emitStateChange(ctx, "attempt.updated", id, attemptNumber)
	return nil
}

// UpdateRecordOutcome persists the record stop metadata and — crucially for
// crash/delivery durability (D-352) — the canonical run pointer as soon as
// the promoted bundle exists. The pointer used to be written only when the
// build was queued, so any failure between promotion and build-queue left a
// fully recorded job that rerun rejected (409) forever.
func (s *Store) UpdateRecordOutcome(ctx context.Context, id string, result recordResult, canonicalRunPath, updatedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record outcome update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET stop_reason = ?,
    record_exit_code = ?,
    record_stop_detail = ?,
    artifact_run_path = ?,
    updated_at = ?
WHERE id = ?`, nullableString(result.StopReason), intOrNil(result.ExitCode), nullableString(result.StopDetail), canonicalRunPath, updatedAt, id)
	if err != nil {
		return fmt.Errorf("update record outcome: %w", err)
	}
	attemptNumber, err := currentAttemptNumberTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE job_attempts
SET stop_reason = ?,
    record_exit_code = ?,
    record_stop_detail = ?,
    artifact_run_path = ?,
    updated_at = ?
WHERE job_id = ? AND attempt_number = ?`, nullableString(result.StopReason), intOrNil(result.ExitCode), nullableString(result.StopDetail), nullableString(result.ArtifactRunPath), updatedAt, id, attemptNumber); err != nil {
		return fmt.Errorf("update attempt record outcome: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit record outcome update: %w", err)
	}
	s.emitStateChange(ctx, "attempt.updated", id, attemptNumber)
	return nil
}

func (s *Store) MarkRecordFailed(ctx context.Context, id, errText string, result recordResult, finishedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record failure update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
UPDATE jobs
SET stage = ?, state = ?, error = ?, stop_reason = ?, record_exit_code = ?, record_stop_detail = ?, updated_at = ?, record_finished_at = ?, completed_at = ?
WHERE id = ?`, "done", "failed", strings.TrimSpace(errText), nullableString(result.StopReason), intOrNil(result.ExitCode), nullableString(firstNonEmpty(result.StopDetail, errText)), finishedAt, finishedAt, finishedAt, id)
	if err != nil {
		return fmt.Errorf("update record failure: %w", err)
	}
	attemptNumber, err := currentAttemptNumberTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE job_attempts
SET stage = ?, state = ?, artifact_run_path = ?, error = ?, stop_reason = ?, record_exit_code = ?, record_stop_detail = ?, updated_at = ?, record_finished_at = ?, completed_at = ?
WHERE job_id = ? AND attempt_number = ?`, "done", "failed", nullableString(result.ArtifactRunPath), strings.TrimSpace(errText), nullableString(result.StopReason), intOrNil(result.ExitCode), nullableString(firstNonEmpty(result.StopDetail, errText)), finishedAt, finishedAt, finishedAt, id, attemptNumber); err != nil {
		return fmt.Errorf("update attempt record failure: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit record failure update: %w", err)
	}
	s.emitStateChange(ctx, "attempt.updated", id, attemptNumber)
	return nil
}

func stringOrNil(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableString(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func intOrNil(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Store) ListJobs(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, provider, request_json, stage, state,
       current_attempt_number, rerun_count,
       artifact_run_path, artifact_meeting_path, artifact_opus_path, artifact_opus_sha256, artifact_site_path, error,
       stop_reason, stop_requested_at, stop_signal_sent_at, record_exit_code, record_stop_detail,
       created_at, updated_at,
       record_queued_at, record_started_at, record_finished_at,
       build_queued_at, build_retry_not_before, build_deferral_count, build_started_at, build_finished_at,
       seal_queued_at, seal_started_at, seal_finished_at,
       publish_queued_at, publish_started_at, publish_finished_at,
       interrupted_at, completed_at,
       talk_binding, talk_stopped_at,
       room_token, room_name, room_audience, room_audience_at, audience_mode, audience_notice,
       COALESCE((SELECT trigger_kind FROM job_attempts a WHERE a.job_id = jobs.id AND a.attempt_number = jobs.current_attempt_number), '')
FROM jobs
ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("query jobs: %w", err)
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate jobs: %w", err)
	}
	if jobs == nil {
		jobs = []Job{}
	}
	return jobs, nil
}

func (s *Store) GetJob(ctx context.Context, id string) (Job, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, provider, request_json, stage, state,
       current_attempt_number, rerun_count,
       artifact_run_path, artifact_meeting_path, artifact_opus_path, artifact_opus_sha256, artifact_site_path, error,
       stop_reason, stop_requested_at, stop_signal_sent_at, record_exit_code, record_stop_detail,
       created_at, updated_at,
       record_queued_at, record_started_at, record_finished_at,
       build_queued_at, build_retry_not_before, build_deferral_count, build_started_at, build_finished_at,
       seal_queued_at, seal_started_at, seal_finished_at,
       publish_queued_at, publish_started_at, publish_finished_at,
       interrupted_at, completed_at,
       talk_binding, talk_stopped_at,
       room_token, room_name, room_audience, room_audience_at, audience_mode, audience_notice,
       COALESCE((SELECT trigger_kind FROM job_attempts a WHERE a.job_id = jobs.id AND a.attempt_number = jobs.current_attempt_number), '')
FROM jobs
WHERE id = ?`, id)
	job, err := scanJob(row)
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(scanner rowScanner) (Job, error) {
	var job Job
	var artifactRunPath sql.NullString
	var artifactMeetingPath sql.NullString
	var artifactOpusPath sql.NullString
	var artifactOpusSHA256 sql.NullString
	var artifactSitePath sql.NullString
	var jobError sql.NullString
	var stopReason sql.NullString
	var stopRequestedAt sql.NullString
	var stopSignalSentAt sql.NullString
	var recordExitCode sql.NullInt64
	var recordStopDetail sql.NullString
	var recordQueuedAt sql.NullString
	var recordStartedAt sql.NullString
	var recordFinishedAt sql.NullString
	var buildQueuedAt sql.NullString
	var buildRetryNotBefore sql.NullString
	var buildStartedAt sql.NullString
	var buildFinishedAt sql.NullString
	var sealQueuedAt sql.NullString
	var sealStartedAt sql.NullString
	var sealFinishedAt sql.NullString
	var publishQueuedAt sql.NullString
	var publishStartedAt sql.NullString
	var publishFinishedAt sql.NullString
	var interruptedAt sql.NullString
	var completedAt sql.NullString
	var talkBinding sql.NullString
	var talkStoppedAt sql.NullString
	var roomToken sql.NullString
	var roomName sql.NullString
	var roomAudience sql.NullString
	var roomAudienceAt sql.NullString
	var audienceMode sql.NullString
	var audienceNotice sql.NullString

	err := scanner.Scan(
		&job.ID,
		&job.Provider,
		&job.RequestJSON,
		&job.Stage,
		&job.State,
		&job.CurrentAttemptNumber,
		&job.RerunCount,
		&artifactRunPath,
		&artifactMeetingPath,
		&artifactOpusPath,
		&artifactOpusSHA256,
		&artifactSitePath,
		&jobError,
		&stopReason,
		&stopRequestedAt,
		&stopSignalSentAt,
		&recordExitCode,
		&recordStopDetail,
		&job.CreatedAt,
		&job.UpdatedAt,
		&recordQueuedAt,
		&recordStartedAt,
		&recordFinishedAt,
		&buildQueuedAt,
		&buildRetryNotBefore,
		&job.BuildDeferralCount,
		&buildStartedAt,
		&buildFinishedAt,
		&sealQueuedAt,
		&sealStartedAt,
		&sealFinishedAt,
		&publishQueuedAt,
		&publishStartedAt,
		&publishFinishedAt,
		&interruptedAt,
		&completedAt,
		&talkBinding,
		&talkStoppedAt,
		&roomToken,
		&roomName,
		&roomAudience,
		&roomAudienceAt,
		&audienceMode,
		&audienceNotice,
		&job.CurrentTriggerKind,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, err
		}
		return Job{}, fmt.Errorf("scan job: %w", err)
	}

	job.ArtifactRunPath = nullableStringPtr(artifactRunPath)
	job.ArtifactMeetingPath = nullableStringPtr(artifactMeetingPath)
	job.ArtifactOpusPath = nullableStringPtr(artifactOpusPath)
	job.ArtifactOpusSHA256 = nullableStringPtr(artifactOpusSHA256)
	job.ArtifactSitePath = nullableStringPtr(artifactSitePath)
	job.Error = nullableStringPtr(jobError)
	job.StopReason = nullableStringPtr(stopReason)
	job.StopRequestedAt = nullableStringPtr(stopRequestedAt)
	job.StopSignalSentAt = nullableStringPtr(stopSignalSentAt)
	job.RecordExitCode = nullableIntPtr(recordExitCode)
	job.RecordStopDetail = nullableStringPtr(recordStopDetail)
	job.RecordQueuedAt = nullableStringPtr(recordQueuedAt)
	job.RecordStartedAt = nullableStringPtr(recordStartedAt)
	job.RecordFinishedAt = nullableStringPtr(recordFinishedAt)
	job.BuildQueuedAt = nullableStringPtr(buildQueuedAt)
	job.BuildRetryNotBefore = nullableStringPtr(buildRetryNotBefore)
	job.BuildStartedAt = nullableStringPtr(buildStartedAt)
	job.BuildFinishedAt = nullableStringPtr(buildFinishedAt)
	job.SealQueuedAt = nullableStringPtr(sealQueuedAt)
	job.SealStartedAt = nullableStringPtr(sealStartedAt)
	job.SealFinishedAt = nullableStringPtr(sealFinishedAt)
	job.PublishQueuedAt = nullableStringPtr(publishQueuedAt)
	job.PublishStartedAt = nullableStringPtr(publishStartedAt)
	job.PublishFinishedAt = nullableStringPtr(publishFinishedAt)
	job.InterruptedAt = nullableStringPtr(interruptedAt)
	job.CompletedAt = nullableStringPtr(completedAt)
	job.TalkBinding = nullableStringPtr(talkBinding)
	job.TalkStoppedAt = nullableStringPtr(talkStoppedAt)
	job.RoomToken = nullableStringPtr(roomToken)
	job.RoomName = nullableStringPtr(roomName)
	job.RoomAudience = nullableStringPtr(roomAudience)
	job.RoomAudienceAt = nullableStringPtr(roomAudienceAt)
	job.AudienceMode = strings.TrimSpace(audienceMode.String)
	if job.AudienceMode == "" {
		job.AudienceMode = shareAudienceRoom
	}
	if audienceNotice.Valid {
		job.AudienceNotice = audienceNotice.String
	}
	return job, nil
}

func nullableStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	value := v.String
	return &value
}

func nullableIntPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	value := int(v.Int64)
	return &value
}

func (rt *Runtime) jobDetailHandler(w http.ResponseWriter, r *http.Request) {
	if id, attempt, stage, ok := parseAttemptLogPath(r.URL.Path); ok {
		rt.handleAttemptLog(w, r, id, attempt, stage)
		return
	}
	id, action, ok := parseJobPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if action == "stop" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		rt.handleStopJob(w, r, id)
		return
	}
	if action == "cleanup" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		rt.handleRetryMediaCleanup(w, r, id)
		return
	}
	if action == "rerun" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		rt.handleRerunJob(w, r, id)
		return
	}
	if action == "reshare" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		rt.handleReshareJob(w, r, id)
		return
	}
	if action == "summary" {
		rt.handleJobSummary(w, r, id)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	job, err := rt.store.GetJob(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONError(w, http.StatusNotFound, "job not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("get job: %v", err))
		return
	}
	attempts, err := rt.store.ListJobAttempts(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("list job attempts: %v", err))
		return
	}
	for i := range attempts {
		a := &attempts[i]
		a.FilesPresent = map[string]bool{}
		for key, p := range map[string]*string{"run": a.ArtifactRunPath, "meeting": a.ArtifactMeetingPath, "opus": a.ArtifactOpusPath, "site": a.ArtifactSitePath, "record_log": a.RecordLogPath, "build_log": a.BuildLogPath, "seal_log": a.SealLogPath, "publish_log": a.PublishLogPath} {
			if p != nil {
				_, e := os.Stat(*p)
				a.FilesPresent[key] = e == nil
			}
		}
	}
	projectedJobs := []Job{job}
	rt.projectJobRoomNames(r.Context(), projectedJobs)
	job = projectedJobs[0]
	job.MeetingDeleted = rt.store.meetingDeleted(r.Context(), job.ID)
	sharing := rt.jobSharing(r.Context(), &job)
	availability := rt.artifactAvailability(job)
	rt.fillPublishedStepOutcomes(id, availability.PublishedAttempt, attempts)
	writeJSON(w, http.StatusOK, jobDetailResponse{Job: job, Attempts: attempts, Availability: availability, RecordingFileID: rt.recordingFileID(r.Context(), id), Sharing: sharing})
}

// fillPublishedStepOutcomes reads the outcomes of a published attempt built
// before they were recorded from the bundle it published, so a meeting from
// before D-854 still says it has no transcript or no summary, and one from
// before D-816 still names the models that made it. Nothing is stored: the
// bundle stays the source, and a read that fails leaves the attempt as it was.
func (rt *Runtime) fillPublishedStepOutcomes(jobID string, published int, attempts []JobAttempt) {
	if published <= 0 {
		return
	}
	for i := range attempts {
		a := &attempts[i]
		if a.AttemptNumber != published || !missingStepOutcomes(*a) {
			continue
		}
		outcomes, err := readBundleStepOutcomes(canonicalMeetingPath(rt.cfg.WorkRoot, jobID))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				rt.logger.Printf("step outcomes unreadable for published attempt id=%s attempt=%d: %v", jobID, published, err)
			}
			return
		}
		if a.TranscriptionStatus == "" && a.SummaryStatus == "" {
			a.TranscriptionStatus, a.TranscriptionReason = outcomes.TranscriptionStatus, outcomes.TranscriptionReason
			a.SummaryStatus, a.SummaryReason = outcomes.SummaryStatus, outcomes.SummaryReason
		}
		if a.TranscriptionModel == "" {
			a.TranscriptionModel, a.TranscriptionRevision = outcomes.TranscriptionModel, outcomes.TranscriptionRevision
			a.TranscriptionDevice = outcomes.TranscriptionDevice
		}
		if a.SummaryModel == "" {
			a.SummaryModel = outcomes.SummaryModel
		}
		return
	}
}

// missingStepOutcomes says an attempt was built before its outcomes, or the
// models of the steps that ran, were recorded on it.
func missingStepOutcomes(a JobAttempt) bool {
	if a.TranscriptionStatus == "" && a.SummaryStatus == "" {
		return true
	}
	return (a.TranscriptionStatus == "completed" && a.TranscriptionModel == "") ||
		(a.SummaryStatus == "completed" && a.SummaryModel == "")
}

// recordingFileID looks up the delivered recording of job id by the name the
// Nextcloud Files sink gives it. A failed lookup only costs the Files link, so
// it is logged and the detail is still served.
func (rt *Runtime) recordingFileID(ctx context.Context, id string) int64 {
	fileID, err := rt.meetingMetadata.FileIDFor(ctx, id)
	if err != nil {
		rt.logger.Printf("recording file id lookup failed id=%s: %v", id, err)
		return 0
	}
	return fileID
}

func requestLogger(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("%s %s", r.Method, loggableRequestURI(r))
		next.ServeHTTP(w, r)
	})
}

// loggableRequestURI is the request line as it may safely be written to the
// operator's stderr — which is the container log, and which the artifact
// retention policy does not govern at all.
//
// A meeting list's filter values are innocuous there. A search query is not:
// `?q=severance package for Bob` would sit in that log indefinitely, and in CI
// output, for anyone with container access. The path still identifies the
// route, which is all a request log needs.
//
// A tag label is user content too (D-737): `?tag=redundancies` says what a
// meeting is about as plainly as a search query does. So the meeting list's
// query is redacted whenever it mentions a tag — matched on the raw query, so a
// malformed pair the parser would drop is still kept out — and the annotation
// routes never log a query at all.
func loggableRequestURI(r *http.Request) string {
	if r.URL == nil {
		return ""
	}
	if r.URL.RawQuery != "" {
		switch {
		case strings.HasSuffix(r.URL.Path, "/"+searchURLPath),
			strings.HasSuffix(r.URL.Path, "/"+meetingsListPath) && strings.Contains(strings.ToLower(r.URL.RawQuery), "tag"),
			strings.HasPrefix(r.URL.Path, annotationsURLPath+"/"):
			return r.URL.Path + "?<redacted>"
		}
	}
	return r.URL.RequestURI()
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeCodedJSONError is writeJSONError for a refusal a reader sees as a
// sentence: error stays the English, and error_code lets the app word it in
// the reader's language (D-921). Every Doctor code is in
// zirmeto-app/src/operator/doctorCatalog.json (doctor_catalog_test.go); the
// webhook settings' codes are the Webhooks panel's own, listed in
// docs/events.md.
func writeCodedJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "error_code": code})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		http.Error(w, fmt.Sprintf("encode json: %v", err), http.StatusInternalServerError)
	}
}

// sortableUTCLayout keeps every persisted timestamp at the same precision.
// RFC3339Nano trims trailing fractional zeros, so its strings are not ordered
// chronologically within the same second (for example, .85Z sorts before .8Z).
// Fixed-width timestamps remain valid RFC3339Nano while also sorting correctly.
const sortableUTCLayout = "2006-01-02T15:04:05.000000000Z"

func formatUTCString(value time.Time) string {
	return value.UTC().Format(sortableUTCLayout)
}

func nowUTCString() string {
	return formatUTCString(time.Now())
}
