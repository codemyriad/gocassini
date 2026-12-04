import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import SuggestedTopics from "./SuggestedTopics.svelte";
import { AnnotationError } from "../../viewer/annotations";
import { StaticCatalogProvider } from "../../viewer/dataProvider";
import { get } from "svelte/store";
import { LL } from "../../i18n";
import { type MeetingSuggestions, type TopicDecision, type TopicSuggestion } from "../../viewer/topics";
import { reactiveProps } from "./reactiveProps.svelte";
import "../../app.css";

const COVERAGE_LIMITS = get(LL).viewer.topics.coverage.limits();
const TOPICS_PREVIEW_NOTE = get(LL).viewer.topics.shared.preview_note();
const UNVALIDATED_NOTE = get(LL).viewer.topics.meeting.unvalidated_note();

const entry = { id: "m1", title: "Weekly sync", dateLabel: "", audioPath: "m1.opus" };
let view: MeetingSuggestions;
let decisions: { tagId: string; decision: TopicDecision; requestId: string }[];
let failWith: AnnotationError | null;
// A decision waits for this before it answers.
let gate: Promise<void> | null;
// What the owner does when a decision hands it the meeting's new marks.
let onAnnotations: (() => void) | null;
let app: ReturnType<typeof mount> | undefined;
let props: Record<string, unknown>;
let host: HTMLDivElement;

function suggestionsView(over: Partial<MeetingSuggestions> = {}): MeetingSuggestions {
  return {
    enabled: true, state: "done", language: "en", validatedLanguage: false, confirmable: true,
    suggestions: [{
      tagId: "tag_release", label: "Release planning", definition: "Shipping a new version: checklists, signing, rollouts.",
      color: "teal", icon: null, rule: "supporting-words", supportWords: 89,
      evidence: [{ startMs: 32000, endMs: 48000, wordCount: 42, counted: true }, { startMs: 49000, endMs: 67000, wordCount: 47, counted: true }],
    }],
    decided: [], ...over,
  };
}

beforeEach(() => {
  view = suggestionsView();
  decisions = [];
  failWith = null;
  gate = null;
  onAnnotations = null;
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  host.remove();
});

function show(over: Record<string, unknown> = {}) {
  // Every suggestion the meeting has had: what a reopened one comes back from.
  const known = [...(view.suggestions ?? []), ...suggestionsView().suggestions!].filter((s, i, all) => all.findIndex((o) => o.tagId === s.tagId) === i);
  const provider = {
    loadMeetingSuggestions: vi.fn(async () => view),
    decideSuggestion: vi.fn(async (_e: unknown, tagId: string, decision: TopicDecision, requestId: string) => {
      decisions.push({ tagId, decision, requestId });
      if (gate) await gate;
      if (failWith) throw failWith;
      const label = known.find((s) => s.tagId === tagId)?.label ?? tagId;
      const others = (view.decided ?? []).filter((d) => d.tagId !== tagId);
      const pending = (view.suggestions ?? []).filter((s) => s.tagId !== tagId);
      if (decision === "confirm" || decision === "confirm-passages") {
        view = { ...view, suggestions: pending, decided: [{ tagId, label, verdict: "confirmed", source: "review", at: "" }, ...others] };
        return { annotations: { meetingId: "m1", revision: 2 } as never };
      }
      if (decision === "reject") view = { ...view, suggestions: pending, decided: [{ tagId, label, verdict: "rejected", source: "review", at: "" }, ...others] };
      else view = { ...view, suggestions: known.filter((s) => !others.some((d) => d.tagId === s.tagId)), decided: others };
      return {};
    }),
  };
  const seek = vi.fn();
  const events = { evidence: [] as unknown[], annotations: [] as unknown[] };
  props = reactiveProps<Record<string, unknown>>({ entry, provider, seek, marksRevision: null, quote: (start: number) => (start === 32000 ? "The changelog is not finished, the Android build needs signing." : ""), ...over });
  app = mount(SuggestedTopics, {
    target: host,
    props: props as never,
    events: { evidence: (e: CustomEvent) => events.evidence.push(e.detail), annotations: (e: CustomEvent) => { events.annotations.push(e.detail); onAnnotations?.(); } },
  });
  return { provider, seek, events };
}

