// Topic suggestions (docs/topic-suggestions.md): the topic library people
// describe so Cassini can suggest topics for meetings. Every count the
// operator serves is over the meetings the caller can read.
//
// The sentences here come from the viewer.topics dictionary
// (i18n/en/viewer/topics.ts), read when they are built, as in the viewer's
// other modules. The words each concept goes by are listed at its top.

import { get } from "svelte/store";

import { LL } from "../i18n";
import type { TranslationFunctions } from "../i18n/i18n-types";
import { formatMeetingStartDay } from "./meetingTime";
import type { TagColorId, TagIconId } from "./tagPalette";

export interface TopicUsage {
  // Meetings the caller can read that carry the tag.
  meetings: number;
  // Suggestions waiting for review among those meetings.
  pending: number;
}

export interface Topic {
  tagId: string;
  label: string;
  definition: string;
  color: TagColorId | null;
  icon: TagIconId | null;
  status: "active" | "retired";
  mergedInto?: string;
  revision: number;
  updatedAt: string;
  // No vector for the definition yet: it is not suggested until it has one.
  preparing: boolean;
  // Pending or confirmed on most of the caller's checked meetings.
  broad: boolean;
  usage: TopicUsage;
  // Set while the topic is one Cassini installed and still on Cassini's
  // wording: it is found by typical phrases in a part of the meeting.
  starter?: { position: "opening" | "closing" | "anywhere" };
  // The worker last found the current definition longer than the topic model
  // reads: Cassini cannot suggest the topic until it is shortened.
  definitionTooLong?: boolean;
}

export interface TopicLibrary {
  enabled: boolean;
  ready?: boolean;
  reason?: string;
  library?: Topic[];
}

// A create (no tagId) or an edit (tagId and expectRevision).
export interface TopicSave {
  tagId?: string;
  expectRevision?: number;
  label?: string;
  definition?: string;
  color?: TagColorId | "";
  icon?: TagIconId | "";
  status?: "active" | "retired";
  fromTagId?: string;
  separate?: boolean;
}

export interface TopicRevision {
  revision: number;
  kind: string;
  label?: string;
  definition?: string;
  at: string;
  redacted: boolean;
  canRedact: boolean;
  // Cassini made this revision: it installed the topic or reworded it.
  byCassini?: boolean;
}

// The rooms of the caller's meetings carrying a tag: describing a tag seen in
// one room publishes its name to everyone who can tag.
export interface TopicTagRooms {
  rooms: string[];
  roomCount: number;
}

export interface TopicPreviewPassage {
  meetingId: string;
  title: string;
  // The catalog's zone-less date label, and the start as an instant when the
  // catalog has one: passageDay shows them.
  date: string;
  recordedAtUtc?: string;
  startMs: number;
  endMs: number;
  quote?: string;
}

// passageDay is the day of a quoted meeting as the meeting list writes it: in
// the reader's locale and, for a start the catalog has as an instant, in the
// reader's zone. A label with no date in it is shown as it is.
export function passageDay(p: { date: string; recordedAtUtc?: string }): string {
  return formatMeetingStartDay({ dateLabel: p.date, recordedAtUtc: p.recordedAtUtc }) || p.date;
}

export interface TopicMatchPreview {
  page: number;
  pageSize: number;
  checked: number;
  available: number;
  matched: number;
  matches: TopicPreviewPassage[];
  closest: TopicPreviewPassage[];
  // The text is a built-in topic's own wording, matched by its phrases.
  starter?: boolean;
}

export const DEFINITION_LIMIT = 1000;

// definitionRoom is how many characters a definition has left, negative when
// it is too long, and the counter's words for it.
export function definitionRoom(definition: string): { left: number; text: string } {
  const left = DEFINITION_LIMIT - [...definition.trim()].length;
  const t = get(LL).viewer.topics.shared;
  const count = Math.abs(left);
  return { left, text: left < 0 ? t.definition_over({ count }) : t.definition_left({ count }) };
}

// quoted puts a name or a passage in the reader's language's quotation marks.
export const quoted = (text: string) => get(LL).viewer.topics.shared.quoted({ text });

// starterNote says how a built-in topic is found, or "" for a described topic.
export function starterNote(topic: Pick<Topic, "starter"> | null | undefined): string {
  if (!topic?.starter) return "";
  const t = get(LL).viewer.topics.shared;
  switch (topic.starter.position) {
    case "opening": return t.starter_note_opening();
    case "closing": return t.starter_note_closing();
    default: return t.starter_note_anywhere();
  }
}

// newRequestId names one write, so a retry replays its first answer.
export function newRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(12));
  return "req_" + Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

// A refused write to the topic library or to a proposed topic, as the operator
// answered it: its HTTP status and its `error` text (an AnnotationError has
// both).
export interface TopicRefusal {
  code: string;
  status?: number;
}

