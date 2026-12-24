import type { RecordingReadiness, RecordingSetupUpdate } from "./readiness";
import type { LogStage } from "./attemptModels";
import type { RetentionSettings } from "./retention";

// GET/PUT operator/settings/imports. A 404 means the server does not serve
// imports.
export interface ImportSettings {
  max_concurrent_imports: number;
  default: number;
  max: number;
  // The largest file one import may be, in MiB (#508); the default and the
  // highest allowed are both max_file_mib_limit, 4096.
  max_file_mib: number;
  max_file_mib_limit: number;
}
import { normalizeRecordedAtMigration, type RecordedAtMigration } from "./recordedAtMigration";
import type {
  InsightTemplateDraft,
  InsightWorkflow,
  Job,
  JobAttempt,
  JobDetailResponse,
  LLMEffectiveStep,
  LLMModel,
  LLMProviderView,
  LLMSettings,
  LLMSettingsUpdate,
  LLMStep,
  Settings,
  SpeechModelInventory,
  SpeechModelJob,
  SummaryPlan,
  TopicBackfillResult,
  TopicSettingsStatus,
  SettingsEffective,
  SettingsQuality,
  SettingsUpdate,
  StorageServiceAccount,
  WebhookDelivery,
  WebhookSettings,
  WebhookSettingsUpdate,
  WebhookTestResult,
  StorageSetupStep,
  StorageStatus,
  StorageUsageCategory,
  StorageUsage,
  StorageUsageSource,
  DetailedStorageUsage,
  DetailedStorageDirectory,
  ArtifactStorageFileType,
} from "./types";

const SETTINGS_QUALITIES: readonly SettingsQuality[] = ["fast", "balanced", "best"];

export interface OperatorStateChangeEvent {
  availability?: JobDetailResponse["availability"];
  type: string;
  job_id: string;
  attempt_number?: number;
  at: string;
  job: Job;
  attempt?: JobAttempt;
  sharing?: JobDetailResponse["sharing"];
}

interface OperatorStreamHandlers {
  onOpen?: () => void;
  onError?: () => void;
  onStateChange: (event: OperatorStateChangeEvent) => void;
}

interface CreateJobResponse {
  id: string;
}

interface StopJobResponse {
  id: string;
}

interface RerunJobResponse {
  id: string;
  attempt_number: number;
}

export class OperatorHttpError extends Error {
  status: number;
  // The error body's other fields, for a refusal that names more than its
  // sentence (a 409 on a template delete names the step that uses it).
  details: Record<string, unknown>;

  constructor(status: number, message: string, details: Record<string, unknown> = {}) {
    super(message);
    this.name = "OperatorHttpError";
    this.status = status;
    this.details = details;
  }
}

export class OperatorClient {
  #baseUrl: string;

  constructor(baseUrl: string) {
    this.#baseUrl = baseUrl.replace(/\/+$/, "");
  }

  async getReadiness(): Promise<RecordingReadiness> {
    return this.#request<RecordingReadiness>("/health");
  }