describe("suggested topics on the meeting page", () => {
  it("shows the suggestion, its evidence and the notes, and seeks", async () => {
    const { seek, events } = show();
    await expect.element(page.getByRole("group", { name: "Suggested topics" }).getByText("Preview", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    const dialog = page.getByRole("dialog", { name: "Suggested topic: Release planning" });
    await expect.element(dialog.getByText(TOPICS_PREVIEW_NOTE)).toBeVisible();
    await expect.element(dialog.getByText("Shipping a new version", { exact: false })).toBeVisible();
    await expect.element(dialog.getByText("Discussed for about 1 minute across 2 passages", { exact: false })).not.toBeInTheDocument();
    await expect.element(dialog.getByText(/Discussed for about/)).toBeVisible();
    await expect.element(dialog.getByText("The changelog is not finished", { exact: false })).toBeVisible();
    await expect.element(dialog.getByText("Not saved to the recording until someone confirms it.", { exact: false })).toBeVisible();
    await expect.element(dialog.getByText("Suggestions have not been validated for this meeting's language.")).toBeVisible();
    expect(events.evidence.at(-1)).toEqual([{ startMs: 32000, endMs: 48000 }, { startMs: 49000, endMs: 67000 }]);
    expect(dialog.getByText(COVERAGE_LIMITS).query()).toBeNull();
    // Both passages counted: none is marked as a brief mention.
    expect(dialog.getByText("Brief mention").query()).toBeNull();
    await dialog.getByRole("button", { name: "Show transcript at 0:32" }).click();
    expect(seek).toHaveBeenCalledWith(32000);
  });

  it("marks the passages the why line calls brief mentions", async () => {
    view.suggestions![0].evidence = [
      { startMs: 32000, endMs: 148000, wordCount: 300, counted: true },
      { startMs: 200000, endMs: 204000, wordCount: 9, counted: false },
    ];
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    const dialog = page.getByRole("dialog", { name: "Suggested topic: Release planning" });
    await expect.element(dialog.getByText("Discussed for about 2 minutes, and mentioned briefly in 1 more passage")).toBeVisible();
    const marks = dialog.getByText("Brief mention").all();
    expect(marks).toHaveLength(1);
    expect(marks[0].element().closest("li")?.textContent).toContain("3:20");
  });

  it("keeps actions inside a short meeting pane and tags eight chosen passages after a transcript jump", async () => {
    host.className = "meeting-viewer";
    host.style.cssText = "position:fixed;top:80px;height:220px;width:420px;overflow:hidden";
    const evidence = Array.from({ length: 10 }, (_, i) => ({ startMs: 1000 * i, endMs: 1000 * i + 700, wordCount: 20, counted: true }));
    view.suggestions![0].evidence = evidence;
    const { provider } = show();
    const chip = page.getByRole("button", { name: "Suggested topic Release planning" });
    await chip.click();
    const choose = page.getByRole("checkbox", { name: "Choose passages to tag" });
    await choose.click();
    const include = (n: number) => page.getByRole("checkbox", { name: new RegExp(`^Include passage ${n} at`) });
    await include(2).click();
    await include(9).click();
    await page.getByRole("button", { name: "Show transcript at 0:08" }).click();
    await chip.click();
    await expect.element(include(2)).not.toBeChecked();
    const save = page.getByRole("button", { name: "Tag 8 passages" });
    const footer = save.element().getBoundingClientRect();
    const bounds = host.getBoundingClientRect();
    expect(footer.bottom).toBeLessThanOrEqual(bounds.bottom);
    expect(footer.top).toBeGreaterThanOrEqual(bounds.top);
    await save.click();
    expect(provider.decideSuggestion).toHaveBeenCalledWith(entry, "tag_release", "confirm-passages", expect.any(String),
      evidence.filter((_, i) => i !== 1 && i !== 8).map(({ startMs, endMs }) => ({ startMs, endMs })));
  });

  it("stays marked Preview when nothing is pending", async () => {
    view = suggestionsView({ suggestions: [], decided: [{ tagId: "tag_release", label: "Release planning", verdict: "rejected", source: "review", at: "" }] });
    show();
    const group = page.getByRole("group", { name: "Suggested topics" });
    await expect.element(group.getByText("Decided for this meeting (1)")).toBeVisible();
    await expect.element(group.getByText("Preview", { exact: true })).toBeVisible();
  });

  it("shows no lone Preview badge on a checked meeting with nothing to show", async () => {
    view = suggestionsView({ suggestions: [] });
    show();
    await expect.element(page.getByRole("group", { name: "Suggested topics" })).toBeInTheDocument();
    await expect.element(page.getByText("Preview", { exact: true })).not.toBeInTheDocument();
  });

  it("confirms, hands the annotations on, and undoes from the toast", async () => {
    const { events } = show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    expect(events.annotations).toHaveLength(1);
    expect(page.getByRole("button", { name: "Suggested topic Release planning" }).query()).toBeNull();
    await page.getByRole("button", { name: "Undo" }).click();
    await expect.element(page.getByRole("button", { name: "Suggested topic Release planning" })).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["confirm", "undo"]);
  });

  it("rejects, lists the decision, and reopens it", async () => {
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await page.getByRole("button", { name: "Not this meeting" }).click();
    await expect.element(page.getByText("won't be suggested for this meeting", { exact: false })).toBeVisible();
    await page.getByText("Decided for this meeting (1)").click();
    await page.getByRole("button", { name: "Reopen" }).click();
    await expect.element(page.getByRole("button", { name: "Suggested topic Release planning" })).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["reject", "reopen"]);
  });

  it("explains unresolved marks and keeps Confirm off", async () => {
    view = suggestionsView({ confirmable: false, blockedReason: "marks-unresolved" });
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await expect.element(page.getByText("This meeting's audio changed", { exact: false })).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Confirm" })).toBeDisabled();
    await expect.element(page.getByRole("button", { name: "Not this meeting" })).toBeEnabled();
  });

  it("keeps one request id across a retry", async () => {
    failWith = new AnnotationError(503, "");
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("That did not work. Try again.")).toBeVisible();
    failWith = null;
    await page.getByRole("button", { name: "Confirm" }).click();
    await vi.waitFor(() => expect(decisions).toHaveLength(2));
    expect(decisions[0].requestId).toBe(decisions[1].requestId);
  });

  it("says why a meeting has nothing to review", async () => {
    view = suggestionsView({ state: "unavailable", reason: "no-transcript", suggestions: [] });
    show();
    await expect.element(page.getByText("could not be checked (no transcript)", { exact: false })).toBeVisible();
  });

  it("is absent from the public viewer", () => {
    const provider = new StaticCatalogProvider() as unknown as Record<string, unknown>;
    expect(provider.loadMeetingSuggestions).toBeUndefined();
    expect(provider.decideSuggestion).toBeUndefined();
    expect(provider.loadTopicLibrary).toBeUndefined();
  });

  it("forgets the last meeting's toast when another opens", async () => {
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByRole("button", { name: "Undo" })).toBeVisible();
    view = suggestionsView();
    props.entry = { ...entry, id: "m2" };
    await vi.waitFor(() => expect(page.getByRole("button", { name: "Undo" }).query()).toBeNull());
  });

  it("sends an Undo clicked while the page reloads", async () => {
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await page.getByRole("button", { name: "Confirm" }).click();
    await page.getByRole("button", { name: "Undo" }).click();
    await vi.waitFor(() => expect(decisions.map((d) => d.decision)).toEqual(["confirm", "undo"]));
  });

  it("reads the suggestions once when the meeting's marks arrive while they load", async () => {
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    const { provider } = show();
    provider.loadMeetingSuggestions.mockImplementationOnce(async () => { await held; return view; });
    // The mount's read is already on its way; hold the next one instead.
    props.entry = { ...entry, id: "m3" };
    await vi.waitFor(() => expect(provider.loadMeetingSuggestions).toHaveBeenCalledTimes(2));
    props.marksRevision = 3;
    release();
    await expect.element(chip()).toBeVisible();
    await pause(50);
    expect(provider.loadMeetingSuggestions).toHaveBeenCalledTimes(2);
  });

  it("reads the suggestions again when the marks change while a read is on its way", async () => {
    view = suggestionsView({ confirmable: false, blockedReason: "marks-unresolved" });
    const { provider } = show({ marksRevision: 1 });
    await expect.element(chip()).toBeVisible();
    // A read asked before the old marks were sorted out answers what it saw then.
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    const before = view;
    provider.loadMeetingSuggestions.mockImplementationOnce(async () => { await held; return before; });
    props.marksRevision = 2;
    await vi.waitFor(() => expect(provider.loadMeetingSuggestions).toHaveBeenCalledTimes(2));
    view = suggestionsView();
    props.marksRevision = 3;
    release();
    await vi.waitFor(() => expect(provider.loadMeetingSuggestions).toHaveBeenCalledTimes(3));
    await chip().click();
    await expect.element(page.getByRole("button", { name: "Confirm" })).toBeEnabled();
    await pause(50);
    expect(provider.loadMeetingSuggestions).toHaveBeenCalledTimes(3);
  });

  it("reads the suggestions once after a confirm that changes the meeting's marks", async () => {
    const { provider } = show();
    props.marksRevision = 1;
    await expect.element(chip()).toBeVisible();
    const before = provider.loadMeetingSuggestions.mock.calls.length;
    // The owner moves the revision on as the confirm hands it the new marks.
    onAnnotations = () => (props.marksRevision = 2);
    await chip().click();
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    await pause(50);
    expect(provider.loadMeetingSuggestions.mock.calls.length - before).toBe(1);
  });

  it.each([
    { code: "topic-retired", says: "“Release planning” has been retired, so it is no longer suggested." },
    { code: "disabled", says: "Topic suggestions were switched off on this server, so nothing was saved." },
  ])("says what happened when a confirm is refused with $code, and reads the suggestions again", async ({ code, says }) => {
    const { provider } = show();
    await chip().click();
    failWith = new AnnotationError(409, code);
    view = code === "disabled" ? { enabled: false } : suggestionsView({ suggestions: [] });
    const before = provider.loadMeetingSuggestions.mock.calls.length;
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByRole("alert")).toHaveTextContent(says);
    expect(provider.loadMeetingSuggestions.mock.calls.length).toBe(before + 1);
    expect(chip().query()).toBeNull();
  });

  it("lets Confirm through once the old marks are sorted out", async () => {
    view = suggestionsView({ confirmable: false, blockedReason: "marks-unresolved" });
    show();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await expect.element(page.getByRole("button", { name: "Confirm" })).toBeDisabled();
    view = suggestionsView();
    props.marksRevision = 7;
    await expect.element(page.getByRole("button", { name: "Suggested topic Release planning" })).toBeVisible();
    await page.getByRole("button", { name: "Suggested topic Release planning" }).click();
    await expect.element(page.getByRole("button", { name: "Confirm" })).toBeEnabled();
  });
});

