import { mount, unmount } from "svelte";
import { get } from "svelte/store";
import { afterEach, expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import ImportPanel from "./ImportPanel.svelte";
import { LL } from "../../i18n";
import { StaticCatalogProvider } from "../../viewer/dataProvider";
import type { DataProvider } from "../../viewer/dataProvider";
import type { ImportJobRecord } from "../../viewer/imports";
import type { ImportStatus } from "./importStatus";
import fixture from "../../../../spec/testdata/transcription-v1.json";

let app: ReturnType<typeof mount> | undefined;
let host: HTMLDivElement;
afterEach(async () => { if (app) await unmount(app); app = undefined; host?.remove(); localStorage.clear(); vi.restoreAllMocks(); });
function job(id: string, state: ImportJobRecord["state"]): ImportJobRecord {
 return { id, batchId: "b", createdBy: "alice", sourceName: `${id}.json`, stagedPath: `.CassiniImports/${id}.json`, state, stagingState: state === "upload_failed" ? "pending" : "present", sharing: { share: false }, createdAt: "", updatedAt: "", error: state === "upload_failed" ? "Upload did not complete. Add the file again to import it." : undefined };
}
function open(provider: DataProvider, opts: { open?: boolean; onStatus?: (status: ImportStatus) => void; openableIds?: Set<string>; onOpen?: (id: string) => void } = {}) {
 host = document.createElement("div"); document.body.append(host);
 app = mount(ImportPanel, {
  target: host,
  props: { dataProvider: provider, open: opts.open ?? true, openableIds: opts.openableIds ?? new Set() },
  events: {
   status: (event: CustomEvent<ImportStatus>) => opts.onStatus?.(event.detail),
   openMeeting: (event: CustomEvent<string>) => opts.onOpen?.(event.detail),
  },
 });
}
it("offers Retry only where the upload is still there, and removes attempts durably", async () => {
 let jobs = [job("partial", "upload_failed"), job("staged", "staged"), job("success", "done"), { ...job("swept", "failed"), stagingState: "removed" }];
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => jobs,
  retryImport: vi.fn(async () => {}),
  removeImport: vi.fn(async (id: string) => { jobs = jobs.filter((j) => j.id !== id); }),
 });
 open(provider);
 await expect.element(page.getByText("partial.json", { exact: true })).toBeVisible();
 const row = (name: string) => Array.from(host.querySelectorAll(".import-item")).find((r) => r.textContent?.includes(name))!;
 expect(row("partial.json").textContent).not.toContain("Retry");
 expect(row("swept.json").textContent).not.toContain("Retry");
 expect(row("staged.json").textContent).toContain("Retry");
 await page.getByRole("button", { name: "Remove" }).first().click();
 await expect.element(page.getByText("partial.json", { exact: true })).not.toBeInTheDocument();
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText("success.json", { exact: true })).toBeVisible();
 await expect.element(page.getByText("partial.json", { exact: true })).not.toBeInTheDocument();
});
it.each(["success", "failure"])("warns before leaving only during the local import (%s)", async (outcome) => {
 let finishUpload!: (path: string) => void;
 let finishHandoff!: () => void;
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [job("server", "validating")],
  stageImportUpload: () => new Promise<string>((resolve) => { finishUpload = resolve; }),
  startImports: vi.fn(async () => {
   await new Promise<void>((resolve) => { finishHandoff = resolve; });
   if (outcome === "failure") throw new Error("Could not start import");
   return [];
  }),
 });
 open(provider);
 const wouldWarn = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
 const transfer = new DataTransfer();
 transfer.items.add(new File([JSON.stringify(fixture)], "meeting.json"));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 const submit = page.getByRole("button", { name: "Import 1 meeting", exact: true });
 await expect.element(submit).toBeEnabled();
 expect(wouldWarn()).toBe(false);
 await submit.click();
 expect(wouldWarn()).toBe(true);
 finishUpload(".CassiniImports/meeting.json");
 await vi.waitFor(() => expect(provider.startImports).toHaveBeenCalled());
 expect(wouldWarn()).toBe(true);
 finishHandoff();
 await expect.poll(wouldWarn).toBe(false);
});

it("keeps staged imports recoverable when job submission fails and a new selection creates new uploads", async () => {
 let jobs: ImportJobRecord[] = [];
 let uploads = 0;
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => jobs,
  stageImportUpload: vi.fn(async () => { const j = job(`attempt-${++uploads}`, "staged"); jobs = [...jobs, j]; return j.stagedPath; }),
  startImports: vi.fn(async () => { throw new Error("Could not start import"); }),
  retryImport: vi.fn(async () => {}),
 });
 open(provider);
 async function addFile() {
  const transfer = new DataTransfer();
  transfer.items.add(new File([JSON.stringify(fixture)], "meeting.json", { type: "application/json" }));
  const input = host.querySelector('input[type="file"]') as HTMLInputElement;
  input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
  await page.getByRole("button", { name: "Import 1 meeting", exact: true }).click();
 }
 await addFile();
 await expect.element(page.getByText("attempt-1.json", { exact: true })).toBeVisible();
 await expect.element(page.getByText("Could not start import", { exact: true })).toBeVisible();
 await expect.element(page.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText("attempt-1.json", { exact: true })).toBeVisible();
 await addFile();
 await expect.element(page.getByText("attempt-2.json", { exact: true })).toBeVisible();
 expect(uploads).toBe(2);
});

