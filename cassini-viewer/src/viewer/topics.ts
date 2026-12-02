// Topic suggestions (docs/topic-suggestions.md): the topic library people
// describe so Cassini can suggest topics for meetings. Every count the
// operator serves is over the meetings the caller can read.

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

export const TOO_LONG_NOTE = "Too long for Cassini: this definition is longer than the topic model can read, so the topic is not suggested. Shorten it.";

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
  const n = Math.abs(left);
  return { left, text: `${n} ${n === 1 ? "character" : "characters"} ${left < 0 ? "over the limit" : "left"}` };
}

// The one line that says the feature is a preview, wherever it is marked.
export const TOPICS_PREVIEW_NOTE = "Topic suggestions are a preview. They can be wrong or miss topics, and have been tested on English meetings only.";

export const TOPIC_NOTICE = "People who can tag meetings can see this topic’s name and definition.";

const STARTER_PLACES = { opening: "near the start of the meeting", closing: "near the end of the meeting", anywhere: "anywhere in the meeting" };

// starterNote says how a built-in topic is found, or "" for a described topic.
export function starterNote(topic: Pick<Topic, "starter"> | null | undefined): string {
  if (!topic?.starter) return "";
  return `Built-in topic. Cassini looks for typical English phrases ${STARTER_PLACES[topic.starter.position] ?? STARTER_PLACES.anywhere}, and one matching passage is enough.`;
}

export const STARTER_EDIT_WARNING = "With your own definition this becomes an ordinary topic: Cassini stops looking for those phrases and suggests it only for longer discussions that match your text. Its history can bring the built-in wording back.";
export const STARTER_MISSED_NOTE = "These passages are close to the definition, but contain none of the phrases this built-in topic looks for, or are in another part of the meeting. Changing the definition will not add them.";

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
  const called = name ? `“${name}”` : "that name";
  switch (code) {
    case "label-taken": return `${name ? `${called} is already a topic` : "Another topic already has that name"}. Choose another name.`;
    case "topic-retired": return `${name ? `${called} was a topic that has been retired` : "That topic has been retired"}.`;
    case "label-exists": return `Another tag on your meetings is already called ${called}. Choose another name, or merge the two in the Tags tab.`;
    case "busy": return "Another tag change of yours is still running. Wait for it to finish, then try again.";
    case "revision-conflict": return "Someone else changed this topic meanwhile. Try again.";
    case "rate-limited": return "You have changed many definitions in the last hour. Try again later.";
    case "library-full": return "The library already has the most topics it can hold. Retire one first.";
    case "disabled": return "Topic suggestions were switched off on this server, so nothing was saved. An administrator can switch them on again.";
    case "not-found": return "This topic is no longer in the library. Close this and check the list.";
    // A request id reused for another change: a new attempt gets a new id.
    case "request-collision": return "That change did not go through. Try again.";
    // Removing a wording from a topic's history.
    case "current-revision": return "This is the topic's current wording, so it cannot be removed from the history. Edit the topic to change it.";
    case "not-allowed": return "Only the person who wrote this wording, or an administrator, can remove it from the history.";
  }
  if (code.startsWith("label must")) return "The name must be 1 to 64 characters, on one line.";
  if (code.startsWith("definition must")) return `The definition must be 1 to ${DEFINITION_LIMIT} characters.`;
  if (status === 404) return "This topic is no longer in the library. Close this and check the list.";
  if (status === 503) return "Cassini is still preparing its tag index. Try again in a moment.";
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

// A wait in words: "30 seconds", "2 minutes".
function waitText(ms: number): string {
  const seconds = Math.max(1, Math.ceil(ms / 1000));
  if (seconds < 90) return `${seconds} ${seconds === 1 ? "second" : "seconds"}`;
  const minutes = Math.ceil(seconds / 60);
  return `${minutes} minutes`;
}