const chip = (label = "Release planning") => page.getByRole("button", { name: `Suggested topic ${label}`, exact: true });
const popover = (label = "Release planning") => page.getByRole("dialog", { name: `Suggested topic: ${label}` });
const budget = (): TopicSuggestion => ({ ...suggestionsView().suggestions![0], tagId: "tag_budget", label: "Budget" });
const ranges = [{ startMs: 32000, endMs: 48000 }, { startMs: 49000, endMs: 67000 }];
const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// Escapes that reach the window: there the shell closes the meeting on one.
function escapesReachingWindow() {
  const seen = vi.fn();
  const listen = (event: KeyboardEvent) => event.key === "Escape" && seen();
  window.addEventListener("keydown", listen);
  return { seen, stop: () => window.removeEventListener("keydown", listen) };
}

describe("the suggestion popover and the keyboard", () => {
  let escapes: ReturnType<typeof escapesReachingWindow>;
  beforeEach(() => {
    escapes = escapesReachingWindow();
  });
  afterEach(() => escapes.stop());

  it("takes the focus when it opens; Escape closes it alone and hands the focus back to its chip", async () => {
    show();
    await chip().click();
    await expect.element(popover()).toBeVisible();
    expect(popover().element().contains(document.activeElement)).toBe(true);
    await userEvent.keyboard("{Escape}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(document.activeElement).toBe(chip().element());
    expect(escapes.seen).not.toHaveBeenCalled();
  });

  it("closes alone on an Escape pressed on its chip", async () => {
    show();
    await chip().click();
    await expect.element(popover()).toBeVisible();
    (chip().element() as HTMLElement).focus();
    await userEvent.keyboard("{Escape}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(escapes.seen).not.toHaveBeenCalled();
  });

  it("comes right after its chip in Tab order; Tab past its last control closes it and the next chip follows", async () => {
    view.suggestions = [view.suggestions![0], budget()];
    show();
    await expect.element(chip()).toBeVisible();
    (chip().element() as HTMLElement).focus();
    await userEvent.keyboard("{Enter}");
    await expect.element(popover()).toBeVisible();
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    expect(document.activeElement).toBe(chip().element());
    await expect.element(popover()).toBeVisible();
    await userEvent.keyboard("{Tab}");
    expect(document.activeElement).toBe(page.getByRole("checkbox", { name: "Choose passages to tag" }).element());
    // Two timestamps, Not this meeting, Confirm.
    for (let i = 0; i < 4; i++) await userEvent.keyboard("{Tab}");
    expect(document.activeElement).toBe(popover().getByRole("button", { name: "Confirm" }).element());
    // Out of the popover: it closes, and its focus goes back to its chip.
    await userEvent.keyboard("{Tab}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(document.activeElement).toBe(chip().element());
    await userEvent.keyboard("{Tab}");
    expect(document.activeElement).toBe(chip("Budget").element());
  });

  it("closes when focus leaves its chip for another control", async () => {
    view.suggestions = [view.suggestions![0], budget()];
    show();
    await chip("Budget").click();
    await expect.element(popover("Budget")).toBeVisible();
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    expect(document.activeElement).toBe(chip("Budget").element());
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    expect(document.activeElement).toBe(chip().element());
    await expect.element(popover("Budget")).not.toBeInTheDocument();
  });

  it("reports a failed decision beside its buttons and keeps the focus, so Escape still closes it alone", async () => {
    failWith = new AnnotationError(503, "");
    show();
    await chip().click();
    const confirm = popover().getByRole("button", { name: "Confirm" });
    await confirm.click();
    await expect.element(popover().getByRole("alert")).toHaveTextContent("That did not work. Try again.");
    expect(page.getByRole("alert").elements()).toHaveLength(1);
    await expect.poll(() => document.activeElement).toBe(confirm.element());
    await userEvent.keyboard("{Escape}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(escapes.seen).not.toHaveBeenCalled();
    expect(page.getByRole("alert").query()).toBeNull();
  });

  it("keeps the focus when Cancel goes away with the choice of passages", async () => {
    show();
    await chip().click();
    await page.getByRole("checkbox", { name: "Choose passages to tag" }).click();
    await popover().getByRole("button", { name: "Cancel" }).click();
    await expect.poll(() => popover().element().contains(document.activeElement)).toBe(true);
    await userEvent.keyboard("{Escape}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(escapes.seen).not.toHaveBeenCalled();
  });
});

// The contrast of an element's text on what is painted behind it, as a canvas
// composes the two: the theme colours are oklch and some are translucent.
function contrast(element: Element): number {
  const context = Object.assign(document.createElement("canvas"), { width: 1, height: 1 }).getContext("2d", { willReadFrequently: true })!;
  const paint = (color: string) => {
    context.fillStyle = color;
    context.fillRect(0, 0, 1, 1);
    const [r, g, b] = context.getImageData(0, 0, 1, 1).data;
    const linear = (v: number) => (v / 255 <= 0.03928 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4);
    return 0.2126 * linear(r) + 0.7152 * linear(g) + 0.0722 * linear(b);
  };
  paint("#fff");
  const behind: Element[] = [];
  for (let node: Element | null = element; node; node = node.parentElement) behind.unshift(node);
  let surface = 1;
  for (const node of behind) surface = paint(getComputedStyle(node).backgroundColor);
  const ink = paint(getComputedStyle(element).color);
  return (Math.max(ink, surface) + 0.05) / (Math.min(ink, surface) + 0.05);
}

describe.each(["saturn-light", "saturn-dark"])("the suggestion text in %s", (theme) => {
  beforeEach(() => {
    host.className = "cassini-root";
    host.dataset.theme = theme;
  });

  it("can be read: the caveats, the error and the notes are at least 4.5:1", async () => {
    view = suggestionsView({ confirmable: false, blockedReason: "marks-unresolved", decided: [{ tagId: "tag_old", label: "Hiring", verdict: "rejected", source: "review", at: "" }] });
    failWith = new AnnotationError(503, "");
    show();
    await chip().click();
    await popover().getByRole("button", { name: "Not this meeting" }).click();
    await expect.element(popover().getByRole("alert")).toBeVisible();
    expect(contrast(popover().getByText(UNVALIDATED_NOTE).element())).toBeGreaterThanOrEqual(4.5);
    const inPopover = [...popover().element().querySelectorAll("p, q, label, button.link")];
    expect(inPopover.length).toBeGreaterThan(8);
    for (const text of inPopover) expect(contrast(text), text.textContent ?? "").toBeGreaterThanOrEqual(4.5);
    await userEvent.keyboard("{Escape}");
    await page.getByText("Decided for this meeting (1)").click();
    const inRow = [...host.querySelectorAll("[role=group] span:not(.tag-chip, .tag-chip *, .preview-badge), [role=group] summary, [role=group] button.link")];
    expect(inRow.length).toBeGreaterThan(3);
    for (const text of inRow) expect(contrast(text), text.textContent ?? "").toBeGreaterThanOrEqual(4.5);
  });
});

describe("a decision on a suggested topic", () => {
  it("keeps the surface and Undo when the read after it fails, and offers to retry", async () => {
    const { provider } = show();
    await chip().click();
    provider.loadMeetingSuggestions.mockRejectedValueOnce(new Error("offline"));
    await popover().getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("Suggestions could not be refreshed.")).toBeVisible();
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    await expect.element(page.getByText("Decided for this meeting (1)")).toBeVisible();
    expect(chip().query()).toBeNull();
    await page.getByRole("button", { name: "Retry" }).click();
    await expect.element(page.getByText("Suggestions could not be refreshed.")).not.toBeInTheDocument();
    await page.getByRole("button", { name: "Undo", exact: true }).click();
    await expect.element(chip()).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["confirm", "undo"]);
  });

  it("shows nothing when the first read fails", async () => {
    const provider = { loadMeetingSuggestions: vi.fn(async () => { throw new Error("offline"); }), decideSuggestion: vi.fn() };
    app = mount(SuggestedTopics, { target: host, props: { entry, provider } as never });
    await vi.waitFor(() => expect(provider.loadMeetingSuggestions).toHaveBeenCalled());
    await pause(50);
    expect(host.textContent?.trim()).toBe("");
  });
});

describe("the passages a suggestion rests on", () => {
  it("stay marked in the transcript after a jump to one, and after a click outside", async () => {
    const { events } = show();
    await chip().click();
    await popover().getByRole("button", { name: "Show transcript at 0:32" }).click();
    await expect.element(popover()).not.toBeInTheDocument();
    expect(events.evidence.at(-1)).toEqual(ranges);
    await chip().click();
    await expect.element(popover()).toBeVisible();
    document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    await expect.element(popover()).not.toBeInTheDocument();
    expect(events.evidence.at(-1)).toEqual(ranges);
  });

  it("are cleared when the popover is closed with Escape or from its chip, and when the topic is decided", async () => {
    const { events } = show();
    await chip().click();
    await expect.element(popover()).toBeVisible();
    await userEvent.keyboard("{Escape}");
    await expect.element(popover()).not.toBeInTheDocument();
    expect(events.evidence.at(-1)).toEqual([]);
    await chip().click();
    expect(events.evidence.at(-1)).toEqual(ranges);
    await chip().click();
    expect(events.evidence.at(-1)).toEqual([]);
    await chip().click();
    await popover().getByRole("button", { name: "Show transcript at 0:32" }).click();
    expect(events.evidence.at(-1)).toEqual(ranges);
    await chip().click();
    await popover().getByRole("button", { name: "Not this meeting" }).click();
    await expect.element(page.getByText("won't be suggested", { exact: false })).toBeVisible();
    expect(events.evidence.at(-1)).toEqual([]);
  });
});

describe("the message that offers Undo", () => {
  it("takes the focus after a decision and waits while focus is in it", async () => {
    show({ toastMs: 150 });
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    const undo = page.getByRole("button", { name: "Undo", exact: true });
    await expect.element(undo).toBeVisible();
    await expect.poll(() => (document.activeElement as HTMLElement | null)?.textContent).toContain("Confirmed “Release planning”.");
    await userEvent.keyboard("{Tab}");
    expect(document.activeElement).toBe(undo.element());
    await pause(500);
    await expect.element(undo).toBeVisible();
    (document.activeElement as HTMLElement).blur();
    await expect.element(undo).not.toBeInTheDocument();
  });

  it("waits while the pointer is over it", async () => {
    show({ toastMs: 150 });
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    const undo = page.getByRole("button", { name: "Undo", exact: true });
    await userEvent.hover(undo);
    (document.activeElement as HTMLElement).blur();
    await pause(500);
    await expect.element(undo).toBeVisible();
    await userEvent.unhover(undo);
    await expect.element(undo).not.toBeInTheDocument();
  });

  it("goes after a while when nobody is at it", async () => {
    show({ toastMs: 150 });
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByRole("button", { name: "Undo", exact: true })).toBeVisible();
    (document.activeElement as HTMLElement).blur();
    await expect.element(page.getByRole("button", { name: "Undo", exact: true })).not.toBeInTheDocument();
  });

  it("puts the focus on the topic that an Undo brings back", async () => {
    show();
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    await page.getByRole("button", { name: "Undo", exact: true }).click();
    await expect.element(chip()).toBeVisible();
    await expect.poll(() => document.activeElement).toBe(chip().element());
  });

  it("leaves an older message where it is when a later decision fails: the error and the focus stay in the popover", async () => {
    view.suggestions = [view.suggestions![0], budget()];
    show();
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    failWith = new AnnotationError(503, "");
    await chip("Budget").click();
    const confirm = popover("Budget").getByRole("button", { name: "Confirm" });
    await confirm.click();
    await expect.element(popover("Budget").getByRole("alert")).toHaveTextContent("That did not work. Try again.");
    await expect.poll(() => document.activeElement).toBe(confirm.element());
    await pause(50);
    await expect.element(popover("Budget")).toBeVisible();
    expect(popover("Budget").element().contains(document.activeElement)).toBe(true);
  });

  it("keeps the focus off another topic's message after a Reopen, and keeps that message", async () => {
    view.suggestions = [view.suggestions![0], budget()];
    show();
    await chip("Budget").click();
    await popover("Budget").getByRole("button", { name: "Not this meeting" }).click();
    await expect.element(chip("Budget")).not.toBeInTheDocument();
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    await page.getByText("Decided for this meeting (2)").click();
    await page.getByRole("button", { name: "Reopen “Budget”" }).click();
    await expect.element(chip("Budget")).toBeVisible();
    await expect.poll(() => document.activeElement).toBe(chip("Budget").element());
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["reject", "confirm", "reopen"]);
  });

  it("does not send an Undo pressed while another decision is being sent", async () => {
    view.suggestions = [view.suggestions![0], budget()];
    show();
    await chip().click();
    await popover().getByRole("button", { name: "Confirm" }).click();
    const undo = page.getByRole("button", { name: "Undo", exact: true });
    await expect.element(undo).toBeVisible();
    let release = () => {};
    gate = new Promise((resolve) => (release = resolve));
    await chip("Budget").click();
    await popover("Budget").getByRole("button", { name: "Not this meeting" }).click();
    // Marked aria-disabled meanwhile, so the press is made on the element.
    (undo.element() as HTMLElement).click();
    await pause(50);
    await expect.element(page.getByText("Confirmed “Release planning”.")).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["confirm", "reject"]);
    gate = null;
    release();
    await expect.element(page.getByText("“Budget” won't be suggested for this meeting.")).toBeVisible();
  });
});

