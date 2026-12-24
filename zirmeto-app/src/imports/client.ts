// The import client (D-828): staging into the caller's own Files, the operator
// imports API, and Nextcloud's sharee search.
//
// Staging deliberately does NOT go through the operator. The browser PUTs the
// file over Nextcloud's own WebDAV into `.CassiniImports/` in the caller's
// Files — same origin, session cookie plus requesttoken, the transport the
// Files app itself uses — so the operator API keeps its small-JSON-only
// invariant and the large transfer rides infrastructure already sized for it.
// The operator later pulls the staged file AS THE CALLER and removes it after
// a successful import.

import { get } from "svelte/store";
import { LL } from "cassini-viewer/i18n";
import { resolvePublishedUrl } from "cassini-viewer/dataProvider";
import type { ImportAccessState, ImportAudioDetails, ImportDuplicate, ImportFileRequest, ImportJobRecord, ImportSharee, ImportSharingRequest } from "cassini-viewer/imports";
import { formatImportFileLimit, maxImportFileBytes } from "cassini-viewer/imports";

// The staging folder inside the caller's Files. Must match the operator's
// importStagingDir — it refuses staged paths anywhere else.
const STAGING_DIR = ".CassiniImports";

interface NextcloudWindowGlobals {
  requestToken?: string;
  currentUser?: string;
  getRootPath?: () => string;
  getCurrentUser?: () => { uid?: string } | null;
}

function nextcloudGlobals(): NextcloudWindowGlobals | null {
  const oc = (globalThis as { OC?: NextcloudWindowGlobals }).OC;
  return oc && typeof oc === "object" ? oc : null;
}

function nextcloudOriginUrl(path: string): string {
  const root = nextcloudGlobals()?.getRootPath?.() ?? "";
  return `${root.replace(/\/+$/, "")}${path}`;
}

function currentUserId(): string {
  const oc = nextcloudGlobals();
  const uid = oc?.getCurrentUser?.()?.uid ?? oc?.currentUser ?? "";
  if (!uid) {
    throw new Error(get(LL).app.shell.imports_client.no_session());
  }
  return uid;
}

function requestToken(): string {
  return nextcloudGlobals()?.requestToken ?? "";
}

// --- staging over WebDAV -------------------------------------------------------

// The upload heartbeat. While a PUT is live the browser renews the server's
// upload lease (importUploadLease, two minutes) every HEARTBEAT_INTERVAL_MS.
// A beat that fails is not fatal on its own: the operator may be restarting,
// or a proxy may have hiccupped, and the lease still has time on it. The
// browser gives up only after HEARTBEAT_MAX_MISSES consecutive failures — 80
// seconds of silence, inside the lease — or at once when the server says the
// row is no longer an upload (409: removed, or already settled by the
// lease-expiry reconciliation; 404: the row is gone), because then no amount
// of patience will get the bytes claimed.
export const HEARTBEAT_INTERVAL_MS = 20_000;
export const HEARTBEAT_MAX_MISSES = 4;

export type HeartbeatVerdict = "continue" | "abort";

// heartbeatVerdict decides what a failed beat means, given how many have
// failed in a row (counting this one).
export function heartbeatVerdict(error: unknown, consecutiveMisses: number): HeartbeatVerdict {
  const status = requestStatus(error);
  if (status === 409 || status === 404) return "abort";
  return consecutiveMisses >= HEARTBEAT_MAX_MISSES ? "abort" : "continue";
}

function requestStatus(error: unknown): number {
  if (typeof error === "object" && error !== null && "status" in error) {
    const status = Number((error as { status?: unknown }).status);
    return Number.isFinite(status) ? status : 0;
  }
  return 0;
}

function davBase(): string {
  return nextcloudOriginUrl(`/remote.php/dav/files/${encodeURIComponent(currentUserId())}`);
}