// topicRefusal says why a write was refused and what to do next. name is the
// topic's name as typed; fallback is the caller's line for an answer that
// names no reason.
export function topicRefusal(refusal: TopicRefusal | null | undefined, name: string, fallback: string): string {
  const code = refusal?.code ?? "";
  const status = refusal?.status ?? 0;
  const t = get(LL).viewer.topics.refusal;
  switch (code) {
    case "label-taken": return name ? t.label_taken_named({ name }) : t.label_taken();
    case "topic-retired": return name ? t.topic_retired_named({ name }) : t.topic_retired();
    case "label-exists": return name ? t.label_exists_named({ name }) : t.label_exists();
    case "busy": return t.busy();
    case "revision-conflict": return t.revision_conflict();
    case "rate-limited": return t.rate_limited();
    case "library-full": return t.library_full();
    case "disabled": return t.disabled();
    case "not-found": return t.not_found();
    // A request id reused for another change: a new attempt gets a new id.
    case "request-collision": return t.request_collision();
    // Removing a wording from a topic's history.
    case "current-revision": return t.current_revision();
    case "not-allowed": return t.not_allowed();
  }
  if (code.startsWith("label must")) return t.label_invalid();
  if (code.startsWith("definition must")) return t.definition_invalid({ limit: DEFINITION_LIMIT });
  if (status === 404) return t.not_found();
  if (status === 503) return t.index_preparing();
  return fallback;
}

// What a failed passage preview says, and who can make it work: "auto" passes
// by itself (the preview asks again), "manual" may work on another try, and
// "none" needs the definition or the server changed first.
export interface PreviewFailure {
  text: string;
  retry: "auto" | "manual" | "none";
  // How long to wait before asking again, when the server said.
  retryAfterMs?: number;
}

// The rate limit's wait in words: seconds under a minute and a half, whole
// minutes from there.
function rateLimitedText(ms: number): string {
  const t = get(LL).viewer.topics.preview_failure;
  const seconds = Math.max(1, Math.ceil(ms / 1000));
  if (seconds < 90) return t.rate_limited_seconds({ seconds });
  return t.rate_limited_minutes({ minutes: Math.ceil(seconds / 60) });
}

export function previewFailure(refusal: (TopicRefusal & { retryAfterMs?: number }) | null | undefined): PreviewFailure {
  const status = refusal?.status ?? 0;
  const t = get(LL).viewer.topics.preview_failure;
  switch (refusal?.code ?? "") {
    case "preview-rate-limited": {
      const after = refusal?.retryAfterMs;
      return after !== undefined
        ? { retry: "auto", retryAfterMs: after, text: rateLimitedText(after) }
        : { retry: "auto", text: t.rate_limited() };
    }
    case "preview-unavailable": return { retry: "manual", text: t.unavailable() };
    case "definition-too-long": return { retry: "none", text: t.too_long() };
    case "preview-waiting": return { retry: "auto", text: t.waiting() };
    case "preview-preparing": return { retry: "auto", text: t.preparing() };
    case "preview-busy": return { retry: "auto", text: t.busy() };
    case "model-unavailable":
    case "model-fault": return { retry: "none", text: t.model() };
    case "disabled": return { retry: "none", text: t.disabled() };
  }
  if (status === 422) return { retry: "none", text: t.shorten() };
  if (status === 404) return { retry: "none", text: t.gone() };
  return { retry: "manual", text: t.failed() };
}

// usageLine says how much of the caller's archive a topic touches.
export function usageLine(topic: Topic): string {
  const t = get(LL).viewer.topics;
  const { meetings, pending } = topic.usage;
  return pending > 0 ? t.usage_pending({ meetings, pending }) : t.usage({ meetings });
}

// roomWarning is the editor's line before a tag's name goes to everyone, or
// "" when no warning is due. adopting: the topic takes an existing tag, by
// "Describe as topic" (fromTag) or because the typed name is one. Until the
// rooms are known, an adopted tag gets the general warning.
export function roomWarning(rooms: TopicTagRooms | null, fromTag: boolean, adopting = fromTag): string {
  if (!adopting) return "";
  const t = get(LL).viewer.topics;
  if (!rooms) return t.room_warning.general();
  if (!fromTag && rooms.roomCount >= 2) return "";
  const named = rooms.rooms.length ? rooms.rooms.map(quoted).join(t.shared.list_separator()) : t.room_warning.one_room();
  if (rooms.roomCount < 2) return t.room_warning.only({ rooms: named });
  return t.room_warning.several({ rooms: named });
}

// Review on the meeting page (S5).

export interface TopicPassageRange {
  startMs: number;
  endMs: number;
}

export interface TopicEvidence extends TopicPassageRange {
  wordCount: number;
  // Counted toward the rule that made the suggestion.
  counted: boolean;
}

