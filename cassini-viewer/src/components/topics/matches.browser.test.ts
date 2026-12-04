import { mount, unmount } from "svelte";
import { expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import { AnnotationError } from "../../viewer/annotations";
import { get } from "svelte/store";
import { LL } from "../../i18n";
import { type TopicMatchPreview } from "../../viewer/topics";
import TopicEditor from "./TopicEditor.svelte";
import TopicMatchExamples from "./TopicMatchExamples.svelte";

const STARTER_MISSED_NOTE = get(LL).viewer.topics.shared.starter_missed_note();

it("previews the latest definition, ignores late replies and keeps the unsaved draft", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const empty: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 0, matches: [], closest: [] };
  let release!: (result: TopicMatchPreview) => void;
  const previewTopicMatches = vi.fn(async (_text: string, _tag?: string, _signal?: AbortSignal) => empty)
    .mockImplementationOnce(() => new Promise(resolve => { release = resolve; }))
    .mockResolvedValueOnce({ ...empty, matched: 1, matches: [{ meetingId: "m2", title: "Design review", date: "Tuesday", startMs: 12000, endMs: 18000, quote: "We can register the name." }] });
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches } } });
  // The preview waits for a pause in typing; the test decides when one is over,
  // so a slow runner cannot make two quick fills look like two pauses.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    const input = page.getByRole("textbox", { name: "What is this topic about?" });
    await input.fill("partial");
    await input.fill("a finished description");
    expect(previewTopicMatches).not.toHaveBeenCalled();
    vi.advanceTimersByTime(550);
    expect(previewTopicMatches).toHaveBeenCalledTimes(1);
    expect(previewTopicMatches.mock.calls[0][0]).toBe("a finished description");
    await input.fill("trademark registration");
    vi.advanceTimersByTime(550);
    vi.useRealTimers();
    const link = page.getByRole("link", { name: /Design review/ });
    await expect.element(link).toHaveAttribute("href", "#meeting=m2&t=12000ms");
    await expect.element(link).toHaveAccessibleName(/\(opens in a new tab\)$/);
    expect(previewTopicMatches.mock.calls[0][2]?.aborted).toBe(true);
    release(empty);
    await expect.element(page.getByText("“We can register the name.”")).toBeVisible();
    await expect.element(input).toHaveValue("trademark registration");
    await input.fill("");
    await vi.waitFor(() => expect(host.querySelector('[aria-label="Passage preview"]')).toBeNull());
    expect(previewTopicMatches).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
    await unmount(app);
    host.remove();
  }
});

