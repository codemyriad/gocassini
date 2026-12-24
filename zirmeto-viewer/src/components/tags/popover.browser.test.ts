import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { userEvent } from "vitest/browser";

import { popover } from "./popover";

// The popover action against real focus and keys: its anchor is part of it
// for the keyboard, so a popover never stays open behind focus that has gone
// elsewhere, and an Escape meant for it never reaches the page behind.

let host: HTMLDivElement;
let before: HTMLButtonElement;
let anchor: HTMLButtonElement;
let panel: HTMLDivElement;
let inside: HTMLButtonElement;
let close: ReturnType<typeof vi.fn<() => void>>;
let escapes: ReturnType<typeof vi.fn<() => void>>;
let action: ReturnType<typeof popover> | undefined;

const button = (text: string) => Object.assign(document.createElement("button"), { type: "button", textContent: text });
const onWindowKey = (event: KeyboardEvent) => event.key === "Escape" && escapes();

beforeEach(() => {
  host = document.createElement("div");
  before = button("Before");
  anchor = button("Anchor");
  panel = document.createElement("div");
  inside = button("Inside");
  panel.append(inside);
  host.append(before, anchor, panel);
  document.body.append(host);
  close = vi.fn<() => void>();
  escapes = vi.fn<() => void>();
  window.addEventListener("keydown", onWindowKey);
});

afterEach(() => {
  action?.destroy();
  action = undefined;
  window.removeEventListener("keydown", onWindowKey);
  host.remove();
});

describe("a popover and its anchor", () => {
  it("closes on an Escape pressed on the anchor, and the Escape goes no further", async () => {
    action = popover(panel, { anchor, close });
    anchor.focus();
    await userEvent.keyboard("{Escape}");
    expect(close).toHaveBeenCalledTimes(1);
    expect(escapes).not.toHaveBeenCalled();
  });

  it("closes on an Escape pressed inside it, and the Escape goes no further", async () => {
    action = popover(panel, { anchor, close });
    inside.focus();
    await userEvent.keyboard("{Escape}");
    expect(close).toHaveBeenCalledTimes(1);
    expect(escapes).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(anchor);
  });

  it("stays open while focus moves between the anchor and the popover", async () => {
    action = popover(panel, { anchor, close });
    anchor.focus();
    inside.focus();
    anchor.focus();
    expect(close).not.toHaveBeenCalled();
  });

  it("closes when focus leaves the anchor for another control, and lets it go there", async () => {
    action = popover(panel, { anchor, close: () => { close(); action?.destroy(); action = undefined; } });
    anchor.focus();
    await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
    expect(close).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(before);
  });

  it("follows a new anchor: the old one no longer closes it", async () => {
    action = popover(panel, { anchor, close });
    action.update({ anchor: before, close });
    anchor.focus();
    await userEvent.keyboard("{Escape}");
    expect(close).not.toHaveBeenCalled();
    expect(escapes).toHaveBeenCalledTimes(1);
    before.focus();
    await userEvent.keyboard("{Escape}");
    expect(close).toHaveBeenCalledTimes(1);
    expect(escapes).toHaveBeenCalledTimes(1);
  });

  it("keeps inside the element it is told to fit, when that changes too", async () => {
    const first = Object.assign(document.createElement("div"), { style: "position:fixed;top:0;left:0;width:300px;height:400px" });
    const second = Object.assign(document.createElement("div"), { style: "position:fixed;top:0;left:0;width:300px;height:400px" });
    panel.style.cssText = "height:1000px;overflow:hidden";
    host.append(first, second);
    action = popover(panel, { anchor, close, fitTo: first });
    expect(panel.getBoundingClientRect().height).toBeLessThanOrEqual(400);
    action.update({ anchor, close, fitTo: second });
    second.style.height = "200px";
    await expect.poll(() => panel.getBoundingClientRect().height).toBeLessThanOrEqual(200);
  });
});
