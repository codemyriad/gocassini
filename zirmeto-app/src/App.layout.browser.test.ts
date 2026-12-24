import { mount, unmount } from "svelte";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import { get } from "svelte/store";
import { LL, operatorPlace } from "cassini-viewer/i18n";
import App from "./App.svelte";
import "./app.css";

// #500: the recording warning ("Calls may not be recorded") sits
// above the browse surface. Whatever else the shell draws, the viewer must fit
// in what is left — the frame clips overflow, so anything pushed below it (the
// selection bar's "Prepare meeting for insight") cannot be reached at all.

const HEIGHT = 800;
const catalog = {
  version: "cassini.viewer.catalog.v1",
  meetings: [
    { id: "m1", title: "Layout fixture", dateLabel: "2026-11-17", audioPath: "m1.opus" },
    { id: "m2", title: "Second fixture", dateLabel: "2026-11-16", audioPath: "m2.opus" },
  ],
};

// A transcript for "Layout fixture": the player only renders for a meeting
// that has one. Served as an artifact directory, which the viewer reads only
// for an entry with no audioPath.
const transcript = {
  version: "transcript.words.v1",
  media: { src: "m1.opus", durationMs: 10_000 },
  speakers: [{ id: "ana", label: "Ana" }],
  segments: [{ id: "s1", speaker: "ana", startMs: 0, endMs: 2000, text: "Layout check.", words: [] }],
};

let app: ReturnType<typeof mount> | undefined;
let host: HTMLDivElement;
const originalUrl = location.href;

function stubOperator(options: { admin: boolean; setupOk: boolean; transcript?: boolean }) {
  vi.stubGlobal("OC", { isUserAdmin: () => options.admin });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), location.href).pathname;
    if (path === "/operator/status") return Response.json({ ok: true, recordings_access: { ok: true, setup: [] } });
    if (path === "/operator/setup") {
      return Response.json(options.setupOk
        ? { ok: true, state: "ready", mode: "direct_shares", recording_state: "needs_action", features: { summaries: false, insights: false } }
        : { ok: false, state: "unconfigured", mode: "", cause: "no_service_account", recording_state: "needs_action", features: { summaries: false, insights: false } });
    }
    if (path.endsWith("/catalog.json")) {
      // A constructed Response has no url, and the catalog resolves its
      // asset paths against it.
      const response = Response.json(options.transcript
        ? { ...catalog, meetings: catalog.meetings.map((m) => (m.id === "m1" ? { id: m.id, title: m.title, dateLabel: m.dateLabel, artifactPath: "./m1" } : m)) }
        : catalog);
      Object.defineProperty(response, "url", { value: new URL(path, location.href).toString() });
      return response;
    }
    if (options.transcript && path.endsWith("/m1/transcript.words.v1.json")) return Response.json(transcript);
    if (path === "/operator/settings/workflows") return Response.json([]);
    if (path === "/operator/storage/retention") return Response.json({ revision: 1 });
    return new Response(null, { status: 404 });
  }));
}

beforeEach(() => {
  Object.assign(window, { __CASSINI_CONFIG__: { operatorBasePath: "/operator" } });
  history.replaceState({}, "", location.pathname + location.search);
  host = document.createElement("div");
  host.style.cssText = `position:fixed;top:0;left:0;right:0;height:${HEIGHT}px`;
  document.body.append(host);
});

afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  host.remove();
  history.replaceState({}, "", originalUrl);
  delete (window as Window & { __CASSINI_CONFIG__?: unknown }).__CASSINI_CONFIG__;
  vi.unstubAllGlobals();
});

const recordingWarning = () => page.getByText(get(LL).app.shell.setup_notice.title_recording(), { exact: false });
// Under a setup notice the recording warning is held back (storage is one of
// the checks it summarises), so the strip on show is the notice itself.
const strip = (setupOk: boolean) =>
  setupOk ? recordingWarning() : page.getByText(get(LL).app.shell.setup_notice.title_failing(), { exact: false });