describe("decided for this meeting", () => {
  const confirmed = (source: "review" | "direct") =>
    suggestionsView({ suggestions: [], decided: [{ tagId: "tag_release", label: "Release planning", verdict: "confirmed", source, at: "" }] });
  const onMeeting = [{ id: "tag_release", label: "Release planning" }];

  it("offers Undo, not Reopen, for a topic confirmed in review, and it takes the tag back", async () => {
    view = confirmed("review");
    show({ carried: onMeeting });
    await page.getByText("Decided for this meeting (1)").click();
    expect(page.getByRole("button", { name: /Reopen/ }).query()).toBeNull();
    await page.getByRole("button", { name: "Undo confirming “Release planning”" }).click();
    await expect.element(chip()).toBeVisible();
    expect(decisions.map((d) => d.decision)).toEqual(["undo"]);
  });

  it("offers nothing that would be refused for a tag put on by hand, and Reopen once the tag is off", async () => {
    view = confirmed("direct");
    show({ carried: onMeeting });
    await page.getByText("Decided for this meeting (1)").click();
    await expect.element(page.getByText("Remove the tag to reopen")).toBeVisible();
    expect(host.querySelectorAll("details button")).toHaveLength(0);
    props.carried = [];
    await page.getByRole("button", { name: "Reopen “Release planning”" }).click();
    expect(decisions.map((d) => d.decision)).toEqual(["reopen"]);
  });

  it("matches the meeting's tag by name as well as by id", async () => {
    view = confirmed("direct");
    show({ carried: [{ id: "tag_local", label: " release planning" }] });
    await page.getByText("Decided for this meeting (1)").click();
    await expect.element(page.getByText("Remove the tag to reopen")).toBeVisible();
  });

  it("opens on a row of its own under the chips", async () => {
    view = suggestionsView({ decided: [{ tagId: "tag_old", label: "Hiring", verdict: "rejected", source: "review", at: "" }] });
    host.style.width = "900px";
    show();
    await page.getByText("Decided for this meeting (1)").click();
    const list = host.querySelector("details")!.getBoundingClientRect();
    expect(list.top).toBeGreaterThanOrEqual(chip().element().getBoundingClientRect().bottom);
  });
});

