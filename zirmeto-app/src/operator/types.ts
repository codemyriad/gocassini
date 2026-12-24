/** Who receives a recording: the whole Talk room, the people who were in the
 *  call, or the room's owner and moderators. */
export type ShareAudience = "room" | "attendees" | "moderators";

export interface MediaCleanupStatus {
  status: "waiting" | "pending" | "error" | "completed";
  last_error?: string;
  completed_at?: string;
}

export interface Job {
  media_cleanup?: MediaCleanupStatus;
	/** True when retention has deleted the original source recording. */
	source_expired?: boolean;
	/** True when a user deleted the published meeting (D-861). */
	meeting_deleted?: boolean;
	/** How many of the room's audience a published meeting could not be shared
	 * with (D-885). Who they are is in the job detail's `sharing`. */
	unshared_count?: number;
  id: string;
  provider: string;
  request_json: string;
  stage: string;
  state: string;
  current_attempt_number: number;
  /** What the current attempt does: record, rerun, refine or summarize. */
  current_trigger_kind?: string;
  rerun_count: number;
  artifact_run_path: string | null;
  artifact_meeting_path: string | null;
  artifact_opus_path: string | null;
  artifact_opus_sha256: string | null;
  artifact_site_path: string | null;
  error: string | null;
  stop_reason: string | null;
  stop_requested_at: string | null;
  stop_signal_sent_at: string | null;
  record_exit_code: number | null;
  record_stop_detail: string | null;
  created_at: string;
  updated_at: string;
  record_queued_at: string | null;
  record_started_at: string | null;
  record_finished_at: string | null;
  build_queued_at: string | null;
  build_retry_not_before: string | null;
  build_deferral_count: number;
  build_started_at: string | null;
  build_finished_at: string | null;
  seal_queued_at: string | null;
  seal_started_at: string | null;
  seal_finished_at: string | null;
  publish_queued_at: string | null;
  publish_started_at: string | null;
  publish_finished_at: string | null;
  interrupted_at: string | null;
  completed_at: string | null;
  /** The Talk conversation's display name, as it was when this job ran. Null
   * for a non-Talk job, for a job whose room-name lookup never completed, and
   * for any job recorded before the operator promoted the room to a column. */
  room_name: string | null;
  room_display_name?: string;
  /** The audience saved on the job when recording started; old jobs are room. */
  audience_mode?: ShareAudience;
  /** A run-level audience warning, e.g. no attendee list was captured. */
  audience_notice?: string;
}

export interface JobAttempt {
  files_present?: Record<string, boolean>;
  job_id: string;
  attempt_number: number;
  trigger_kind: string;
  request_json: string;
  stage: string;
  state: string;
  artifact_run_path: string | null;
  artifact_meeting_path: string | null;
  artifact_opus_path: string | null;
  artifact_opus_sha256: string | null;
  artifact_site_path: string | null;
  error: string | null;
  stop_reason: string | null;
  stop_requested_at: string | null;
  stop_signal_sent_at: string | null;
  record_exit_code: number | null;
  record_stop_detail: string | null;
  record_log_path: string | null;
  build_log_path: string | null;
  seal_log_path: string | null;
  publish_log_path: string | null;
  created_at: string;
  updated_at: string;
  record_queued_at: string | null;
  record_started_at: string | null;
  record_finished_at: string | null;
  build_queued_at: string | null;
  build_retry_not_before: string | null;
  build_deferral_count: number;
  build_started_at: string | null;
  build_finished_at: string | null;
  seal_queued_at: string | null;
  seal_started_at: string | null;
  seal_finished_at: string | null;
  publish_queued_at: string | null;
  publish_started_at: string | null;
  publish_finished_at: string | null;
  interrupted_at: string | null;
  completed_at: string | null;
  // What the transcription and summary steps did (D-854, D-814). Absent until
  // the attempt is built, and for attempts built before this was recorded
  // (the published one is then read from its bundle).
  transcription_status?: string;
  transcription_reason?: string;
  transcription_detail?: string;
  summary_status?: string;
  summary_reason?: string;
  // The models the steps ran (D-816): the speech model, its revision and the
  // device it ran on ("cpu" or "cuda"), and the summary model.
  transcription_model?: string;
  transcription_revision?: string;
  transcription_device?: string;
  summary_model?: string;
  /** A speaker-edit attempt's summary choice: "rewrite", or absent to keep it. */
  summary_mode?: string;
  // When this attempt wrote its summary (D-899): the build's model call, or a
  // speaker-edit rewrite. Absent when it wrote none, and before D-899.
  summary_started_at?: string;
  summary_finished_at?: string;
}