it.each(["staged", "failed", "canceled"] as const)("polls a retried %s import through completion without reloading", async (initialState) => {
 let current = job("retry", initialState);
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: vi.fn(async () => [{ ...current }]),
  retryImport: vi.fn(async () => { current = { ...current, state: "queued" }; }),
 });
 open(provider);
 await page.getByRole("button", { name: "Retry", exact: true }).click();
 await expect.element(page.getByText("Waiting for the server…", { exact: true })).toBeVisible();
 // The server completes after the immediate post-Retry refresh. Only polling
 // can discover this transition; do not remount or navigate the workbench.
 current = { ...current, state: "done" };
 await expect.poll(() => host.querySelector(".import-item")?.textContent ?? "", { timeout: 6000 }).toContain("Imported");
 expect(host.querySelector(".import-item progress")).toBeNull();
});

it("says whether an import is queued behind the person's own or being worked on", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [
   { ...job("third", "queued"), queuePosition: 2 },
   { ...job("second", "queued"), queuePosition: 1 },
   job("first", "validating"),
  ],
 });
 open(provider);
 const row = async (name: string) => {
  await expect.element(page.getByText(`${name}.json`, { exact: true })).toBeVisible();
  return Array.from(host.querySelectorAll(".import-item")).find((item) => item.textContent?.includes(`${name}.json`))!;
 };
 const first = await row("first");
 expect(first.textContent).toContain("Checking…");
 expect(first.querySelector("progress")).not.toBeNull();
 const second = await row("second");
 expect(second.textContent).toContain("Queued · 1 import ahead");
 // A queued row is waiting, not working: no progress bar.
 expect(second.querySelector("progress")).toBeNull();
 expect((await row("third")).textContent).toContain("Queued · 2 imports ahead");
});

it("offers Cancel until the meeting is added and shared, not while it is indexed", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [job("sharing", "sharing"), job("indexing", "indexing")],
  cancelImport: vi.fn(async () => {}),
 });
 open(provider);
 await expect.element(page.getByRole("button", { name: "Cancel sharing.json" })).toBeVisible();
 await expect.element(page.getByText("indexing.json", { exact: true })).toBeVisible();
 expect(page.getByRole("button", { name: "Cancel indexing.json" }).elements()).toHaveLength(0);
});
it.each(["failed", "canceled"] as const)("explains recovery for %s CLI imports without offering web Retry", async (state) => {
 const cli = { ...job("cli", state), stagedPath: "local:/tmp/source.json", origin: "cli" as const, error: "CLI import failed" };
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [cli, job("browser", "failed")],
  retryImport: vi.fn(async () => {}),
 });
 open(provider);
 await expect.element(page.getByText("cli.json", { exact: true })).toBeVisible();
 const cliRow = Array.from(host.querySelectorAll(".import-item")).find((row) => row.textContent?.includes("cli.json"))!;
 // A plain line in the row; the operator's text only behind Details.
 expect(cliRow.textContent).not.toContain("CLI import failed");
 expect(cliRow.textContent).toContain(state === "failed" ? "Import on the server didn't finish" : "Canceled");
 expect(cliRow.textContent).toContain("Dismiss");
 expect(cliRow.textContent).not.toContain("Retry");
 expect(cliRow.querySelector('[aria-label^="Cancel"]')).toBeNull();
 await expect.element(page.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
 // Clear finished takes the row nothing can be done about, and keeps the one Retry can fix.
 await page.getByRole("button", { name: "Clear finished" }).click();
 await expect.element(page.getByText("cli.json", { exact: true })).not.toBeInTheDocument();
 await expect.element(page.getByText("browser.json", { exact: true })).toBeVisible();
});

it("keeps the operator's error behind Details", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [{ ...job("broken", "failed"), error: "mkdir /seed/.import-x: read-only file system" }],
  retryImport: vi.fn(async () => {}),
 });
 open(provider);
 await expect.element(page.getByText("Couldn't import this file", { exact: true })).toBeVisible();
 await expect.element(page.getByText(/read-only file system/)).not.toBeInTheDocument();
 await page.getByRole("button", { name: "Details" }).click();
 await expect.element(page.getByText(/read-only file system/)).toBeVisible();
});

// #510: a failure the server classified says what happened, and what to do,
// in the reader's language; the operator's words stay behind Details.
it("says why the server failed an import when it knows", async () => {
 const failed = (id: string, errorCode: string, error: string) => ({ ...job(id, "failed"), errorCode, error });
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [
   failed("big", "disk_short", "This file is too big to import right now. Please contact your administrator."),
   failed("slow", "stalled", "the download from your Files stalled: less than 64 KiB arrived in 2m0s"),
   failed("long", "timed_out", "the import did not finish within 3h50m0s"),
   failed("odd", "invalid_file", "not a valid portable meeting: exit status 1"),
   failed("new", "a_code_from_a_newer_server", "something new"),
  ],
  retryImport: vi.fn(async () => {}),
 });
 open(provider);
 const line = (name: string) => Array.from(host.querySelectorAll(".import-item")).find((r) => r.textContent?.includes(name))?.querySelector("span.text-error")?.textContent;
 await expect.element(page.getByText("big.json", { exact: true })).toBeVisible();
 expect(line("big.json")).toBe("Too big to import right now. Ask your administrator.");
 expect(line("slow.json")).toBe("The download from your Files stopped. Try again.");
 expect(line("long.json")).toBe("The import took too long. Try again.");
 expect(line("odd.json")).toBe("Not a valid meeting file from Cassini");
 expect(line("new.json")).toBe("Couldn't import this file");
 // Retrying an invalid file would fail the same way; the others may succeed.
 const row = (name: string) => Array.from(host.querySelectorAll(".import-item")).find((r) => r.textContent?.includes(name))!;
 expect(row("odd.json").textContent).not.toContain("Retry");
 expect(row("slow.json").textContent).toContain("Retry");
 await expect.element(page.getByText(/less than 64 KiB/)).not.toBeInTheDocument();
});

