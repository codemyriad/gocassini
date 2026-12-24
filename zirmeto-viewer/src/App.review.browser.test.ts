import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { page, userEvent } from "vitest/browser";
import App from "./App.svelte";
import { reviewApp, reviewPending } from "./testing/reviewFixture";
import "./app.css";

// Needs review as the whole viewer shows it: the rail's count, the sheet it
// opens, and how often the counts are asked for.

let app: ReturnType<typeof mount>;
let host: HTMLDivElement;
let previousBase: string | undefined;

beforeEach(() => {
  history.replaceState(null, "", location.pathname + location.search);
  previousBase = window.__CASSINI_VIEWER_BASE__;
  host = document.createElement("div");
  host.style.cssText = "position:fixed;inset:0";
  document.body.append(host);
});
afterEach(async () => {
  await unmount(app);
  host.remove();
  if (previousBase === undefined) delete window.__CASSINI_VIEWER_BASE__;
  else window.__CASSINI_VIEWER_BASE__ = previousBase;
  await page.viewport(1440, 1000);
});

const settle = () => new Promise((resolve) => setTimeout(resolve, 150));
const rail = () => page.getByRole("button", { name: /^Needs review/ });

async function start(options: Parameters<typeof reviewApp>[0] & { embedded?: boolean; enabled?: boolean } = {}) {
  // The embedded viewer refreshes on return to the tab and on a timer.
  if (options.embedded) window.__CASSINI_VIEWER_BASE__ = location.origin + "/";
  const fixture = reviewApp(options);
  if (options.enabled === false) fixture.queue.enabled = false;
  // Count the suggested-topics reads a meeting view makes.
  const suggestionReads: string[] = [];
  const loadMeetingSuggestions = fixture.provider.loadMeetingSuggestions;
  fixture.provider.loadMeetingSuggestions = (entry) => {
    suggestionReads.push(entry.id);
    return loadMeetingSuggestions(entry);
  };
  await page.viewport(1440, 900);
  // Focus the page first: its first focus is a return to the tab.
  await userEvent.click(host);
  app = mount(App, { target: host, props: { dataProvider: fixture.provider } });
  await expect.poll(() => host.querySelectorAll(".meeting-row").length).toBe(8);
  await settle();
  return { ...fixture, suggestionReads };
}

describe("the review counts", () => {
  it("are asked again only on a return to the tab once suggestions are off", async () => {
    const { queue } = await start({ embedded: true, enabled: false });
    expect(queue.queries).toHaveLength(1);
    expect(host.textContent).not.toContain("Needs review");
    // Opening and closing a meeting asks nothing.
    await page.getByRole("button", { name: /^Hiring sync/ }).click();
    await expect.poll(() => host.querySelector('[aria-label="Meeting view"]')).not.toBeNull();
    await userEvent.keyboard("{Escape}");
    await expect.poll(() => host.querySelector('[aria-label="Meeting view"]')).toBeNull();
    await settle();
    expect(queue.queries).toHaveLength(1);
    // A return to the tab asks once, and finds them switched on.
    queue.enabled = true;
    window.dispatchEvent(new Event("focus"));
    await expect.element(rail()).toBeVisible();
    await settle();
    expect(queue.queries).toHaveLength(2);
  });

  it("leave a meeting's suggested topics unasked once suggestions are off", async () => {
    const { suggestionReads } = await start({ enabled: false });
    await page.getByRole("button", { name: /^Hiring sync/ }).click();
    await expect.poll(() => host.querySelector('[aria-label="Meeting view"]')).not.toBeNull();
    await settle();
    expect(suggestionReads).toEqual([]);
  });

  it("ask for a meeting's suggested topics while suggestions are on", async () => {
    const { suggestionReads } = await start();
    await page.getByRole("button", { name: /^Hiring sync/ }).click();
    await expect.poll(() => suggestionReads).toContain("m5");
  });

  it("are asked once per return to the tab while suggestions are on", async () => {
    const { queue } = await start({ embedded: true });
    const before = queue.queries.length;
    window.dispatchEvent(new Event("focus"));
    await settle();
    expect(queue.queries.length - before).toBe(1);
  });
});

describe("Needs review and the selected room", () => {
  it("counts on the rail what the sheet shows, and offers the other rooms from an empty room", async () => {
    // Nothing waits in Engineering.
    await start({ pending: reviewPending().filter((row) => row.meetingId !== "m2") });
    await expect.element(rail()).toHaveTextContent(/5/);
    await expect.element(rail()).toHaveAccessibleName(/5 suggestions in all rooms/);
    await page.getByRole("button", { name: /^Product team/ }).click();
    await expect.element(rail()).toHaveAccessibleName(/4 suggestions in Product team/);
    await rail().click();
    const title = page.getByRole("heading", { name: /^Needs review/, level: 2 });
    await expect.element(title).toHaveTextContent(/Product team\s*4/);
    await page.getByRole("button", { name: "Close Needs review" }).click();

    await page.getByRole("button", { name: /^Engineering/ }).click();
    await expect.element(rail()).toHaveAccessibleName(/0 suggestions in Engineering/);
    await rail().click();
    await expect.element(page.getByTestId("review-empty")).toHaveTextContent("Nothing to review in Engineering. 5 suggestions wait in other rooms.");
    await page.getByRole("button", { name: "Show all rooms" }).click();
    await expect.element(title).toHaveTextContent(/Needs review\s*5/);
  });

  it("goes back to Needs review when a meeting opened from it closes", async () => {
    await start();
    await rail().click();
    await page.getByRole("dialog", { name: /Needs review/ }).getByRole("button", { name: "Product weekly", exact: true }).first().click();
    await expect.poll(() => host.querySelector('[aria-label="Meeting view"]')).not.toBeNull();
    expect(host.querySelector('[role="dialog"][aria-labelledby="needs-review-title"]')).toBeNull();
    await userEvent.keyboard("{Escape}");
    await expect.poll(() => host.querySelector('[role="dialog"][aria-labelledby="needs-review-title"]')).not.toBeNull();
  });
});
