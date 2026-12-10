import { get } from "svelte/store";
import { afterEach, expect, it, vi } from "vitest";
import { LL } from "cassini-viewer/i18n";
import { askImportAccess, cancelImport, clearImportStaging, findImportDuplicates, listImports, removeImport, retryImport, stageImportUpload, startImports } from "./client";

afterEach(() => vi.unstubAllGlobals());
function mockUpload(putStatus = 201, prepareStatus = 202) {
 const events: string[] = [];
 let prepareBody: Record<string, any>;
 vi.stubGlobal("OC", { currentUser: "alice", requestToken: "test", getRootPath: () => "" });
 vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
  if (init?.method === "MKCOL") { events.push("mkdir"); return new Response(null,{status:201}); }
  const body = JSON.parse(String(init?.body || "{}"));
  if (body.prepare) { events.push("prepare"); prepareBody = body; return Response.json({ imports: [{id:"job-1"}] },{status:prepareStatus}); }
  const action = new URL(_url,location.href).pathname.split("/").at(-1)!;
  events.push(action);
  return Response.json({accepted:true});
 }));
 class XHR extends EventTarget {
  upload = new EventTarget();
  status = putStatus;
  onload?: () => void;
  withCredentials = false;
  open() {}
  setRequestHeader() {}
  send() { events.push("put"); this.onload?.(); this.dispatchEvent(new Event("loadend")); }
 }
 vi.stubGlobal("XMLHttpRequest", XHR);
 return { events, body: () => prepareBody };
}
it("registers owner metadata and sharing before sending bytes, then confirms staging",async()=>{
 const mock = mockUpload();
 const path = await stageImportUpload(new File(["123"],"test.json"),undefined,{share:true,audience:[{type:"user",id:"bob",label:"Bob Lee"}]});
 expect(mock.events).toEqual(["prepare","mkdir","put","staged"]);
 expect(mock.body().files[0]).toMatchObject({stagedPath:path,expectedBytes:3,sourceName:"test.json",share:true,audience:[{type:"user",id:"bob",label:"Bob Lee"}]});
});
it("does not upload when DB preparation fails",async()=>{
 const mock=mockUpload(201,503);
 await expect(stageImportUpload(new File(["123"],"test.json"))).rejects.toThrow();
 expect(mock.events).toEqual(["prepare"]);
});
it("reports a failed PUT to its durable record",async()=>{
 const mock=mockUpload(507);
 await expect(stageImportUpload(new File(["123"],"test.json"))).rejects.toMatchObject({importJobId:"job-1",message:"Not enough space in your Nextcloud Files for this upload."});
 expect(mock.events).toEqual(["prepare","mkdir","put","upload-failed"]);
});

// #510: a refusal the operator coded reads in the reader's language; any
// other keeps the operator's own sentence.
const refuse = (body: object, status = 409) => vi.fn(async () => Response.json(body, { status }));

it("words a refusal the operator coded", async () => {
  vi.stubGlobal("fetch", refuse({ error: "the meeting has already been added and shared; it can no longer be canceled", error_code: "import_cancel_too_late" }));
  await expect(cancelImport("a1")).rejects.toMatchObject({
    message: "The meeting has already been added and shared, so it can no longer be canceled.",
    status: 409,
    errorCode: "import_cancel_too_late",
  });
  vi.stubGlobal("fetch", refuse({ error: "staging is busy; try again", error_code: "import_busy" }, 503));
  await expect(startImports([{ stagedPath: ".CassiniImports/a.opus" }])).rejects.toMatchObject({
    message: "Cassini is busy right now. Try again in a moment.",
    status: 503,
    errorCode: "import_busy",
  });
});

it("keeps the operator's sentence for a refusal it has no words for", async () => {
  vi.stubGlobal("fetch", refuse({ error: "something new", error_code: "import_something_new" }));
  await expect(cancelImport("a1")).rejects.toThrow("something new");
});

it("words server timeouts without leaking raw Go context errors, and handles item 404s cleanly", async () => {
  const t = get(LL).app.shell.imports_client;
  vi.stubGlobal("fetch", refuse({ error: "Cassini timed out", error_code: "import_timed_out" }, 504));
  await expect(startImports([{ stagedPath: ".CassiniImports/a.opus" }])).rejects.toThrow(t.refused_timed_out());

  // Defense against an older operator or proxy returning raw Go deadline text without error_code.
  vi.stubGlobal("fetch", refuse({ error: "context deadline exceeded" }, 500));
  await expect(startImports([{ stagedPath: ".CassiniImports/a.opus" }])).rejects.toThrow(t.refused_timed_out());

  // 404 on the root collection means imports aren't served; 404 on an item means that row is gone;
  // 404 on remove resolves cleanly because the row was already removed.
  vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 })));
  await expect(listImports()).rejects.toThrow(t.imports_not_served());
  await expect(clearImportStaging()).rejects.toThrow(t.imports_not_served());
  await expect(findImportDuplicates(["mtg_" + "a".repeat(64)])).rejects.toThrow(t.imports_not_served());
  await expect(askImportAccess("mtg_" + "a".repeat(64))).rejects.toThrow(t.imports_not_served());
  await expect(retryImport("gone")).rejects.toThrow(t.import_not_found());
  await expect(removeImport("gone")).resolves.toBeUndefined();
});
