// Meeting import (D-828): the types the Import tab exchanges with a provider,
// and the browser-side preview parse of a dropped portable meeting file.
//
// The preview runs locally, before a byte is uploaded: a dropped file is read
// with the same parsers the player uses, so the list can show what the file is
// — title, date, duration, speakers, tags — and a non-portable file is refused
// without costing any bandwidth. Detection is by CONTENT, never by the name the
// file arrived under, mirroring how the published routes tolerate a recipient's
// rename.

import { get } from "svelte/store";

import { LL } from "../i18n";
import { dateFormat, durationFormat } from "../i18n/format";
import {
  PortableFormatError,
  extractPortableManifestFromArrayBuffer,
  extractTranscriptionDocument,
  readPortableAnnotations,
  readPortableSummaryMarkdown,
  type PortableMeetingManifest,
} from "./portable";

// One recipient of the shares an import creates. `label` is display-only: the
// operator keeps it on the job row so the list can say who "Shared with 3"
// means, and shares by type and id alone.
export interface ImportSharee {
  type: "user" | "group" | "circle";
  id: string;
  label: string;
}

// The sharing chosen for one file. It is sent when the upload is REGISTERED
// (before a byte moves) and is final from then on: submit and retry use what
// was stored. To import with different sharing, remove the attempt and drop
// the file again.
export interface ImportSharingRequest {
  share: boolean;
  audience: Array<{ type: string; id: string; label?: string }>;
}

// What POST imports sends per file once it is staged: the path, nothing else.
export interface ImportFileRequest {
  stagedPath: string;
}

// One import job as the operator serves it (GET imports).
export interface ImportPrincipal {
  type: string;
  id: string;
  label?: string;
}

export interface ImportJobRecord {
  origin?: "upload" | "cli";
  id: string;
  batchId: string;
  createdBy: string;
  sourceName: string;
  stagedPath: string;
  format?: string;
  state:
    | "uploading"
    | "upload_failed"
    | "staged"
    | "queued"
    | "fetching"
    | "validating"
    | "delivering"
    | "sharing"
    | "indexing"
    | "done"
    | "failed"
    | "canceled";
  expectedBytes?: number;
  stagingState?: string;
  phase?: string;
  error?: string;
  // What kind of failure error describes, when the server knows (#510).
  // One of disk_short, stalled, timed_out, invalid_file, duplicate (the
  // person already has the meeting: open it by contentId) or
  // duplicate_hidden (someone else has it); others may come.
  errorCode?: string;
  sharing: {
    share: boolean;
    audience?: ImportPrincipal[];
    // Who Nextcloud's limit on new shares held back, the importer possibly
    // included; Cassini shares with them on its own once it can (#484).
    waiting?: ImportPrincipal[];
    // Who Nextcloud refused, with its own reason.
    notShared?: Array<{ type: string; id: string; reason?: string }>;
  };
  contentId?: string;
  deliveredName?: string;
  importedAt?: string;
  createdAt: string;
  updatedAt: string;
  // Set on a queued import: how many of the caller's own imports run before it.
  queuePosition?: number;
  // "audio": a recording Cassini builds into a meeting (#505); otherwise a
  // portable meeting imported whole. An audio row also has the title the
  // person gave it.
  kind?: "meeting" | "audio";
  audioTitle?: string;
}

// What an audio upload says about its meeting, entered before it is uploaded:
// its title, and when it started (RFC 3339 UTC), if known.
export interface ImportAudioDetails {
  title: string;
  recordedAt?: string;
}

// The longest title an audio upload may have, in UTF-8 bytes
// (maxAudioTitleBytes in the operator).
export const maxAudioTitleBytes = 160;

// Which step a running import is at, as its row says it.
export type ImportRunningStage =
  | "uploading"
  | "waiting"
  | "queued"
  | "fetching"
  | "checking"
  | "adding"
  // An audio upload's own steps (#505).
  | "preparing"
  | "waiting_for_recording"
  | "waiting_for_transcription"
  | "transcribing";

