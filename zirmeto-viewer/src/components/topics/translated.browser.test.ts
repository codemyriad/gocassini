// Every word the topic screens show comes from the dictionary
// (docs/translations.md): with every dictionary string marked, nothing on
// screen is left unmarked but the fixtures' own names, titles and quotes.
import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import NeedsReview from "./NeedsReview.svelte";
import SuggestedTopics from "./SuggestedTopics.svelte";
import TopicEditor from "./TopicEditor.svelte";
import TagManager from "../tags/TagManager.svelte";
import type { TagJob, VocabularyTag } from "../../viewer/annotations";
import type { MeetingSuggestions, Topic, TopicLibrary, TopicMatchPreview, TopicProposal, TopicQueue, TopicRevision } from "../../viewer/topics";
import { PSEUDO_OPEN, untranslated, usePseudoLocale } from "../../testing/pseudoLocale";
import "../../app.css";

// What the fixtures put on screen; nothing else may be unmarked.
const DATA = ["Audio bugs", "Release planning", "Weekly sync", "Planning", "Team", "the playback stutters", "budget", "Budgets and spending.", "travel", "Trips and travel.",
  "hiring", "Shipping a new version.", "Garage permits", "parking", "permits", "Facilities", "Office sync", "the garage permits are late", "Design review", "We ship on Friday.",
  "Money words.", "Saying goodbye."];

let host: HTMLDivElement;
let app: ReturnType<typeof mount> | undefined;
let restore: () => void;

beforeEach(() => {
  restore = usePseudoLocale();
  host = document.createElement("div");
  host.style.position = "relative";
  host.style.height = "900px";
  document.body.append(host);
});
afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  host.remove();
  restore();
});

const marked = () => expect.element(page.getByText(PSEUDO_OPEN, { exact: false }).first()).toBeVisible();

const topic = (over: Partial<Topic>): Topic => ({
  tagId: "tag_budget", label: "budget", definition: "Budgets and spending.", color: null, icon: null, status: "active",
  revision: 2, updatedAt: "2026-10-14T10:00:00Z", preparing: false, broad: false, usage: { meetings: 4, pending: 2 }, ...over,
});
const tag = (tagId: string, label: string): VocabularyTag => ({ tagId, namespace: "ns", label, meetings: 3, marks: 3, color: "", icon: "" });

describe("untranslated", () => {
  const node = (html: string) => {
    host.innerHTML = html;
    return host;
  };

  it("reports English that shares a text node with a dictionary string", () => {
    expect(untranslated(node("<p>⟪3 meetings⟫ in total</p>"))).toEqual(["⟪3 meetings⟫ in total"]);
    expect(untranslated(node('<span title="Open ⟪Needs review⟫">⟪x⟫</span>'))).toEqual(['title="Open ⟪Needs review⟫"']);
  });

  it("accepts marked strings, nested ones, fixture values, numbers and dates", () => {
    expect(untranslated(node("<p>⟪Topic ⟪budget⟫ added⟫ · Weekly sync · 14 Oct 2026, 10:00 · 42</p>"), ["Weekly sync"])).toEqual([]);
  });
});

