import { mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import TopicEditor from "./TopicEditor.svelte";
import TopicInbox from "./TopicInbox.svelte";
import TopicsPanel from "./TopicsPanel.svelte";
import type { Topic } from "../../viewer/topics";
import "../../app.css";

// The topic screens' warnings and badges must stay readable as small text in
// both themes: WCAG AA asks 4.5:1 between the text and what is behind it.

type RGB = [number, number, number];

// A CSS colour as the browser paints it over `under`, so a translucent tint or
// a colour-mix is measured as it is seen.
function paint(color: string, under: RGB): RGB {
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = 1;
  const ctx = canvas.getContext("2d")!;
  ctx.fillStyle = `rgb(${under.join(",")})`;
  ctx.fillRect(0, 0, 1, 1);
  ctx.fillStyle = color;
  ctx.fillRect(0, 0, 1, 1);
  const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
  return [r, g, b];
}

const luminance = ([r, g, b]: RGB) => {
  const channel = (v: number) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(r) + 0.7152 * channel(g) + 0.0722 * channel(b);
};

function contrast(el: Element, root: HTMLElement): number {
  const chain: Element[] = [];
  for (let node: Element | null = el; node && node !== root.parentElement; node = node.parentElement) chain.unshift(node);
  let behind: RGB = [255, 255, 255];
  for (const node of chain) behind = paint(getComputedStyle(node).backgroundColor, behind);
  const ink = paint(getComputedStyle(el).color, behind);
  const [hi, lo] = [luminance(ink), luminance(behind)].sort((a, b) => b - a);
  return (hi + 0.05) / (lo + 0.05);
}

const starter = (over: Partial<Topic> = {}): Topic => ({
  tagId: "tag_wrap", label: "Wrapping up", definition: "Closing the meeting.", color: null, icon: null, status: "active",
  revision: 2, updatedAt: "2026-10-14T10:00:00Z", preparing: false, broad: true, usage: { meetings: 4, pending: 2 }, starter: { position: "closing" }, ...over,
});

let apps: ReturnType<typeof mount>[] = [];
let root: HTMLDivElement;

afterEach(async () => {
  for (const app of apps) await unmount(app);
  apps = [];
  root?.remove();
});

describe.each(["saturn-light", "saturn-dark"])("in %s", (theme) => {
  it("keeps every warning and badge at 4.5:1 or more", async () => {
    root = document.createElement("div");
    root.dataset.theme = theme;
    root.className = "cassini-root bg-base-100 text-base-content";
    document.body.append(root);
    const editor = document.createElement("div");
    const panel = document.createElement("div");
    const inbox = document.createElement("div");
    root.append(editor, panel, inbox);
    apps.push(mount(TopicEditor, { target: editor, props: { topic: starter(), rooms: null } }));
    apps.push(mount(TopicEditor, { target: editor, props: { fromTag: { tagId: "tag_x", label: "x", color: "" }, rooms: { rooms: ["Board"], roomCount: 1 } } }));
    apps.push(mount(TopicsPanel, { target: panel, props: { library: { enabled: true, ready: false, library: [starter()] }, provider: {} } }));
    const proposals = [{ id: "tp1", roomId: "r1", room: "Board", state: "open" as const, draftName: "wrap", hints: [], flags: {}, meetings: 2, days: 2, evidence: [], nearest: { tagId: "tag_wrap", label: "Wrapping up" } }];
    apps.push(mount(TopicInbox, { target: inbox, props: { topics: [starter()], provider: {
      loadTopicProposals: vi.fn(async () => ({ enabled: true, proposals })),
      decideTopicProposal: vi.fn(async () => ({ proposal: { id: "tp1", state: "linked" } })),
      saveTopic: vi.fn(),
    } } }));
    // The editor of a built-in topic warns once its wording changes.
    const definition = editor.querySelector("textarea")!;
    definition.value = "Closing the meeting, and more.";
    definition.dispatchEvent(new Event("input", { bubbles: true }));
    // The box that sharpens a linked built-in topic warns the same way.
    await vi.waitFor(() => expect(inbox.querySelector("button")?.textContent).toBeTruthy());
    [...inbox.querySelectorAll("button")].find((b) => b.textContent === "Link to topic")!.click();
    await vi.waitFor(() => expect([...inbox.querySelectorAll("button")].some((b) => b.textContent === "Link")).toBe(true));
    [...inbox.querySelectorAll("button")].find((b) => b.textContent === "Link")!.click();
    await vi.waitFor(() => expect(inbox.querySelector('textarea[aria-label="New definition"]')).not.toBeNull());
    const sharpen = inbox.querySelector<HTMLTextAreaElement>('textarea[aria-label="New definition"]')!;
    sharpen.value = "Closing the meeting, and the release.";
    sharpen.dispatchEvent(new Event("input", { bubbles: true }));

    await vi.waitFor(() => expect(root.querySelectorAll(".alert-warning, .badge-warning").length).toBe(5));
    for (const el of root.querySelectorAll(".alert-warning, .badge-warning")) {
      expect.soft(contrast(el, root), el.textContent ?? "").toBeGreaterThanOrEqual(4.5);
    }
  });
});
