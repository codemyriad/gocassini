import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { page } from "vitest/browser";
import App from "../App.svelte";
import { reviewApp } from "../testing/reviewFixture";
import "../app.css";

// The "N suggested" badge is laid out by the list row's grid, so this is
// measured in the whole viewer, at the desktop width and at the width of the
// embedded phone layout.

let app: ReturnType<typeof mount>;
let host: HTMLDivElement;

beforeEach(() => {
  history.replaceState(null, "", location.pathname + location.search);
  host = document.createElement("div");
  host.style.cssText = "position:fixed;inset:0";
  document.body.append(host);
});
afterEach(async () => {
  await unmount(app);
  host.remove();
  await page.viewport(1440, 1000);
});

async function list(width: number) {
  await page.viewport(width, 900);
  app = mount(App, { target: host, props: { dataProvider: reviewApp().provider } });
  await expect.poll(() => host.querySelectorAll(".row-suggested").length).toBe(5);
  await expect.poll(() => host.querySelectorAll(".row-tags").length).toBe(2);
  const row = (title: string, nth = 0) => [...host.querySelectorAll<HTMLElement>(".meeting-row")].filter((r) => r.querySelector(".row-title")?.textContent === title)[nth];
  const box = (root: HTMLElement, selector: string) => root.querySelector<HTMLElement>(selector)!.getBoundingClientRect();
  return { row, box };
}

describe("the suggested badge on a meeting row", () => {
  it("sits in the meta line at its own width and leaves the tags beside it", async () => {
    const { row, box } = await list(1440);
    for (const badge of host.querySelectorAll<HTMLElement>(".row-suggested")) expect(badge.getBoundingClientRect().width).toBeLessThan(100);
    // "Product weekly" has both a badge and a tag; "Hiring sync" has tags only.
    const both = row("Product weekly");
    expect(both.querySelector(".row-suggested")!.textContent).toBe("2 suggested");
    const badge = box(both, ".row-suggested");
    const meta = box(both, ".row-meta");
    const tags = box(both, ".row-tags");
    expect(badge.top).toBeGreaterThanOrEqual(meta.top);
    expect(badge.bottom).toBeLessThanOrEqual(meta.bottom);
    // The tags share the meta's line, to its right.
    expect(tags.left).toBeGreaterThanOrEqual(badge.right);
    expect(Math.abs((tags.top + tags.bottom) / 2 - (meta.top + meta.bottom) / 2)).toBeLessThan(3);
    expect(both.getBoundingClientRect().height).toBe(row("Hiring sync").getBoundingClientRect().height);
  });

  it("stays as wide as its text at 380 px", async () => {
    const { row } = await list(380);
    for (const badge of host.querySelectorAll<HTMLElement>(".row-suggested")) expect(badge.getBoundingClientRect().width).toBeLessThan(100);
    // One suggestion costs a row no height: the badge fits on the meta's last line.
    expect(row("Engineering standup", 0).querySelector(".row-suggested")).not.toBeNull();
    expect(row("Engineering standup", 1).querySelector(".row-suggested")).toBeNull();
    expect(row("Engineering standup", 0).getBoundingClientRect().height).toBe(row("Engineering standup", 1).getBoundingClientRect().height);
  });
});