describe("a meeting with a lot to show", () => {
  it("keeps suggestions past the tenth behind Show more", async () => {
    view.suggestions = Array.from({ length: 13 }, (_, i) => ({ ...budget(), tagId: `tag_${i}`, label: `Topic ${i + 1}` }));
    show();
    await expect.element(chip("Topic 1")).toBeVisible();
    expect(host.querySelectorAll("[data-topic]")).toHaveLength(10);
    await page.getByRole("button", { name: "Show 3 more suggestions" }).click();
    expect(host.querySelectorAll("[data-topic]")).toHaveLength(13);
    await page.getByRole("button", { name: "Show fewer" }).click();
    expect(host.querySelectorAll("[data-topic]")).toHaveLength(10);
  });

  it("says Show 1 more suggestion for one past the tenth", async () => {
    view.suggestions = Array.from({ length: 11 }, (_, i) => ({ ...budget(), tagId: `tag_${i}`, label: `Topic ${i + 1}` }));
    show();
    await expect.element(page.getByRole("button", { name: "Show 1 more suggestion", exact: true })).toBeVisible();
  });

  it("clears the passages of a suggestion that Show fewer hides", async () => {
    view.suggestions = Array.from({ length: 13 }, (_, i) => ({ ...budget(), tagId: `tag_${i}`, label: `Topic ${i + 1}` }));
    const { events } = show();
    await page.getByRole("button", { name: "Show 3 more suggestions" }).click();
    await chip("Topic 12").click();
    await expect.element(popover("Topic 12")).toBeVisible();
    expect(events.evidence.at(-1)).toEqual(ranges);
    await page.getByRole("button", { name: "Show fewer" }).click();
    expect(chip("Topic 12").query()).toBeNull();
    expect(events.evidence.at(-1)).toEqual([]);
  });

  it("keeps the passages of a suggestion that stays in view after Show fewer", async () => {
    view.suggestions = Array.from({ length: 13 }, (_, i) => ({ ...budget(), tagId: `tag_${i}`, label: `Topic ${i + 1}` }));
    const { events } = show();
    await page.getByRole("button", { name: "Show 3 more suggestions" }).click();
    await chip("Topic 2").click();
    await expect.element(popover("Topic 2")).toBeVisible();
    await page.getByRole("button", { name: "Show fewer" }).click();
    expect(events.evidence.at(-1)).toEqual(ranges);
  });

  it("cuts a long definition to a few lines until asked for all of it", async () => {
    view.suggestions![0].definition = "Shipping a new version, with its checklists and rollouts. ".repeat(17);
    show();
    await chip().click();
    const definition = popover().getByText(/^Shipping a new version/).element();
    const cut = definition.getBoundingClientRect().height;
    expect(cut).toBeLessThan(80);
    await popover().getByRole("button", { name: "Show the whole definition" }).click();
    expect(definition.getBoundingClientRect().height).toBeGreaterThan(cut * 2);
    await expect.element(popover().getByRole("button", { name: "Show less" })).toBeVisible();
  });

  it("offers no Show more for a definition that fits", async () => {
    show();
    await chip().click();
    await expect.element(popover()).toBeVisible();
    expect(popover().getByRole("button", { name: "Show the whole definition" }).query()).toBeNull();
  });
});