  // `only` names rows to re-check, and runs just the probes behind them. Omitted,
  // every probe runs — what "Run all checks" asks for.
  async checkReadiness(only?: string[]): Promise<RecordingReadiness> {
    if (!only || only.length === 0) {
      return this.#request<RecordingReadiness>("/health/check", { method: "POST" });
    }
    return this.#request<RecordingReadiness>("/health/check", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ only }),
    });
  }

  // Starts a repair the operator performs itself and returns the checklist as it
  // stands. The work outlives the request, so the row reports that it is running
  // and the next read says how it went.
  async repairReadiness(action: string): Promise<RecordingReadiness> {
    return this.#request<RecordingReadiness>("/health/repair", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action }),
    });
  }

  async updateRecordingSetup(payload: RecordingSetupUpdate): Promise<RecordingReadiness> {
    return this.#request<RecordingReadiness>("/talk/setup", {
      method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload),
    });
  }

  // The recordedAtUtc file migration (recorded_at_migration.go). Read from
  // /status, which answers 503 with the same body when something ELSE is
  // unhealthy — the migration's block is still the answer then.
  async getRecordedAtMigration(): Promise<RecordedAtMigration> {
    const response = await fetch(`${this.#baseUrl}/status`, { headers: { Accept: "application/json" }, cache: "no-store" });
    let payload: unknown = null;
    try {
      payload = await response.json();
    } catch {
      // not the operator's status body
    }
    const block = payload && typeof payload === "object" ? (payload as Record<string, unknown>).recorded_at_migration : undefined;
    if (!response.ok && block === undefined) {
      const message = payload && typeof payload === "object" && typeof (payload as { error?: unknown }).error === "string"
        ? (payload as { error: string }).error : `${response.status} ${response.statusText}`;
      throw new OperatorHttpError(response.status, message);
    }
    return normalizeRecordedAtMigration(block);
  }

  async startRecordedAtMigration(): Promise<RecordedAtMigration> {
    return normalizeRecordedAtMigration(await this.#request<unknown>("/migrations/recorded-at/start", { method: "POST" }));
  }

  async pauseRecordedAtMigration(): Promise<RecordedAtMigration> {
    return normalizeRecordedAtMigration(await this.#request<unknown>("/migrations/recorded-at/pause", { method: "POST" }));
  }

  async listJobs(): Promise<Job[]> {
    return this.#request<Job[]>("/jobs");
  }

  async getJobDetail(jobId: string): Promise<JobDetailResponse> {
    return this.#request<JobDetailResponse>(`/jobs/${encodeURIComponent(jobId)}`);
  }

  async startJob(url: string): Promise<CreateJobResponse> {
    return this.#request<CreateJobResponse>("/jobs?provider=nextcloud-talk", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify({
        platform: "nextcloud-talk",
        url,
      }),
    });
  }

  async stopJob(jobId: string): Promise<StopJobResponse> {
    return this.#request<StopJobResponse>(`/jobs/${encodeURIComponent(jobId)}/stop`, {
      method: "POST",
    });
  }

  async retryMediaCleanup(jobId: string): Promise<{ status: string }> {
    return this.#request(`/jobs/${encodeURIComponent(jobId)}/cleanup`, { method: "POST" });
  }

  // What writing this run's summary would cost, before anything is sent.
  async getJobSummary(jobId: string): Promise<SummaryPlan> {
    return this.#request<SummaryPlan>(`/jobs/${encodeURIComponent(jobId)}/summary`);
  }

  // Queues a summarize attempt. replace must be true to rewrite a summary the
  // meeting already has.
  async writeJobSummary(jobId: string, replace: boolean): Promise<RerunJobResponse> {
    return this.#request<RerunJobResponse>(`/jobs/${encodeURIComponent(jobId)}/summary`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ replace }),
    });
  }

  // Where one step's log for an attempt is served; ?download=1 is the whole
  // file as an attachment (D-816).
  attemptLogUrl(jobId: string, attempt: number, stage: LogStage, download = false): string {
    return `${this.#baseUrl}/jobs/${encodeURIComponent(jobId)}/attempts/${attempt}/logs/${stage}${download ? "?download=1" : ""}`;
  }

  // The end of one step's log, and whether anything before it was left out.
  async getAttemptLog(jobId: string, attempt: number, stage: LogStage): Promise<{ text: string; truncated: boolean }> {
    const response = await fetch(this.attemptLogUrl(jobId, attempt, stage), { headers: { Accept: "text/plain" } });
    if (!response.ok) {
      let message = `${response.status} ${response.statusText}`;
      try {
        const payload = (await response.json()) as { error?: string };
        if (typeof payload.error === "string" && payload.error.trim() !== "") message = payload.error;
      } catch {
        // keep the status text
      }
      throw new OperatorHttpError(response.status, message);
    }
    return { text: await response.text(), truncated: response.headers.get("X-Zirmeto-Log-Truncated") === "1" };
  }

  async rerunJob(jobId: string): Promise<RerunJobResponse> {
    return this.#request<RerunJobResponse>(`/jobs/${encodeURIComponent(jobId)}/rerun`, {
      method: "POST",
    });
  }

  /** Shares a published meeting with its room's audience again, adding only
   * who is missing (D-885). Answers with the new share outcome. */
  async reshareJob(jobId: string): Promise<{ sharing?: JobDetailResponse["sharing"] }> {
    return this.#request<{ sharing?: JobDetailResponse["sharing"] }>(`/jobs/${encodeURIComponent(jobId)}/reshare`, {
      method: "POST",
    });
  }

  async getSpeechModels(device: string): Promise<SpeechModelInventory> {
    return this.#request<SpeechModelInventory>(`/settings/models?device=${encodeURIComponent(device)}`);
  }
  async installSpeechModel(model: string, revision: string, device: string): Promise<SpeechModelJob> {
    return this.#request<SpeechModelJob>("/settings/models/install", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({model, revision, device}) });
  }
  async speechModelJobAction(id: string, action: "cancel" | "retry"): Promise<unknown> {
    return this.#request(`/settings/models/jobs/${encodeURIComponent(id)}/${action}`, { method: "POST" });
  }

  async getTopicSettings(): Promise<TopicSettingsStatus> {
    return this.#request<TopicSettingsStatus>("/settings/topics");
  }
  async putTopicSettings(payload: { enabled?: boolean; threads?: number }): Promise<TopicSettingsStatus> {
    return this.#request<TopicSettingsStatus>("/settings/topics", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload) });
  }
  async startTopicBackfill(since?: string, limit?: number): Promise<TopicBackfillResult> {
    return this.#request<TopicBackfillResult>("/settings/topics/backfill", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ since, limit }) });
  }
  async retryTopicMeetings(meetings?: string[]): Promise<{ retried: number }> {
    return this.#request<{ retried: number }>("/settings/topics/retry", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(meetings ? { meetings } : {}) });
  }

  async getSettings(): Promise<Settings> {
    return normalizeSettings(await this.#request<unknown>("/settings"));
  }

  async putSettings(payload: SettingsUpdate): Promise<Settings> {
    return normalizeSettings(
      await this.#request<unknown>("/settings", {
        method: "PUT",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify(payload),
      }),
    );
  }

  async getLLMSettings(): Promise<LLMSettings> {
    return normalizeLLMSettings(await this.#request<unknown>("/settings/llm"));
  }

  async putLLMSettings(payload: LLMSettingsUpdate): Promise<LLMSettings> {
    return normalizeLLMSettings(
      await this.#request<unknown>("/settings/llm", {
        method: "PUT",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify(payload),
      }),
    );
  }

  async getWebhookSettings(): Promise<WebhookSettings> {
    return normalizeWebhookSettings(await this.#request<unknown>("/settings/webhook"));
  }

  async putWebhookSettings(payload: WebhookSettingsUpdate): Promise<WebhookSettings> {
    return normalizeWebhookSettings(
      await this.#request<unknown>("/settings/webhook", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      }),
    );
  }

  // Sends one webhook.test event to the SAVED receiver. A receiver's 4xx/5xx
  // is a result here, not a failed call; only a refusal by the operator (409
  // webhook_not_configured) throws.
  async testWebhook(): Promise<WebhookTestResult> {
    const raw = (await this.#request<unknown>("/settings/webhook/test", { method: "POST" })) ?? {};
    const value = raw as Record<string, unknown>;
    const status = typeof value.status === "number" && Number.isInteger(value.status) && value.status > 0 ? value.status : null;
    return {
      status,
      error: status === null ? asString(value.error) : "",
      error_code: status === null ? asString(value.error_code) : "",
      duration_ms: asNonNegativeNumber(value.duration_ms),
    };
  }

  async listProviderModels(providerId: string): Promise<LLMModel[]> {
    const raw = await this.#request<{ models?: unknown }>(
      `/settings/llm/providers/${encodeURIComponent(providerId)}/models`,
    );
    if (!Array.isArray(raw.models)) {
      return [];
    }
    return raw.models
      .filter((item): item is Record<string, unknown> => item != null && typeof item === "object")
      .filter((item) => typeof item.id === "string" && item.id !== "")
      .map((item) => ({
        id: item.id as string,
        name: typeof item.name === "string" ? item.name : undefined,
        context_length:
          typeof item.context_length === "number" && Number.isFinite(item.context_length)
            ? item.context_length
            : undefined,
      }));
  }

  async getStorage(): Promise<StorageStatus> {
    return normalizeStorage(await this.#request<unknown>("/storage"));
  }

  async getStorageUsage(): Promise<StorageUsage> {
    return normalizeStorageUsage(await this.#request<unknown>("/storage/usage"));
  }

  async recalculateStorageUsage(): Promise<StorageUsage> {
    return normalizeStorageUsage(
      await this.#request<unknown>("/storage/usage", { method: "POST" }),
    );
  }

  async getDetailedStorageUsage(): Promise<DetailedStorageUsage> {
    return normalizeDetailedStorageUsage(await this.#request<unknown>("/storage/usage/details"));
  }

  async recalculateDetailedStorageUsage(): Promise<DetailedStorageUsage> {
    return normalizeDetailedStorageUsage(
      await this.#request<unknown>("/storage/usage/details", { method: "POST" }),
    );
  }

  retentionOperations(offset = 0): Promise<import("./retention").RetentionOperations> {
    return this.#request(`/storage/retention/operations?offset=${offset}`);
  }
  previewRetention(settings: RetentionSettings): Promise<import("./retention").RetentionPreview> {
 return this.#request("/storage/retention/preview",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(settings)});
 }
  getRetention(): Promise<RetentionSettings> {
    return this.#request<RetentionSettings>("/storage/retention", { cache: "no-store" });
  }
  putRetention(settings: RetentionSettings): Promise<RetentionSettings> {
    return this.#request<RetentionSettings>("/storage/retention", {
      method: "PUT", headers: { "Content-Type": "application/json", "If-Match": `"${settings.revision}"` },
      body: JSON.stringify(settings),
    });
  }

  // How many imports run at once and how large one may be: the
  // administrator's values, saved on the operator's volume, applied without a
  // restart and kept across redeploys.
  getImportSettings(): Promise<ImportSettings> {
    return this.#request<ImportSettings>("/settings/imports", { cache: "no-store" });
  }
  putImportSettings(update: { max_concurrent_imports?: number; max_file_mib?: number }): Promise<ImportSettings> {
    return this.#request<ImportSettings>("/settings/imports", {
      method: "PUT", headers: { "Content-Type": "application/json" },
      body: JSON.stringify(update),
    });
  }

  // Re-probe Nextcloud after browser-side account creation.
  async recheckStorage(): Promise<StorageStatus> {
    return normalizeStorage(
      await this.#request<unknown>("/storage", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: "recheck" }),
      }),
    );
  }

  async listInsightWorkflows(): Promise<InsightWorkflow[]> {
    return normalizeInsightWorkflows(await this.#request<unknown>("/settings/workflows"));
  }

  // Writes one custom template. The operator checks it against the recorder's
  // registry and refuses (400, with the recorder's reason) one that would not
  // run, so a rejection here is the message to show. createOnly sends
  // `If-None-Match: *`: the operator answers 412 rather than replace a
  // template that is already there under this id.
  async saveInsightTemplate(
    id: string,
    draft: InsightTemplateDraft,
    options: { createOnly?: boolean } = {},
  ): Promise<InsightWorkflow> {
    const saved = normalizeInsightWorkflows([
      await this.#request<unknown>(`/settings/workflows/${encodeURIComponent(id)}`, {
        method: "PUT",
        headers: {
          "Content-Type": "application/json",
          ...(options.createOnly ? { "If-None-Match": "*" } : {}),
        },
        body: JSON.stringify(draft),
      }),
    ]);
    if (saved.length !== 1) {
      throw new Error("the saved template came back in a shape this app does not understand");
    }
    return saved[0];
  }

  async deleteInsightTemplate(id: string): Promise<void> {
    await this.#request<unknown>(`/settings/workflows/${encodeURIComponent(id)}`, { method: "DELETE" });
  }

  openEventStream(handlers: OperatorStreamHandlers): EventSource {
    const eventSource = new EventSource(`${this.#baseUrl}/events`);
    const handleMessage = (event: MessageEvent<string>) => {
      const payload = JSON.parse(event.data) as OperatorStateChangeEvent;
      handlers.onStateChange(payload);
    };
    eventSource.onopen = () => {
      handlers.onOpen?.();
    };
    eventSource.onerror = () => {
      handlers.onError?.();
    };
    eventSource.onmessage = handleMessage;
    eventSource.addEventListener("job.created", handleMessage as EventListener);
    eventSource.addEventListener("job.updated", handleMessage as EventListener);
    eventSource.addEventListener("attempt.updated", handleMessage as EventListener);
    return eventSource;
  }

  async #request<T>(path: string, init?: RequestInit): Promise<T> {
    const response = await fetch(`${this.#baseUrl}${path}`, {
      ...init,
      headers: {
        Accept: "application/json",
        ...(init?.headers ?? {}),
      },
    });
    if (!response.ok) {
      let message = `${response.status} ${response.statusText}`;
      let details: Record<string, unknown> = {};
      try {
        const payload = (await response.json()) as { error?: string } & Record<string, unknown>;
        if (typeof payload.error === "string" && payload.error.trim() !== "") {
          message = payload.error;
        }
        if (payload && typeof payload === "object") {
          details = payload;
        }
      } catch {
        // ignore JSON parse failures and keep status text
      }
      throw new OperatorHttpError(response.status, message, details);
    }
    return (await response.json()) as T;
  }
}

