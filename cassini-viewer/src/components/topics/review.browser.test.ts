import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import NeedsReview from "./NeedsReview.svelte";
import { fakeReviewQueue, type FakeSuggestion } from "../../testing/fakeReviewQueue";
import type { MeetingCatalogEntry } from "../../viewer/catalog";
import { TOPICS_PREVIEW_NOTE, type TopicQueue } from "../../viewer/topics";
import { reactiveProps } from "./reactiveProps.svelte";
import "../../app.css";

let app: ReturnType<typeof mount> | undefined;
let host: HTMLDivElement;
let queue: TopicQueue;
let batches: { tagId: string; meetingIds: string[]; decision: string }[];
let props: Record<string, unknown>;

const item = (meetingId: string, title: string, quote?: string) => ({ meetingId, title, date: "14 Oct", room: "Team", rule: "supporting-words" as const, supportWords: 90, quote, quoteStartMs: quote ? 0 : undefined });

beforeEach(() => {
  queue = {
    total: 3, byMeeting: { m1: 2, m2: 1 }, next: "",
    coverage: { visible: 5, checked: 3, waiting: 1, notChecked: 0, unavailable: { "no-transcript": 1 }, blocked: 0, unvalidatedLanguage: 3, unknownLanguage: 0 },
    groups: [
      { tagId: "tag_audio", label: "Audio bugs", color: "amber", icon: null, total: 1, items: [item("m1", "Weekly sync", "the playback stutters every few seconds")] },
      { tagId: "tag_release", label: "Release planning", color: "teal", icon: null, total: 2, items: [item("m1", "Weekly sync"), item("m2", "Planning")] },
    ],
  };
  batches = [];
  host = document.createElement("div");
  host.style.position = "relative";
  host.style.height = "900px";
  document.body.append(host);
});
afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  host.remove();
  await page.viewport(1440, 1000);
});

function show() {
  const provider = {
    loadReviewQueue: vi.fn(async () => queue),
    decideSuggestionBatch: vi.fn(async (request: { tagId: string; meetingIds: string[]; decision: "confirm" | "reject" }) => {
      batches.push(request);
      return { results: request.meetingIds.map((meetingId) => ({ meetingId, status: request.decision === "confirm" ? "confirmed" as const : "rejected" as const })) };
    }),
  };
  const events = { opened: [] as { meetingId: string; startMs?: number }[], changed: 0 };
  props = reactiveProps<Record<string, unknown>>({ open: true, provider, room: "" });
  app = mount(NeedsReview, {
    target: host, props: props as never,
    events: { openMeeting: (e: CustomEvent<{ meetingId: string; startMs?: number }>) => events.opened.push(e.detail), changed: () => events.changed++ },
  });
  return { provider, events };
}

// A queue that answers like the operator's: two topics over meetings a1…,
// b1…, in pages, and a decided row is no longer served.
const TOPICS = [{ tagId: "tag_alpha", label: "Alpha" }, { tagId: "tag_beta", label: "Beta" }];
function showQueue(rows: string[], options: { pageSize?: number; meetings?: MeetingCatalogEntry[] } = {}) {
  const meetings = options.meetings ?? rows.map((id): MeetingCatalogEntry => ({ id, title: `Meeting ${id}`, dateLabel: "2026-10-14", roomId: "r-team", roomName: "Team" }));
  const known = new Set(meetings.map((meeting) => meeting.id));
  const pending = rows.filter((id) => known.has(id)).map((id): FakeSuggestion => ({ tagId: id.startsWith("a") ? "tag_alpha" : "tag_beta", meetingId: id }));
  const fake = fakeReviewQueue({ meetings, topics: TOPICS, pending, pageSize: options.pageSize });
  const events = { changed: 0, closed: 0 };
  props = reactiveProps<Record<string, unknown>>({ open: true, provider: fake.provider, room: "", meetings });
  app = mount(NeedsReview, { target: host, props: props as never, events: { changed: () => events.changed++, close: () => events.closed++ } });
  return { state: fake.state, events };
}