// A dropped file that cannot be imported says why, in the reader's language.
it("says why a dropped file was skipped", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), { listImports: async () => [] });
 open(provider);
 const transfer = new DataTransfer();
 transfer.items.add(new File(["RIFF....WAVE"], "song.bin"));
 transfer.items.add(new File([JSON.stringify({ kind: "cassini-transcription", version: 2 })], "future.json"));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 await expect.element(page.getByText("Not a meeting file from Cassini or an audio recording, so it was skipped.")).toBeVisible();
 await expect.element(page.getByText(/^This file was made by a newer version of Cassini/)).toBeVisible();
 // The parser's words stay on hover.
 expect(page.getByText("Not a meeting file from Cassini or an audio recording, so it was skipped.").element().getAttribute("title")).toMatch(/neither an Ogg\/Opus/);
});

it("imports a 51-file selection without hitting the server batch limit", async () => {
 let jobs: ImportJobRecord[] = [];
 let uploads = 0;
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [...jobs],
  stageImportUpload: vi.fn(async () => `.CassiniImports/batch-${++uploads}.json`),
  startImports: vi.fn(async (files: Array<{ stagedPath: string }>) => {
   if (files.length > 50) throw new Error("an import names between 1 and 50 staged files");
   const created = files.map((file) => ({ ...job(file.stagedPath.split("/").at(-1)!, "done"), stagedPath: file.stagedPath }));
   jobs.push(...created);
   return created;
  }),
 });
 open(provider);
 const transfer = new DataTransfer();
 for (let i = 0; i < 51; i++) transfer.items.add(new File([JSON.stringify(fixture)], `meeting-${i}.json`, {type:"application/json"}));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change",{bubbles:true}));
 await page.getByRole("button",{name:"Import 51 meetings",exact:true}).click();
 await expect.poll(() => host.querySelectorAll(".import-item .text-success").length).toBe(51);
 expect(uploads).toBe(51);
 expect(host.querySelector('[role="alert"]')).toBeNull();
});

it("tells every settled row how it is shared, with the names on hover", async () => {
 const shared = { ...job("shared", "canceled"), sharing: { share: true, audience: [{ type: "user", id: "bob", label: "Bob Lee" }, { type: "group", id: "design", label: "Design" }] } };
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [shared, job("private", "done"), job("live", "validating")],
  retryImport: vi.fn(async () => {}),
 });
 open(provider);
 await expect.element(page.getByText("Shared with 3 recipients", { exact: true })).toBeVisible();
 expect((host.querySelector(".import-sharing") as HTMLElement).title).toBe("you, Bob Lee, Design (group)");
 await expect.element(page.getByText("Only you", { exact: true })).toBeVisible();
 const live = Array.from(host.querySelectorAll(".import-item")).find((row) => row.textContent?.includes("live.json"))!;
 expect(live.querySelector(".import-sharing")).toBeNull();
 expect(live.querySelector("progress")).not.toBeNull();
});

it("tells the Import button about failures until the sheet is opened, and about meetings that just landed", async () => {
 let current = [job("broken", "failed")];
 const statuses: ImportStatus[] = [];
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), { listImports: vi.fn(async () => current.map((j) => ({ ...j }))) });
 open(provider, { open: false, onStatus: (status) => statuses.push(status) });
 await expect.poll(() => statuses.at(-1)).toEqual({ kind: "failed", count: 1 });
 // Opening the sheet counts the failure as seen, and that sticks.
 await unmount(app!); app = undefined; host.remove();
 open(provider, { open: true, onStatus: (status) => statuses.push(status) });
 await expect.poll(() => statuses.at(-1)).toEqual({ kind: "idle", count: 0 });
 await unmount(app!); app = undefined; host.remove();
 current = [job("broken", "failed"), job("fresh", "validating")];
 open(provider, { open: false, onStatus: (status) => statuses.push(status) });
 await expect.poll(() => statuses.at(-1)).toEqual({ kind: "running", count: 1 });
 current = [job("broken", "failed"), job("fresh", "done")];
 await expect.poll(() => statuses.at(-1), { timeout: 6000 }).toEqual({ kind: "done", count: 1 });
});

it("groups the people a meeting is shared with, and an empty list means only me", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [],
  stageImportUpload: vi.fn(async () => ".CassiniImports/x.json"),
  startImports: vi.fn(async () => []),
  searchImportSharees: vi.fn(async () => [{ type: "group" as const, id: "sales", label: "Sales" }]),
 });
 open(provider);
 const transfer = new DataTransfer();
 transfer.items.add(new File([JSON.stringify(fixture)], "meeting.json", { type: "application/json" }));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 await page.getByRole("button", { name: "Only me" }).click();
 await page.getByRole("combobox", { name: "Add a person, group or team" }).fill("sal");
 await page.getByRole("option", { name: /Sales/ }).click();
 await expect.element(page.getByText("Groups", { exact: true })).toBeVisible();
 await expect.element(page.getByRole("button", { name: "Shared" })).toBeVisible();
 await page.getByRole("button", { name: "Remove Sales" }).click();
 await expect.element(page.getByText("Groups", { exact: true })).not.toBeInTheDocument();
 await expect.element(page.getByRole("button", { name: "Only me" })).toBeVisible();
});

