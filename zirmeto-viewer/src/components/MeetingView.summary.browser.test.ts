import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { page } from "vitest/browser";

import MeetingView from "./MeetingView.svelte";
import "../app.css";
import { meeting, original, speakersFixture } from "./speakers/speakers.fixture";
import type { LoadedArtifact } from "../viewer/loadArtifact";
import { reactiveProps } from "../testing/reactiveProps.svelte";

// A meeting's summary, as its readers ask for it (D-814): nothing is sent
// before the cost is shown, replacing one is offered only to whoever may, and
// a speaker edit keeps the summary unless someone allowed to asks otherwise.

const SHOTS = "../../node_modules/.cache/vitest-screenshots/summary";

let fixture: ReturnType<typeof speakersFixture>;
let view: ReturnType<typeof mount> | undefined;
let root: HTMLDivElement;

beforeEach(() => {
  root = document.createElement("div");
  root.className = "cassini-root";
  root.dataset.theme = "saturn-light";
  root.style.height = "100vh";
  document.body.append(root);
});

afterEach(async () => {
  if (view) await unmount(view);
  view = undefined;
  fixture?.dispose();
  root.remove();
});

function mountView() {
  view = mount(MeetingView, {
    target: root,
    props: {
      dataProvider: fixture.provider, meeting, surface: "app", bundled: false, isDesktop: true,
      speakerEditsPollMs: 20, speakerEditsClock: fixture.time.clock, summaryRequestPollMs: 20,
    },
  });
}

const details = () => page.getByRole("dialog", { name: "Meeting details" });
const openPeople = () => page.getByRole("button", { name: "Meeting details" }).click();
const SUMMARY = "# Summary\n\nThe team agreed to ship on Friday.";