const rowBox = (id: string) => host.querySelector<HTMLInputElement>(`[data-review-row][data-meeting="${id}"]`)!;
const rowIds = () => [...host.querySelectorAll<HTMLElement>("[data-review-row]")].map((row) => row.dataset.meeting);
const shownRows = (count: number) => expect.poll(() => rowIds().length).toBe(count);

describe("Needs review", () => {
  it("groups suggestions by topic with the coverage line and quotes", async () => {
    show();
    await expect.element(page.getByRole("heading", { name: "Needs review" })).toHaveTextContent(/Preview/);
    await expect.element(page.getByText(TOPICS_PREVIEW_NOTE)).toBeVisible();
    await expect.element(page.getByTestId("coverage-line")).toHaveTextContent(
      "Checked 3 of the 5 meetings you can see · 1 waiting · 1 could not be checked (no transcript) · 3 in languages not yet validated.");
    await expect.element(page.getByRole("group", { name: "Suggested: Release planning" })).toBeVisible();
    await expect.element(page.getByText("the playback stutters every few seconds")).toBeVisible();
  });

  it("says what each kind of suggestion rests on", async () => {
    queue.groups[1].items = [
      { ...item("m1", "Weekly sync"), rule: "starter-passage", supportWords: 14, passages: 3 },
      { ...item("m2", "Planning"), rule: "starter-passage", supportWords: 6, passages: 1 },
    ];
    show();
    await expect.element(page.getByText("14 Oct · Team · 90 words about this topic")).toBeVisible();
    await expect.element(page.getByText("14 Oct · Team · 3 matching passages")).toBeVisible();
    await expect.element(page.getByText("14 Oct · Team · one matching passage")).toBeVisible();
  });

  it("confirms several meetings at once", async () => {
    const { events } = show();
    const group = page.getByRole("group", { name: "Suggested: Release planning" });
    await group.getByRole("checkbox", { name: "Select Weekly sync" }).click();
    await group.getByRole("checkbox", { name: "Select Planning" }).click();
    await group.getByRole("button", { name: "Confirm selected (2)" }).click();
    await expect.element(group.getByText("Confirmed on 2 meetings.")).toBeVisible();
    expect(batches).toEqual([expect.objectContaining({ tagId: "tag_release", meetingIds: ["m1", "m2"], decision: "confirm" })]);
    expect(events.changed).toBe(1);
  });

  it("selects a whole topic group and leaves unchecked meetings pending", async () => {
    queue.groups[0].items = Array.from({ length: 10 }, (_, n) => item(`m${n}`, `Meeting ${n}`));
    queue.groups[0].total = 10;
    show();
    const group = page.getByRole("group", { name: "Suggested: Audio bugs" });
    await group.getByRole("checkbox", { name: "Select all shown meetings" }).click();
    for (const n of [2, 7]) await group.getByRole("checkbox", { name: `Select Meeting ${n} for Audio bugs`, exact: true }).click();
    await group.getByRole("button", { name: "Confirm selected (8)" }).click();
    expect(batches[0].meetingIds).toEqual(["m0", "m1", "m3", "m4", "m5", "m6", "m8", "m9"]);
  });

  it("decides from the keyboard", async () => {
    show();
    await expect.element(page.getByTestId("coverage-line")).toBeVisible();
    page.getByRole("checkbox", { name: "Select Weekly sync for Audio bugs" }).element().focus();
    await userEvent.keyboard("r");
    await vi.waitFor(() => expect(batches).toEqual([expect.objectContaining({ tagId: "tag_audio", meetingIds: ["m1"], decision: "reject" })]));
  });

  it("opens a meeting", async () => {
    const { events } = show();
    await page.getByRole("group", { name: "Suggested: Release planning" }).getByRole("button", { name: "Planning", exact: true }).click();
    await page.getByRole("button", { name: "Open passage at 0:00" }).click();
    expect(events.opened).toEqual([{ meetingId: "m2" }, { meetingId: "m1", startMs: 0 }]);
  });

  it("ignores shortcuts and keys meant for a row's buttons", async () => {
    show();
    await expect.element(page.getByTestId("coverage-line")).toBeVisible();
    page.getByRole("checkbox", { name: "Select Weekly sync for Audio bugs" }).element().focus();
    await userEvent.keyboard("{Control>}c{/Control}");
    page.getByRole("button", { name: "Not Audio bugs on Weekly sync" }).element().focus();
    await userEvent.keyboard("c");
    expect(batches).toEqual([]);
    await userEvent.keyboard(" ");
    await vi.waitFor(() => expect(batches).toEqual([expect.objectContaining({ tagId: "tag_audio", decision: "reject" })]));
  });

  it("forgets selections when it opens again or the room changes", async () => {
    show();
    const group = page.getByRole("group", { name: "Suggested: Release planning" });
    await group.getByRole("checkbox", { name: "Select Planning" }).click();
    await expect.element(group.getByRole("button", { name: "Confirm selected (1)" })).toBeEnabled();
    props.room = "id:other";
    await expect.element(page.getByRole("group", { name: "Suggested: Release planning" }).getByRole("button", { name: "Confirm selected" })).toBeDisabled();
  });

  it("does not repeat a meeting a later page brings again", async () => {
    queue.next = "c1";
    const { provider } = show();
    await expect.element(page.getByTestId("coverage-line")).toBeVisible();
    provider.loadReviewQueue.mockResolvedValueOnce({ ...queue, next: "", groups: [{ ...queue.groups[1], items: [item("m2", "Planning"), item("m3", "Retro")] }] });
    await page.getByRole("button", { name: "Show more" }).click();
    await expect.element(page.getByRole("button", { name: "Retro", exact: true })).toBeVisible();
    expect(page.getByRole("button", { name: "Planning", exact: true }).all()).toHaveLength(1);
  });

  it("says so when suggestions were switched off", async () => {
    queue = { enabled: false } as TopicQueue;
    show();
    await expect.element(page.getByText("Topic suggestions are switched off.")).toBeVisible();
  });
});

