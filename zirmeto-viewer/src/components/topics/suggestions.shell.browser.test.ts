import { mount, unmount } from "svelte";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import App from "../../App.svelte";
import { AnnotationError } from "../../viewer/annotations";
import type { MeetingCatalogEntry } from "../../viewer/catalog";
import { StaticCatalogProvider } from "../../viewer/dataProvider";
import type { MeetingSuggestions } from "../../viewer/topics";
import { original, silentWav } from "../speakers/speakers.fixture";
import "../../app.css";

// A suggestion's popover inside the whole shell: the shell closes the open
// meeting on an Escape nothing else took, so the popover has to take its own.

let app: ReturnType<typeof mount>;
let host: HTMLDivElement;
let previousUrl: string;
let audio: string;
let fail: Error | null;

const suggestions: MeetingSuggestions = {
  enabled: true, state: "done", validatedLanguage: true, confirmable: true, decided: [],
  suggestions: [{
    tagId: "tag_ship", label: "Shipping", definition: "Planning a release", color: null, icon: null,
    rule: "supporting-words", supportWords: 90, evidence: [{ startMs: 20000, endMs: 23000, counted: true, wordCount: 90 }],
  }],
};

beforeEach(() => {
  previousUrl = location.href;
  history.replaceState(null, "", location.pathname + location.search);
  host = document.createElement("div");
  host.style.cssText = "position:fixed;inset:0";
  document.body.append(host);
  audio = silentWav();
  fail = null;
});

afterEach(async () => {
  await unmount(app);
  host.remove();
  URL.revokeObjectURL(audio);
  history.replaceState(null, "", previousUrl);
});

const meetingView = () => host.querySelector('[aria-label="Meeting view"]');
const popover = () => page.getByRole("dialog", { name: "Suggested topic: Shipping" });

async function openSuggestion() {
  const meetings: MeetingCatalogEntry[] = [
    { id: "a", title: "Alpha fixture", dateLabel: "2026-10-20", audioPath: "a.opus" },
    { id: "b", title: "Beta fixture", dateLabel: "2026-10-20", audioPath: "b.opus" },
  ];
  const provider = Object.assign(new StaticCatalogProvider(), {
    loadCatalog: vi.fn(async () => ({ version: "cassini.viewer.catalog.v1" as const, meetings })),
    loadMeetingSummary: async () => null,
    loadMeetingForEntry: async () => original(audio),
    loadContextBundle: async () => "",
    loadMeetingSuggestions: async () => suggestions,
    decideSuggestion: async () => {
      if (fail) throw fail;
      return {};
    },
  });
  await page.viewport(1440, 900);
  app = mount(App, { target: host, props: { dataProvider: provider } });
  await page.getByRole("button", { name: /^Alpha fixture/ }).click();
  await page.getByRole("button", { name: "Suggested topic Shipping" }).click();
  await expect.element(popover()).toBeVisible();
}

it("closes the suggestion on Escape and leaves the meeting open; the next Escape closes the meeting", async () => {
  await openSuggestion();
  await userEvent.keyboard("{Escape}");
  await expect.element(popover()).not.toBeInTheDocument();
  await new Promise((resolve) => setTimeout(resolve, 50));
  expect(meetingView()).not.toBeNull();
  await userEvent.keyboard("{Escape}");
  await expect.poll(meetingView).toBeNull();
});

it("leaves the meeting open on an Escape pressed after a decision failed", async () => {
  await openSuggestion();
  fail = new AnnotationError(503, "");
  await popover().getByRole("button", { name: "Confirm" }).click();
  await expect.element(popover().getByRole("alert")).toBeVisible();
  await userEvent.keyboard("{Escape}");
  await expect.element(popover()).not.toBeInTheDocument();
  await new Promise((resolve) => setTimeout(resolve, 50));
  expect(meetingView()).not.toBeNull();
});