describe("asking for a meeting's summary", () => {
  it("opens the transcript and scrolls to the evidence from a summary", async () => {
    fixture = speakersFixture();
    fixture.summaryWritten(SUMMARY);
    fixture.provider.loadMeetingSuggestions = async () => ({
      enabled: true, suggestions: [{ tagId: "tag_ship", label: "Shipping", definition: "Planning a release",
        color: null, icon: null, rule: "supporting-words", supportWords: 90,
        evidence: [{ startMs: 20000, endMs: 23000, counted: true, wordCount: 90 }] }],
    });
    fixture.provider.decideSuggestion = async () => ({});
    mountView();
    root.querySelector<HTMLElement>(".meeting-viewer")!.style.maxHeight = "420px";
    await expect.element(page.getByRole("tab", { name: "Summary" })).toHaveAttribute("aria-selected", "true");
    await page.getByRole("button", { name: "Suggested topic Shipping" }).click();
    await page.getByRole("button", { name: "Show transcript at 0:20" }).click();
    await expect.element(page.getByRole("tab", { name: "Transcript" })).toHaveAttribute("aria-selected", "true");
    await expect.poll(() => root.querySelector(".mv-scroll")?.scrollTop ?? 0).toBeGreaterThan(0);
    const passage = root.querySelectorAll<HTMLElement>("[data-word-id]")[40].getBoundingClientRect();
    const pane = root.querySelector(".mv-scroll")!.getBoundingClientRect();
    expect(passage.top).toBeGreaterThanOrEqual(pane.top);
    expect(passage.bottom).toBeLessThanOrEqual(pane.bottom);
    await expect.element(page.getByRole("dialog", { name: "Suggested topic: Shipping" })).not.toBeInTheDocument();
    // The popover is gone and the passage it led to is still marked.
    const marked = [...root.querySelectorAll<HTMLElement>("[data-word-id][data-topic-evidence]")];
    expect(marked).toHaveLength(6);
    expect(marked).toContain(root.querySelectorAll<HTMLElement>("[data-word-id]")[40]);
    expect(getComputedStyle(marked[0]).textDecorationStyle).toBe("dotted");
  });

  it("unmarks a suggestion's passages when topics turn off while it is drawn", async () => {
    fixture = speakersFixture();
    fixture.summaryWritten(SUMMARY);
    fixture.provider.loadMeetingSuggestions = async () => ({
      enabled: true, suggestions: [{ tagId: "tag_ship", label: "Shipping", definition: "Planning a release",
        color: null, icon: null, rule: "supporting-words", supportWords: 90,
        evidence: [{ startMs: 20000, endMs: 23000, counted: true, wordCount: 90 }] }],
    });
    fixture.provider.decideSuggestion = async () => ({});
    const props = reactiveProps({ dataProvider: fixture.provider, meeting, surface: "app" as const, bundled: false, isDesktop: true, topicsOff: false });
    view = mount(MeetingView, { target: root, props });
    await page.getByRole("button", { name: "Suggested topic Shipping" }).click();
    await page.getByRole("button", { name: "Show transcript at 0:20" }).click();
    await expect.poll(() => root.querySelectorAll("[data-word-id][data-topic-evidence]").length).toBeGreaterThan(0);
    props.topicsOff = true;
    await expect.element(page.getByRole("button", { name: "Suggested topic Shipping" })).not.toBeInTheDocument();
    await expect.poll(() => root.querySelectorAll("[data-word-id][data-topic-evidence]").length).toBe(0);
  });

  it("offers to reopen a confirmed topic only when the meeting no longer has its tag", async () => {
    const tag = { id: "tag_ship", label: "Shipping" };
    const marks = (tagged: boolean) => ({
      meetingId: meeting.id, revision: tagged ? 1 : 2, resolved: true,
      annotations: {
        format: "cassini.annotations.v1", revision: tagged ? 1 : 2, audioOpusSha256: "", tagNamespace: "local", tags: [tag],
        items: tagged ? [{ id: "a1", tagId: tag.id, target: { kind: "meeting" as const }, createdAtUtc: "", actor: { kind: "person", id: "u" }, operationId: "op1" }] : [],
      },
    });
    for (const tagged of [true, false]) {
      fixture = speakersFixture();
      fixture.provider.loadMeetingSuggestions = async () => ({
        enabled: true, suggestions: [], decided: [{ tagId: tag.id, label: tag.label, verdict: "confirmed", source: "direct", at: "" }],
      });
      fixture.provider.decideSuggestion = async () => ({});
      view = mount(MeetingView, {
        target: root,
        props: { dataProvider: fixture.provider, meeting, surface: "app", bundled: false, isDesktop: true, loadAnnotations: async () => marks(tagged) },
      });
      await page.getByText("Decided for this meeting (1)").click();
      if (tagged) {
        await expect.element(page.getByText("Remove the tag to reopen")).toBeVisible();
        expect(page.getByRole("button", { name: "Reopen “Shipping”" }).query()).toBeNull();
      } else {
        await expect.element(page.getByRole("button", { name: "Reopen “Shipping”" })).toBeVisible();
      }
      await unmount(view!);
      view = undefined;
      fixture.dispose();
    }
  });

  it("writes a missing one only after the cost is shown, then shows it", async () => {
    fixture = speakersFixture();
    fixture.summaryRequest({ available: true, reason: undefined, canWrite: true });
    mountView();
    // The meeting has finished loading before anything is asked.
    await expect.element(page.getByText("Loading meeting…")).not.toBeInTheDocument();

    await page.getByRole("button", { name: "Write summary", exact: true }).click();
    const confirm = page.getByRole("alertdialog", { name: "Write a summary for this meeting?" });
    await expect.element(confirm.getByText("1 call to summary-model (Hosted) · about 900 input tokens, 120 words")).toBeVisible();
    await expect.element(confirm.getByText("The transcript is sent to an external service, which may bill for it.")).toBeVisible();
    expect(fixture.requestSummary).not.toHaveBeenCalled();
    await page.screenshot({ path: `${SHOTS}/01-confirm-write.png` });

    await confirm.getByRole("button", { name: "Write summary", exact: true }).click();
    expect(fixture.requestSummary).toHaveBeenLastCalledWith(meeting, false);
    await expect.element(page.getByText(/Writing the summary/)).toBeVisible();

    // Written and republished: the meeting is read again and shows it.
    fixture.summaryWritten(SUMMARY);
    await expect.element(page.getByText("The team agreed to ship on Friday.")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Write summary", exact: true })).not.toBeInTheDocument();
  });

  // Review of #402: one failed poll while the summary is being written must
  // not stop the page from showing it once it is.
  it("keeps waiting for the summary through a failed poll", async () => {
    fixture = speakersFixture();
    fixture.summaryRequest({ available: true, reason: undefined, canWrite: true });
    mountView();
    await expect.element(page.getByText("Loading meeting…")).not.toBeInTheDocument();
    await page.getByRole("button", { name: "Write summary", exact: true }).click();
    fixture.loadSummaryRequestState.mockRejectedValueOnce(new Error("temporary network error"));
    await page.getByRole("alertdialog").getByRole("button", { name: "Write summary", exact: true }).click();
    const loadsBefore = fixture.loadSummaryRequestState.mock.calls.length;
    await expect.poll(() => fixture.loadSummaryRequestState.mock.calls.length).toBeGreaterThan(loadsBefore + 1);
    await expect.element(page.getByText(/Writing the summary/)).toBeVisible();

    fixture.summaryWritten(SUMMARY);
    await expect.element(page.getByText("The team agreed to ship on Friday.")).toBeVisible();
  });

  it("offers to regenerate only to someone who may replace it", async () => {
    fixture = speakersFixture();
    fixture.summaryWritten(SUMMARY);
    fixture.summaryRequest({ available: true, reason: undefined, canRegenerate: false });
    mountView();
    await expect.element(page.getByText("The team agreed to ship on Friday.")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Regenerate summary", exact: true })).not.toBeInTheDocument();
    await unmount(view!);

    fixture.summaryRequest({ canRegenerate: true });
    mountView();
    await page.getByRole("button", { name: "Regenerate summary", exact: true }).click();
    const confirm = page.getByRole("alertdialog", { name: "Replace this meeting's summary?" });
    await expect.element(confirm.getByText(/sees the new summary instead of this one/)).toBeVisible();
    await confirm.getByRole("button", { name: "Regenerate summary", exact: true }).click();
    expect(fixture.requestSummary).toHaveBeenLastCalledWith(meeting, true);
  });

  it("says why a meeting has no summary when its file says, with nothing to offer", async () => {
    fixture = speakersFixture();
    const { loadSummaryRequestState: _l, requestSummary: _r, ...readOnly } = fixture.provider;
    const failed = (audio: string): LoadedArtifact => ({ ...original(audio), summaryStatus: { status: "failed", reason: "llm_failed" } });
    readOnly.loadMeetingForEntry = async () => failed(fixture.audioSrc);
    view = mount(MeetingView, { target: root, props: { dataProvider: readOnly, meeting, surface: "app", bundled: false, isDesktop: true } });
    await expect.element(page.getByText("No summary: it could not be generated when the meeting was published.")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Write summary", exact: true })).not.toBeInTheDocument();
  });
});

describe("speaker edits and the summary", () => {
  it("keeps the summary unless someone allowed to asks to rewrite it", async () => {
    fixture = speakersFixture();
    fixture.summaryWritten(SUMMARY);
    fixture.summaryRequest({ available: true, reason: undefined });
    fixture.canRewriteSummary(true);
    mountView();
    await openPeople();
    await details().getByRole("textbox", { name: "Name for Ben Ortiz" }).fill("Benjamin Ortiz");
    const rewrite = details().getByRole("checkbox", { name: /Also rewrite the summary for these names/ });
    await expect.element(rewrite).not.toBeChecked();
    await expect.element(details().getByText("1 call to summary-model (Hosted) · about 900 input tokens, 120 words")).toBeVisible();
    await page.screenshot({ element: details(), path: `${SHOTS}/02-rewrite-choice.png` });
    await rewrite.click();
    await details().getByRole("button", { name: "Save", exact: true }).click();
    expect(fixture.save).toHaveBeenLastCalledWith(meeting, 0, expect.objectContaining({ labels: [{ speakerId: "spk_ben", label: "Benjamin Ortiz" }] }), "rewrite");
  });

  it("does not offer the rewrite to a reader who may not ask for it", async () => {
    fixture = speakersFixture();
    fixture.summaryWritten(SUMMARY);
    mountView();
    await openPeople();
    await details().getByRole("textbox", { name: "Name for Ben Ortiz" }).fill("Benjamin Ortiz");
    await expect.element(details().getByRole("checkbox", { name: /Also rewrite the summary/ })).not.toBeInTheDocument();
    await details().getByRole("button", { name: "Save", exact: true }).click();
    expect(fixture.save.mock.lastCall).toHaveLength(3);
  });
});