export interface TopicSuggestion {
  tagId: string;
  label: string;
  definition: string;
  color: TagColorId | null;
  icon: TagIconId | null;
  rule: "supporting-words" | "short-strong" | "starter-passage";
  supportWords: number;
  evidence: TopicEvidence[];
}

export interface TopicDecided {
  tagId: string;
  label: string;
  verdict: "confirmed" | "rejected";
  source: "review" | "direct" | "merge";
  by?: string;
  at: string;
}

export interface MeetingSuggestions {
  enabled: boolean;
  // waiting | not-checked | done | unavailable | blocked
  state?: string;
  reason?: string;
  language?: string;
  validatedLanguage?: boolean;
  confirmable?: boolean;
  blockedReason?: string;
  suggestions?: TopicSuggestion[];
  decided?: TopicDecided[];
}

export type TopicDecision = "confirm" | "confirm-passages" | "reject" | "undo" | "reopen";

export interface TopicCoverage {
  enabled?: boolean;
  visible: number;
  checked: number;
  waiting: number;
  notChecked: number;
  unavailable: Record<string, number>;
  blocked: number;
  checkedSince?: string;
  unvalidatedLanguage: number;
  unknownLanguage: number;
}

// whyLine says, in words, why a topic was suggested.
export function whyLine(s: TopicSuggestion): string {
  const t = get(LL).viewer.topics.meeting;
  if (s.rule === "starter-passage") return t.why_starter({ count: s.evidence.length });
  if (s.rule === "short-strong") return t.why_short_strong();
  const counted = s.evidence.filter((e) => e.counted);
  const ms = counted.reduce((sum, e) => sum + Math.max(0, e.endMs - e.startMs), 0);
  const minutes = Math.max(1, Math.round(ms / 60000));
  const passages = counted.length;
  // The popover lists every passage; the brief ones the rule did not count
  // are named here, so the count matches the list.
  const brief = s.evidence.length - passages;
  if (passages > 1) return brief > 0 ? t.why_discussed_across_brief({ minutes, passages, brief }) : t.why_discussed_across({ minutes, passages });
  return brief > 0 ? t.why_discussed_brief({ minutes, brief }) : t.why_discussed({ minutes });
}

// meetingNote explains a meeting with no suggestions to review yet, or "".
export function meetingNote(view: MeetingSuggestions): string {
  const t = get(LL).viewer.topics.meeting;
  switch (view.state) {
    case "waiting": return t.note_waiting();
    case "not-checked": return t.note_not_checked();
    case "unavailable": return t.note_unavailable({ reason: reasonText(view.reason) });
    case "blocked": return t.note_blocked();
    default: return "";
  }
}

// The reasons the worker sends for a meeting it could not read, and their
// keys in viewer.topics.reason.
const REASONS: Record<string, Exclude<keyof TranslationFunctions["viewer"]["topics"]["reason"], "unknown" | "blocked">> = {
  "no-transcript": "no_transcript",
  "transcript-has-no-words": "transcript_has_no_words",
  "transcript-integrity": "transcript_integrity",
  "unsupported-format": "unsupported_format",
  "recording-missing": "recording_missing",
  "transcription-disabled": "transcription_disabled",
};
export function reasonText(reason?: string): string {
  const t = get(LL).viewer.topics.reason;
  const key = reason && Object.hasOwn(REASONS, reason) ? REASONS[reason] : undefined;
  return key ? t[key]() : t.unknown();
}

// coverageLine is the one line of coverage over the meetings the caller can
// read, in the words of the Settings card: a meeting Cassini could not read,
// for whatever reason, "could not be checked".
export function coverageLine(c: TopicCoverage): string {
  const t = get(LL).viewer.topics;
  const line = t.coverage;
  const parts = [line.checked({ checked: c.checked, visible: c.visible })];
  if (c.waiting) parts.push(line.waiting({ count: c.waiting }));
  const unavailable = Object.values(c.unavailable).reduce((a, b) => a + b, 0);
  if (unavailable || c.blocked) {
    const reasons = [...Object.keys(c.unavailable).map(reasonText), ...(c.blocked ? [t.reason.blocked()] : [])];
    parts.push(line.unavailable({ count: unavailable + c.blocked, reasons: [...new Set(reasons)].join(t.shared.list_separator()) }));
  }
  if (c.notChecked) parts.push(line.not_checked({ count: c.notChecked }));
  if (c.unvalidatedLanguage) parts.push(line.unvalidated({ count: c.unvalidatedLanguage }));
  if (c.unknownLanguage) parts.push(line.unknown_language({ count: c.unknownLanguage }));
  return line.line({ parts: parts.join(t.shared.separator()) });
}

// The cross-meeting review queue (S6).