// What writing (or rewriting) a meeting's summary would do and cost, as
// GET /jobs/{id}/summary says before anyone confirms it (D-814).
export interface SummaryPlan {
  available: boolean;
  /** Why it cannot be written now: not_published, no_transcript,
   *  summaries_off, no_local_copy or busy. */
  reason?: string;
  has_summary: boolean;
  calls: number;
  words: number;
  estimated_input_tokens: number;
  provider?: string;
  model?: string;
  /** The endpoint is not on this network, so the call may be billed. */
  external: boolean;
}

export interface JobDetailResponse {
  availability?: { media_cleanup?: MediaCleanupStatus; source_retention?: string; source: string; output: string; published_attempt: number; rerun_blocked_reason?: string };
  job: Job;
  attempts: JobAttempt[];
  // The Nextcloud file id of the run's delivered recording; absent when the
  // operator has none indexed (D-825).
  recording_file_id?: number;
  // Who the published meeting could not be shared with (D-885); absent when
  // the operator recorded no share reconciliation for it.
  sharing?: JobShareOutcome;
}

/** One audience member Nextcloud refused a share for. `type` is user, group
 * or circle (a Nextcloud Team); `reason` is Nextcloud's own refusal. */
export interface SkippedShare {
  type: string;
  id: string;
  reason?: string;
}

/** The last share reconciliation of a published meeting (D-885).
 * `starter_refused`: the person who started the recording could not be given
 * it, so it was not published. `partial`: published, with `skipped` refused.
 * `deferred`: published, nobody refused, but Nextcloud's limit on new shares
 * held some back; `deferred` names them, with a partial outcome too. */
export interface JobShareOutcome {
  status: "complete" | "partial" | "starter_refused" | "deferred" | string;
  skipped?: SkippedShare[];
  /** Who Nextcloud's limit on new shares held back. Not refused: a re-share
   * once the limit allows reaches them. */
  deferred?: SkippedShare[];
  updated_at?: string;
  /** The size of the room audience the publish used — the list a re-share
   * re-applies. Absent when the operator did not have it at hand. */
  audience_count?: number;
}

export type SettingsQuality = "fast" | "balanced" | "best";

// Settings mirror GET/PUT <basePath>/settings (D-435). The panel stays tolerant
// of extra or missing fields so a server on a slightly older/newer contract
// still renders rather than erroring.
// SettingsEffective is the operator's answer to "what will the next build
// actually do": the device its resource governor will admit, the model the
// recorder will load on it, and one sentence of context. On a host with no
// usable GPU that device is the CPU — a supported, slower outcome the panel
// must show rather than leave the admin to infer from a failed build.
export interface SettingsEffective {
  quality: SettingsQuality;
  device: string;
  model: string;
  // Approximate download size in MB when the running image does not bake this
  // model, and 0 when the build starts without a download.
  model_download_mb: number;
  // Memory that must be free before a build of this tier starts, in MB.
  min_free_memory_mb: number;
  note: string;
}

