import { flushSync, mount, unmount } from "svelte";
import { createClassComponent } from "svelte/legacy";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import TopicSuggestionsSettings from "./TopicSuggestionsSettings.svelte";
import { OperatorClient } from "./operator/client";
import type { SpeechModel, SpeechModelInventory, TopicSettingsStatus } from "./operator/types";
import { TOPIC_SUGGESTIONS_MODEL_ID } from "./speechModels";
import { get } from "svelte/store";
import { LL, useFormatLocale, useLocale } from "cassini-viewer/i18n";
// The dictionaries every language is read from, to swap one for a marked copy.
import { loadedLocales } from "../../cassini-viewer/src/i18n/i18n-util";
import "./app.css";
// For the styles every Settings card takes from the page around it.
import "./Settings.svelte";

const embedder = (ready: boolean): SpeechModel => ({
  id: TOPIC_SUGGESTIONS_MODEL_ID, kind: "embedding", name: "EmbeddingGemma 2 (text) — int8", description: "Multilingual text embeddings",
  revision: "e".repeat(64), download_bytes: 288733465, installed_bytes: 318909106, installed: ready, ready, device: "cpu", runtime_supported: true,
});
const inventory = (ready: boolean): SpeechModelInventory => ({ models: [embedder(ready)], jobs: [], downloads_allowed: true, device: "cpu" });

function status(over: Partial<TopicSettingsStatus> = {}): TopicSettingsStatus {
  return {
    enabled: false, threads: 0, available: true, ready: false, scorerVersion: 1,
    counts: {}, unavailable: {}, oldestWaitingSeconds: 0, blocked: [], vectorsBytes: 0, estimateSecondsPerMeeting: 25, worker: {}, audit: [],
    ...over,
  };
}

let current = status();
// The operator's topic suggestions are locked (`topics-preview off`).
let locked = false;
// What the operator answers a status read or a change with, when not 200.
let statusFails = 0;
let changeFails: { status: number; error: string } | null = null;
// Set, the operator answers nothing until it resolves.
let held: Promise<void> | null = null;
let requests: { method: string; path: string; body: unknown }[] = [];
let app: ReturnType<typeof mount> | undefined;
let legacy: ReturnType<typeof createClassComponent> | undefined;
let host: HTMLDivElement;

const statusReads = () => requests.filter((r) => r.method === "GET" && r.path === "/settings/topics").length;

beforeEach(() => {
  current = status();
  locked = false;
  statusFails = 0;
  changeFails = null;
  held = null;
  requests = [];
  host = document.createElement("div");
  // The page every Settings card sits in.
  host.className = "op-settings";
  document.body.append(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), location.href).pathname.replace(/^\/operator/, "");
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    requests.push({ method, path, body });
    if (held) await held;
    if (locked && path.startsWith("/settings/topics")) return new Response("404 page not found\n", { status: 404 });
    if (method !== "GET" && changeFails) return Response.json({ error: changeFails.error }, { status: changeFails.status });
    if (path === "/settings/topics" && method === "GET" && statusFails) return new Response("", { status: statusFails });
    if (path === "/settings/topics" && method === "PUT") {
      if (!current.ready) return Response.json({ error: "Install the topic suggestions model first." }, { status: 409 });
      current = { ...current, enabled: body.enabled };
    }
    if (path === "/settings/topics/backfill") {
      current = { ...current, backfillSince: body.limit ? current.backfillSince : body.since ?? "all", counts: { ...current.counts, queued: body.limit || 12 } };
      return Response.json({ queued: body.limit || 12, estimateSeconds: (body.limit || 12) * 10 });
    }
    if (path === "/settings/topics/retry") {
      current = { ...current, blocked: [], counts: { ...current.counts, blocked: 0, queued: (current.counts.queued ?? 0) + 1 } };
      return Response.json({ retried: 1 });
    }
    return Response.json(current);
  }));
});

afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  legacy?.$destroy();
  legacy = undefined;
  host.remove();
  vi.unstubAllGlobals();
});

function mountCard(ready: boolean, inv: SpeechModelInventory = inventory(ready), refreshMs = 0) {
  app = mount(TopicSuggestionsSettings, { target: host, props: { client: new OperatorClient("/operator"), inventory: inv, refreshMs } });
}

