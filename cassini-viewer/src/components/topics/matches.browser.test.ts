import { mount, unmount } from "svelte";
import { expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import type { TopicMatchPreview } from "../../viewer/topics";
import TopicEditor from "./TopicEditor.svelte";

it("previews the latest definition, ignores late replies and keeps the unsaved draft", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const empty: TopicMatchPreview = { checked: 1, available: 1, matched: 0, matches: [], closest: [] };
  let release!: (result: TopicMatchPreview) => void;
  const previewTopicMatches = vi.fn(async (_text: string, _tag?: string, _signal?: AbortSignal) => empty)
    .mockImplementationOnce(() => new Promise(resolve => { release = resolve; }))
    .mockResolvedValueOnce({ ...empty, matched: 1, matches: [{ meetingId: "m2", title: "Design review", date: "Tuesday", startMs: 12000, endMs: 18000, quote: "We can register the name." }] });
  const app = mount(TopicEditor, { target: host, props: { provider: { previewTopicMatches } } });
  try {
    const input = page.getByRole("textbox", { name: "Definition" });
    await input.fill("partial");
    await input.fill("a finished description");
    await vi.waitFor(() => expect(previewTopicMatches).toHaveBeenCalledTimes(1));
    expect(previewTopicMatches.mock.calls[0][0]).toBe("a finished description");
    await input.fill("trademark registration");
    const link = page.getByRole("link", { name: /Design review/ });
    await expect.element(link).toHaveAttribute("href", "#meeting=m2&t=12000ms");
    expect(previewTopicMatches.mock.calls[0][2]?.aborted).toBe(true);
    release(empty);
    await expect.element(page.getByText("“We can register the name.”")).toBeVisible();
    await expect.element(input).toHaveValue("trademark registration");
    await input.fill("");
    await vi.waitFor(() => expect(host.querySelector('[aria-label="Passage preview"]')).toBeNull());
    expect(previewTopicMatches).toHaveBeenCalledTimes(2);
  } finally {
    await unmount(app);
    host.remove();
  }
});