// #508: a file over the administrator's limit is skipped naming that limit,
// and a later change to the limit rechecks it.
it("skips a file over the server's size limit, and rechecks it when the limit changes", async () => {
 let limit = 2 ** 20;
 const importMaxFileBytes = vi.fn(() => limit);
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), { listImports: async () => [], importMaxFileBytes });
 open(provider);
 const drop = (file: File) => {
  const transfer = new DataTransfer();
  transfer.items.add(file);
  const input = host.querySelector('input[type="file"]') as HTMLInputElement;
  input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 };
 // The first list has told the panel the limit.
 await vi.waitFor(() => expect(importMaxFileBytes).toHaveBeenCalled());
 drop(new File([new Uint8Array(2 ** 20 + 1)], "big.bin"));
 await expect.element(page.getByText("This file is larger than 1 MiB, so it was skipped.")).toBeVisible();
 // The limit is raised; the next list (a new drop asks for one) rechecks it.
 limit = 4 * 2 ** 30;
 drop(new File(["RIFF....WAVE"], "song.bin"));
 await expect.element(page.getByText(/^This file is larger than/)).not.toBeInTheDocument();
 await vi.waitFor(() => expect(page.getByText("Not a meeting file from Cassini or an audio recording, so it was skipped.").elements()).toHaveLength(2));
});

// #505: an audio recording gets a title and start, editable before upload,
// and is registered as audio with them; a row without a title holds the
// import back.
it("lets the person name and date an audio recording before it is uploaded", async () => {
 const stageImportUpload = vi.fn(async () => ".CassiniImports/x-call.wav");
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [],
  stageImportUpload,
  startImports: vi.fn(async () => []),
 });
 open(provider);
 const transfer = new DataTransfer();
 transfer.items.add(new File(["RIFF....WAVE"], "Board call.wav", { type: "audio/wav", lastModified: new Date(2026, 2, 11, 9, 30).getTime() }));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 const title = page.getByLabelText("Title");
 await expect.element(title).toHaveValue("Board call");
 await expect.element(page.getByLabelText("Started")).toHaveValue("2026-03-11T09:30");
 await expect.element(page.getByText("Audio recording · transcribed here")).toBeVisible();

 await title.fill(" ");
 await expect.element(page.getByText("Give the meeting a title.")).toBeVisible();
 await expect.element(page.getByRole("button", { name: "Import 1 meeting" })).toBeDisabled();

 await title.fill("Weekly sync");
 await page.getByRole("button", { name: "Import 1 meeting" }).click();
 await vi.waitFor(() => expect(stageImportUpload).toHaveBeenCalled());
 const audio = (stageImportUpload.mock.calls[0] as unknown[])[3];
 expect(audio).toEqual({ title: "Weekly sync", recordedAt: new Date(2026, 2, 11, 9, 30).toISOString().replace(/\.\d{3}Z$/, "Z") });
});

it("says what an audio import is doing", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [
   { ...job("waiting", "validating"), kind: "audio" as const, phase: "waiting_for_recording", audioTitle: "Board call" },
   { ...job("built", "done"), kind: "audio" as const, audioTitle: "Weekly sync" },
  ],
 });
 open(provider);
 await expect.element(page.getByText("Board call")).toBeVisible();
 await expect.element(page.getByText("Waiting for a recording to finish…")).toBeVisible();
 await expect.element(page.getByText("Weekly sync")).toBeVisible();
 await expect.element(page.getByText("Meeting created")).toBeVisible();
});

it("shows Removing… while Remove runs, prevents repeat clicks, and refreshes even on failure", async () => {
 const text = get(LL).viewer.browse.import;
 let jobs = [job("stalled", "staged")];
 let finishRemove!: () => void;
 const removeImport = vi.fn(() => new Promise<void>((resolve) => { finishRemove = resolve; }));
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: vi.fn(async () => [...jobs]),
  retryImport: vi.fn(async () => {}),
  removeImport,
 });
 open(provider);
 await expect.element(page.getByRole("button", { name: "Remove" })).toBeVisible();
 await page.getByRole("button", { name: "Remove" }).click();
 await expect.element(page.getByText(text.removing(), { exact: true })).toBeVisible();
 expect(page.getByRole("button", { name: "Remove" }).elements()).toHaveLength(0);
 expect(page.getByRole("button", { name: "Retry" }).elements()).toHaveLength(0);
 expect(removeImport).toHaveBeenCalledTimes(1);

 jobs = [];
 finishRemove();
 await expect.element(page.getByText("stalled.json", { exact: true })).not.toBeInTheDocument();
});