it("browses every match and resets to the sample when the definition changes", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const all = Array.from({ length: 43 }, (_, i) => ({
    meetingId: "m1", title: "Design review", date: "Tuesday", startMs: 1000 * i, endMs: 1000 * (i + 1), quote: `Passage ${i + 1}.`,
  }));
  const previewTopicMatches = vi.fn(async (_text: string, _tag?: string, _signal?: AbortSignal, page = 0): Promise<TopicMatchPreview> => ({
    page, pageSize: 20, checked: 1, available: 1, matched: all.length,
    matches: page === 0 ? all.slice(0, 3) : all.slice((page - 1) * 20, page * 20),
    closest: [],
  }));
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches } } });
  try {
    const input = page.getByRole("textbox", { name: "What is this topic about?" });
    await input.fill("User experience");
    const browse = page.getByRole("button", { name: "Browse all 43 matches" });
    await expect.element(page.getByText("Showing 1–3 of 43 matching passages", { exact: false })).toBeVisible();
    await browse.click();
    await expect.element(page.getByText("“Passage 20.”")).toBeVisible();
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await expect.element(page.getByText("Showing 21–40 of 43 matching passages", { exact: false })).toBeVisible();
    await page.getByRole("combobox", { name: "Match page" }).selectOptions("3");
    await expect.element(page.getByText("“Passage 43.”")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Next", exact: true })).toBeDisabled();
    await page.getByRole("button", { name: "Previous", exact: true }).click();
    await expect.element(page.getByText("“Passage 21.”")).toBeVisible();
    await input.fill("A different description");
    await expect.element(browse).toBeVisible();
    expect(page.getByRole("combobox", { name: "Match page" }).query()).toBeNull();
    expect(previewTopicMatches.mock.calls.at(-1)?.[0]).toBe("A different description");
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("explains missed passages of a built-in topic by its phrases, not its definition", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const closest = [{ meetingId: "m1", title: "Weekly sync", date: "Monday", startMs: 5000, endMs: 9000, quote: "So that is where we are." }];
  const previewTopicMatches = vi.fn(async (text: string, _tagId?: string): Promise<TopicMatchPreview> => ({
    page: 0, pageSize: 20, checked: 1, available: 1, matched: 0, matches: [], closest, starter: text === "Saying goodbye.",
  }));
  const topic = {
    tagId: "tag_wrap", label: "Wrapping up", definition: "Saying goodbye.", color: null, icon: null, status: "active" as const, revision: 1,
    updatedAt: "2026-12-02T10:00:00Z", preparing: false, broad: false, usage: { meetings: 0, pending: 0 }, starter: { position: "closing" as const },
  };
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches }, topic } });
  try {
    await expect.element(page.getByText(STARTER_MISSED_NOTE)).toBeVisible();
    expect(previewTopicMatches.mock.calls[0][1]).toBe("tag_wrap");
    await page.getByRole("textbox", { name: "What is this topic about?" }).fill("How we end our calls.");
    await expect.element(page.getByText(/try adjusting the definition/)).toBeVisible();
    expect(page.getByText(STARTER_MISSED_NOTE).query()).toBeNull();
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("says why a new definition cannot be compared yet and asks again by itself", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const found: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 1, matches: [{ meetingId: "m1", title: "Weekly sync", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }], closest: [] };
  const previewTopicMatches = vi.fn(async (): Promise<TopicMatchPreview> => found)
    .mockRejectedValueOnce(new AnnotationError(503, "preview-waiting"))
    .mockRejectedValueOnce(new AnnotationError(503, "preview-busy"));
  const app = mount(TopicMatchExamples, { target: host, props: { provider: { previewTopicMatches }, definition: "Preparing a release.", retryMs: 60 } });
  try {
    const preview = page.getByRole("region", { name: "Passage preview" });
    await expect.element(preview).toHaveTextContent("waits while a meeting is being recorded or transcribed");
    // A heading of its own, above the group headings, under the sheet's.
    await expect.element(preview.getByRole("heading", { name: "Passage preview", level: 3 })).toBeVisible();
    // Asking again by hand cannot help, so no link offers it.
    expect(preview.getByRole("button").query()).toBeNull();
    await expect.element(page.getByText("“We ship on Friday.”")).toBeVisible();
    expect(previewTopicMatches).toHaveBeenCalledTimes(3);
    // The meeting's day as the meeting list writes it, and the passage's place
    // in the recording named as such.
    await expect.element(page.getByRole("link", { name: /Weekly sync/ })).toHaveTextContent("Weekly sync · 30 Nov 2026 · at 0:10");
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("waits as long as the server asks after too many previews, then asks again by itself", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const found: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 1, matches: [{ meetingId: "m1", title: "Weekly sync", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }], closest: [] };
  const limited = new AnnotationError(429, "preview-rate-limited");
  limited.retryAfterMs = 30_000;
  const previewTopicMatches = vi.fn(async (): Promise<TopicMatchPreview> => found).mockRejectedValueOnce(limited);
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const app = mount(TopicMatchExamples, { target: host, props: { provider: { previewTopicMatches }, definition: "Preparing a release.", retryMs: 60 } });
  try {
    vi.advanceTimersByTime(550);
    const preview = page.getByRole("region", { name: "Passage preview" });
    await expect.element(preview).toHaveTextContent("previewed many new definitions in a short time. The preview starts by itself in about 30 seconds.");
    expect(preview.getByRole("button", { name: "Try again" }).query()).toBeNull();
    // Not after retryMs: after the server's Retry-After.
    vi.advanceTimersByTime(29_000);
    expect(previewTopicMatches).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(1_000);
    vi.useRealTimers();
    await expect.element(page.getByText("“We ship on Friday.”")).toBeVisible();
    expect(previewTopicMatches).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
    await unmount(app);
    host.remove();
  }
});