export function importRunningStage(job: Pick<ImportJobRecord, "state" | "queuePosition" | "phase">): ImportRunningStage {
  if (job.state === "validating") {
    switch (job.phase) {
      case "preparing":
      case "waiting_for_recording":
      case "waiting_for_transcription":
      case "transcribing":
        return job.phase;
    }
  }
  switch (job.state) {
    case "uploading":
      return "uploading";
    case "queued":
      return (job.queuePosition ?? 0) > 0 ? "queued" : "waiting";
    case "fetching":
      return "fetching";
    case "validating":
      return "checking";
    default:
      return "adding";
  }
}

export function importJobTerminal(state: ImportJobRecord["state"]): boolean {
  return state === "upload_failed" || state === "staged" || state === "done" || state === "failed" || state === "canceled";
}

// What the local parse learned about a dropped file.
export interface ImportPreview {
  // "audio": a recording to build a meeting from, described only by its
  // file (the browser does not decode it); the rest are Cassini files.
  format: "opus" | "json" | "audio";
  title: string;
  dateLabel: string;
  durationMs: number;
  speakerCount: number;
  tagCount: number;
  markCount: number;
  hasSummary: boolean;
  hasAudio: boolean;
  // The recording's content id (mtg_ and its audio digest), the same in
  // every copy: what the archive is checked for before upload (#475). Absent
  // for audio, which has none until Cassini builds a meeting from it.
  contentId?: string;
}

// A picked file whose recording the archive already holds (#475). visible:
// the person can open that meeting, by the content id, which is its catalog
// id. Otherwise they learn only that it exists.
export interface ImportDuplicate {
  contentId: string;
  visible: boolean;
}

// What asking for access to a hidden duplicate did (#475): the meeting's
// owner was notified (asked), or was this week (already_asked); the person can
// open it now (visible); no meeting holds the recording any more (gone);
// Cassini cannot tell whom to ask (no_one); they asked too many owners today
// (limited); notifications cannot be sent here (unavailable).
export type ImportAccessState = "asked" | "already_asked" | "visible" | "gone" | "no_one" | "limited" | "unavailable";

// Why a dropped file was refused: empty, not a Cassini meeting file, written
// by a newer Cassini, a Cassini file that is damaged or incomplete, or one
// whose recording Cassini already holds, in a meeting the person can open
// (duplicate) or not (duplicate_hidden, #475).
export type ImportFileProblem =
  | "empty"
  | "too_large"
  | "unreadable"
  | "not_cassini"
  | "newer"
  | "damaged"
  | "duplicate"
  | "duplicate_hidden";

// The largest file the server ever takes (maxImportUploadBytes in the
// operator). An administrator can set a lower limit (#508); the import list
// says which applies.
export const maxImportFileBytes = 4 * 2 ** 30;

// formatImportFileLimit words a size limit: "4 GiB", or "500 MiB" when it is
// not a whole number of GiB.
export function formatImportFileLimit(bytes: number): string {
  const gib = bytes / 2 ** 30;
  if (Number.isInteger(gib)) return `${gib} GiB`;
  return `${Math.floor(bytes / 2 ** 20)} MiB`;
}

// ImportFileError's message is the sentence the review list shows, in the
// reader's language; detail is the parser's own, for whoever needs it.
export class ImportFileError extends Error {
  readonly problem: ImportFileProblem;
  readonly detail: string;
  constructor(problem: ImportFileProblem, detail = "", maxBytes = maxImportFileBytes) {
    super(importFileProblemText(problem, maxBytes));
    this.name = "ImportFileError";
    this.problem = problem;
    this.detail = detail;
  }
}