export interface Settings {
  retain_video?: boolean;
  meeting_format?: "opus" | "json";
  source_retention?: "storage-policy" | "delete-after-processing";
  transcription_enabled?: boolean;
  /**
   * Share a recording's Files file (and so its summary) with all of the Talk
   * room's participants ("room", the default), only the people Talk reports
   * in the call while it is being recorded ("attendees"), or only the room's
   * owner and moderators ("moderators"). The chosen mode is
   * frozen on the job at recording start.
   */
  share_audience?: ShareAudience;
  /**
   * Whether the person who started a recording always receives it, whatever
   * the audience (#505). Missing means true.
   */
  share_with_starter?: boolean;
  transcript_style?: "clean" | "verbatim";
  transcript_style_notice_seen?: boolean;
  active_model?: string;
  active_revision?: string;
  quality: SettingsQuality;
  device_override: string;
  transcription_terms: string[];
  /**
   * Spellings the transcriber produces for names it gets wrong, one group per
   * name: the first entry is what someone would type, the rest are what the
   * transcript actually says. Searching for any of them finds all of them.
   */
  search_aliases: string[][];
  source: string;
  detected_gpu: boolean;
  cores: number;
  hardware_fingerprint: string;
  effective: SettingsEffective;
}

export interface SettingsUpdate {
  retain_video?: boolean;
  meeting_format?: "opus" | "json";
  source_retention?: "storage-policy" | "delete-after-processing";
  transcription_enabled?: boolean;
  share_audience?: ShareAudience;
  share_with_starter?: boolean;
  transcript_style?: "clean" | "verbatim";
  transcript_style_notice_seen?: boolean;
  active_model?: string;
  active_revision?: string;
  quality?: SettingsQuality;
  device_override?: string;
  transcription_terms?: string[];
  search_aliases?: string[][];
}

// --- LLM settings (D-696): mirror GET/PUT <basePath>/settings/llm. Keys are
// write-only: the server reports api_key_configured and never the value.

export interface LLMProviderView {
  id: string;
  name: string;
  base_url: string;
  api_key_configured: boolean;
  // 0 means "use the recorder default" (900s / 4096 tokens).
  timeout_sec: number;
  max_tokens: number;
  // The endpoint's default model: what every step on it asks for unless the
  // step names one of its own (D-749). Empty means the recorder's own default.
  model: string;
}

export interface LLMStep {
  enabled: boolean;
  provider: string;
  model: string;
  // The workflow this step runs, by id. Empty means the shipped default,
  // which is what a settings file written before D-719 reads as.
  template: string;
}

export interface LLMEffectiveStep {
  provider: string;
  base_url: string;
  model: string;
  api_key_configured: boolean;
  // True when this step has no endpoint of its own and is running on another
  // step's — so it moves when that one moves (D-719).
  inherited: boolean;
}

export interface LLMSettings {
  providers: LLMProviderView[];
  summary: LLMStep;
  // The endpoint an insight runs on. Off means it inherits the summary's,
  // never that insights are unavailable (D-719).
  insight: LLMStep;
  effective: {
    summary: LLMEffectiveStep | null;
    insight: LLMEffectiveStep | null;
  };
}

// api_key semantics on PUT: omitted/null keeps the stored key for that id,
// "" clears it, any other string replaces it.
export interface LLMProviderUpdate {
  id: string;
  name: string;
  base_url: string;
  api_key?: string | null;
  timeout_sec?: number;
  max_tokens?: number;
  model?: string;
}

export interface LLMSettingsUpdate {
  providers?: LLMProviderUpdate[];
  summary?: LLMStep;
  insight?: LLMStep;
}

// The event webhook (GET/PUT operator/settings/webhook, docs/events.md). The
// secret is write-only: the server only ever says whether one is set.
export interface WebhookDelivery {
  last_delivered_at: string;
  // When an event was last given up on.
  last_failed_at: string;
  // Counts over the outbox, which keeps rows for 7 days.
  delivered: number;
  waiting: number;
  failed: number;
  last_error: string;
  last_error_at: string;
}