for (const scenario of [
  { name: "a reader with no operator tab", admin: false, setupOk: true },
  { name: "a reader under the setup notice", admin: false, setupOk: false },
  { name: "an administrator", admin: true, setupOk: true },
]) {
  it(`keeps the selection bar inside the frame under the recording warning, for ${scenario.name}`, async () => {
    stubOperator(scenario);
    app = mount(App, { target: host });
    await expect.element(strip(scenario.setupOk)).toBeVisible();
    if (!scenario.setupOk) await expect.element(recordingWarning()).not.toBeInTheDocument();
    await page.getByRole("checkbox", { name: "Select Layout fixture", exact: true }).click();
    await expect.poll(() => host.querySelector(".selection-dock")).not.toBeNull();

    const frame = host.getBoundingClientRect();
    const dockElement = host.querySelector<HTMLElement>(".selection-dock")!;
    const dock = dockElement.getBoundingClientRect();
    expect(dock.height).toBeGreaterThan(0);
    expect(dock.bottom).toBeLessThanOrEqual(frame.bottom + 0.5);
    // The browse surface as a whole, not only the bar: nothing of it is clipped.
    const root = dockElement.closest<HTMLElement>(".cassini-root")!.getBoundingClientRect();
    expect(root.bottom).toBeLessThanOrEqual(frame.bottom + 0.5);

    // The warning is themed: it paints an opaque surface, not Nextcloud's
    // wallpaper through a transparent box.
    const shown = strip(scenario.setupOk).element() as HTMLElement;
    expect(shown.closest("[data-theme]")).not.toBeNull();
    let painted: HTMLElement | null = shown;
    while (painted && getComputedStyle(painted).backgroundColor === "rgba(0, 0, 0, 0)") painted = painted.parentElement;
    expect(painted && host.contains(painted)).toBe(true);

    const openSetup = page.getByRole("button", { name: get(LL).app.shell.setup_notice.open_doctor({ place: operatorPlace("doctor") }) });
    if (!scenario.admin) {
      await expect.element(openSetup).not.toBeInTheDocument();
      return;
    }
    // An administrator's route still lands on the operator surface, and the
    // warning stays above it.
    await openSetup.click();
    await expect.poll(() => host.querySelector(".cassini-shell-scroll")).not.toBeNull();
    expect(dockElement.closest(".cassini-shell-hidden")).not.toBeNull();
    await expect.element(recordingWarning()).toBeVisible();
    const operator = host.querySelector<HTMLElement>(".cassini-shell-scroll")!.getBoundingClientRect();
    expect(operator.height).toBeGreaterThan(0);
    expect(operator.bottom).toBeLessThanOrEqual(frame.bottom + 0.5);
  });
}

// The demo (Dec 2026): a meeting opened under the recording warning ran its
// sheet — and the player pinned to the sheet's foot — past the frame.
it("keeps an open meeting inside the frame under the recording warning", async () => {
  stubOperator({ admin: false, setupOk: true, transcript: true });
  app = mount(App, { target: host });
  await expect.element(recordingWarning()).toBeVisible();
  await page.getByText("Layout fixture", { exact: true }).click();
  await expect.poll(() => host.querySelector(".meeting-sheet")).not.toBeNull();
  // The player is what ran past the frame, so it is measured too: a sheet
  // that fits says nothing about a player that overflows it.
  await expect.poll(() => host.querySelector(".mv-player-bar")).not.toBeNull();
  const frame = host.getBoundingClientRect();
  const sheet = host.querySelector<HTMLElement>(".meeting-sheet")!.getBoundingClientRect();
  const player = host.querySelector<HTMLElement>(".mv-player-bar")!.getBoundingClientRect();
  expect(sheet.height).toBeGreaterThan(0);
  expect(sheet.bottom).toBeLessThanOrEqual(frame.bottom + 0.5);
  expect(player.height).toBeGreaterThan(0);
  expect(player.bottom).toBeLessThanOrEqual(frame.bottom + 0.5);
});