it.each([
  { error: new AnnotationError(503, "model-unavailable"), says: "needs the topic model, which is not ready on this server", again: false },
  { error: new AnnotationError(409, "disabled"), says: "Topic suggestions were switched off on this server", again: false },
  { error: new AnnotationError(422, "definition-too-long"), says: "longer than the topic model can read. Shorten it to preview matches.", again: false },
  { error: new AnnotationError(503, "preview-unavailable"), says: "The passage preview is not available on this server right now.", again: true },
  { error: new AnnotationError(500, ""), says: "The passage preview failed.", again: true },
])("offers Try again for $error.code only when asking again can help ($again)", async ({ error, says, again }) => {
  const host = document.createElement("div");
  document.body.append(host);
  const previewTopicMatches = vi.fn(async (): Promise<TopicMatchPreview> => { throw error; });
  const app = mount(TopicMatchExamples, { target: host, props: { provider: { previewTopicMatches }, definition: "Preparing a release.", retryMs: 60 } });
  try {
    const preview = page.getByRole("region", { name: "Passage preview" });
    await expect.element(preview).toHaveTextContent(says);
    expect(preview.getByRole("button", { name: "Try again" }).query() !== null).toBe(again);
    // Nothing is asked again unless the refusal passes by itself.
    await new Promise((resolve) => setTimeout(resolve, 250));
    expect(previewTopicMatches).toHaveBeenCalledTimes(1);
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("keeps the last passages in place while the next definition is compared", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const found: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 1, matches: [{ meetingId: "m1", title: "Weekly sync", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }], closest: [] };
  const previewTopicMatches = vi.fn(async (): Promise<TopicMatchPreview> => found);
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches } } });
  try {
    const input = page.getByRole("textbox", { name: "What is this topic about?" });
    await input.fill("Shipping a release.");
    await expect.element(page.getByText("“We ship on Friday.”")).toBeVisible();
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    await input.fill("Shipping a release on Friday.");
    // Typing does not fold the preview away, so what is below it stays put.
    await expect.element(page.getByText("“We ship on Friday.”")).toBeVisible();
    await expect.element(page.getByRole("region", { name: "Passage preview" })).toHaveTextContent("Updating…");
    // A pause in typing is not announced: the live region keeps the last answer.
    expect(page.getByRole("region", { name: "Passage preview" }).getByRole("status").element().textContent).not.toContain("Updating");
    vi.advanceTimersByTime(550);
    vi.useRealTimers();
    await vi.waitFor(() => expect(previewTopicMatches).toHaveBeenCalledTimes(2));
    await expect.element(page.getByRole("region", { name: "Passage preview" })).not.toHaveTextContent("Updating…");
  } finally {
    vi.useRealTimers();
    await unmount(app);
    host.remove();
  }
});

it("drops the last passages when the next definition cannot be compared", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const found: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 1, matches: [{ meetingId: "m1", title: "Weekly sync", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }], closest: [] };
  const previewTopicMatches = vi.fn(async (): Promise<TopicMatchPreview> => found)
    .mockResolvedValueOnce(found)
    .mockRejectedValueOnce(new AnnotationError(503, "preview-waiting"));
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches } } });
  try {
    const input = page.getByRole("textbox", { name: "What is this topic about?" });
    await input.fill("Shipping a release.");
    await expect.element(page.getByText("“We ship on Friday.”")).toBeVisible();
    await input.fill("Planning the next sprint.");
    const preview = page.getByRole("region", { name: "Passage preview" });
    await expect.element(preview).toHaveTextContent("waits while a meeting is being recorded or transcribed");
    // The passages were found for the earlier wording, not this one.
    expect(preview.element().textContent).not.toContain("Matching passages");
    expect(page.getByText("“We ship on Friday.”").query()).toBeNull();
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("keeps the passages of the wording shown when only another page is refused", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const all = Array.from({ length: 25 }, (_, i) => ({ meetingId: "m1", title: "Design review", date: "Tuesday", startMs: 1000 * i, endMs: 1000 * (i + 1), quote: `Passage ${i + 1}.` }));
  const previewTopicMatches = vi.fn(async (_text: string, _tag?: string, _signal?: AbortSignal, page = 0): Promise<TopicMatchPreview> => {
    if (page === 1) throw new AnnotationError(503, "preview-unavailable");
    return { page, pageSize: 20, checked: 1, available: 1, matched: all.length, matches: all.slice(0, 3), closest: [] };
  });
  const app = mount(TopicMatchExamples, { target: host, props: { provider: { previewTopicMatches }, definition: "User experience" } });
  try {
    await page.getByRole("button", { name: "Browse all 25 matches" }).click();
    await expect.element(page.getByRole("button", { name: "Try again" })).toBeVisible();
    await expect.element(page.getByText("“Passage 1.”")).toBeVisible();
  } finally {
    await unmount(app);
    host.remove();
  }
});

it("puts Save above the passage preview, so a long list does not push it out of view", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const found: TopicMatchPreview = { page: 0, pageSize: 20, checked: 1, available: 1, matched: 1, matches: [{ meetingId: "m1", title: "Weekly sync", date: "2026-11-30 10:00", startMs: 10000, endMs: 15000, quote: "We ship on Friday." }], closest: [] };
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches: vi.fn(async () => found) } } });
  try {
    await page.getByRole("textbox", { name: "What is this topic about?" }).fill("Shipping a release.");
    const preview = page.getByRole("region", { name: "Passage preview" });
    await expect.element(preview).toBeVisible();
    const create = page.getByRole("button", { name: "Create topic" }).element();
    expect(create.compareDocumentPosition(preview.element()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  } finally {
    await unmount(app);
    host.remove();
  }
});
