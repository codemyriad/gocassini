import { get } from "svelte/store";

import { LL, locale } from "../i18n";
import { colorFor, TAG_ICONS, type TagColorId, type TagIconId } from "./tagPalette";

// The wire of the annotation routes (D-737, D-746). Time ranges are half-open
// [startMs, endMs) integers.

export type TimeRangeTarget = { kind: "time-range"; startMs: number; endMs: number };
export type AnnotationTarget = { kind: "meeting" } | TimeRangeTarget;

export interface AnnotationTag {
  id: string;
  label: string;
	color?: string;
	icon?: string;
}

export interface AnnotationItem {
  id: string;
  tagId: string;
  target: AnnotationTarget;
  createdAtUtc: string;
  actor: { kind: string; id: string };
  operationId: string;
}

export interface AnnotationsDocument {
  format: string;
  revision: number;
  audioOpusSha256: string;
  tagNamespace: string;
  tags: AnnotationTag[];
  items: AnnotationItem[];
  // The user-set meeting title (D-862). Absent on a meeting nobody renamed;
  // the catalog's title then carries the recorded default.
  meeting?: { title: string; setAtUtc: string; actor: { kind: string; id: string } } | null;
}

// `resolved: false` means the marks were made against other audio, and their
// time ranges must not be drawn against this recording.
export interface AnnotationSync {
 state: "saved" | "pending" | "delayed" | "blocked";
 desired: number;
 confirmed: number;
 error?: string;
}

export interface MeetingAnnotations {
 stateToken?: string;
 sync?: AnnotationSync;
  meetingId: string;
  revision: number;
  annotations: AnnotationsDocument | null;
  resolved: boolean | null;
}

export interface AnnotationResult extends MeetingAnnotations {
  operationId: string;
  added: string[];
  removed: string[];
  notFound: string[];
}

export interface VocabularyTag {
  tagId: string;
  namespace: string;
  label: string;
  meetings: number;
  marks: number;
  color: TagColorId | "";
  icon: TagIconId | "";
	// Historical responses may still include these installation-level audit
	// fields. They are not used to resolve recording-local appearance.
	changedBy?: string;
	changedAtUtc?: string;
}

export interface TagUpdate {
  label?: string;
  color?: TagColorId | "";
  icon?: TagIconId | "";
}

// A rename, merge or delete rewrites every recording that carries the tag, so
// it runs as a job the manager polls.
export interface TagJob {
  id: string;
  kind: "rename" | "restyle" | "merge" | "delete";
  tagId: string;
  into?: string;
  state: "running" | "finished" | "interrupted";
  total: number;
  done: number;
  failed: { meeting: string; error: string }[];
  actor: string;
  startedAtUtc: string;
  finishedAtUtc?: string;
}

export interface MeetingTagRef {
  tagId: string;
  whole: boolean;
  stretches: number;
	color?: string;
	icon?: string;
}

export interface TagVocabulary {
  tags: VocabularyTag[];
  meetings: { meetingId: string; tags: MeetingTagRef[] }[];
  coverage: { visible: number; indexed: number };
}

export type AnnotationOp =
  | { op: "mark"; tag: { id?: string; label: string }; target: AnnotationTarget }
  | { op: "unmark"; itemId: string }
  | { op: "unmark-tag"; tagId: string; target?: AnnotationTarget }
  | { op: "relabel"; tagId: string; label: string }
  | { op: "merge-tag"; tagId: string; into: AnnotationTag }
  | { op: "undo-operation"; operationId: string }
  // Renames the meeting itself; an empty title restores the recorded default.
  | { op: "set-title"; title: string };

interface TagStyle {
  label: string;
  color: TagColorId;
  icon?: TagIconId | "";
}

export interface AnnotationRequest {
 requestId?: string;
 stateToken?: string;
 retrySync?: boolean;
  ops: AnnotationOp[];
  expectRevision?: number;
  tagStyles?: TagStyle[];
}

export interface AnnotationBatchRequest extends AnnotationRequest {
  requestId: string;
  meetingIds: string[];
}