describe("with every dictionary string marked", () => {
  it("leaves nothing unmarked in Needs review, before and after a decision", async () => {
    const item = (meetingId: string, title: string, quote?: string) => ({ meetingId, title, date: "2026-10-14 10:00", recordedAtUtc: "2026-10-14T08:00:00Z", room: "Team", rule: "supporting-words" as const, supportWords: 90, quote, quoteStartMs: quote ? 0 : undefined });
    const queue: TopicQueue = {
      total: 3, byMeeting: { m1: 2, m2: 1 }, next: "more",
      coverage: { visible: 5, checked: 3, waiting: 1, notChecked: 1, unavailable: { "no-transcript": 1 }, blocked: 1, unvalidatedLanguage: 3, unknownLanguage: 1 },
      groups: [
        { tagId: "tag_audio", label: "Audio bugs", color: "amber", icon: null, total: 1, items: [item("m1", "Weekly sync", "the playback stutters")] },
        { tagId: "tag_release", label: "Release planning", color: "teal", icon: null, total: 2, items: [item("m1", "Weekly sync"), item("m2", "Planning")] },
      ],
    };
    const provider = {
      loadReviewQueue: vi.fn(async () => queue),
      decideSuggestionBatch: vi.fn(async (request: { meetingIds: string[] }) => ({ results: request.meetingIds.map((meetingId) => ({ meetingId, status: "confirmed" as const })) })),
      decideSuggestion: vi.fn(async () => ({})),
    };
    app = mount(NeedsReview, { target: host, props: { open: true, provider, room: "r", roomLabel: "Team" } });
    await marked();
    await expect.element(page.getByText("the playback stutters", { exact: false })).toBeVisible();
    expect(untranslated(host, DATA)).toEqual([]);
    host.querySelector('[data-review-row][data-meeting="m2"]')!.closest("li")!.querySelector<HTMLButtonElement>("button.btn-xs:not(.btn-ghost)")!.click();
    await vi.waitFor(() => expect(host.querySelector('[data-testid="review-status"] p')!.textContent).toContain(PSEUDO_OPEN));
    expect(untranslated(host, DATA)).toEqual([]);
  });

  it("leaves nothing unmarked in a meeting's suggestions and their popover", async () => {
    const view: MeetingSuggestions = {
      enabled: true, state: "done", validatedLanguage: false, confirmable: false,
      suggestions: Array.from({ length: 11 }, (_, i) => ({
        tagId: `tag_${i}`, label: i === 0 ? "Release planning" : `Audio bugs`, definition: "Shipping a new version.", color: null, icon: null,
        rule: "supporting-words" as const, supportWords: 89,
        evidence: [{ startMs: 32000, endMs: 98000, wordCount: 42, counted: true }, { startMs: 99000, endMs: 101000, wordCount: 4, counted: false }],
      })),
      decided: [{ tagId: "tag_x", label: "budget", verdict: "rejected", source: "review", at: "" }, { tagId: "tag_y", label: "travel", verdict: "confirmed", source: "direct", at: "" }],
    };
    const provider = { loadMeetingSuggestions: vi.fn(async () => view), decideSuggestion: vi.fn(async () => ({})) };
    app = mount(SuggestedTopics, { target: host, props: { entry: { id: "m1", title: "Weekly sync", dateLabel: "" }, provider, carried: [{ id: "tag_y", label: "travel" }] } });
    await marked();
    host.querySelector<HTMLButtonElement>('[data-topic="tag_0"]')!.click();
    await expect.element(page.getByRole("dialog")).toBeVisible();
    host.querySelector<HTMLDetailsElement>("details")!.open = true;
    expect(untranslated(host, DATA)).toEqual([]);
  });

  it("leaves nothing unmarked in the topic editor and its passage preview", async () => {
    const preview: TopicMatchPreview = {
      page: 0, pageSize: 1, checked: 3, available: 4, matched: 2,
      matches: [{ meetingId: "m1", title: "Design review", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }],
      closest: [{ meetingId: "m2", title: "Weekly sync", date: "2026-11-29 10:00", startMs: 5000, endMs: 9000 }],
    };
    const provider = { previewTopicMatches: vi.fn(async () => preview) };
    const starter = topic({ definition: "Saying goodbye.", starter: { position: "closing" }, definitionTooLong: true });
    app = mount(TopicEditor, { target: host, props: { provider, topic: starter, error: { code: "revision-conflict" } } });
    await expect.element(page.getByText("We ship on Friday.", { exact: false })).toBeVisible();
    expect(untranslated(host, DATA)).toEqual([]);
  });

  it("leaves nothing unmarked in the topic tabs of Manage tags", async () => {
    const library: TopicLibrary = { enabled: true, ready: false, library: [
      topic({ starter: { position: "opening" }, preparing: true, broad: true }),
      topic({ tagId: "tag_old", label: "travel", definition: "Trips and travel.", status: "retired" }),
    ] };
    const proposal: TopicProposal = {
      id: "p1", roomId: "r1", room: "Facilities", state: "open", draftName: "Garage permits", hints: ["parking", "permits"],
      flags: {}, nearest: { tagId: "tag_budget", label: "budget" }, meetings: 3, days: 2,
      evidence: [{ meetingId: "m1", title: "Office sync", date: "2026-10-01 09:00", startMs: 0, endMs: 1000, quote: "the garage permits are late" }],
    };
    const revisions: TopicRevision[] = [
      { revision: 1, kind: "create", label: "budget", definition: "Money words.", at: "2026-10-01T10:00:00Z", redacted: false, canRedact: true, byCassini: true },
      { revision: 2, kind: "definition", label: "budget", definition: "Budgets and spending.", at: "2026-10-02T10:00:00Z", redacted: true, canRedact: false },
    ];
    const provider = {
      updateTag: vi.fn(), mergeTag: vi.fn(), loadTagJob: vi.fn(async () => null),
      deleteTag: vi.fn(async () => ({}) as TagJob),
      loadTopicLibrary: vi.fn(async () => library),
      saveTopic: vi.fn(async () => ({ topic: topic({}) })),
      loadTopicHistory: vi.fn(async () => ({ revisions, earlier: 1 })),
      loadTopicProposals: vi.fn(async () => ({ proposals: [proposal, { ...proposal, id: "p4", flags: { routine: true, edges: true } }, { ...proposal, id: "p2", state: "dismissed" as const }, { ...proposal, id: "p3", state: "linked" as const, linked: { tagId: "tag_budget", label: "budget" } }] })),
      decideTopicProposal: vi.fn(async () => ({})),
    };
    app = mount(TagManager, { target: host, props: { tags: [tag("tag_budget", "budget"), tag("tag_hiring", "hiring")], provider, open: true } });
    const topics = page.getByRole("tab", { name: /Topics/ }).first();
    await expect.element(topics).toBeVisible();
    // The tabs, and a tag's menu with Describe as topic in it.
    expect(untranslated(host.querySelector('[role="tablist"]')!, DATA)).toEqual([]);
    host.querySelector<HTMLButtonElement>('[data-tag-menu="tag_hiring"]')!.click();
    await expect.element(page.getByRole("menu")).toBeVisible();
    expect(untranslated(host.querySelector('[role="menu"]')!, DATA)).toEqual([]);
    await topics.click();
    await page.getByRole("button", { name: /History/ }).click();
    await expect.element(page.getByText("Money words.", { exact: false })).toBeVisible();
    for (const badge of host.querySelectorAll<HTMLButtonElement>(".badge")) badge.click();
    host.querySelectorAll<HTMLDetailsElement>("details").forEach((d) => (d.open = true));
    expect(untranslated(host.querySelector('[role="tabpanel"]')!, DATA)).toEqual([]);

    await page.getByRole("tab", { name: /Proposed topics/ }).click();
    await expect.element(page.getByText("the garage permits are late", { exact: false }).first()).toBeVisible();
    host.querySelectorAll<HTMLDetailsElement>("details").forEach((d) => (d.open = true));
    expect(untranslated(host.querySelector('[role="tabpanel"]')!, DATA)).toEqual([]);
    // The form that turns it into a topic.
    (host.querySelector<HTMLButtonElement>('[role="tabpanel"] details .btn-xs:not(.btn-ghost)'))!.click();
    await expect.element(page.getByRole("textbox", { name: /Definition/ })).toBeVisible();
    expect(untranslated(host.querySelector('[role="tabpanel"]')!, DATA)).toEqual([]);
  });
});