export function importFileProblemText(problem: ImportFileProblem, maxBytes = maxImportFileBytes): string {
  const text = get(LL).viewer.browse.import;
  switch (problem) {
    case "empty":
      return text.file_empty();
    case "too_large":
      return text.file_too_large({ limit: formatImportFileLimit(maxBytes) });
    case "unreadable":
      return text.file_unreadable();
    case "not_cassini":
      return text.not_a_meeting();
    case "newer":
      return text.file_newer();
    case "duplicate":
      return text.file_duplicate();
    case "duplicate_hidden":
      return text.file_duplicate_hidden();
    default:
      return text.file_damaged();
  }
}

// parseImportPreview reads a dropped file far enough to describe it, or throws
// an ImportFileError saying why it cannot be imported. The parsers are
// fail-closed — the same contract the operator re-checks server-side — so a
// file that previews here can still be refused there, but not the other way
// around.
export async function parseImportPreview(file: File, maxBytes = maxImportFileBytes): Promise<ImportPreview> {
  // Checked before reading: the server would refuse it, and a browser may
  // not read a file this large into memory at all.
  if (file.size > maxBytes) {
    throw new ImportFileError("too_large", "", maxBytes);
  }
  if (file.size === 0) {
    throw new ImportFileError("empty");
  }
  // A file that cannot be read (moved since it was picked, or too large for
  // this browser to hold) says so, rather than being called damaged.
  const read = async (blob: Blob) => {
    try {
      return new Uint8Array(await blob.arrayBuffer());
    } catch (error) {
      throw new ImportFileError("unreadable", error instanceof Error ? error.message : String(error));
    }
  };
  // The first bytes say what it is. Only a Cassini candidate (Ogg, or text
  // that may be JSON) is read whole; other audio is never loaded (#505).
  const head = await read(file.slice(0, 4));
  const ogg = head[0] === 0x4f && head[1] === 0x67 && head[2] === 0x67 && head[3] === 0x53;
  // JSON opens with "{", a UTF-8 BOM or ASCII whitespace.
  const textual = head.length > 0 && [0x7b, 0xef, 0x20, 0x09, 0x0a, 0x0d].includes(head[0]);
  if (!ogg && !textual) {
    if (looksLikeAudio(file)) return describeAudioUpload(file);
    throw new ImportFileError("not_cassini", "neither an Ogg/Opus recording, a JSON transcription document, nor audio");
  }
  const bytes = await read(file);
  try {
    if (ogg) {
      try {
        const { manifest } = await extractPortableManifestFromArrayBuffer(bytes);
        return describePortableManifest(manifest, "opus");
      } catch (error) {
        // An ordinary Ogg/Opus recording is not a Cassini file but is still
        // audio to build a meeting from. A Cassini file that is damaged or
        // from a newer version stays refused as that: building it as plain
        // audio would quietly drop its transcript.
        if (error instanceof PortableFormatError && error.problem === "not_cassini" && looksLikeAudio(file)) {
          return describeAudioUpload(file);
        }
        throw error;
      }
    }
    const text = stripUTF8BOM(new TextDecoder().decode(bytes));
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch (error) {
      // A Cassini transcription cut short (a half-finished download) names its
      // kind near the start: damaged, not some other file.
      if (/^\s*\{/.test(text) && text.slice(0, 4096).includes('"cassini-transcription"')) {
        throw new ImportFileError("damaged", error instanceof Error ? error.message : String(error));
      }
      throw new ImportFileError("not_cassini", "neither an Ogg/Opus recording nor a JSON transcription document");
    }
    const { manifest } = await extractTranscriptionDocument(parsed);
    return describePortableManifest(manifest, "json");
  } catch (error) {
    if (error instanceof ImportFileError) throw error;
    const detail = error instanceof Error ? error.message : String(error);
    throw new ImportFileError(error instanceof PortableFormatError ? error.problem : "damaged", detail);
  }
}

// Audio a browser may hand over: by type, or by extension where it gives none.
// A hint only; the server's probe decides what it can read.
const audioExtensions = /\.(mp3|m4a|m4b|mp4|aac|wav|flac|ogg|oga|opus|webm|weba|aif|aiff|wma|amr|3gp|caf)$/i;

function looksLikeAudio(file: File): boolean {
  return file.type.startsWith("audio/") || audioExtensions.test(file.name);
}

// The file picker's accept list: Cassini files and the audio offered above.
export const importAcceptTypes =
  ".opus,.ogg,.oga,.ogx,.json,.mp3,.m4a,.m4b,.mp4,.aac,.wav,.flac,.webm,.weba,.aif,.aiff,.wma,.amr,.3gp,.caf,audio/*,application/ogg,application/json";

function describeAudioUpload(file: File): ImportPreview {
  return {
    format: "audio",
    title: file.name.replace(/\.[^.]+$/, "").trim() || get(LL).viewer.browse.import.untitled(),
    dateLabel: "",
    durationMs: 0,
    speakerCount: 0,
    tagCount: 0,
    markCount: 0,
    hasSummary: false,
    hasAudio: true,
  };
}

// audioTitleProblem says what is wrong with a title entered for an audio
// upload, or "" when it is fine.
export function audioTitleProblem(title: string): "" | "empty" | "too_long" {
  const trimmed = cleanAudioTitle(title);
  if (trimmed === "") return "empty";
  if (new TextEncoder().encode(trimmed).length > maxAudioTitleBytes) return "too_long";
  return "";
}

// cleanAudioTitle is the title as it is sent: control characters (a pasted
// tab or line break) become spaces, and the ends are trimmed.
export function cleanAudioTitle(title: string): string {
  return title.replace(/[\u0000-\u001f\u007f-\u009f]+/g, " ").trim();
}

// A datetime-local value ("2026-03-11T09:30") read in this browser's zone,
// as the RFC 3339 UTC the server takes; "" for none, null when it is not a
// date or is in the future.
export function audioRecordedAtUTC(local: string, now = new Date()): string | null {
  if (local.trim() === "") return "";
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(local.trim());
  if (!match) return null;
  const at = new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]), Number(match[4]), Number(match[5]));
  if (Number.isNaN(at.getTime()) || at.getTime() > now.getTime() + 60_000) return null;
  // A time the clocks skip (moving to summer time) does not exist here.
  if (at.getHours() !== Number(match[4]) || at.getMinutes() !== Number(match[5])) return null;
  return at.toISOString().replace(/\.\d{3}Z$/, "Z");
}