export interface AnnotationBatchResult {
  results: AnnotationResult[];
  tags: VocabularyTag[];
}

// `code` is the operator's `error` value verbatim. A 409 carries exactly
// "revision-conflict", "unresolved" or "conflict" from a meeting, and "busy" or
// "label-exists" from the tag routes; with "label-exists", `tagId` is the tag
// that already has the label.
export class AnnotationError extends Error {
  status: number;
  code: string;
  tagId?: string;
  // The words a 409 terms-from-meetings names: the typed words the server
  // found in a proposed topic's meetings.
  terms?: string[];
  // How long a rate-limited caller waits, from the answer's Retry-After.
  retryAfterMs?: number;

  constructor(status: number, code: string, tagId?: string) {
    super(code || `HTTP ${status}`);
    this.name = "AnnotationError";
    this.status = status;
    this.code = code;
    this.tagId = tagId;
  }
}

export interface TagMarks {
  tag: AnnotationTag;
  whole: AnnotationItem | null;
  stretches: AnnotationItem[];
}

// One entry per tag that has at least one mark, in the document's tag order;
// stretches by time.
export function groupByTag(doc: AnnotationsDocument | null): TagMarks[] {
  if (!doc) {
    return [];
  }
  const groups = new Map<string, TagMarks>(
    doc.tags.map((tag) => [tag.id, { tag, whole: null, stretches: [] }]),
  );
  for (const item of doc.items) {
    const group = groups.get(item.tagId);
    if (!group) {
      continue;
    }
    if (item.target.kind === "meeting") {
      group.whole = item;
    } else if (item.target.kind === "time-range") {
      group.stretches.push(item);
    }
  }
  const result = [...groups.values()].filter((group) => group.whole || group.stretches.length > 0);
  for (const group of result) {
    group.stretches.sort((a, b) => rangeOf(a)[0] - rangeOf(b)[0] || rangeOf(a)[1] - rangeOf(b)[1]);
  }
  return result;
}

function rangeOf(item: AnnotationItem): [number, number] {
  return item.target.kind === "time-range" ? [item.target.startMs, item.target.endMs] : [0, 0];
}

export interface MeetingTag {
  tag: VocabularyTag;
  whole: boolean;
  stretches: number;
}

// Each meeting's tags, by meeting id. Whole-meeting tags come first, then by label.
export function tagsByMeeting(vocabulary: TagVocabulary): Map<string, MeetingTag[]> {
  const byId = new Map(vocabulary.tags.map((tag) => [tag.tagId, tag]));
  const result = new Map<string, MeetingTag[]>();
  for (const meeting of vocabulary.meetings) {
    const tags = meeting.tags.flatMap(({ tagId, whole, stretches, color, icon }) => {
      const tag = byId.get(tagId);
      if (!tag) return [];
      const local: VocabularyTag = {
        ...tag,
        color: color == null ? tag.color : colorFor({ tagId, color }),
        icon: icon == null ? tag.icon : TAG_ICONS.includes(icon as TagIconId) ? icon as TagIconId : "",
      };
      return [{ tag: local, whole, stretches }];
    });
    tags.sort((a, b) => Number(b.whole) - Number(a.whole) || a.tag.label.localeCompare(b.tag.label, get(locale)));
    result.set(meeting.meetingId, tags);
  }
  return result;
}

// The operator matches labels trimmed and case-insensitively, so the picker does too.
export function labelKey(label: string): string {
  return label.trim().toLowerCase();
}

export function findByLabel(
  tags: readonly VocabularyTag[],
  label: string,
): VocabularyTag | undefined {
  const key = labelKey(label);
  return tags.find((tag) => labelKey(tag.label) === key);
}

