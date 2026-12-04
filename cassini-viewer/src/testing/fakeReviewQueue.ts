// A review queue that behaves like the operator's (topics_review.go), for
// tests: pending suggestions ordered by topic label and then meeting, served
// in pages behind a cursor and narrowed by room. A decision takes its row out
// of the queue and an undo puts it back, so a test sees the queue shrink the
// way a reviewer does.

import { AnnotationError } from "../viewer/annotations";
import type { MeetingCatalogEntry } from "../viewer/catalog";
import { roomKeyOf, roomLabelOf } from "../viewer/rooms";
import type { TagColorId } from "../viewer/tagPalette";
import type { MeetingSuggestions, TopicBatchResult, TopicDecision, TopicQueue, TopicQueueGroup, TopicQueueItem, TopicQueueQuery } from "../viewer/topics";

export interface FakeTopic {
  tagId: string;
  label: string;
  color?: TagColorId | null;
}

export type FakeSuggestion = { tagId: string; meetingId: string } & Partial<Pick<TopicQueueItem, "rule" | "supportWords" | "passages" | "quote" | "quoteStartMs">>;

export interface FakeBatch {
  requestId: string;
  tagId: string;
  meetingIds: string[];
  decision: "confirm" | "reject";
}

export function fakeReviewQueue(options: { meetings: MeetingCatalogEntry[]; topics: FakeTopic[]; pending: FakeSuggestion[]; pageSize?: number }) {
  const pageSize = options.pageSize ?? 50;
  const meetings = new Map(options.meetings.map((meeting) => [meeting.id, meeting]));
  const topics = new Map(options.topics.map((topic) => [topic.tagId, topic]));
  const key = (tagId: string, meetingId: string) => `${tagId}\n${meetingId}`;
  const sortKey = (s: FakeSuggestion) => `${topics.get(s.tagId)!.label.toLowerCase()}\n${s.tagId}\n${s.meetingId}`;
  const pending = new Map(options.pending.map((s) => [key(s.tagId, s.meetingId), s]));
  // What was decided, so an undo can put it back.
  const decided = new Map<string, FakeSuggestion>();

  const state = {
    enabled: true,
    // The error a meeting's decision answers with, by meeting id: the batch
    // route's per-meeting `error`, or "not-found".
    refuse: new Map<string, string>(),
    // Set to make the next batch request fail as a whole, once.
    failNextBatch: false,
    // Set to make undo fail for these meetings.
    refuseUndo: new Set<string>(),
    // Set to have an undo succeed for these meetings but leave the
    // suggestion withdrawn, as the operator does when the topic's definition
    // changed since the decision and the meeting no longer qualifies.
    withdrawOnUndo: new Set<string>(),
    // Set to make reading a meeting's suggestions fail.
    failSuggestions: false,
    // While set, decisions and undos are taken but answered only once it
    // resolves: a test can act while they are on their way.
    hold: null as Promise<void> | null,
    queries: [] as TopicQueueQuery[],
    batches: [] as FakeBatch[],
    undos: [] as { meetingId: string; tagId: string }[],
    pendingCount: () => pending.size,
  };

  async function loadReviewQueue(query: TopicQueueQuery = {}): Promise<TopicQueue> {
    state.queries.push(query);
    if (!state.enabled) return { enabled: false } as TopicQueue;
    const visible = options.meetings.filter((meeting) => !query.room || roomKeyOf(meeting) === query.room);
    const ids = new Set(visible.map((meeting) => meeting.id));
    const rows = [...pending.values()].filter((s) => ids.has(s.meetingId)).sort((a, b) => sortKey(a).localeCompare(sortKey(b)));
    const byMeeting: Record<string, number> = {};
    const totals = new Map<string, number>();
    for (const s of rows) {
      byMeeting[s.meetingId] = (byMeeting[s.meetingId] ?? 0) + 1;
      totals.set(s.tagId, (totals.get(s.tagId) ?? 0) + 1);
    }
    const limit = Math.min(query.limit ?? pageSize, pageSize);
    const after = rows.filter((s) => !query.cursor || sortKey(s) > query.cursor).filter((s) => !query.tag || s.tagId === query.tag);
    const page = after.slice(0, limit);
    const groups: TopicQueueGroup[] = [];
    for (const s of page) {
      const topic = topics.get(s.tagId)!;
      const meeting = meetings.get(s.meetingId)!;
      const { tagId: _tagId, meetingId: _meetingId, ...evidence } = s;
      const item: TopicQueueItem = { meetingId: meeting.id, title: meeting.title, date: meeting.dateLabel, room: roomLabelOf(meeting), rule: "supporting-words", supportWords: 90, ...evidence };
      const last = groups.at(-1);
      if (last?.tagId === s.tagId) last.items.push(item);
      else groups.push({ tagId: topic.tagId, label: topic.label, color: topic.color ?? null, icon: null, total: totals.get(s.tagId)!, items: [item] });
    }
    return {
      groups, total: rows.length, byMeeting,
      next: after.length > limit ? sortKey(page[page.length - 1]) : "",
      coverage: { visible: visible.length, checked: visible.length, waiting: 0, notChecked: 0, unavailable: {}, blocked: 0, unvalidatedLanguage: 0, unknownLanguage: 0 },
    };
  }

  async function decideSuggestionBatch(request: FakeBatch): Promise<{ results: TopicBatchResult[] }> {
    state.batches.push(request);
    if (state.failNextBatch) {
      state.failNextBatch = false;
      throw new Error("offline");
    }
    const results = request.meetingIds.map((meetingId): TopicBatchResult => {
      const refusal = state.refuse.get(meetingId);
      if (refusal === "not-found") return { meetingId, status: "not-found" };
      if (refusal) return { meetingId, status: "error", error: refusal };
      const row = pending.get(key(request.tagId, meetingId));
      if (!row) return { meetingId, status: "error", error: "not-pending" };
      pending.delete(key(request.tagId, meetingId));
      decided.set(key(request.tagId, meetingId), row);
      return { meetingId, status: request.decision === "confirm" ? "confirmed" : "rejected" };
    });
    await state.hold;
    return { results };
  }

  async function decideSuggestion(entry: MeetingCatalogEntry, tagId: string, decision: TopicDecision): Promise<Record<string, never>> {
    if (decision !== "undo") throw new Error(`the fake queue only undoes, not ${decision}`);
    state.undos.push({ meetingId: entry.id, tagId });
    const row = decided.get(key(tagId, entry.id));
    if (state.refuseUndo.has(entry.id) || !row) throw new AnnotationError(409, "not-decided");
    decided.delete(key(tagId, entry.id));
    if (!state.withdrawOnUndo.has(entry.id)) pending.set(key(tagId, entry.id), row);
    await state.hold;
    return {};
  }

  // A meeting's pending suggestions, each with one passage that holds the
  // row's quote.
  async function loadMeetingSuggestions(entry: MeetingCatalogEntry): Promise<MeetingSuggestions> {
    if (state.failSuggestions) throw new Error("offline");
    if (!state.enabled) return { enabled: false };
    const suggestions = [...pending.values()].filter((s) => s.meetingId === entry.id).map((s) => {
      const topic = topics.get(s.tagId)!;
      const start = s.quoteStartMs ?? 0;
      return {
        tagId: s.tagId, label: topic.label, definition: "", color: topic.color ?? null, icon: null,
        rule: s.rule ?? "supporting-words" as const, supportWords: s.supportWords ?? 90,
        evidence: [{ startMs: start, endMs: start + 30_000, wordCount: 90, counted: true }],
      };
    });
    return { enabled: true, state: "done", suggestions, decided: [] };
  }

  return { state, provider: { loadReviewQueue, decideSuggestionBatch, decideSuggestion, loadMeetingSuggestions } };
}