const toggleSwitch = () => page.getByRole("checkbox", { name: "Suggest topics after each meeting" });
const settle = (ms = 60) => new Promise((resolve) => setTimeout(resolve, ms));
// The colour a theme variable paints text with.
function themeColor(variable: string): string {
  const probe = document.createElement("span");
  probe.style.color = `var(${variable})`;
  host.append(probe);
  const color = getComputedStyle(probe).color;
  probe.remove();
  return color;
}
const preview_note = () => get(LL).app.settings.topic_suggestions.preview_note();

describe("topic suggestions in Settings", () => {
  it("is marked as a preview, with the note before the switch", async () => {
    mountCard(false);
    await expect.element(page.getByRole("heading", { name: /Topic suggestions/ })).toHaveTextContent("Topic suggestions (optional) Preview");
    await expect.element(page.getByText(preview_note())).toBeVisible();
  });

  it("keeps the switch off until the model is ready", async () => {
    mountCard(false);
    await expect.element(toggleSwitch()).toBeDisabled();
    await expect.element(page.getByText("Download the model and let its check pass first.")).toBeVisible();
    expect(requests.some((r) => r.method === "PUT")).toBe(false);
  });

  it("switches on, checks past meetings from a date and shows the work counts", async () => {
    current = status({ ready: true, counts: { done: 3 } });
    mountCard(true);
    const toggle = toggleSwitch();
    await expect.element(toggle).toBeEnabled();
    await toggle.click();
    await expect.element(toggle).toBeChecked();
    expect(requests.find((r) => r.method === "PUT")?.body).toEqual({ enabled: true });
    await expect.element(page.getByText(/Use Check past meetings to include earlier meetings/)).toBeVisible();

    // The date field is named by the label people see beside it.
    const from = page.getByLabelText("Recorded on or after", { exact: true });
    expect(from.element().getAttribute("aria-label")).toBeNull();
    await expect.element(page.getByRole("option", { name: "The 10 most recent meetings not checked yet", exact: true })).toBeInTheDocument();
    await from.fill("2026-06-01");
    await page.getByRole("button", { name: "Check past meetings" }).click();
    await expect.element(page.getByText(`Queued 10 past meetings. The meetings waiting now take about 2 minutes of this server's CPU time.`)).toBeVisible();
    expect(requests.find((r) => r.path === "/settings/topics/backfill")?.body).toEqual({ since: "2026-06-01", limit: 10 });
    await page.getByLabelText("How many").selectOptions("0");
    await page.getByRole("button", { name: "Check past meetings" }).click();
    // The date reads as a date, not as the operator stores it.
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent("Checked 3 meetings · 12 meetings waiting. Meetings recorded since 1 Jun 2026 are included.");
    expect(host.textContent).not.toContain("2026-06-01");
    expect(host.textContent).not.toContain("Batch");
    // The two fields are labelled in the size of the lines around them.
    const label = getComputedStyle(page.getByText("How many").element());
    expect(label.fontSize).toBe(getComputedStyle(page.getByTestId("topic-counts").element()).fontSize);
    expect(label.fontSize).toBe("12.5px");
  });

  it("says that it is loading until the operator answers", async () => {
    let answer = () => {};
    held = new Promise<void>((resolve) => (answer = resolve));
    mountCard(false);
    await expect.element(page.getByText("Loading the topic suggestions status…")).toBeVisible();
    expect(toggleSwitch().query()).toBeNull();
    answer();
    await expect.element(toggleSwitch()).toBeVisible();
    expect(page.getByText(/Loading the topic suggestions status/).query()).toBeNull();
  });

  it("gives every count its noun, and the reason a meeting could not be checked", async () => {
    current = status({ ready: true, enabled: true });
    mountCard(true);
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent("Checked 0 meetings. Use Check past meetings to include earlier meetings.");
    await unmount(app!);

    current = status({
      ready: true, enabled: true, backfillSince: "all", vectorsBytes: 3 * 1024 * 1024,
      counts: { done: 1, queued: 2, running: 1, unavailable: 3, blocked: 1 },
      unavailable: { "no-transcript": 2, "transcript-has-no-words": 1 },
      blocked: [{ meeting: "abc.opus", reason: "failed", error: "onnx runtime crashed" }],
    });
    mountCard(true);
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent(
      "Checked 1 meeting · 3 meetings waiting · 4 meetings could not be checked (no transcript, the transcript is empty, checking failed). Past meetings are included.");
    await expect.element(page.getByText("Topic suggestions use 3.0 MiB of this server's storage.")).toBeVisible();
    await expect.element(page.getByText(`Checking a 30-minute meeting uses about 25 seconds of this server's CPU time.`)).toBeVisible();
  });

  it("words the CPU time in the language of its sentence when dates follow another locale", async () => {
    useFormatLocale(["de-DE"]);
    try {
      current = status({ ready: true, enabled: true });
      mountCard(true);
      await expect.element(page.getByText(`Checking a 30-minute meeting uses about 25 seconds of this server's CPU time.`)).toBeVisible();
    } finally {
      useFormatLocale([]);
    }
  });

  it("keeps the CPU time's units in the language its sentence falls back to", async () => {
    // A German reader whose translation leaves the sentence blank reads it in
    // English, units included.
    useLocale(["de"]);
    try {
      current = status({ ready: true, enabled: true });
      mountCard(true);
      await expect.element(page.getByTestId("topic-cost")).toHaveTextContent("Checking a 30-minute meeting uses about 25 seconds of this server's CPU time.");
    } finally {
      useLocale(["en"]);
    }
  });

  it("lists blocked meetings and retries them", async () => {
    current = status({ ready: true, enabled: true, counts: { done: 1, blocked: 1 }, blocked: [{ meeting: "abc.opus", reason: "failed", error: "onnx runtime crashed" }] });
    mountCard(true);
    await expect.element(page.getByText("1 meeting could not be checked after several tries:")).toBeVisible();
    // Counted as the viewer's coverage line counts it.
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent(/^Checked 1 meeting · 1 meeting could not be checked \(checking failed\)\./);
    await expect.element(page.getByText("onnx runtime crashed", { exact: false })).toBeVisible();
    await page.getByRole("button", { name: "Retry" }).click();
    await expect.element(page.getByText(/after several tries/)).not.toBeInTheDocument();
    expect(requests.some((r) => r.path === "/settings/topics/retry" && r.method === "POST")).toBe(true);
  });

  it("says how many blocked meetings it does not list", async () => {
    const blocked = Array.from({ length: 8 }, (_, i) => ({ meeting: `m${i}.opus`, reason: "failed", error: "timed out" }));
    current = status({ ready: true, enabled: true, counts: { blocked: 8 }, blocked });
    mountCard(true);
    await expect.element(page.getByText("8 meetings could not be checked after several tries:")).toBeVisible();
    expect(host.querySelectorAll(".topics-blocked li code")).toHaveLength(5);
    await expect.element(page.getByText("and 3 more meetings")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Retry all 8 meetings" })).toBeVisible();
  });

  it("says why it is paused when the model's check failed", async () => {
    current = status({ ready: false, enabled: true, reason: "model-fault" });
    mountCard(false);
    const paused = page.getByText("Paused: the model's check failed. Check it again above.");
    await expect.element(paused).toBeVisible();
    // A line of the card, in the size of its other lines and marked as a warning.
    const style = getComputedStyle(paused.element());
    expect(style.fontSize).toBe("12.5px");
    expect(style.color).toBe(themeColor("--color-warning"));
  });

  it("says why the whole worker waits", async () => {
    current = status({ ready: true, enabled: true, worker: { paused: "archive-unavailable" } });
    mountCard(true);
    const paused = page.getByText("Paused: Nextcloud does not answer for the recordings folder. Cassini tries again on its own within 15 minutes; no meeting counts as failed meanwhile.");
    await expect.element(paused).toBeVisible();
    expect(getComputedStyle(paused.element()).color).toBe(themeColor("--color-warning"));
    await unmount(app!);

    // The same wait in the status reason reads the same.
    current = status({ ready: true, enabled: true, reason: "definitions-failed" });
    mountCard(true);
    await expect.element(page.getByText("Paused: the model could not read the topic definitions. Cassini tries again on its own within 15 minutes; no meeting counts as failed meanwhile.")).toBeVisible();
  });

  it("names what failed while the whole worker waits", async () => {
    current = status({
      ready: true, enabled: true, reason: "archive-unavailable",
      worker: {
        hold: { reason: "archive-unavailable", cause: "PROPFIND recordings: 503 Service Unavailable" },
        lastError: "archive-unavailable: PROPFIND recordings: 503 Service Unavailable; no meeting is read until this is over, and no attempt is used",
      },
    });
    mountCard(true);
    await expect.element(page.getByText(/^Paused: Nextcloud does not answer for the recordings folder/)).toBeVisible();
    await expect.element(page.getByTestId("topic-hold-cause")).toHaveTextContent("What failed: PROPFIND recordings: 503 Service Unavailable");
    // The operator's English last error is for logs: the wait is said once, in words.
    expect(page.getByTestId("topic-problems").query()).toBeNull();
    expect(page.getByTestId("topic-last-error").query()).toBeNull();
    expect(host.textContent).not.toContain("archive-unavailable");
    expect(host.textContent).not.toContain("no meeting is read until this is over");
    await unmount(app!);

    // The hold alone, without the status reason, reads the same.
    current = status({ ready: true, enabled: true, worker: { hold: { reason: "definitions-failed", cause: "embed definitions: timeout" } } });
    mountCard(true);
    await expect.element(page.getByText(/^Paused: the model could not read the topic definitions/)).toBeVisible();
    await expect.element(page.getByTestId("topic-hold-cause")).toHaveTextContent("What failed: embed definitions: timeout");
  });

  it("does not show a wait that ran out as paused", async () => {
    // The hold ran out: the operator leaves hold and the status reason out,
    // and worker.paused still names the wait until the worker's next pass.
    current = status({ ready: true, enabled: true, worker: { paused: "archive-unavailable", problems: [] } });
    mountCard(true);
    await expect.element(page.getByText("Suggest topics after each meeting")).toBeVisible();
    expect(host.textContent).not.toContain("Paused");
    expect(page.getByTestId("topic-hold-cause").query()).toBeNull();
  });

  it("takes a worker's wait from worker.hold, not from a status reason without it", async () => {
    // A status that names the worker's wait as its reason but sends no hold
    // beside it says the wait is over.
    current = status({ ready: true, enabled: true, reason: "archive-unavailable", worker: { problems: [] } });
    mountCard(true);
    await expect.element(page.getByText("Suggest topics after each meeting")).toBeVisible();
    expect(host.textContent).not.toContain("Paused");
    await unmount(app!);
    // The model's own reason needs no hold.
    current = status({ ready: false, enabled: true, reason: "model-unavailable", worker: { problems: [] } });
    mountCard(true);
    await expect.element(page.getByText(/^Paused until the model is installed/)).toBeVisible();
  });

  it("lists each problem the worker reports on its own line", async () => {
    current = status({
      ready: true, enabled: true,
      worker: {
        problems: [
          "Rescore failed: database is locked.",
          "A definition is too long for the model, so these topics are not suggested until it is shortened: Budget; Hiring.",
        ],
        lastError: "rescore: database is locked; a definition is too long for the model",
      },
    });
    mountCard(true);
    const problems = page.getByTestId("topic-problems");
    await expect.element(problems).toHaveTextContent("2 problems while checking meetings:");
    // Each sentence as the operator wrote it, even with a "; " inside.
    expect([...problems.element().querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "Rescore failed: database is locked.",
      "A definition is too long for the model, so these topics are not suggested until it is shortened: Budget; Hiring.",
    ]);
    expect(page.getByTestId("topic-last-error").query()).toBeNull();
    await unmount(app!);

    current = status({ ready: true, enabled: true, worker: { problems: ["Rescore failed: database is locked."] } });
    mountCard(true);
    await expect.element(page.getByTestId("topic-problems")).toHaveTextContent("A problem while checking meetings:");
  });

  it("shows an older operator's last error as it came", async () => {
    current = status({
      ready: true, enabled: true, worker: { paused: "archive-unavailable", lastError: "rescore: database is locked; fit topic gates: no vectors" },
    });
    mountCard(true);
    // The wait an older operator names in worker.paused still shows.
    await expect.element(page.getByText(/^Paused: Nextcloud does not answer for the recordings folder/)).toBeVisible();
    await expect.element(page.getByTestId("topic-last-error")).toHaveTextContent("Last error while checking meetings: rescore: database is locked; fit topic gates: no vectors");
    expect(page.getByTestId("topic-problems").query()).toBeNull();
    expect(page.getByTestId("topic-hold-cause").query()).toBeNull();
  });

  it("does not repeat as a problem the wait the Paused line shows", async () => {
    // The model's wait shows as the model's Paused line, with its cause.
    current = status({
      ready: false, enabled: true, reason: "model-unavailable",
      worker: {
        hold: { reason: "model-unavailable", cause: "model file missing" },
        lastError: "model-unavailable: model file missing; no meeting is read until this is over, and no attempt is used",
      },
    });
    mountCard(false);
    await expect.element(page.getByText("Paused until the model is installed and checked.")).toBeVisible();
    await expect.element(page.getByTestId("topic-hold-cause")).toHaveTextContent("What failed: model file missing");
    expect(page.getByTestId("topic-problems").query()).toBeNull();
    expect(page.getByTestId("topic-last-error").query()).toBeNull();
    await unmount(app!);

    // Another problem next to the wait still shows.
    current = status({
      ready: true, enabled: true, reason: "definitions-failed",
      worker: {
        hold: { reason: "definitions-failed", cause: "embed definitions: timeout" },
        problems: ["Rescore failed: database is locked."],
        lastError: "definitions-failed: embed definitions: timeout; no meeting is read until this is over, and no attempt is used; rescore: database is locked",
      },
    });
    mountCard(true);
    await expect.element(page.getByText(/^Paused: the model could not read the topic definitions/)).toBeVisible();
    expect([...host.querySelectorAll("[data-testid=topic-problems] li")].map((li) => li.textContent)).toEqual(["Rescore failed: database is locked."]);
  });

  it("does not repeat an older operator's record of the wait the Paused line shows", async () => {
    // An older operator sends neither hold nor problems: it names the wait in
    // worker.paused and records its start as the last error.
    current = status({
      ready: true, enabled: true,
      worker: {
        paused: "archive-unavailable",
        lastError: "archive-unavailable: 503 Service Unavailable; no meeting is read until this is over, and no attempt is used",
      },
    });
    mountCard(true);
    await expect.element(page.getByText(/^Paused: Nextcloud does not answer for the recordings folder/)).toBeVisible();
    expect(page.getByTestId("topic-last-error").query()).toBeNull();
    expect(host.textContent).not.toContain("no meeting is read until this is over");
    await unmount(app!);

    // The model's wait, from an older operator, likewise.
    current = status({
      ready: false, enabled: true, reason: "model-unavailable",
      worker: {
        paused: "model-unavailable",
        lastError: "model-unavailable: model file missing; no meeting is read until this is over, and no attempt is used",
      },
    });
    mountCard(false);
    await expect.element(page.getByText("Paused until the model is installed and checked.")).toBeVisible();
    expect(page.getByTestId("topic-last-error").query()).toBeNull();
  });

  it("reads a hold without a cause and skips problems that are not text", async () => {
    current = status({
      ready: true, enabled: true,
      worker: { hold: { reason: "archive-unavailable" }, problems: [42, "", "Rescore failed: database is locked."] as unknown as string[] },
    });
    mountCard(true);
    await expect.element(page.getByText(/^Paused: Nextcloud does not answer for the recordings folder/)).toBeVisible();
    expect(page.getByTestId("topic-hold-cause").query()).toBeNull();
    expect([...host.querySelectorAll("[data-testid=topic-problems] li")].map((li) => li.textContent)).toEqual(["Rescore failed: database is locked."]);
  });

  it("says that this server cannot run the model, instead of asking for a download", async () => {
    const inv = inventory(false);
    inv.models[0].runtime_supported = false;
    mountCard(false, inv);
    await expect.element(toggleSwitch()).toBeDisabled();
    await expect.element(page.getByText(/This server's Cassini build cannot run this model, so topic suggestions cannot work here/)).toBeVisible();
    expect(host.textContent).not.toMatch(/download this model|Download the model/i);
    expect(page.getByRole("button", { name: "Download" }).query()).toBeNull();
  });

  it("says that this server cannot run the model when suggestions were on already", async () => {
    current = status({ enabled: true, reason: "model-unavailable" });
    const inv = inventory(false);
    inv.models[0].runtime_supported = false;
    mountCard(false, inv);
    await expect.element(page.getByText("Paused: this server's Cassini build cannot run the model.")).toBeVisible();
    expect(host.textContent).not.toContain("Paused until the model is installed and checked.");
    // It can still be switched off.
    await expect.element(toggleSwitch()).toBeEnabled();
  });
});

describe("topic suggestions when a request fails", () => {
  it("puts the switch back where the server has it when switching on is refused", async () => {
    current = status({ ready: true });
    mountCard(true);
    const toggle = toggleSwitch();
    await expect.element(toggle).toBeEnabled();
    // The model lost its check since the card last asked.
    current = { ...current, ready: false };
    await toggle.click();
    const alert = page.getByRole("alert");
    await expect.element(alert).toHaveTextContent("Install the topic suggestions model first.");
    await expect.element(toggle).not.toBeChecked();
    // The refusal is read again, so the card shows why: the model is not ready.
    await expect.element(toggle).toBeDisabled();
    await expect.element(page.getByText("Download the model and let its check pass first.")).toBeVisible();
    // The box Settings shows a refused save in.
    const style = getComputedStyle(alert.element());
    expect(style.color).toBe(themeColor("--color-error"));
    expect(style.fontSize).toBe("12.5px");
    expect(style.borderTopStyle).toBe("solid");
  });

  it("keeps the switch on when switching off fails", async () => {
    current = status({ ready: true, enabled: true });
    mountCard(true);
    const toggle = toggleSwitch();
    await expect.element(toggle).toBeChecked();
    changeFails = { status: 502, error: "" };
    await toggle.click();
    await expect.element(page.getByRole("alert")).toBeVisible();
    await expect.element(toggle).toBeChecked();
    await expect.element(toggle).toBeEnabled();

    // The next change that works takes the message away.
    changeFails = null;
    await toggle.click();
    await expect.element(toggle).not.toBeChecked();
    expect(page.getByRole("alert").query()).toBeNull();
  });

  it("drops a failed refresh's message at the next one that works", async () => {
    current = status({ ready: true, enabled: true, counts: { done: 2 } });
    mountCard(true, inventory(true), 30);
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent("Checked 2 meetings");
    statusFails = 502;
    const failed = page.getByText("Cannot refresh the topic suggestions status: the server answered 502.");
    await expect.element(failed).toBeVisible();
    expect(failed.element().getAttribute("role")).toBe("status");
    expect(getComputedStyle(failed.element()).color).toBe(themeColor("--color-warning"));
    // What it last read stays on the card meanwhile.
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent("Checked 2 meetings");

    statusFails = 0;
    current = { ...current, counts: { done: 3 } };
    await expect.element(page.getByTestId("topic-counts")).toHaveTextContent("Checked 3 meetings");
    await expect.element(failed).not.toBeInTheDocument();
  });

  it("tries again on its own when the first read fails", async () => {
    statusFails = 502;
    mountCard(false, inventory(false), 30);
    // Nothing has been read yet, so there is nothing to refresh.
    await expect.element(page.getByText("Cannot read the topic suggestions status: the server answered 502.")).toBeVisible();
    expect(page.getByText(/Cannot refresh/).query()).toBeNull();
    statusFails = 0;
    await expect.element(toggleSwitch()).toBeVisible();
    expect(page.getByText(/Cannot read/).query()).toBeNull();
  });

  it("keeps the switch on when switching on works but the read after it fails", async () => {
    current = status({ ready: true });
    mountCard(true);
    const toggle = toggleSwitch();
    await expect.element(toggle).toBeEnabled();
    statusFails = 502;
    await toggle.click();
    await expect.element(page.getByText("Cannot refresh the topic suggestions status: the server answered 502.")).toBeVisible();
    expect(current.enabled).toBe(true);
    expect(page.getByRole("alert").query()).toBeNull();
    await expect.element(toggle).toBeChecked();
  });

  it("marks a failed download in the model's row as a warning", async () => {
    const model = embedder(false);
    const job = { id: "j1", model: model.id, revision: model.revision, device: "cpu", state: "failed", error: "disk full", updated_at: "now", progress: { phase: "failed", completed_bytes: 5, total_bytes: 10, reused_bytes: 0 } };
    mountCard(false, { ...inventory(false), jobs: [job] });
    const failed = page.getByText("disk full");
    await expect.element(failed).toBeVisible();
    const style = getComputedStyle(failed.element());
    expect(style.color).toBe(themeColor("--color-warning"));
    expect(style.fontSize).toBe("12.5px");
    await expect.element(page.getByRole("button", { name: "Retry" })).toBeVisible();
  });
});

describe("topic suggestions while the panel polls its models", () => {
  function mountPolled(ready: boolean) {
    legacy = createClassComponent({ component: TopicSuggestionsSettings, target: host, props: { client: new OperatorClient("/operator"), inventory: inventory(ready), refreshMs: 0 } });
  }

  it("does not ask for the status again for an inventory that says the same", async () => {
    mountPolled(false);
    await expect.element(toggleSwitch()).toBeVisible();
    expect(statusReads()).toBe(1);
    // The panel replaces the inventory with a new object every two seconds.
    for (let i = 0; i < 10; i++) {
      legacy!.$set({ inventory: inventory(false) });
      await settle(5);
    }
    await settle();
    expect(statusReads()).toBe(1);
  });

  it("asks again when the model becomes ready", async () => {
    mountPolled(false);
    await expect.element(toggleSwitch()).toBeDisabled();
    current = status({ ready: true });
    legacy!.$set({ inventory: inventory(true) });
    await expect.element(toggleSwitch()).toBeEnabled();
    expect(statusReads()).toBe(2);
  });

  it("asks the panel to read the models again after a download starts", async () => {
    mountPolled(false);
    const refreshes = vi.fn();
    legacy!.$on("refresh", refreshes);
    await page.getByRole("button", { name: "Download" }).click();
    await expect.poll(() => refreshes.mock.calls.length).toBe(1);
    expect(requests.some((r) => r.method === "POST" && r.path === "/settings/models/install")).toBe(true);
  });

  it("stops asking once the operator no longer lists the model", async () => {
    legacy = createClassComponent({ component: TopicSuggestionsSettings, target: host, props: { client: new OperatorClient("/operator"), inventory: inventory(false), refreshMs: 20 } });
    await expect.poll(statusReads).toBeGreaterThan(1);
    legacy.$set({ inventory: { models: [], jobs: [], downloads_allowed: true, device: "cpu" } });
    await settle(30);
    const asked = statusReads();
    await settle(100);
    expect(statusReads()).toBe(asked);
  });
});

describe("topic suggestions while the preview is locked", () => {
  it("shows no card and asks nothing when the operator lists no model", async () => {
    locked = true;
    // The card asks for the status in the same update that mounts it, so
    // once that update is flushed a read it was going to make has been made.
    const client = new OperatorClient("/operator");
    const read = vi.spyOn(client, "getTopicSettings");
    app = mount(TopicSuggestionsSettings, { target: host, props: { client, inventory: { models: [], jobs: [], downloads_allowed: true, device: "cpu" }, refreshMs: 0 } });
    flushSync();
    expect(host.textContent?.trim()).toBe("");
    expect(read).not.toHaveBeenCalled();
    expect(requests).toEqual([]);
    await unmount(app);

    // The same flush is enough to see the read when the model is listed.
    app = mount(TopicSuggestionsSettings, { target: host, props: { client, inventory: inventory(false), refreshMs: 0 } });
    flushSync();
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("shows no card when the operator answers 404, and the card once unlocked", async () => {
    locked = true;
    mountCard(true);
    await expect.poll(() => requests.some((r) => r.path === "/settings/topics")).toBe(true);
    await expect.element(page.getByRole("heading", { name: /Topic suggestions/ })).not.toBeInTheDocument();
    expect(page.getByText(preview_note()).query()).toBeNull();
    await unmount(app!);
    app = undefined;

    locked = false;
    current = status({ ready: true });
    mountCard(true);
    await expect.element(page.getByRole("heading", { name: /Topic suggestions/ })).toBeVisible();
    await expect.element(toggleSwitch()).toBeEnabled();
  });
});

describe("topic suggestions in another language", () => {
  // Every string of a stand-in language wrapped in ⟦…⟧, so a word the card
  // writes itself, outside the dictionary, shows unwrapped.
  const wrap = (value: unknown): unknown => typeof value === "string" ? `⟦${value}⟧`
    : value && typeof value === "object" ? Object.fromEntries(Object.entries(value).map(([k, v]) => [k, wrap(v)]))
    : value;
  const original = loadedLocales.hr;
  beforeEach(() => {
    loadedLocales.hr = wrap(loadedLocales.en) as typeof original;
    useLocale(["hr"]);
  });
  afterEach(() => {
    loadedLocales.hr = original;
    useLocale(["en"]);
  });

  // What the operator sends as it is: the model's name, meeting files and errors.
  const data = ["EmbeddingGemma 2 (text) — int8", "abc.opus", "onnx runtime crashed", "embed definitions: timeout", "Rescore failed: database is locked.", "rescore: database is locked"];
  function unwrapped(): string[] {
    const left: string[] = [];
    const walker = document.createTreeWalker(host, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      // The Preview badge belongs to the viewer's words.
      if (node.parentElement?.closest(".preview-badge")) continue;
      let text = node.textContent ?? "";
      // Wrapped strings nest where one fills another's placeholder.
      for (let prev = ""; prev !== text;) { prev = text; text = text.replace(/⟦[^⟦⟧]*⟧/g, ""); }
      for (const d of data) text = text.split(d).join("");
      if (/[A-Za-z]/.test(text)) left.push(text.trim());
    }
    return left;
  }

  it("takes every word of the card from the dictionary", async () => {
    // Not downloaded yet.
    mountCard(false);
    await expect.element(toggleSwitch()).toBeVisible();
    expect(unwrapped()).toEqual([]);
    await unmount(app!);

    // Switched on, with counts, a wait, a problem and meetings that failed.
    current = status({
      ready: true, enabled: true, backfillSince: "2026-06-01", vectorsBytes: 3 * 1024 * 1024, reason: "definitions-failed",
      counts: { done: 1, queued: 2, unavailable: 2, blocked: 6 }, unavailable: { "no-transcript": 1, "some-new-reason": 1 },
      blocked: Array.from({ length: 6 }, () => ({ meeting: "abc.opus", reason: "failed", error: "onnx runtime crashed" })),
      worker: { hold: { reason: "definitions-failed", cause: "embed definitions: timeout" }, problems: ["Rescore failed: database is locked."] },
    });
    mountCard(true);
    await expect.element(page.getByTestId("topic-hold-cause")).toBeVisible();
    await page.getByRole("button", { name: /Check past meetings/ }).click();
    await expect.element(page.getByText(/Queued 10 past meetings/)).toBeVisible();
    expect(unwrapped()).toEqual([]);
    await unmount(app!);

    // An older operator's last error, and a refresh that fails.
    current = status({ ready: true, enabled: true, worker: { lastError: "rescore: database is locked" } });
    mountCard(true, inventory(true), 30);
    await expect.element(page.getByTestId("topic-last-error")).toBeVisible();
    statusFails = 502;
    await expect.element(page.getByText(/Cannot refresh/)).toBeVisible();
    expect(unwrapped()).toEqual([]);
    await unmount(app!);

    // A server that cannot run the model.
    statusFails = 0;
    const inv = inventory(false);
    inv.models[0].runtime_supported = false;
    current = status({ enabled: true, reason: "model-unavailable" });
    mountCard(false, inv);
    await expect.element(page.getByText(/Paused: this server's Cassini build cannot run the model/)).toBeVisible();
    expect(unwrapped()).toEqual([]);
  });

  it("keeps the translations of the words both model cards share", async () => {
    loadedLocales.hr = original;
    useLocale(["it"]);
    const inv = inventory(false);
    inv.models[0].installed = true;
    mountCard(false, inv);
    await expect.element(page.getByRole("heading", { name: /Topic suggestions/ })).toHaveTextContent("(facoltativo)");
    await expect.element(page.getByText("Installato: serve un controllo di esecuzione")).toBeVisible();
  });
});