export function previewFailure(refusal: (TopicRefusal & { retryAfterMs?: number }) | null | undefined): PreviewFailure {
  const status = refusal?.status ?? 0;
  switch (refusal?.code ?? "") {
    case "preview-rate-limited": {
      const after = refusal?.retryAfterMs;
      return after !== undefined
        ? { retry: "auto", retryAfterMs: after, text: `You have previewed many new definitions in a short time. The preview starts by itself in about ${waitText(after)}.` }
        : { retry: "auto", text: "You have previewed many new definitions in a short time. The preview starts by itself in a moment." };
    }
    case "preview-unavailable": return { retry: "manual", text: "The passage preview is not available on this server right now." };
    case "definition-too-long": return { retry: "none", text: "This definition is longer than the topic model can read. Shorten it to preview matches." };
    case "preview-waiting": return { retry: "auto", text: "The preview of a new definition waits while a meeting is being recorded or transcribed. It starts by itself when that has finished." };
    case "preview-preparing": return { retry: "auto", text: "Cassini is still preparing the topics. The preview starts by itself when they are ready." };
    case "preview-busy": return { retry: "auto", text: "Other previews are running. This one starts by itself in a moment." };
    case "model-unavailable":
    case "model-fault": return { retry: "none", text: "The preview needs the topic model, which is not ready on this server. An administrator can check it in the Cassini settings." };
    case "disabled": return { retry: "none", text: "Topic suggestions were switched off on this server." };
  }
  if (status === 422) return { retry: "none", text: "Shorten the definition to preview matches." };
  if (status === 404) return { retry: "none", text: "This topic is no longer in the library." };
  return { retry: "manual", text: "The passage preview failed." };
}

// usageLine says how much of the caller's archive a topic touches.
export function usageLine(topic: Topic): string {
  const parts: string[] = [];
  parts.push(topic.usage.meetings === 1 ? "On 1 meeting" : `On ${topic.usage.meetings} meetings`);
  if (topic.usage.pending > 0) parts.push(`${topic.usage.pending} to review`);
  return parts.join(" · ");
}