// normalizeSettings keeps the panel resilient to the settings contract drifting:
// missing fields fall back to safe defaults and unknown quality values degrade to
// "balanced" so the UI always has a renderable, well-typed shape.
function normalizeSettings(raw: unknown): Settings {
  const value = (raw ?? {}) as Record<string, unknown>;
  const rawEffective =
    value.effective != null && typeof value.effective === "object"
      ? (value.effective as Record<string, unknown>)
      : {};
  const effective: SettingsEffective = {
    quality: normalizeQuality(rawEffective.quality),
    device: asString(rawEffective.device),
    model: asString(rawEffective.model),
    model_download_mb: asNumber(rawEffective.model_download_mb),
    min_free_memory_mb: asNumber(rawEffective.min_free_memory_mb),
    note: asString(rawEffective.note),
  };
  return {
    meeting_format: value.meeting_format === "json" ? "json" : "opus",
    source_retention: value.source_retention === "delete-after-processing" ? "delete-after-processing" : "storage-policy",
    transcription_enabled: value.transcription_enabled === true,
    retain_video: value.retain_video === true,
    // Kept, or the panel would show the whole room after a reload and the next
    // save, of any setting, would send that and widen later recordings.
    share_audience:
      value.share_audience === "attendees" || value.share_audience === "moderators" ? value.share_audience : "room",
    // Likewise: only an explicit false leaves the starter out.
    share_with_starter: value.share_with_starter !== false,
    transcript_style: value.transcript_style === "clean" || value.transcript_style === "verbatim" ? value.transcript_style : undefined,
    transcript_style_notice_seen: value.transcript_style_notice_seen === true,
    active_model: asString(value.active_model),
    active_revision: asString(value.active_revision),
    quality: normalizeQuality(value.quality),
    device_override: asString(value.device_override),
    transcription_terms: asStringArray(value.transcription_terms),
    search_aliases: asStringArrayArray(value.search_aliases),
    source: asString(value.source) || "auto",
    detected_gpu: value.detected_gpu === true,
    cores: typeof value.cores === "number" && Number.isFinite(value.cores) ? value.cores : 0,
    hardware_fingerprint: asString(value.hardware_fingerprint),
    effective,
  };
}