describe("the Needs review sheet", () => {
  it("keeps a row's keys on its checkbox, which says whether the meeting is selected", async () => {
    showQueue(["a1", "a2"]);
    await shownRows(2);
    expect(host.querySelectorAll("li[tabindex]")).toHaveLength(0);
    const first = page.getByRole("checkbox", { name: "Select Meeting a1 for Alpha" });
    first.element().focus();
    await userEvent.keyboard(" ");
    await expect.element(first).toBeChecked();
    await expect.element(page.getByRole("button", { name: "Confirm selected (1)" })).toBeEnabled();
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rowBox("a2"));
    // A topic is a group under a heading, not a landmark of its own.
    expect(page.getByRole("region").elements()).toHaveLength(0);
    await expect.element(page.getByRole("group", { name: "Suggested: Alpha" }).getByRole("heading", { level: 3 })).toHaveTextContent(/Alpha\s*2 meetings/);
  });

  it("leaves a row reachable by keyboard when the selection is full", async () => {
    const ids = Array.from({ length: 101 }, (_, n) => `a${n}`);
    const { state } = showQueue(ids, { pageSize: 101 });
    await shownRows(101);
    await page.getByRole("checkbox", { name: "Select first 100 meetings" }).click();
    const last = rowBox("a99");
    expect(last.checked).toBe(false);
    last.focus();
    expect(document.activeElement).toBe(last);
    await userEvent.keyboard(" ");
    expect(last.checked).toBe(false);
    await userEvent.keyboard("c");
    await vi.waitFor(() => expect(state.batches.map((batch) => batch.meetingIds)).toEqual([["a99"]]));
  });
});