export interface WebhookSettings {
  url: string;
  secret_set: boolean;
  events: string[];
  // How long one request may take, in whole seconds from 1 to 60.
  timeout_seconds: number;
  // Every event a receiver can subscribe to, in the operator's order.
  catalog: string[];
  // The admin's optional reason, shown after "A summary of this meeting was sent to
  // {host}." on meetings whose summary was sent. Kept while summary.completed
  // is unticked. "" when there is none, or the operator is older.
  summary_notice: string;
  // Summaries are sent, but meetings cannot name the address (a 0.4.0 one), so
  // they show no notice until it is saved again (#532).
  summary_notice_unnamed: boolean;
  delivery: WebhookDelivery;
  // Why the saved settings were refused at startup; url, secret_set and
  // events are empty when it is set.
  error: string;
}

// A field left out keeps its stored value. secret "" clears it.
export interface WebhookSettingsUpdate {
  url?: string;
  secret?: string;
  events?: string[];
  timeout_seconds?: number;
  summary_notice?: string;
}

// What POST operator/settings/webhook/test reports: an HTTP status when the
// receiver answered (any status), else the reason there was no answer.
export interface WebhookTestResult {
  status: number | null;
  error: string;
  // Set when the operator refused to connect, for a reason the panel words
  // itself: "webhook_address_not_allowed". Empty otherwise.
  error_code: string;
  duration_ms: number;
}

export interface LLMModel {
  id: string;
  name?: string;
  context_length?: number;
}

// One Nextcloud share model. The browser only provisions Zirmeto's owner account.
export interface StorageServiceAccount {
  user: string;
  known: boolean;
  exists: boolean;
  reset_occ: string;
}

export interface StorageSetupStep {
  id: string;
  action: string;
  title: string;
  args: Record<string, string>;
  browser: boolean;
  occ: string;
}

export interface StorageStatus {
  service_account: StorageServiceAccount;
  ok: boolean;
  state: string;
  step: string;
  detail: string;
  checked_at: string;
  setup: StorageSetupStep[];
}

// --- Insight templates (D-718): mirror GET <basePath>/settings/workflows.
// Built-ins are compiled into the recorder image and cannot be written; custom
// templates are files on the app's volume, written with
// PUT/DELETE <basePath>/settings/workflows/<id> (D-819).

// What the panel sends to save a custom template. The version is the
// operator's to bump, so it is not part of the request.
export interface InsightTemplateDraft {
  name: string;
  description: string;
  instruction: string;
}

export interface InsightWorkflow {
  id: string;
  // The immutable version of the prompt. A change is a new version, never an
  // edit in place, so (id, version) names one set of bytes forever.
  version: string;
  // SHA-256 of those bytes. An insight document records it, which is how a
  // document a month old can be traced to the prompt that made it.
  sha256: string;
  name: string;
  // One sentence for the person choosing it: what it does and what comes
  // back. Built-ins and custom templates have the same three visible parts,
  // name, description and prompt; whether one asks for a question is read off
  // the instruction's {{QUESTION}} slot, never declared.
  description: string;
  // Where the bytes came from — "Built in" for everything shipped in the
  // image, "Custom" for a template file on the app's volume (D-819). Derived
  // by the recorder, never written on a row.
  origin: string;
  // The system prompt with its template already spliced in: the exact bytes
  // sent to the model, not a description of them.
  instruction: string;
  // Set on a custom template that cannot run, saying why. Such a row has no
  // hash, cannot be chosen, and is listed so an administrator can fix it.
  error: string;
}