it("explains Retry and Remove on staged uploads, warning when another import of the file ran or finished", async () => {
 const text = get(LL).viewer.browse.import;
 let jobs: ImportJobRecord[] = [{ ...job("attempt-1", "staged"), sourceName: "Chris - Talk.opus" }];
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => jobs,
  retryImport: vi.fn(async () => {}),
  removeImport: vi.fn(async () => {}),
 });
 open(provider);
 await expect.element(page.getByText(text.staged_hint(), { exact: true })).toBeVisible();

 // Another unconfirmed upload still in flight does not claim the import is already running.
 jobs = [
  { ...job("attempt-2", "uploading"), sourceName: "Chris - Talk.opus" },
  { ...job("attempt-1", "staged"), sourceName: "Chris - Talk.opus" },
 ];
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText(text.staged_hint(), { exact: true })).toBeVisible();

 jobs = [
  { ...job("attempt-2", "validating"), sourceName: "Chris - Talk.opus" },
  { ...job("attempt-1", "staged"), sourceName: "Chris - Talk.opus" },
 ];
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText(text.staged_active_hint(), { exact: true })).toBeVisible();

 jobs = [
  { ...job("attempt-2", "done"), sourceName: "Chris - Talk.opus", expectedBytes: 17000000 },
  { ...job("attempt-1", "staged"), sourceName: "Chris - Talk.opus", expectedBytes: 17000000 },
 ];
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText(text.staged_duplicate_hint(), { exact: true })).toBeVisible();

 // Different byte sizes with the same generic filename are distinct files.
 jobs = [
  { ...job("attempt-2", "done"), sourceName: "recording.opus", expectedBytes: 5000000 },
  { ...job("attempt-1", "staged"), sourceName: "recording.opus", expectedBytes: 17000000 },
 ];
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText(text.staged_hint(), { exact: true })).toBeVisible();

 // A staged upload whose temporary file was swept does not offer Retry or tell the reader to Retry.
 jobs = [{ ...job("attempt-1", "staged"), stagingState: "removed" }];
 await unmount(app!); app = undefined; host.remove(); open(provider);
 await expect.element(page.getByText(text.staged_removed_hint(), { exact: true })).toBeVisible();
 expect(page.getByRole("button", { name: "Retry" }).elements()).toHaveLength(0);
});

it("suppresses a start timeout when the refreshed list shows the upload already started, and lets alerts be dismissed", async () => {
 let jobs: ImportJobRecord[] = [];
 let failStartWithStartedJob = true;
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => jobs,
  stageImportUpload: vi.fn(async () => ".CassiniImports/started.json"),
  startImports: vi.fn(async () => {
   if (failStartWithStartedJob) {
    jobs = [{ ...job("started", "done"), stagedPath: ".CassiniImports/started.json" }];
    throw new Error("Cassini took too long to answer.");
   }
   jobs = [{ ...job("stranded", "staged"), stagedPath: ".CassiniImports/started.json" }];
   throw new Error("Cassini took too long to answer.");
  }),
 });
 open(provider);
 const drop = async () => {
  const transfer = new DataTransfer();
  transfer.items.add(new File([JSON.stringify(fixture)], "meeting.json", { type: "application/json" }));
  const input = host.querySelector('input[type="file"]') as HTMLInputElement;
  input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
  await page.getByRole("button", { name: "Import 1 meeting", exact: true }).click();
 };

 await drop();
 await expect.element(page.getByText("started.json", { exact: true })).toBeVisible();
 expect(host.querySelector('[role="alert"]')).toBeNull();

 failStartWithStartedJob = false;
 await drop();
 await expect.element(page.getByText("Cassini took too long to answer.", { exact: true })).toBeVisible();
 await page.getByRole("button", { name: get(LL).common.action.dismiss(), exact: true }).click();
 expect(host.querySelector('[role="alert"]')).toBeNull();

 // A later action's error raised while post-submit refreshJobs() is still in flight is preserved.
 let finishPostSubmitList!: (value: ImportJobRecord[]) => void;
 let holdNextList = false;
 const raceProvider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: vi.fn(() =>
   holdNextList
    ? new Promise<ImportJobRecord[]>((resolve) => { holdNextList = false; finishPostSubmitList = resolve; })
    : Promise.resolve([job("other", "failed"), { ...job("started", "done"), stagedPath: ".CassiniImports/race.json" }]),
  ),
  stageImportUpload: vi.fn(async () => ".CassiniImports/race.json"),
  startImports: vi.fn(async () => {
   holdNextList = true;
   throw new Error("Start timed out");
  }),
  retryImport: vi.fn(async () => { throw new Error("Newer retry failure"); }),
 });
 await unmount(app!); app = undefined; host.remove(); open(raceProvider);
 await expect.element(page.getByText("other.json", { exact: true })).toBeVisible();
 const transfer = new DataTransfer();
 transfer.items.add(new File([JSON.stringify(fixture)], "meeting.json", { type: "application/json" }));
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
 await page.getByRole("button", { name: "Import 1 meeting", exact: true }).click();
 await vi.waitFor(() => expect(finishPostSubmitList).toBeTypeOf("function"));
 await page.getByRole("button", { name: "Retry", exact: true }).click();
 await expect.element(page.getByText("Newer retry failure", { exact: true })).toBeVisible();
 finishPostSubmitList([job("other", "failed"), { ...job("started", "done"), stagedPath: ".CassiniImports/race.json" }]);
 await expect.element(page.getByText("started.json", { exact: true })).toBeVisible();
 await expect.element(page.getByText("Newer retry failure", { exact: true })).toBeVisible();

 // If the immediate post-submit refresh also fails, clicking Try again reconciles and clears the start timeout.
 let failNextList = false;
 let recoveredJobs: ImportJobRecord[] = [];
 const delayedRefreshProvider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: vi.fn(async () => {
   if (failNextList) {
    failNextList = false;
    throw new Error("List temporarily unavailable");
   }
   return recoveredJobs;
  }),
  stageImportUpload: vi.fn(async () => ".CassiniImports/delayed.json"),
  startImports: vi.fn(async () => {
   recoveredJobs = [{ ...job("delayed", "done"), stagedPath: ".CassiniImports/delayed.json" }];
   failNextList = true;
   throw new Error("Start timed out");
  }),
 });
 await unmount(app!); app = undefined; host.remove(); open(delayedRefreshProvider);
 const delayedTransfer = new DataTransfer();
 delayedTransfer.items.add(new File([JSON.stringify(fixture)], "meeting.json", { type: "application/json" }));
 const delayedInput = host.querySelector('input[type="file"]') as HTMLInputElement;
 delayedInput.files = delayedTransfer.files; delayedInput.dispatchEvent(new Event("change", { bubbles: true }));
 await page.getByRole("button", { name: "Import 1 meeting", exact: true }).click();
 await expect.element(page.getByText("List temporarily unavailable", { exact: true })).toBeVisible();
 await page.getByRole("button", { name: get(LL).common.action.try_again(), exact: true }).click();
 await expect.element(page.getByText("delayed.json", { exact: true })).toBeVisible();
 expect(host.querySelector('[role="alert"]')).toBeNull();
});