function normalizeQuality(value: unknown): SettingsQuality {
  return SETTINGS_QUALITIES.includes(value as SettingsQuality)
    ? (value as SettingsQuality)
    : "balanced";
}

function asNumber(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function asString(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function asStringArrayArray(value: unknown): string[][] {
  if (!Array.isArray(value)) {
    return [];
  }
  return value.map((group) => asStringArray(group)).filter((group) => group.length > 0);
}

function asStringArray(value: unknown): string[] {
  if (!Array.isArray(value)) {
    return [];
  }
  return value.filter((item): item is string => typeof item === "string");
}

// normalizeLLMSettings mirrors normalizeSettings: tolerate contract drift so
// the panel always has a renderable shape, and never carry a raw key even if a
// buggy server were to send one.
function normalizeLLMSettings(raw: unknown): LLMSettings {
  const value = (raw ?? {}) as Record<string, unknown>;
  const effective =
    value.effective != null && typeof value.effective === "object"
      ? (value.effective as Record<string, unknown>)
      : {};
  const providers = Array.isArray(value.providers)
    ? value.providers
        .filter((item): item is Record<string, unknown> => item != null && typeof item === "object")
        // Typed on the callback rather than left to inference: a field added
        // to LLMProviderView but not copied here is otherwise invisible to
        // the compiler, and that is exactly how `model` was served by the
        // operator, dropped on the way in, and then sent back empty (D-749).
        .map((item): LLMProviderView => ({
          id: asString(item.id),
          name: asString(item.name),
          base_url: asString(item.base_url),
          api_key_configured: item.api_key_configured === true,
          timeout_sec: asNonNegativeNumber(item.timeout_sec),
          max_tokens: asNonNegativeNumber(item.max_tokens),
          model: asString(item.model),
        }))
        .filter((item) => item.id !== "")
    : [];
  return {
    providers,
    summary: normalizeLLMStep(value.summary),
    insight: normalizeLLMStep(value.insight),
    effective: {
      summary: normalizeLLMEffectiveStep(effective.summary),
      insight: normalizeLLMEffectiveStep(effective.insight),
    },
  };
}

// normalizeWebhookSettings: a renderable shape whatever the operator sends,
// and never a secret, even from a buggy server.
export function normalizeWebhookSettings(raw: unknown): WebhookSettings {
  const value = (raw ?? {}) as Record<string, unknown>;
  const delivery = (value.delivery != null && typeof value.delivery === "object" ? value.delivery : {}) as Record<string, unknown>;
  const normalizedDelivery: WebhookDelivery = {
    last_delivered_at: asString(delivery.last_delivered_at),
    last_failed_at: asString(delivery.last_failed_at),
    delivered: asNonNegativeNumber(delivery.delivered),
    waiting: asNonNegativeNumber(delivery.waiting),
    failed: asNonNegativeNumber(delivery.failed),
    last_error: asString(delivery.last_error),
    last_error_at: asString(delivery.last_error_at),
  };
  return {
    url: asString(value.url),
    secret_set: value.secret_set === true,
    events: asStringArray(value.events),
    timeout_seconds: asNonNegativeNumber(value.timeout_seconds),
    catalog: asStringArray(value.catalog),
    summary_notice: asString(value.summary_notice),
    summary_notice_unnamed: value.summary_notice_unnamed === true,
    delivery: normalizedDelivery,
    error: asString(value.error),
  };
}

function normalizeLLMStep(raw: unknown): LLMStep {
  const value = (raw ?? {}) as Record<string, unknown>;
  return {
    enabled: value.enabled === true,
    provider: asString(value.provider),
    model: asString(value.model),
    template: asString(value.template),
  };
}

function normalizeLLMEffectiveStep(raw: unknown): LLMEffectiveStep | null {
  if (raw == null || typeof raw !== "object") {
    return null;
  }
  const value = raw as Record<string, unknown>;
  return {
    provider: asString(value.provider),
    base_url: asString(value.base_url),
    model: asString(value.model),
    api_key_configured: value.api_key_configured === true,
    inherited: value.inherited === true,
  };
}

function asNonNegativeNumber(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : 0;
}

function normalizeStorage(raw: unknown): StorageStatus {
  const value = (raw ?? {}) as Record<string, unknown>;
  return {
    service_account: normalizeServiceAccount(value.service_account),
    ok: value.ok === true,
    state: asString(value.state),
    step: asString(value.step),
    detail: asString(value.detail),
    checked_at: asString(value.checked_at),
    setup: normalizeSetupSteps(value.setup),
  };
}

function normalizeServiceAccount(value: unknown): StorageServiceAccount {
  const row = (value ?? {}) as Record<string, unknown>;
  return {
    user: asString(row.user),
    known: row.known === true,
    exists: row.exists === true,
    reset_occ: asString(row.reset_occ),
  };
}

function normalizeSetupSteps(value: unknown): StorageSetupStep[] {
  if (!Array.isArray(value)) return [];
  return value.flatMap((entry) => {
    if (entry == null || typeof entry !== "object") return [];
    const row = entry as Record<string, unknown>;
    const id = asString(row.id);
    const action = asString(row.action);
    if (!id || !action) return [];
    const args: Record<string, string> = {};
    if (row.args != null && typeof row.args === "object" && !Array.isArray(row.args)) {
      for (const [key, raw] of Object.entries(row.args as Record<string, unknown>)) {
        if (typeof raw === "string") args[key] = raw;
      }
    }
    return [{ id, action, title: asString(row.title), args,
      browser: row.browser === true, occ: asString(row.occ) }];
  });
}

function asCount(value: unknown): number { return Math.max(0, Math.floor(asNumber(value))); }

function normalizeStorageUsage(raw: unknown): StorageUsage {
  const value = raw != null && typeof raw === "object" ? (raw as Record<string, unknown>) : {};
  const sources: StorageUsageSource[] = [];
  if (Array.isArray(value.sources)) {
    for (const item of value.sources) {
      if (item == null || typeof item !== "object") continue;
      const row = item as Record<string, unknown>;
      const id = asString(row.id);
      if (id === "") continue;
      sources.push({
        id,
        label: asString(row.label) || id,
        location: asString(row.location),
        bytes: Math.max(0, asNumber(row.bytes)),
        duration_ms: Math.max(0, asNumber(row.duration_ms)),
        files: asCount(row.files),
        collections: asCount(row.collections),
        requests: asCount(row.requests),
        error: asString(row.error),
      });
    }
  }
  return {
    measured_at: asString(value.measured_at),
    duration_ms: Math.max(0, asNumber(value.duration_ms)),
    sources,
  };
}

function normalizeDetailedStorageUsage(raw: unknown): DetailedStorageUsage {
  const value = raw != null && typeof raw === "object" ? (raw as Record<string, unknown>) : {};
  const published = normalizeStorageUsage({ sources: value.published }).sources;
  const directories: DetailedStorageDirectory[] = [];
  if (Array.isArray(value.directories)) {
    for (const rawRoot of value.directories) {
      if (rawRoot == null || typeof rawRoot !== "object") continue;
      const row = rawRoot as Record<string, unknown>;
      const id = asString(row.id);
      if (id === "") continue;
      const formats: ArtifactStorageFileType[] = [];
      if (Array.isArray(row.formats)) {
        for (const rawFormat of row.formats) {
          if (rawFormat == null || typeof rawFormat !== "object") continue;
          const format = rawFormat as Record<string, unknown>;
          const extension = asString(format.extension);
          if (extension === "") continue;
          formats.push({
            extension,
            bytes: Math.max(0, asNumber(format.bytes)),
            files: asCount(format.files),
          });
        }
      }
      directories.push({
        id,
        label: asString(row.label) || id,
        location: asString(row.location),
        bytes: Math.max(0, asNumber(row.bytes)),
        files: asCount(row.files),
        collections: asCount(row.collections),
        formats,
        error: asString(row.error),
      });
    }
  }
  return {
    measured_at: asString(value.measured_at),
    duration_ms: Math.max(0, asNumber(value.duration_ms)),
    published,
    directories,
    category_error: asString(value.category_error),
    published_category: normalizeStorageCategories([value.published_category])[0] ?? null,
    published_category_error: asString(value.published_category_error),
    categories: normalizeStorageCategories(value.categories),
  };
}

function normalizeStorageCategories(raw: unknown): StorageUsageCategory[] {
  return Array.isArray(raw) ? raw.filter((row): row is Record<string, unknown> => row != null && typeof row === "object" && typeof row.id === "string").map((row): StorageUsageCategory => ({
      id: asString(row.id), bytes: Math.max(0, asNumber(row.bytes)), files: asCount(row.files),
      undated_bytes: Math.max(0, asNumber(row.undated_bytes)), undated_files: asCount(row.undated_files),
      days: Array.isArray(row.days) ? row.days.filter((day): day is Record<string, unknown> => day != null && typeof day === "object" && typeof day.date === "string").map(day => ({ date: asString(day.date), bytes: Math.max(0, asNumber(day.bytes)), files: asCount(day.files) })) : [],
    })) : [];
}

function normalizeInsightWorkflows(raw: unknown): InsightWorkflow[] {
  if (!Array.isArray(raw)) {
    throw new Error("the workflow registry came back in a shape this app does not understand");
  }
  return raw
    .filter((item): item is Record<string, unknown> => item != null && typeof item === "object")
    .map((item) => ({
      id: asString(item.id),
      version: asString(item.version),
      sha256: asString(item.sha256),
      name: asString(item.name),
      description: asString(item.description),
      origin: asString(item.origin),
      instruction: asString(item.instruction),
      error: asString(item.error),
    }))
    .filter((item) => item.id !== "" && (item.sha256 !== "" || item.error !== ""));
}

// runnableWorkflows drops the broken custom templates the registry lists for
// the panel's sake: they cannot be chosen anywhere a template runs (D-819).
export function runnableWorkflows<T extends { error?: string }>(list: readonly T[]): T[] {
  return list.filter((workflow) => !workflow.error);
}