export interface SpeechModel {
  id: string; name: string; description: string; revision: string;
  download_bytes: number; installed_bytes: number; installed: boolean; ready: boolean; device: string;
  // "speech" transcribes; "diarization" separates the voices on a shared
  // device and "embedding" reads transcripts for topic suggestions; neither
  // is ever the transcription model. Absent from older operators.
  kind?: "speech" | "diarization" | "embedding";
  // Diarization and embedding only: whether this server's runtime can run it.
  runtime_supported?: boolean;
  // Set while this model is not installed, or is installed but failed its
  // runtime check (not while that check is still to run): the retired model
  // it replaced whose files are still installed, which recordings are
  // transcribed with meanwhile.
  stand_in?: string;
}
export interface SpeechModelJob {
  id: string; model: string; revision: string; device: string; state: string; error?: string; updated_at: string;
  progress: { phase: string; file?: string; completed_bytes: number; total_bytes: number; reused_bytes: number };
}
export interface SpeechModelInventory {
  models: SpeechModel[]; jobs: SpeechModelJob[]; downloads_allowed: boolean; device: string;
}

// TopicSettingsStatus is ADMIN `GET operator/settings/topics`
// (docs/proposals/automatic-tagging): the switch, work counts that say
// nothing of what was suggested, and who last edited the topic library. It
// never carries suggestion or verdict counts.
export interface TopicSettingsStatus {
  enabled: boolean;
  threads: number;
  available: boolean;
  ready: boolean;
  reason?: string;
  modelRevision?: string;
  scorerVersion: number;
  enabledAt?: string;
  backfillSince?: string;
  counts: Record<string, number>;
  unavailable: Record<string, number>;
  oldestWaitingSeconds: number;
  blocked: { meeting: string; reason: string; error?: string }[];
  vectorsBytes: number;
  estimateSecondsPerMeeting: number;
  worker: TopicWorkerStatus;
  // The library's newest edits, at most 50: which tag, and the user id of
  // who made each. Administrators only.
  audit: { tagId: string; revision: number; kind: string; actor: string; at: string; redacted: boolean }[];
}

// A wait of the whole topics worker: something every meeting needs did not
// answer, so no meeting is read and none uses an attempt until it does.
export type TopicWorkerHoldReason = "archive-unavailable" | "definitions-failed" | "model-unavailable";

export interface TopicWorkerStatus {
  // Why the worker last did not run, such as a wait of the whole worker.
  paused?: string;
  // The wait in force now, with the error that started it; absent when the
  // worker is not waiting. An older operator never sends it.
  // A reason this app does not know yet still comes through; `string & {}`
  // keeps the known ones offered by the editor.
  hold?: { reason: TopicWorkerHoldReason | (string & {}); cause?: string };
  // What still fails now outside any one meeting, one English sentence each
  // (a failing gate fit or rescore, definitions too long for the model);
  // absent when nothing does. An older operator never sends it.
  problems?: string[];
  // The worker's last error, for logs and older apps: a newer operator also
  // sends it, beside hold and problems.
  lastError?: string;
}

export interface TopicBackfillResult { queued: number; estimateSeconds: number }

// StorageUsage is the first-pass accounting view (D-804): apparent file bytes
// in the folders that hold a recording or its build artifacts. It deliberately
// does not claim filesystem allocation, free space, or a de-duplicated total.
export interface StorageUsageSource {
  id: string;
  label: string;
  location: string;
  bytes: number;
  duration_ms: number;
  files: number;
  collections: number;
  requests: number;
  error: string;
}

export interface StorageUsage {
  measured_at: string;
  duration_ms: number;
  sources: StorageUsageSource[];
}

export interface ArtifactStorageFileType {
  extension: string;
  bytes: number;
  files: number;
}

export interface DetailedStorageDirectory {
  id: string;
  label: string;
  location: string;
  bytes: number;
  files: number;
  collections: number;
  formats: ArtifactStorageFileType[];
  error: string;
}

export interface StorageUsageDay { date: string; bytes: number; files: number }
export interface StorageUsageCategory {
  id: string; bytes: number; files: number;
  undated_bytes: number; undated_files: number; days: StorageUsageDay[];
}
export interface DetailedStorageUsage {
  published_category?: StorageUsageCategory | null;
  published_category_error?: string;
  categories: StorageUsageCategory[];
  category_error: string;
  measured_at: string;
  duration_ms: number;
  published: StorageUsageSource[];
  directories: DetailedStorageDirectory[];
}