it("polls for late starts only when the start failure is uncertain, not on definitive refusals", async () => {
 const activePollCallbacks = new Map<ReturnType<typeof setInterval>, () => void>();
 const origSetInterval = window.setInterval.bind(window);
 const origClearInterval = window.clearInterval.bind(window);
 const setSpy = vi.spyOn(window, "setInterval").mockImplementation(((handler: TimerHandler, timeout?: number, ...args: unknown[]) => {
  const id = origSetInterval(handler, timeout, ...args);
  if (timeout === 2500 && typeof handler === "function") {
   activePollCallbacks.set(id, handler as () => void);
  }
  return id;
 }) as typeof window.setInterval);
 const clearSpy = vi.spyOn(window, "clearInterval").mockImplementation(((id?: number) => {
  if (id !== undefined) activePollCallbacks.delete(id as unknown as ReturnType<typeof setInterval>);
  origClearInterval(id);
 }) as typeof window.clearInterval);

 try {
  let listedJobs: ImportJobRecord[] = [];
  let startQueue: Array<() => never> = [];
  let stagedSeq = 0;
  const listImports = vi.fn(async () => listedJobs);
  const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
   listImports,
   stageImportUpload: vi.fn(async (file: File) => `.CassiniImports/${++stagedSeq}-${file.name}`),
   startImports: vi.fn(async (files: Array<{ stagedPath: string }>) => {
    const stagedPath = files[0]!.stagedPath;
    if (!listedJobs.some((existing) => existing.stagedPath === stagedPath)) {
     listedJobs = [...listedJobs, { ...job(`attempt-${stagedSeq}`, "staged"), stagedPath }];
    }
    const fail = startQueue.shift();
    if (fail) fail();
    return [];
   }),
  });
  open(provider);
  await vi.waitFor(() => expect(listImports).toHaveBeenCalled());

  const dropAndSubmit = async (names = ["meeting.json"]) => {
   const transfer = new DataTransfer();
   for (const name of names) {
    transfer.items.add(new File([JSON.stringify(fixture)], name, { type: "application/json" }));
   }
   const input = host.querySelector('input[type="file"]') as HTMLInputElement;
   input.files = transfer.files;
   input.dispatchEvent(new Event("change", { bubbles: true }));
   const label = names.length === 1 ? "Import 1 meeting" : `Import ${names.length} meetings`;
   await page.getByRole("button", { name: label, exact: true }).click();
  };

  // A definitive 409 refusal leaves no active follow-up polling timer.
  startQueue = [() => {
   throw Object.assign(new Error("The upload could not be used. Add the file again."), {
    status: 409,
    errorCode: "import_add_again",
   });
  }];
  await dropAndSubmit();
  await expect.element(page.getByText("The upload could not be used. Add the file again.", { exact: true })).toBeVisible();
  await expect.element(page.getByText("attempt-1.json", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(0);

  // A coded 503 import_busy refusal (returned before taking the staging lock) is definitive,
  // whereas an uncoded gateway 503 (proxy lost upstream mid-request) still reconciles late starts.
  startQueue = [() => {
   throw Object.assign(new Error("Cassini is busy right now. Try again in a moment."), {
    status: 503,
    errorCode: "import_busy",
   });
  }];
  await dropAndSubmit();
  await expect.element(page.getByText("Cassini is busy right now. Try again in a moment.", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(0);

  startQueue = [() => {
   throw Object.assign(new Error("Request failed (HTTP 503)."), { status: 503 });
  }];
  await dropAndSubmit(["gateway503.json"]);
  await expect.element(page.getByText("Request failed (HTTP 503).", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(1);
  listedJobs = listedJobs.map((existing) =>
   existing.stagedPath.endsWith("gateway503.json") ? { ...existing, state: "done" } : existing,
  );
  const [gatewayPollTick] = activePollCallbacks.values();
  gatewayPollTick();
  await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).toBeNull());
  expect(activePollCallbacks.size).toBe(0);

  // An uncertain 504 timeout schedules bounded follow-up polling and clears once the server commits late.
  startQueue = [() => {
   throw Object.assign(new Error("Cassini took too long to answer."), {
    status: 504,
    errorCode: "import_timed_out",
   });
  }];
  await dropAndSubmit(["timeout504.json"]);
  await expect.element(page.getByText("Cassini took too long to answer.", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(1);

  listedJobs = listedJobs.map((existing) =>
   existing.stagedPath.endsWith("timeout504.json") ? { ...existing, state: "done" } : existing,
  );
  const [pollTick] = activePollCallbacks.values();
  pollTick();
  await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).toBeNull());
  expect(activePollCallbacks.size).toBe(0);

  // In a mixed batch (definitive 409 on file 1, uncertain 504 on file 2 that committed late),
  // confirming file 2 clears the timeout warning and restores file 1's actionable refusal.
  startQueue = [
   () => {
    throw Object.assign(new Error("The upload could not be used. Add the file again."), {
     status: 409,
     errorCode: "import_add_again",
    });
   },
   () => {
    throw Object.assign(new Error("Cassini took too long to answer."), {
     status: 504,
     errorCode: "import_timed_out",
    });
   },
  ];
  await dropAndSubmit(["first.json", "second.json"]);
  await expect.element(page.getByText("Cassini took too long to answer.", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(1);

  listedJobs = listedJobs.map((existing) =>
   existing.stagedPath.endsWith("second.json") ? { ...existing, state: "done" } : existing,
  );
  const [mixedPollTick] = activePollCallbacks.values();
  mixedPollTick();
  await expect.element(page.getByText("The upload could not be used. Add the file again.", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(0);

  // Reverse mixed batch (uncertain 504 on file 1, definitive 409 on file 2):
  // follow-up polling still runs for file 1 so Recent imports refreshes its late commit,
  // while keeping file 2's refusal displayed.
  startQueue = [
   () => {
    throw Object.assign(new Error("Cassini took too long to answer."), {
     status: 504,
     errorCode: "import_timed_out",
    });
   },
   () => {
    throw Object.assign(new Error("The upload could not be used. Add the file again."), {
     status: 409,
     errorCode: "import_add_again",
    });
   },
  ];
  await dropAndSubmit(["third.json", "fourth.json"]);
  await expect.element(page.getByText("The upload could not be used. Add the file again.", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(1);

  listedJobs = listedJobs.map((existing) =>
   existing.stagedPath.endsWith("third.json") ? { ...existing, state: "done" } : existing,
  );
  const [reverseMixedPollTick] = activePollCallbacks.values();
  reverseMixedPollTick();
  await vi.waitFor(() => expect(activePollCallbacks.size).toBe(0));
  await expect.element(page.getByText("The upload could not be used. Add the file again.", { exact: true })).toBeVisible();

  // An older initial listImports snapshot still populates active jobs and starts polling
  // even if an overlapping newer refresh rejected earlier.
  let resolveInitial!: (value: ImportJobRecord[]) => void;
  let callCount = 0;
  const overlapProvider: DataProvider = Object.assign(new StaticCatalogProvider(), {
   listImports: vi.fn(() => {
    callCount += 1;
    if (callCount === 1) {
     return new Promise<ImportJobRecord[]>((resolve) => { resolveInitial = resolve; });
    }
    if (callCount === 2) {
     return Promise.reject(new Error("Transient list glitch"));
    }
    return Promise.resolve([job("recovered-active", "done")]);
   }),
  });
  await unmount(app!); app = undefined; host.remove();
  open(overlapProvider);
  await expect.element(page.getByText("Transient list glitch", { exact: true })).toBeVisible();
  resolveInitial([job("recovered-active", "validating")]);
  await expect.element(page.getByText("recovered-active.json", { exact: true })).toBeVisible();
  expect(activePollCallbacks.size).toBe(1);
 } finally {
  setSpy.mockRestore();
  clearSpy.mockRestore();
 }
});

// #475: a picked file whose recording Cassini already holds is not uploaded.
// The person who can open that meeting is offered it; anyone else learns only
// that it exists.
const fixtureContentId = fixture.tags.CASSINI_MEETING_ID;
function pick(...files: File[]) {
 const transfer = new DataTransfer();
 for (const file of files) transfer.items.add(file);
 const input = host.querySelector('input[type="file"]') as HTMLInputElement;
 input.files = transfer.files; input.dispatchEvent(new Event("change", { bubbles: true }));
}
const meetingFile = (name: string) => new File([JSON.stringify(fixture)], name, { type: "application/json" });

it("skips a file the person already has, and offers to open it", async () => {
 const findImportDuplicates = vi.fn(async () => []);
 const stageImportUpload = vi.fn(async () => ".CassiniImports/x.json");
 const opened: string[] = [];
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), { listImports: async () => [], findImportDuplicates, stageImportUpload, startImports: vi.fn(async () => []) });
 open(provider, { openableIds: new Set([fixtureContentId]), onOpen: (id) => opened.push(id) });
 pick(meetingFile("again.json"));
 await expect.element(page.getByText("You already have this recording, so it was skipped.")).toBeVisible();
 // The catalog already lists it: no need to ask the server.
 expect(findImportDuplicates).not.toHaveBeenCalled();
 await page.getByRole("button", { name: "Open", exact: true }).click();
 expect(opened).toEqual([fixtureContentId]);
 // Nothing is left to import.
 expect(page.getByRole("button", { name: /^Import \d/ }).query()).toBeNull();
 expect(stageImportUpload).not.toHaveBeenCalled();
});

it("asks the server about a file the catalog does not list", async () => {
 let answer: Array<{ contentId: string; visible: boolean }> = [{ contentId: fixtureContentId, visible: false }];
 const findImportDuplicates = vi.fn(async () => answer);
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), { listImports: async () => [], findImportDuplicates });
 open(provider);
 pick(meetingFile("theirs.json"));
 await expect.element(page.getByText("This recording is already in Cassini, in a meeting you can't open, so it was skipped.")).toBeVisible();
 expect(findImportDuplicates).toHaveBeenCalledWith([fixtureContentId]);
 expect(page.getByRole("button", { name: "Open", exact: true }).query()).toBeNull();

 // Not held: the file is ready to import.
 answer = [];
 pick(meetingFile("new.json"));
 await expect.element(page.getByRole("button", { name: "Import 1 meeting", exact: true })).toBeVisible();
});

it("lets a file through when the check fails, for the import to check", async () => {
 const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [],
  findImportDuplicates: vi.fn(async () => { throw new Error("502"); }),
 });
 open(provider);
 pick(meetingFile("meeting.json"));
 await expect.element(page.getByRole("button", { name: "Import 1 meeting", exact: true })).toBeVisible();
 expect(warn).toHaveBeenCalled();
});

it("says a refused duplicate import is already there, and offers no retry", async () => {
 const failed = (id: string, errorCode: string, error: string) => ({ ...job(id, "failed"), errorCode, error, contentId: fixtureContentId });
 const opened: string[] = [];
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [
   failed("mine", "duplicate", "this recording is already in Cassini, and you already have it"),
   failed("theirs", "duplicate_hidden", "this recording is already in Cassini, in a meeting you cannot see"),
  ],
  retryImport: vi.fn(async () => {}),
 });
 open(provider, { openableIds: new Set([fixtureContentId]), onOpen: (id) => opened.push(id) });
 const row = (name: string) => Array.from(host.querySelectorAll(".import-item")).find((r) => r.textContent?.includes(name))!;
 await expect.element(page.getByText("mine.json", { exact: true })).toBeVisible();
 expect(row("mine.json").querySelector("span.text-error")?.textContent).toBe("You already have this recording");
 expect(row("theirs.json").querySelector("span.text-error")?.textContent).toBe("This recording is already in Cassini, in a meeting you can't open");
 for (const name of ["mine.json", "theirs.json"]) expect(row(name).textContent).not.toContain("Retry");
 expect(row("theirs.json").textContent).not.toContain("Open");
 (Array.from(row("mine.json").querySelectorAll("button")).find((b) => b.textContent === "Open") as HTMLButtonElement).click();
 expect(opened).toEqual([fixtureContentId]);
});