export interface TopicQueueItem {
  meetingId: string;
  title: string;
  date: string;
  recordedAtUtc?: string;
  room?: string;
  rule: "supporting-words" | "short-strong" | "starter-passage";
  supportWords: number;
  // How many passages the suggestion rests on.
  passages?: number;
  quote?: string;
  quoteStartMs?: number;
}

// queueWhy says, on a review row, what a suggestion rests on.
export function queueWhy(item: Pick<TopicQueueItem, "rule" | "supportWords" | "passages">): string {
  const t = get(LL).viewer.topics.queue_why;
  if (item.rule === "short-strong") return t.short_strong();
  if (item.rule === "starter-passage") return t.starter({ count: Math.max(1, item.passages ?? 1) });
  return t.words({ count: item.supportWords });
}

// requeuedItem is a review row as the meeting's suggestions read now say it
// is, or null when the topic is not suggested for the meeting now: an undo
// takes the verdict back, but the operator scores the meeting again first,
// and a definition or transcript changed meanwhile can leave the suggestion
// withdrawn. A view with topic suggestions switched off says nothing about
// the suggestion, so it is refused rather than read as "not suggested". The
// row's quote is kept only while the suggestion reads as it did when the
// quote was taken (same rule, words and passages) and a passage still holds
// it: a passage at the same time in a changed transcript may say something
// else.
export function requeuedItem(item: TopicQueueItem, view: MeetingSuggestions, tagId: string): TopicQueueItem | null {
  if (view.enabled === false) throw new Error("topic suggestions are switched off");
  const suggestion = view.suggestions?.find((s) => s.tagId === tagId);
  if (!suggestion) return null;
  const same = suggestion.rule === item.rule && suggestion.supportWords === item.supportWords
    && (item.passages === undefined || item.passages === suggestion.evidence.length);
  const quoted = same && item.quoteStartMs !== undefined && suggestion.evidence.some((e) => e.startMs <= item.quoteStartMs! && item.quoteStartMs! < e.endMs);
  return {
    ...item, rule: suggestion.rule, supportWords: suggestion.supportWords, passages: suggestion.evidence.length,
    quote: quoted ? item.quote : undefined, quoteStartMs: quoted ? item.quoteStartMs : undefined,
  };
}

export interface TopicQueueGroup {
  tagId: string;
  label: string;
  color: TagColorId | null;
  icon: TagIconId | null;
  total: number;
  items: TopicQueueItem[];
}

export interface TopicQueue {
  enabled?: boolean;
  groups: TopicQueueGroup[];
  next: string;
  total: number;
  byMeeting: Record<string, number>;
  coverage: TopicCoverage;
}

export interface TopicQueueQuery {
  tag?: string;
  room?: string;
  cursor?: string;
  limit?: number;
}

export interface TopicBatchResult {
  meetingId: string;
  status: "confirmed" | "rejected" | "not-found" | "error";
  error?: string;
}

export const MAX_BATCH = 100;

// Proposed topics: recurring subjects of a room, offered for naming (S7).

export interface TopicProposal {
  id: string;
  roomId: string;
  room: string;
  state: "open" | "dismissed" | "linked";
  // A name made from the meetings' own words: shown as such, never saved as is.
  draftName: string;
  hints: string[];
  flags: { routine?: boolean; edges?: boolean };
  nearest?: { tagId: string; label: string };
  // The topic a linked proposal was linked to.
  linked?: { tagId: string; label: string };
  meetings: number;
  days: number;
  evidence: { meetingId: string; title: string; date: string; recordedAtUtc?: string; startMs: number; endMs: number; quote?: string }[];
}

export type ProposalAction =
  // separate: a new topic beside a retired one of the same name.
  | { action: "approve"; label: string; definition: string; color?: TagColorId; confirmTerms?: boolean; separate?: boolean }
  | { action: "link"; tagId: string }
  | { action: "dismiss" }
  | { action: "restore" };

// termsNotice is the question before wording that reuses words from a room's
// meetings goes to the shared library: which words, from where, and who will
// see them.
export function termsNotice(terms: readonly string[], room: string): string {
  const t = get(LL).viewer.topics;
  const listed = terms.join(t.shared.list_separator());
  if (room) return terms.length ? t.terms_notice.room_terms({ room, terms: listed }) : t.terms_notice.room({ room });
  return terms.length ? t.terms_notice.terms({ terms: listed }) : t.terms_notice.plain();
}

// sharedTerms are the typed words that also occur in a draft name or its
// hints: words that came from the meetings (the operator checks the same).
export function sharedTerms(typed: string, draft: readonly string[]): string[] {
  const terms = (text: string) => (text.toLowerCase().match(/[\p{L}\p{N}\p{M}]{3,}/gu) ?? []);
  const from = new Set(draft.flatMap(terms));
  return [...new Set(terms(typed).filter((term) => from.has(term)))];
}
