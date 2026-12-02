import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import NeedsReview from "./NeedsReview.svelte";
import { fakeReviewQueue, type FakeSuggestion } from "../../testing/fakeReviewQueue";
import type { MeetingCatalogEntry } from "../../viewer/catalog";
import { get } from "svelte/store";
import { LL } from "../../i18n";
import { type TopicQueue } from "../../viewer/topics";
import { reactiveProps } from "./reactiveProps.svelte";
import { escapeClaimed } from "../ui/escapeClaim";
import { formatMeetingStartShort } from "../../viewer/meetingTime";
import "../../app.css";

const TOPICS_PREVIEW_NOTE = get(LL).viewer.topics.shared.preview_note();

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
const status = () => host.querySelector<HTMLElement>('[role="status"]')!;
const statusLine = () => host.querySelector<HTMLElement>('[data-testid="review-status"]')!;
const shownRows = (count: number) => expect.poll(() => rowIds().length).toBe(count);

describe("Needs review", () => {
  it("groups suggestions by topic with the coverage line and quotes", async () => {
    show();
    await expect.element(page.getByRole("heading", { name: "Needs review" })).toHaveTextContent(/Preview/);
    await expect.element(page.getByText(TOPICS_PREVIEW_NOTE)).toBeVisible();
    await expect.element(page.getByTestId("coverage-line")).toHaveTextContent(
      "Checked 3 of the 5 meetings you can see · 1 meeting waiting · 1 meeting could not be checked (no transcript) · 3 meetings in languages not yet validated.");
    await expect.element(page.getByRole("group", { name: "Suggested: Release planning" })).toBeVisible();
    await expect.element(page.getByText("the playback stutters every few seconds")).toBeVisible();
  });

  it("writes the count in the header with the locale's grouping", async () => {
    queue.total = 1234;
    show();
    await expect.element(page.getByTestId("review-total")).toHaveTextContent("1,234");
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
    await expect.element(page.getByRole("status")).toHaveTextContent("Confirmed “Release planning” on 2 meetings.");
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
    page.getByRole("button", { name: "Not this meeting: Audio bugs on Weekly sync" }).element().focus();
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

describe("a decision in Needs review", () => {
  it("takes its row out and keeps the pages shown, the scroll position and the focus", async () => {
    host.style.height = "260px";
    const { state } = showQueue(["a1", "a2", "b1", "b2", "b3"], { pageSize: 2 });
    await shownRows(2);
    await page.getByRole("button", { name: "Show more" }).click();
    await shownRows(4);
    await page.getByRole("button", { name: "Show more" }).click();
    await shownRows(5);
    const scroller = host.querySelector<HTMLElement>(".overflow-y-auto")!;
    scroller.scrollTop = scroller.scrollHeight;
    const scrolled = scroller.scrollTop;
    expect(scrolled).toBeGreaterThan(100);
    rowBox("b2").focus({ preventScroll: true });
    await userEvent.keyboard("r");
    await expect.poll(rowIds).toEqual(["a1", "a2", "b1", "b3"]);
    // Nothing was asked again: the three pages are the ones loaded by hand.
    expect(state.queries.map((query) => Boolean(query.cursor))).toEqual([false, true, true]);
    expect(document.activeElement).toBe(rowBox("b3"));
    expect(scroller.scrollTop).toBeGreaterThan(0);
    expect(Math.abs(scroller.scrollTop - scrolled)).toBeLessThan(120);
    await expect.element(page.getByRole("heading", { name: "Needs review" })).toHaveTextContent(/Needs review\s*4/);
    await expect.element(page.getByRole("group", { name: "Suggested: Beta" })).toHaveTextContent(/2 meetings/);
  });

  it("moves focus to the row before when the last row of a topic is decided", async () => {
    showQueue(["a1", "b1", "b2"]);
    await shownRows(3);
    rowBox("b2").focus();
    await userEvent.keyboard("c");
    await expect.poll(rowIds).toEqual(["a1", "b1"]);
    expect(document.activeElement).toBe(rowBox("b1"));
  });

  it("moves focus to the status line, never to another topic, when a topic has no rows left", async () => {
    showQueue(["a1", "b1", "b2"]);
    await shownRows(3);
    rowBox("a1").focus();
    await userEvent.keyboard("c");
    await expect.poll(rowIds).toEqual(["b1", "b2"]);
    expect(document.activeElement).toBe(statusLine());
    // The arrows go back into the list where the decided row was.
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rowBox("b1"));
  });

  it("ignores a held key: one press decides one meeting", async () => {
    const { state } = showQueue(["a1", "b1", "b2", "b3"]);
    await shownRows(4);
    rowBox("a1").focus();
    for (const repeat of [false, true, true, true]) {
      (document.activeElement as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", { key: "c", repeat, bubbles: true, cancelable: true }));
      await new Promise((resolve) => setTimeout(resolve, 60));
    }
    expect(state.batches.map((batch) => batch.meetingIds)).toEqual([["a1"]]);
    // Nor does a held key decide on a row it is on.
    rowBox("b1").focus();
    rowBox("b1").dispatchEvent(new KeyboardEvent("keydown", { key: "r", repeat: true, bubbles: true, cancelable: true }));
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(state.batches).toHaveLength(1);
    expect(rowIds()).toEqual(["b1", "b2", "b3"]);
  });

  it("names the meeting of a single decision and takes it back with Undo", async () => {
    const { state, events } = showQueue(["a1", "b1", "b2", "b3"]);
    await shownRows(4);
    await page.getByRole("button", { name: "Confirm Beta on Meeting b2" }).click();
    await expect.poll(rowIds).toEqual(["a1", "b1", "b3"]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Confirmed “Beta” on “Meeting b2”.");
    // The status line is not part of a topic: it outlives the rows it is about.
    expect(status().closest('[role="group"]')).toBeNull();
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.poll(rowIds).toEqual(["a1", "b1", "b2", "b3"]);
    expect(state.undos).toEqual([{ meetingId: "b2", tagId: "tag_beta" }]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Undone: “Beta” is suggested again for “Meeting b2”.");
    expect(page.getByRole("button", { name: "Undo" }).elements()).toHaveLength(0);
    expect(document.activeElement).toBe(rowBox("b2"));
    expect(events.changed).toBe(2);
    expect(state.pendingCount()).toBe(4);
  });

  it("reports a rejection from the keyboard by name, with Undo", async () => {
    const { state } = showQueue(["a1", "a2"]);
    await shownRows(2);
    rowBox("a1").focus();
    await userEvent.keyboard("r");
    await expect.element(page.getByRole("status")).toHaveTextContent("“Alpha” will not be suggested for “Meeting a1”.");
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.poll(rowIds).toEqual(["a1", "a2"]);
    expect(state.undos).toEqual([{ meetingId: "a1", tagId: "tag_alpha" }]);
  });

  it("reports a batch outside the topic it empties, and undoes it meeting by meeting", async () => {
    const { state } = showQueue(["a1", "b1", "b2", "b3"]);
    await shownRows(4);
    const group = page.getByRole("group", { name: "Suggested: Beta" });
    await group.getByRole("checkbox", { name: "Select all shown meetings" }).click();
    await group.getByRole("button", { name: "Confirm selected (3)" }).click();
    await expect.poll(rowIds).toEqual(["a1"]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Confirmed “Beta” on 3 meetings.");
    await expect.element(page.getByRole("status")).toBeVisible();
    expect(document.activeElement).toBe(statusLine());
    // One of the three changed again before the Undo.
    state.refuseUndo.add("b2");
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.poll(rowIds).toEqual(["a1", "b1", "b3"]);
    expect(state.undos.map((undo) => undo.meetingId).sort()).toEqual(["b1", "b2", "b3"]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Undone: “Beta” is suggested again for 2 meetings. “Meeting b2” changed again meanwhile and could not be undone.");
    expect(page.getByRole("button", { name: "Undo" }).elements()).toHaveLength(0);
  });

  it("leaves out a meeting whose suggestion the operator withdrew on Undo, and says so", async () => {
    const { state, events } = showQueue(["a1", "b1", "b2", "b3"]);
    await shownRows(4);
    const group = page.getByRole("group", { name: "Suggested: Beta" });
    await group.getByRole("checkbox", { name: "Select all shown meetings" }).click();
    await group.getByRole("button", { name: "Not these meetings" }).click();
    await expect.poll(rowIds).toEqual(["a1"]);
    // The definition changed after the rejection: b2 no longer qualifies.
    state.withdrawOnUndo.add("b2");
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.poll(rowIds).toEqual(["a1", "b1", "b3"]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Undone: “Beta” is suggested again for 2 meetings. Undone: “Beta” is no longer suggested for “Meeting b2”.");
    expect(page.getByRole("button", { name: "Undo" }).elements()).toHaveLength(0);
    expect(events.changed).toBe(2);
    expect(state.pendingCount()).toBe(3);
  });

  it("puts no row back when the meeting cannot be read again after Undo", async () => {
    const { state, events } = showQueue(["a1", "b1"]);
    await shownRows(2);
    await page.getByRole("button", { name: "Confirm Beta on Meeting b1" }).click();
    await expect.poll(rowIds).toEqual(["a1"]);
    state.failSuggestions = true;
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.element(page.getByRole("status")).toHaveTextContent("Undone. Open “Meeting b1” to see whether “Beta” is still suggested.");
    expect(rowIds()).toEqual(["a1"]);
    expect(page.getByRole("button", { name: "Undo" }).elements()).toHaveLength(0);
    expect(events.changed).toBe(2);
  });

  it("does not call a suggestion withdrawn when topic suggestions were switched off before the meeting was read again", async () => {
    const { state } = showQueue(["a1", "b1"]);
    await shownRows(2);
    await page.getByRole("button", { name: "Confirm Beta on Meeting b1" }).click();
    await expect.poll(rowIds).toEqual(["a1"]);
    state.enabled = false;
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.element(page.getByRole("status")).toHaveTextContent("Undone. Open “Meeting b1” to see whether “Beta” is still suggested.");
    expect(rowIds()).toEqual(["a1"]);
  });

  it("offers no Undo where the provider cannot undo", async () => {
    show();
    await page.getByRole("button", { name: "Confirm Audio bugs on Weekly sync" }).click();
    await expect.element(page.getByRole("status")).toHaveTextContent("Confirmed “Audio bugs” on “Weekly sync”.");
    expect(page.getByRole("button", { name: "Undo" }).elements()).toHaveLength(0);
  });

  it("tells a meeting someone else decided apart from one that failed", async () => {
    const { state } = showQueue(["b1", "b2", "b3", "b4"]);
    await shownRows(4);
    state.refuse.set("b1", "already-decided");
    state.refuse.set("b2", "unavailable");
    state.refuse.set("b4", "marks-unresolved");
    const group = page.getByRole("group", { name: "Suggested: Beta" });
    await group.getByRole("checkbox", { name: "Select all shown meetings" }).click();
    await group.getByRole("button", { name: "Confirm selected (4)" }).click();
    await expect.element(page.getByRole("status")).toHaveTextContent(
      "Confirmed “Beta” on “Meeting b3”. “Meeting b1” was already decided by someone else. “Meeting b4” has old tags that need attention first. “Meeting b2” could not be changed. Try again.");
    // What someone else decided is not waiting any more; what failed stays, selected.
    expect(rowIds()).toEqual(["b2", "b4"]);
    await expect.element(group.getByRole("button", { name: "Confirm selected (2)" })).toBeEnabled();
  });

  it("sends a batch again under the same request id after a lost answer", async () => {
    const { state } = showQueue(["a1", "a2"]);
    await shownRows(2);
    state.failNextBatch = true;
    await page.getByRole("button", { name: "Confirm Alpha on Meeting a1" }).click();
    await expect.element(page.getByRole("status")).toHaveTextContent("That did not work. Try again.");
    expect(rowIds()).toEqual(["a1", "a2"]);
    await page.getByRole("button", { name: "Confirm Alpha on Meeting a1" }).click();
    await expect.poll(rowIds).toEqual(["a2"]);
    await page.getByRole("button", { name: "Confirm Alpha on Meeting a2" }).click();
    await expect.poll(rowIds).toEqual([]);
    const ids = state.batches.map((batch) => batch.requestId);
    expect(ids[1]).toBe(ids[0]);
    expect(ids[2]).not.toBe(ids[0]);
  });

  it("passes on a decision answered after the sheet was closed, and leaves the reopened sheet usable", async () => {
    const { state, events } = showQueue(["a1", "b1", "b2"]);
    await shownRows(3);
    let answer!: () => void;
    state.hold = new Promise((resolve) => (answer = resolve));
    await page.getByRole("button", { name: "Confirm Beta on Meeting b1" }).click();
    await expect.poll(() => state.batches.length).toBe(1);
    props.open = false;
    answer();
    state.hold = null;
    // The decision landed: the rail and the meeting list hear of it.
    await expect.poll(() => events.changed).toBe(1);
    props.open = true;
    await expect.poll(rowIds).toEqual(["a1", "b2"]);
    await expect.element(page.getByRole("button", { name: "Confirm Beta on Meeting b2" })).toBeEnabled();
    expect(host.querySelector('[data-testid="review-status"]')?.textContent?.trim() ?? "").toBe("");
  });

  it("passes on an Undo answered after the sheet was closed, and leaves the reopened sheet usable", async () => {
    const { state, events } = showQueue(["a1", "b1", "b2", "b3"]);
    await shownRows(4);
    const group = page.getByRole("group", { name: "Suggested: Beta" });
    await group.getByRole("checkbox", { name: "Select all shown meetings" }).click();
    await group.getByRole("button", { name: "Confirm selected (3)" }).click();
    await expect.poll(rowIds).toEqual(["a1"]);
    expect(events.changed).toBe(1);
    let answer!: () => void;
    state.hold = new Promise((resolve) => (answer = resolve));
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.poll(() => state.undos.length).toBe(3);
    props.open = false;
    answer();
    state.hold = null;
    await expect.poll(() => state.pendingCount()).toBe(4);
    props.open = true;
    await expect.poll(rowIds).toEqual(["a1", "b1", "b2", "b3"]);
    await page.getByRole("button", { name: "Confirm Alpha on Meeting a1" }).click();
    await expect.poll(rowIds).toEqual(["b1", "b2", "b3"]);
    await expect.element(page.getByRole("status")).toHaveTextContent("Confirmed “Alpha” on “Meeting a1”.");
    // The confirmation, the undo answered while closed, and the one after.
    expect(events.changed).toBe(3);
  });

  it("brings the next page when every row shown is decided", async () => {
    showQueue(["a1", "b1", "b2"], { pageSize: 1 });
    await shownRows(1);
    await page.getByRole("button", { name: "Confirm Alpha on Meeting a1" }).click();
    await expect.poll(rowIds).toEqual(["b1"]);
    expect(host.querySelector('[data-testid="review-empty"]')).toBeNull();
  });
});

describe("the Needs review sheet", () => {
  const LONG = "Customer call: Northwind renewal and onboarding of their second team";
  const longMeetings = (): MeetingCatalogEntry[] => [
    { id: "a1", title: LONG, dateLabel: "2026-10-14", roomId: "r-team", roomName: "Team" },
    { id: "a2", title: "Weekly", dateLabel: "2026-10-15", roomId: "r-team", roomName: "Team" },
  ];
  const box = (element: Element) => element.getBoundingClientRect();

  it("cuts a long title short of the row's buttons", async () => {
    showQueue(["a1", "a2"], { meetings: longMeetings() });
    await shownRows(2);
    const title = page.getByRole("button", { name: LONG, exact: true }).element();
    const confirm = page.getByRole("button", { name: `Confirm Alpha on ${LONG}` }).element();
    expect(getComputedStyle(title).textOverflow).toBe("ellipsis");
    expect(title.scrollWidth).toBeGreaterThan(title.clientWidth);
    expect(box(title).right).toBeLessThanOrEqual(box(confirm).left);
    // A short title is as wide as its text, so only the text is the link.
    expect(box(page.getByRole("button", { name: "Weekly", exact: true }).element()).width).toBeLessThan(80);
  });

  it("puts the row's buttons under its text on the phone layout", async () => {
    await page.viewport(380, 760);
    host.style.height = "760px";
    showQueue(["a1", "a2"], { meetings: longMeetings() });
    await shownRows(2);
    const row = rowBox("a1").closest("li")!;
    const title = page.getByRole("button", { name: LONG, exact: true }).element();
    const confirm = page.getByRole("button", { name: `Confirm Alpha on ${LONG}` }).element();
    const reject = page.getByRole("button", { name: `Not this meeting: Alpha on ${LONG}` }).element();
    expect(reject.textContent).toBe("Not this meeting");
    expect(title.scrollWidth).toBeGreaterThan(title.clientWidth);
    expect(box(title).right).toBeLessThanOrEqual(box(row).right);
    expect(box(confirm).top).toBeGreaterThanOrEqual(box(title).bottom);
    expect(box(reject).right).toBeLessThanOrEqual(box(row).right);
    // Large enough for a finger.
    expect(box(confirm).height).toBeGreaterThanOrEqual(32);
    // The topic's own buttons go under its name together rather than run off the sheet.
    const batch = page.getByRole("button", { name: "Not these meetings" }).element();
    expect(box(batch).right).toBeLessThanOrEqual(box(host).right);
    expect(box(batch).top).toBe(box(page.getByRole("button", { name: "Confirm selected" }).element()).top);
    expect(box(batch).top).toBeGreaterThanOrEqual(box(page.getByRole("heading", { level: 3 }).element()).bottom);
    // The keys are of no use here.
    expect(getComputedStyle(page.getByTestId("review-keys").element()).display).toBe("none");
  });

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

  it("shows the meeting's start as the meeting list does, and says the time is a passage", async () => {
    const meetings: MeetingCatalogEntry[] = [
      { id: "a1", title: "Weekly", dateLabel: "2026-11-30 10:00", recordedAtUtc: "2026-11-30T10:00:00Z", roomId: "r-team", roomName: "Team" },
    ];
    const fake = fakeReviewQueue({ meetings, topics: TOPICS, pending: [{ tagId: "tag_alpha", meetingId: "a1", quote: "the free tier stays", quoteStartMs: 10_000 }] });
    props = reactiveProps<Record<string, unknown>>({ open: true, provider: fake.provider, room: "", meetings });
    app = mount(NeedsReview, { target: host, props: props as never });
    await shownRows(1);
    const meta = page.getByText(/· Team ·/).element().textContent!;
    expect(meta).not.toContain("2026-11-30 10:00");
    expect(meta.startsWith(formatMeetingStartShort(meetings[0]))).toBe(true);
    await expect.element(page.getByRole("button", { name: "Open passage at 0:10" })).toHaveTextContent("Passage at 0:10");
  });

  it("shows the start the operator sends for a meeting the catalog does not know, in the reader's zone", async () => {
    // The zone-less label is a day behind the instant in this suite's zone.
    const sent = { date: "2026-11-29 23:30", recordedAtUtc: "2026-11-30T12:00:00Z" };
    queue = { ...queue, groups: [{ ...queue.groups[0], items: [{ ...item("m9", "Off-catalog sync"), ...sent }] }] };
    show();
    await shownRows(1);
    const meta = page.getByText(/· Team ·/).element().textContent!;
    expect(meta.startsWith(formatMeetingStartShort({ dateLabel: sent.date, recordedAtUtc: sent.recordedAtUtc }))).toBe(true);
    expect(meta).not.toContain("2026-11-29");
  });

  it("dates every row by the instant the operator sends, also when the catalog has only a label", async () => {
    const sent = { date: "2026-11-29 23:30", recordedAtUtc: "2026-11-30T12:00:00Z" };
    const meetings: MeetingCatalogEntry[] = [{ id: "m9", title: "Late sync", dateLabel: sent.date, roomId: "r-team", roomName: "Team" }];
    queue = { ...queue, groups: [{ ...queue.groups[0], items: [{ ...item("m9", "Late sync"), ...sent }] }] };
    show();
    props.meetings = meetings;
    await shownRows(1);
    const meta = page.getByText(/· Team ·/).element().textContent!;
    expect(meta.startsWith(formatMeetingStartShort({ dateLabel: sent.date, recordedAtUtc: sent.recordedAtUtc }))).toBe(true);
    expect(meta.startsWith(formatMeetingStartShort(meetings[0]))).toBe(false);
  });

  it("says it is loading until the first page arrives, and drops the answer of a room left meanwhile", async () => {
    const answers: ((queue: TopicQueue) => void)[] = [];
    const provider = { loadReviewQueue: vi.fn(() => new Promise<TopicQueue>((resolve) => answers.push(resolve))), decideSuggestionBatch: vi.fn() };
    props = reactiveProps<Record<string, unknown>>({ open: true, provider, room: "id:one" });
    app = mount(NeedsReview, { target: host, props: props as never });
    await expect.element(page.getByTestId("review-loading")).toHaveTextContent("Loading suggestions…");
    props.room = "id:two";
    await expect.poll(() => answers.length).toBe(2);
    answers[1]({ ...queue, groups: [queue.groups[1]] });
    await expect.element(page.getByRole("group", { name: "Suggested: Release planning" })).toBeVisible();
    // The first room's page arrives last and is not shown.
    answers[0]({ ...queue, groups: [queue.groups[0]] });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(page.getByRole("group", { name: "Suggested: Audio bugs" }).elements()).toHaveLength(0);
    expect(host.querySelector('[data-testid="review-loading"]')).toBeNull();
  });

  it("says when other rooms still have suggestions, and shows them", async () => {
    const meetings: MeetingCatalogEntry[] = [
      { id: "a1", title: "Design crit", dateLabel: "2026-10-14", roomId: "r-design", roomName: "Design" },
      { id: "a2", title: "Weekly", dateLabel: "2026-10-15", roomId: "r-team", roomName: "Team" },
      { id: "b1", title: "Planning", dateLabel: "2026-10-16", roomId: "r-team", roomName: "Team" },
    ];
    const fake = fakeReviewQueue({ meetings, topics: TOPICS, pending: [{ tagId: "tag_alpha", meetingId: "a2" }, { tagId: "tag_beta", meetingId: "b1" }] });
    props = reactiveProps<Record<string, unknown>>({ open: true, provider: fake.provider, room: "id:r-design", roomLabel: "Design", otherRooms: 2, meetings });
    app = mount(NeedsReview, { target: host, props: props as never });
    await expect.element(page.getByTestId("review-empty")).toHaveTextContent("Nothing to review in Design. 2 suggestions wait in other rooms.");
    await expect.element(page.getByRole("heading", { name: /Needs review/ })).toHaveTextContent(/Design/);
    await page.getByRole("button", { name: "Show all rooms" }).click();
    await shownRows(2);
    expect(fake.state.queries.at(-1)?.room).toBeUndefined();
    await expect.element(page.getByRole("heading", { name: /Needs review/ })).not.toHaveTextContent(/Design/);
    // Opening again starts on the selected room.
    props.open = false;
    await expect.poll(() => host.querySelector('[role="dialog"]')).toBeNull();
    props.open = true;
    await expect.element(page.getByTestId("review-empty")).toBeVisible();
    expect(fake.state.queries.at(-1)?.room).toBe("id:r-design");
  });

  it("closes on Escape when the host page cancels every Escape, and claims it", async () => {
    const cancel = (event: KeyboardEvent) => event.preventDefault();
    document.addEventListener("keydown", cancel, true);
    let seen: KeyboardEvent | undefined;
    const after = (event: KeyboardEvent) => (seen = event);
    document.addEventListener("keydown", after);
    try {
      const { events } = showQueue(["a1"]);
      await shownRows(1);
      rowBox("a1").focus();
      await userEvent.keyboard("{Escape}");
      expect(events.closed).toBe(1);
      expect(seen && escapeClaimed(seen)).toBe(true);
    } finally {
      document.removeEventListener("keydown", cancel, true);
      document.removeEventListener("keydown", after);
    }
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