// A staged name that cannot collide across files or tabs, keeping enough of the
// original for the folder to stay legible to its owner.
function stagedName(fileName: string): string {
  const safe = fileName.replace(/[\\/\u0000-\u001f]/g, "_").slice(-120) || "meeting";
  const nonce = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`;
  return `${nonce}-${safe}`;
}

async function ensureStagingDir(): Promise<void> {
  const response = await fetch(`${davBase()}/${encodeURIComponent(STAGING_DIR)}`, {
    method: "MKCOL",
    credentials: "same-origin",
    headers: { requesttoken: requestToken() },
  });
  // 405 is "it already exists" — the normal case after the first import.
  if (!response.ok && response.status !== 405) {
    throw new Error(get(LL).app.shell.imports_client.staging_failed({ status: response.status }));
  }
}

// stageImportUpload registers the upload (source name, size, and the sharing —
// final from here on), PUTs the file, and resolves to the path the operator is
// given at submit. XMLHttpRequest rather than fetch for the one thing fetch
// still cannot do: upload progress events for the per-file bar.
export async function stageImportUpload(
  file: File,
  onProgress?: (sentBytes: number, totalBytes: number) => void,
  sharing: ImportSharingRequest = { share: false, audience: [] },
  audio?: ImportAudioDetails,
): Promise<string> {
  const name = stagedName(file.name);
  const stagedPath = `${STAGING_DIR}/${name}`;
  // An audio file is registered as such, with the meeting's title and start
  // (#505); a Cassini file says both itself.
  const kind = audio ? { kind: "audio", title: audio.title, ...(audio.recordedAt ? { recordedAt: audio.recordedAt } : {}) } : {};
  const prepared = await importsRequest<{ imports: ImportJobRecord[] }>(
    "",
    {
      prepare: true,
      files: [{ stagedPath, sourceName: file.name, expectedBytes: file.size, ...sharing, ...kind }],
    },
    undefined,
    { checkRecent: false },
  );
  const job = prepared.imports[0];
  if (!job) throw new Error(get(LL).app.shell.imports_client.register_failed());
  try {
    await ensureStagingDir();
    const url = `${davBase()}/${encodeURIComponent(STAGING_DIR)}/${encodeURIComponent(name)}`;
    await new Promise<void>((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open("PUT", url);
      xhr.withCredentials = true;
      xhr.setRequestHeader("requesttoken", requestToken());
      xhr.upload.onprogress = (event) => {
        if (event.lengthComputable) {
          onProgress?.(event.loaded, event.total);
        }
      };
      // Set before xhr.abort() so the rejection says why the browser gave up.
      let abortReason = "";
      const t = get(LL).app.shell.imports_client;
      xhr.onerror = () => reject(new Error(t.upload_failed()));
      xhr.onabort = () => reject(new Error(abortReason || t.upload_interrupted()));
      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) {
          onProgress?.(file.size, file.size);
          resolve();
        } else if (xhr.status === 507) {
          reject(new Error(t.not_enough_space()));
        } else {
          reject(new Error(t.upload_refused({ status: xhr.status })));
        }
      };
      let heartbeatPending = false;
      let misses = 0;
      const heartbeat = setInterval(async () => {
        if (heartbeatPending) return;
        heartbeatPending = true;
        try {
          await importsRequest(`/${encodeURIComponent(job.id)}/heartbeat`, {}, AbortSignal.timeout(15_000));
          misses = 0;
        } catch (error) {
          misses += 1;
          if (heartbeatVerdict(error, misses) === "abort") {
            abortReason =
              requestStatus(error) === 409 || requestStatus(error) === 404
                ? t.upload_unregistered()
                : t.upload_unanswered();
            xhr.abort();
          }
        } finally {
          heartbeatPending = false;
        }
      }, HEARTBEAT_INTERVAL_MS);
      xhr.addEventListener("loadend", () => clearInterval(heartbeat), { once: true });
      xhr.send(file);
    });
  } catch (error) {
    try { await importsRequest(`/${encodeURIComponent(job.id)}/upload-failed`, {}); } catch { /* The lease expires if the browser cannot report failure. */ }
    throw Object.assign(error instanceof Error ? error : new Error(String(error)), { importJobId: job.id });
  }
  try { await importsRequest(`/${encodeURIComponent(job.id)}/staged`, {}, undefined, { isItem: true }); }
  catch (error) { throw Object.assign(error instanceof Error ? error : new Error(String(error)), { importJobId: job.id }); }
  return stagedPath;
}

// --- the operator imports API ---------------------------------------------------

// A sibling of the published archive, exactly as the annotations routes are.
function importsUrl(path = ""): string {
  return new URL(`../imports${path}`, resolvePublishedUrl("")).toString();
}

// Above the operator's 10 s lock wait + 45 s WebDAV budget so the server's
// coded 504 normally answers first, while a hung proxy still settles.
export const IMPORT_REQUEST_TIMEOUT_MS = 70_000;

interface ImportRequestOptions {
  checkRecent?: boolean;
  isItem?: boolean;
}

function isRawTimeoutText(text: string): boolean {
  const lower = text.toLowerCase();
  return lower.includes("context deadline exceeded") || lower.includes("client.timeout exceeded");
}

async function importsRequest<T>(
  path: string,
  body?: object,
  signal?: AbortSignal,
  options: ImportRequestOptions = {},
): Promise<T> {
  const checkRecent = options.checkRecent ?? true;
  const effectiveSignal = signal ?? AbortSignal.timeout(IMPORT_REQUEST_TIMEOUT_MS);
  const init: RequestInit =
    body === undefined
      ? { headers: { Accept: "application/json" } }
      : {
          method: "POST",
          headers: { Accept: "application/json", "Content-Type": "application/json" },
          body: JSON.stringify(body),
        };
  let response: Response;
  try {
    // no-store: AppAPI caches a proxied GET for an hour, and this surface is
    // polled for progress.
    response = await fetch(importsUrl(path), { ...init, cache: "no-store", signal: effectiveSignal });
  } catch (error) {
    if (!signal && effectiveSignal.aborted) {
      const t = get(LL).app.shell.imports_client;
      throw Object.assign(new Error(checkRecent ? t.refused_timed_out() : t.request_timed_out()), { status: 504 });
    }
    throw error;
  }
  if (!response.ok) {
    // The status rides along for callers that decide by it (the heartbeat).
    throw Object.assign(new Error(await describeImportFailure(response, options)), { status: response.status });
  }
  return (await response.json()) as T;
}

export async function startImports(files: ImportFileRequest[]): Promise<ImportJobRecord[]> {
  const result = await importsRequest<{ imports: ImportJobRecord[] }>("", { files });
  return result.imports;
}

// The largest file the server imports, as its last list said (#508).
let lastMaxFileBytes: number | undefined;

export function importMaxFileBytes(): number | undefined {
  return lastMaxFileBytes;
}

export async function listImports(): Promise<ImportJobRecord[]> {
  const listed = await importsRequest<{ imports: ImportJobRecord[]; max_file_bytes?: unknown }>("", undefined, undefined, {
    checkRecent: false,
  });
  if (typeof listed.max_file_bytes === "number" && listed.max_file_bytes > 0) lastMaxFileBytes = listed.max_file_bytes;
  return listed.imports;
}

// findImportDuplicates asks which picked files the archive already holds
// (#475), so they are not uploaded only to be refused.
export async function findImportDuplicates(contentIds: string[]): Promise<ImportDuplicate[]> {
  if (contentIds.length === 0) return [];
  const result = await importsRequest<{ duplicates: ImportDuplicate[] }>("/duplicates", { contentIds }, undefined, {
    checkRecent: false,
  });
  return result.duplicates;
}

// askImportAccess asks the owner of the meeting holding this recording to
// share it (#475). Every outcome is a 200; anything else is an error.
export async function askImportAccess(contentId: string): Promise<ImportAccessState> {
  const result = await importsRequest<{ state: ImportAccessState }>("/ask-access", { contentId }, undefined, {
    checkRecent: false,
  });
  return result.state;
}

export async function cancelImport(id: string): Promise<void> {
  await importsRequest(`/${encodeURIComponent(id)}/cancel`, {}, undefined, { isItem: true });
}

export async function removeImport(id: string): Promise<void> {
  try {
    await importsRequest(`/${encodeURIComponent(id)}/remove`, {}, undefined, { isItem: true });
  } catch (error) {
    if (requestStatus(error) === 404) return;
    throw error;
  }
}

export async function clearImportStaging(): Promise<void> {
  await importsRequest("/staging/clear", {}, undefined, { checkRecent: false });
}

export async function retryImport(id: string): Promise<void> {
  await importsRequest(`/${encodeURIComponent(id)}/retry`, {}, undefined, { isItem: true });
}

async function describeImportFailure(response: Response, options: ImportRequestOptions = {}): Promise<string> {
  const t = get(LL).app.shell.imports_client;
  const checkRecent = options.checkRecent ?? true;
  const timeoutMessage = () => (checkRecent ? t.refused_timed_out() : t.request_timed_out());
  let served = "";
  let code = "";
  let maxFileBytes = maxImportFileBytes;
  try {
    const payload = JSON.parse(await response.text()) as { error?: unknown; error_code?: unknown; max_file_bytes?: unknown };
    if (typeof payload.error === "string") served = payload.error.trim();
    if (typeof payload.error_code === "string") code = payload.error_code;
    if (typeof payload.max_file_bytes === "number" && payload.max_file_bytes > 0) maxFileBytes = payload.max_file_bytes;
  } catch {
    // Not JSON: the status is all there is.
  }
  // A refusal the operator coded is worded in the reader's language (#510).
  const refusals: Record<string, () => string> = {
    import_busy: t.refused_busy,
    import_timed_out: timeoutMessage,
    import_too_large: () => t.refused_too_large({ limit: formatImportFileLimit(maxFileBytes) }),
    import_add_again: t.refused_add_again,
    import_uploading: t.refused_uploading,
    import_cancel_too_late: t.refused_cancel_too_late,
  };
  if (Object.hasOwn(refusals, code)) return refusals[code]();
  if (served && isRawTimeoutText(served)) return timeoutMessage();
  // Any other: the operator's own sentence, shown as it was sent.
  if (served) return served;
  switch (response.status) {
    case 404:
      return options.isItem ? t.item_not_found() : t.imports_not_served();
    case 502:
      return t.identity_unverified();
    case 504:
      return timeoutMessage();
    default:
      return t.request_failed({ status: response.status });
  }
}

// --- sharee search ----------------------------------------------------------------

// Nextcloud's own sharee search, narrowed to the kinds recording shares accept.
// Asked directly of Nextcloud (same origin, OCS) rather than proxied: the
// catalogue of who can be shared with is Nextcloud's to answer, and the session
// on this page is already the right identity.
interface OcsShareeEntry {
  label?: string;
  value?: { shareType?: number; shareWith?: string };
}

interface OcsShareesPayload {
  ocs?: {
    data?: {
      exact?: { users?: OcsShareeEntry[]; groups?: OcsShareeEntry[]; circles?: OcsShareeEntry[] };
      users?: OcsShareeEntry[];
      groups?: OcsShareeEntry[];
      circles?: OcsShareeEntry[];
    };
  };
}

export async function searchImportSharees(query: string): Promise<ImportSharee[]> {
  const trimmed = query.trim();
  if (trimmed === "") return [];
  const url = new URL(nextcloudOriginUrl("/ocs/v2.php/apps/files_sharing/api/v1/sharees"), window.location.origin);
  url.searchParams.set("search", trimmed);
  url.searchParams.set("itemType", "file");
  url.searchParams.set("perPage", "20");
  url.searchParams.set("format", "json");
  const response = await fetch(url.toString(), {
    credentials: "same-origin",
    headers: {
      Accept: "application/json",
      "OCS-APIRequest": "true",
      requesttoken: requestToken(),
    },
  });
  if (!response.ok) {
    throw new Error(get(LL).app.shell.imports_client.people_search_failed({ status: response.status }));
  }
  const payload = (await response.json()) as OcsShareesPayload;
  const data = payload.ocs?.data;
  const sharees: ImportSharee[] = [];
  const seen = new Set<string>();
  const take = (entries: OcsShareeEntry[] | undefined, type: ImportSharee["type"]) => {
    for (const entry of entries ?? []) {
      const id = String(entry.value?.shareWith ?? "").trim();
      if (!id) continue;
      const key = `${type}\u0000${id}`;
      if (seen.has(key)) continue;
      seen.add(key);
      sharees.push({ type, id, label: String(entry.label ?? "").trim() || id });
    }
  };
  take(data?.exact?.users, "user");
  take(data?.users, "user");
  take(data?.exact?.groups, "group");
  take(data?.groups, "group");
  take(data?.exact?.circles, "circle");
  take(data?.circles, "circle");
  return sharees;
}