it("asks for access to a skipped file's meeting, once, and says what happened", async () => {
 const askImportAccess = vi.fn(async () => "asked" as const);
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [],
  findImportDuplicates: async () => [{ contentId: fixtureContentId, visible: false }],
  askImportAccess,
 });
 open(provider);
 pick(meetingFile("theirs.json"));
 await page.getByRole("button", { name: "Ask for access", exact: true }).click();
 await expect.element(page.getByText("Asked. You'll see the meeting if they share it with you.")).toBeVisible();
 expect(askImportAccess).toHaveBeenCalledWith(fixtureContentId);
 expect(page.getByRole("button", { name: "Ask for access", exact: true }).query()).toBeNull();
});

it("asks for access from a refused import, and offers to ask again when asking failed", async () => {
 const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
 let fail = true;
 const askImportAccess = vi.fn(async () => {
  if (fail) throw new Error("502");
  return "no_one" as const;
 });
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [
   { ...job("mine", "failed"), errorCode: "duplicate", error: "this recording is already in Cassini, and you already have it", contentId: fixtureContentId },
   { ...job("theirs", "failed"), errorCode: "duplicate_hidden", error: "this recording is already in Cassini, in a meeting you cannot see", contentId: fixtureContentId.replace(/.$/, "0") },
  ],
  askImportAccess,
 });
 open(provider);
 const row = (name: string) => Array.from(host.querySelectorAll(".import-item")).find((r) => r.textContent?.includes(name))!;
 await expect.element(page.getByText("theirs.json", { exact: true })).toBeVisible();
 expect(row("mine.json").textContent).not.toContain("Ask for access");
 await page.getByRole("button", { name: "Ask for access", exact: true }).click();
 await expect.element(page.getByText("Couldn't ask for access. Try again.")).toBeVisible();
 expect(warn).toHaveBeenCalled();
 fail = false;
 await page.getByRole("button", { name: "Ask for access", exact: true }).click();
 await expect.element(page.getByText("Cassini can't tell who has this meeting. Ask your administrator.")).toBeVisible();
 expect(page.getByRole("button", { name: "Ask for access", exact: true }).query()).toBeNull();
});

it("offers no way to ask without a provider that can", async () => {
 const provider: DataProvider = Object.assign(new StaticCatalogProvider(), {
  listImports: async () => [],
  findImportDuplicates: async () => [{ contentId: fixtureContentId, visible: false }],
 });
 open(provider);
 pick(meetingFile("theirs.json"));
 await expect.element(page.getByText("This recording is already in Cassini, in a meeting you can't open, so it was skipped.")).toBeVisible();
 expect(page.getByRole("button", { name: "Ask for access", exact: true }).query()).toBeNull();
});