// roomWarning is the editor's line before a tag's name goes to everyone, or
// "" when no warning is due. adopting: the topic takes an existing tag, by
// "Describe as topic" (fromTag) or because the typed name is one. Until the
// rooms are known, an adopted tag gets the general warning.
export function roomWarning(rooms: TopicTagRooms | null, fromTag: boolean, adopting = fromTag): string {
  if (!adopting) return "";
  if (!rooms) return "This keeps an existing tag. Describing it shows its name to everyone who can tag.";
  if (!fromTag && rooms.roomCount >= 2) return "";
  const named = rooms.rooms.length ? rooms.rooms.map((r) => `“${r}”`).join(", ") : "one room";
  if (rooms.roomCount < 2) return `This tag is only on meetings from ${named} that you can read. Describing it shows its name to everyone who can tag.`;
  return `This tag is on meetings from ${named}. Describing it shows its name to everyone who can tag.`;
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

export const SUGGESTION_NOTE = "Suggested from the transcript. Not saved to the recording until someone confirms it.";
export const UNVALIDATED_NOTE = "Suggestions have not been validated for this meeting's language.";
export const UNRESOLVED_NOTE = "This meeting's audio changed since its tags were made. Its old tags need attention first, in the transcript, before a topic can be confirmed.";

// whyLine says, in words, why a topic was suggested.
export function whyLine(s: TopicSuggestion): string {
  if (s.rule === "starter-passage") return s.evidence.length === 1 ? "One matching passage" : `${s.evidence.length} matching passages`;
  if (s.rule === "short-strong") return "One short, focused discussion";
  const counted = s.evidence.filter((e) => e.counted);
  const ms = counted.reduce((sum, e) => sum + Math.max(0, e.endMs - e.startMs), 0);
  const minutes = Math.max(1, Math.round(ms / 60000));
  const passages = counted.length;
  // The popover lists every passage; the brief ones the rule did not count
  // are named here, so the count matches the list.
  const brief = s.evidence.length - passages;
  const more = brief > 0 ? `, and mentioned briefly in ${brief} more ${brief === 1 ? "passage" : "passages"}` : "";
  return `Discussed for about ${minutes === 1 ? "a minute" : `${minutes} minutes`}${passages > 1 ? ` across ${passages} passages` : ""}${more}`;
}

// meetingNote explains a meeting with no suggestions to review yet, or "".
export function meetingNote(view: MeetingSuggestions): string {
  switch (view.state) {
    case "waiting": return "Topic suggestions: this meeting is waiting to be checked.";
    case "not-checked": return "Topic suggestions: this meeting has not been checked yet.";
    case "unavailable": return `Topic suggestions: this meeting could not be checked (${reasonText(view.reason)}).`;
    case "blocked": return "Topic suggestions: this meeting could not be checked (checking it failed). An administrator can retry it.";
    default: return "";
  }
}

const REASONS: Record<string, string> = {
  "no-transcript": "no transcript",
  "transcript-has-no-words": "the transcript is empty",
  "transcript-integrity": "the transcript is damaged",
  "unsupported-format": "it was published in an older file format",
  "recording-missing": "the recording is missing",
  "transcription-disabled": "transcription was off",
};
export const reasonText = (reason?: string) => REASONS[reason ?? ""] ?? "it could not be read";

const meetings = (n: number) => `${n} ${n === 1 ? "meeting" : "meetings"}`;

// coverageLine is the one line of coverage over the meetings the caller can
// read, in the words of the Settings card: a meeting Cassini could not read,
// for whatever reason, "could not be checked".
export function coverageLine(c: TopicCoverage): string {
  const parts = [`Checked ${c.checked} of the ${meetings(c.visible)} you can see`];
  if (c.waiting) parts.push(`${meetings(c.waiting)} waiting`);
  const unavailable = Object.values(c.unavailable).reduce((a, b) => a + b, 0);
  if (unavailable || c.blocked) {
    const reasons = [...Object.keys(c.unavailable).map(reasonText), ...(c.blocked ? ["checking failed"] : [])];
    parts.push(`${meetings(unavailable + c.blocked)} could not be checked (${[...new Set(reasons)].join(", ")})`);
  }
  if (c.notChecked) parts.push(`${meetings(c.notChecked)} not checked yet`);
  if (c.unvalidatedLanguage) parts.push(`${meetings(c.unvalidatedLanguage)} in ${c.unvalidatedLanguage === 1 ? "a language" : "languages"} not yet validated`);
  if (c.unknownLanguage) parts.push(`${meetings(c.unknownLanguage)} in an unknown language`);
  return parts.join(" · ") + ".";
}

export const COVERAGE_LIMITS = "A missing suggestion does not mean the topic was absent: short mentions are missed, and speech-recognition errors carry through.";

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
  if (item.rule === "short-strong") return "one short, focused discussion";
  if (item.rule === "starter-passage") return (item.passages ?? 1) > 1 ? `${item.passages} matching passages` : "one matching passage";
  return `${item.supportWords} ${item.supportWords === 1 ? "word" : "words"} about this topic`;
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

// suggestedBadge is a list row's "2 suggested", or "".
export const suggestedBadge = (n: number | undefined) => (n ? `${n} suggested` : "");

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
  const from = room ? `meetings in ${room}` : "the meetings";
  return `This wording reuses words from ${from}${terms.length ? `: ${terms.join(", ")}` : ""}. Everyone who can tag will see them. Change the words, or save it as it is.`;
}

// sharedTerms are the typed words that also occur in a draft name or its
// hints: words that came from the meetings (the operator checks the same).
export function sharedTerms(typed: string, draft: readonly string[]): string[] {
  const terms = (text: string) => (text.toLowerCase().match(/[\p{L}\p{N}\p{M}]{3,}/gu) ?? []);
  const from = new Set(draft.flatMap(terms));
  return [...new Set(terms(typed).filter((term) => from.has(term)))];
}