// The datetime-local value for a moment, in this browser's zone: what the
// date field starts at (the file's last-modified time).
export function localDateTimeValue(at: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}T${pad(at.getHours())}:${pad(at.getMinutes())}`;
}

function describePortableManifest(
  manifest: PortableMeetingManifest,
  format: "opus" | "json",
): ImportPreview {
  const annotations = readPortableAnnotations(manifest);
  return {
    format,
    title: String(manifest.meeting?.title ?? "").trim() || get(LL).viewer.browse.import.untitled(),
    dateLabel: meetingDateLabel(manifest),
    durationMs: Number(manifest.meeting?.durationMs ?? manifest.audio?.durationMs ?? 0) || 0,
    speakerCount: Array.isArray(manifest.speakers) ? manifest.speakers.length : 0,
    tagCount: annotations?.tags.length ?? 0,
    markCount: annotations?.items.length ?? 0,
    hasSummary: readPortableSummaryMarkdown(manifest) !== null,
    hasAudio: format === "opus",
    contentId: portableContentId(manifest),
  };
}

// portableContentId is the meeting id a Cassini file states, when it is a
// content id; anything else is left for the server's own check.
function portableContentId(manifest: PortableMeetingManifest): string | undefined {
  const id = String(manifest.meeting?.id ?? "").trim().toLowerCase();
  return /^mtg_[0-9a-f]{64}$/.test(id) ? id : undefined;
}

// The date as the meeting states it: the local recording date when the file
// carries one, else the UTC creation date's day.
function meetingDateLabel(manifest: PortableMeetingManifest): string {
  const recorded = String(manifest.meeting?.recordedAtLocal ?? "").trim();
  if (recorded.length >= 10) {
    return recorded.slice(0, 10);
  }
  const created = String(manifest.meeting?.createdAtUtc ?? "").trim();
  return created.length >= 10 ? created.slice(0, 10) : "";
}

function stripUTF8BOM(text: string): string {
  return text.charCodeAt(0) === 0xfeff ? text.slice(1) : text;
}

// "2026-10-14" as "14 Oct 2026". Anything that is not a plain date passes
// through unchanged.
export function formatImportDate(dateLabel: string): string {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateLabel);
  if (!match) {
    return dateLabel;
  }
  const date = new Date(Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3])));
  return dateFormat({ day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(date);
}

export function formatImportDuration(durationMs: number): string {
  if (!Number.isFinite(durationMs) || durationMs <= 0) {
    return "";
  }
  const text = get(LL).viewer.browse.import;
  const minutes = Math.round(durationMs / 60000);
  if (minutes < 1) {
    return text.duration_under_minute();
  }
  return durationFormat({ hours: Math.floor(minutes / 60), minutes: minutes % 60 });
}

// The sharing line a settled row shows, and the names behind it on hover. The
// list is always the caller's own, so "you" is the importer.
export function describeImportSharing(job: Pick<ImportJobRecord, "sharing"> & { createdBy?: string }): { line: string; title: string } {
  const text = get(LL).viewer.browse.import;
  const audience = job.sharing.audience ?? [];
  const waiting = job.sharing.waiting ?? [];
  const notShared = job.sharing.notShared ?? [];
  const nameOf = (who: { type: string; id: string; label?: string }) => {
    if (who.type === "user" && who.id === job.createdBy) return text.sharing_you();
    const known = audience.find((sharee) => sharee.type === who.type && sharee.id === who.id);
    const name = (who.label ?? known?.label ?? "").trim() || who.id;
    return who.type === "group" ? text.sharee_group({ name }) : who.type === "circle" ? text.sharee_team({ name }) : name;
  };
  // Who it is meant for, each once: the importer, then the audience as
  // chosen (a repeat, or the importer listed again, counts once).
  const key = (who: { type: string; id: string }) => `${who.type}\u0000${who.id}`;
  const intended = new Map<string, { type: string; id: string; label?: string }>();
  if (job.createdBy) intended.set(key({ type: "user", id: job.createdBy }), { type: "user", id: job.createdBy });
  for (const sharee of audience) if (!intended.has(key(sharee))) intended.set(key(sharee), sharee);
  const notYet = new Set([...waiting, ...notShared].map(key));
  // Without createdBy (older callers), the importer is counted as before.
  const shared = [...intended.values()].filter((who) => !notYet.has(key(who)));
  const sharedCount = shared.length + (job.createdBy ? 0 : 1);
  let line: string;
  let title: string;
  if (!job.sharing.share) {
    line = text.sharing_only_you();
    title = text.sharing_only_you_title();
  } else {
    // On hover, only who can open it now; who is waiting or refused follows.
    title = (job.createdBy ? shared.map(nameOf) : [text.sharing_you(), ...shared.map(nameOf)]).join(", ");
    line = sharedCount > 0 ? text.sharing_shared_with({ count: sharedCount }) : text.sharing_not_yet();
  }
  // #484: who is still waiting for Nextcloud's limit, and whom it refused.
  const parts = [line];
  const titles = title ? [title] : [];
  if (waiting.length > 0) {
    if (!job.sharing.share) parts[0] = text.sharing_not_yet();
    parts.push(text.sharing_waiting({ count: waiting.length }));
    titles.push(text.sharing_waiting_title({ names: waiting.map(nameOf).join(", ") }));
  }
  if (notShared.length > 0) {
    parts.push(text.sharing_not_shared({ count: notShared.length }));
    titles.push(text.sharing_not_shared_title({
      names: notShared.map((who) => (who.reason ? `${nameOf(who)} (${who.reason})` : nameOf(who))).join(", "),
    }));
  }
  return { line: parts.join(" · "), title: titles.join("\n") };
}