// Tag matches are always alphabetical. Usage counts change after tagging and
// must not move an option while somebody is interacting with the list.
// mergeVocabularyTags folds entries that share a tagId into one.
//
// The operator returns the vocabulary per (namespace, tagId): the same tag
// applied in two archives comes back twice, with that archive's own counts.
// Everything in the app — the rail's boxes, the filter, the pickers, rename,
// merge and delete — addresses a tag by its tagId alone, so two rows with one
// id is a tag listed twice and, in a keyed each, a render that throws.
export function mergeVocabularyTags(tags: readonly VocabularyTag[]): VocabularyTag[] {
  const byId = new Map<string, VocabularyTag>();
  for (const tag of tags) {
    const seen = byId.get(tag.tagId);
    if (!seen) {
      byId.set(tag.tagId, { ...tag });
      continue;
    }
    seen.meetings += tag.meetings;
    seen.marks += tag.marks;
		if ((tag.changedAtUtc ?? "") > (seen.changedAtUtc ?? "")) {
			seen.changedBy = tag.changedBy;
			seen.changedAtUtc = tag.changedAtUtc;
		}
    seen.color = seen.color || tag.color;
    seen.icon = seen.icon || tag.icon;
  }
  return [...byId.values()];
}

export function matchTags(tags: readonly VocabularyTag[], query: string): VocabularyTag[] {
  const key = labelKey(query);
  return tags
    .filter((tag) => labelKey(tag.label).includes(key))
    .sort(
      (a, b) =>
        a.label.localeCompare(b.label, get(locale), { sensitivity: "base" }) ||
        a.tagId.localeCompare(b.tagId),
    );
}

export function timeRange(startMs: number, endMs: number): TimeRangeTarget {
  const start = Math.max(0, Math.round(startMs));
  const end = Math.round(endMs);
  if (!(end > start)) {
    throw new RangeError(`Not a time range: ${startMs}–${endMs}`);
  }
  return { kind: "time-range", startMs: start, endMs: end };
}

// One batch, so the stretch is never missing between two commits. Passing a
// different tag moves it to that tag.
export function moveStretchOps(
  itemId: string,
  tag: { id?: string; label: string },
  startMs: number,
  endMs: number,
): AnnotationOp[] {
  return [
    { op: "unmark", itemId },
    { op: "mark", tag: { id: tag.id, label: tag.label }, target: timeRange(startMs, endMs) },
  ];
}

// What TagPicker hands back: a tag that exists, or a new one with its colour.
export type TagPick = { tagId: string; label: string } | { label: string; color: TagColorId; icon: "" };

export const WHOLE_MEETING: AnnotationTarget = { kind: "meeting" };

// A new tag carries its colour in the same write.
export function markRequest(pick: TagPick, target: AnnotationTarget): AnnotationRequest {
  if ("tagId" in pick) {
    return { ops: [{ op: "mark", tag: { id: pick.tagId, label: pick.label }, target }] };
  }
  return {
    ops: [{ op: "mark", tag: { label: pick.label }, target }],
    tagStyles: [{ label: pick.label, color: pick.color, icon: "" }],
  };
}

export const untagMeetingRequest = (tagId: string): AnnotationRequest => ({
  ops: [{ op: "unmark-tag", tagId, target: WHOLE_MEETING }],
});

export const removeRequest = (itemIds: readonly string[]): AnnotationRequest => ({
  ops: itemIds.map((itemId) => ({ op: "unmark", itemId })),
});

// 503 while the operator first indexes the archive, 429 once the caller's
// search budget is spent: both mean try again later.
export function retryDelay(error: unknown, attempt: number): number | null {
  if (!(error instanceof AnnotationError) || (error.status !== 503 && error.status !== 429)) {
    return null;
  }
  return Math.min(2_000 * 2 ** attempt, 60_000);
}

// Read when the error is described, so it is in the reader's language.
const ERROR_MESSAGES: Record<string, () => string> = {
  unresolved: () => get(LL).viewer.browse.tags.error_unresolved(),
  busy: () => get(LL).viewer.browse.tags.error_busy(),
};

export function describeAnnotationError(error: unknown): string {
  if (error instanceof AnnotationError) {
    return ERROR_MESSAGES[error.code]?.() ?? error.message;
  }
  return error instanceof Error ? error.message : String(error);
}

// English only. Kept for callers outside the browse area that have not moved
// to the dictionaries yet; new text uses a plural key ({{meeting|meetings}}).
export const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;
