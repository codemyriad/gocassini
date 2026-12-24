import { afterEach, describe, expect, it, vi } from "vitest";
import { loadAudioFile, startBrowserDownload, zipAudioFiles } from "./exportTransfer";

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("meeting file download", () => {
  it("fetches the caller-accessible file bytes and reports a denied download", async () => {
    const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(new Uint8Array([1, 2, 3]), { status: 200 }),
    ).mockResolvedValueOnce(new Response("denied", { status: 403 }));
    const entry = { id: "one", title: "One", audioPath: "/published/one.opus" };
    const file = await loadAudioFile(entry);
    expect(file.name).toBe("One.opus");
    expect(new Uint8Array(await file.blob.arrayBuffer())).toEqual(new Uint8Array([1, 2, 3]));
    expect(fetcher).toHaveBeenCalledWith(entry.audioPath, { cache: "no-store" });
    await expect(loadAudioFile(entry)).rejects.toThrow("(403)");
  });

  it("keeps the actual audio format for bundled and directory recordings", async () => {
    const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(new Uint8Array([4, 5]), { status: 200, headers: { "Content-Type": "audio/webm" } }),
    );
    const file = await loadAudioFile({ id: "one", title: "One", audioPath: "/meeting.webm" });
    expect(file.name).toBe("One.webm");
    expect(file.blob.type).toBe("audio/webm");
  });

  it("packages original audio bytes in a valid stored ZIP layout", async () => {
    const files = [
      { name: "one.opus", blob: new Blob([new Uint8Array([1, 2, 3])]) },
      { name: "two.opus", blob: new Blob([new Uint8Array([4, 5])]) },
    ];
    const blob = await zipAudioFiles(files);
    const bytes = new Uint8Array(await blob.arrayBuffer());
    const view = new DataView(bytes.buffer);
    expect(view.getUint32(0, true)).toBe(0x04034b50);
    expect(view.getUint16(12, true)).toBe(0x0021);
    expect(view.getUint32(14, true)).toBe(0x55bc801d); // CRC-32 of 01 02 03
    const firstNameLength = view.getUint16(26, true);
    expect(new TextDecoder().decode(bytes.slice(30, 30 + firstNameLength))).toBe("one.opus");
    expect([...bytes.slice(30 + firstNameLength, 33 + firstNameLength)]).toEqual([1, 2, 3]);
    const end = bytes.length - 22;
    expect(view.getUint32(end, true)).toBe(0x06054b50);
    expect(view.getUint16(end + 10, true)).toBe(2);
    expect(view.getUint32(view.getUint32(end + 16, true), true)).toBe(0x02014b50);
  });

  it("keeps every recording when names collide after sanitization", async () => {
    const blob = await zipAudioFiles([
      { name: "same.opus", blob: new Blob([new Uint8Array([1])]) },
      { name: "same.opus", blob: new Blob([new Uint8Array([2])]) },
    ]);
    const bytes = new Uint8Array(await blob.arrayBuffer());
    const names = new TextDecoder().decode(bytes);
    expect(names).toContain("same.opus");
    expect(names).toContain("same-2.opus");
  });
});

describe("browser-handled download (#568)", () => {
  const id = "01M9G0VJMM3EXNX2B71Z06FHCT";
  const entry = { id, title: "Weekly standup", dateLabel: "2026-12-10", audioPath: `/apps/app_api/proxy/gocassini/published/meetings/${id}.opus` };
  const name = "2026-12-10 Weekly standup (06FHCT).opus";

  function page(href = "https://cloud.example.com/apps/gocassini/") {
    const clicked: { href: string; download: string }[] = [];
    vi.stubGlobal("window", { location: new URL(href) });
    vi.stubGlobal("document", {
      createElement: () => {
        const anchor = { href: "", download: "", click: () => clicked.push({ href: anchor.href, download: anchor.download }), remove: () => {} };
        return anchor;
      },
      body: { appendChild: () => {} },
    });
    return clicked;
  }

  it("asks for one byte, then hands the named link to the browser", async () => {
    const clicked = page();
    const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response("O", { status: 206, headers: { "Content-Disposition": `attachment; filename="${name}"` } }),
    );
    expect(await startBrowserDownload(entry)).toBe(true);
    const url = new URL(String(fetcher.mock.calls[0]![0]));
    expect(url.origin + url.pathname).toBe(`https://cloud.example.com${entry.audioPath}`);
    expect(url.searchParams.get("download")).toBe(name);
    expect(fetcher.mock.calls[0]![1]).toEqual({ cache: "no-store", headers: { Range: "bytes=0-0" } });
    expect(clicked).toEqual([{ href: url.toString(), download: name }]);
  });

  it("reports a file the reader cannot open in the page, not in the downloads list", async () => {
    const clicked = page();
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response("", { status: 404 }));
    await expect(startBrowserDownload(entry)).rejects.toThrow("(404)");
    expect(clicked).toEqual([]);
  });

  it("leaves a server that does not name downloads to the page's own read", async () => {
    const clicked = page();
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response("O", { status: 206, headers: { "Content-Type": "audio/ogg" } }));
    expect(await startBrowserDownload(entry)).toBe(false);
    expect(clicked).toEqual([]);
  });

  it("accepts a server that ignores the byte range, and leaves an empty file to the page", async () => {
    const clicked = page();
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response("Ogg!", { status: 200, headers: { "Content-Disposition": "attachment" } }))
      .mockResolvedValueOnce(new Response("", { status: 416 }));
    expect(await startBrowserDownload(entry)).toBe(true);
    expect(clicked).toHaveLength(1);
    expect(await startBrowserDownload(entry)).toBe(false);
    expect(clicked).toHaveLength(1);
  });

  it("does not ask another site, or a file opened from disk", async () => {
    page();
    const fetcher = vi.spyOn(globalThis, "fetch");
    expect(await startBrowserDownload({ ...entry, audioPath: "https://elsewhere.example/one.opus" })).toBe(false);
    expect(await startBrowserDownload({ ...entry, audioPath: "blob:https://cloud.example.com/1234" })).toBe(false);
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("names a transcript-only meeting's file .json", async () => {
    page();
    const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response("{", { status: 206, headers: { "Content-Disposition": "attachment" } }),
    );
    expect(await startBrowserDownload({ id, title: "Notes", dateLabel: "2026-12-10", meetingPath: `/published/meetings/${id}.json` })).toBe(true);
    expect(new URL(String(fetcher.mock.calls[0]![0])).searchParams.get("download")).toBe("2026-12-10 Notes (06FHCT).json");
  });
});
