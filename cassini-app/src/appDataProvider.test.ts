import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AppDataProvider } from "./appDataProvider";
import type { InsightRecord } from "cassini-viewer/insights";

// The provider's whole job is the request it builds and the answer it reports
// (D-626): the bundle itself is produced by the operator, from the same
// implementation `cassini meetings context` uses, so there is nothing here that
// formats a document — and a test that asserted a shape would be inventing a
// second opinion about it.

const PROXY_BASE = "https://cloud.example/index.php/apps/app_api/proxy/gocassini/";

type Entry = { id: string; title: string; dateLabel: string };

function entry(id: string): Entry {
  return { id, title: `Meeting ${id}`, dateLabel: "2026-08-18 14:30" };
}

function respondWith(body: string, init?: ResponseInit) {
  const fetchMock = vi.fn(() => Promise.resolve(new Response(body, init)));
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

beforeEach(() => {
  // The embedded page: src/embedded.ts captures the AppAPI proxy base before
  // mount, and the published archive — catalog.json and this endpoint alike —
  // is served under it.
  vi.stubGlobal("window", {
    __CASSINI_VIEWER_BASE__: PROXY_BASE,
    location: { href: `${PROXY_BASE}control-panel/` },
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("AppDataProvider.loadCatalog", () => {
  it("uses the operator list so browsing starts missing annotation imports", async () => {
    const fetchMock = respondWith(JSON.stringify({ version: "cassini.viewer.catalog.v1", meetings: [] }));
    await new AppDataProvider().loadCatalog();
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith(`${PROXY_BASE}published/meetings-list`, { cache: "no-store" });
  });
});

describe("AppDataProvider.loadContextBundle", () => {
  it("asks the published endpoint for the picked ids, in pick order", async () => {
    const fetchMock = respondWith("# Meeting b\n");

    await new AppDataProvider().loadContextBundle([entry("b"), entry("a"), entry("c")]);

    const url = new URL(fetchMock.mock.calls[0][0] as string);
    expect(url.origin + url.pathname).toBe(`${PROXY_BASE}published/meetings-context`);
    // Repeated id params, not a joined list, and the order is the order the
    // document prints in.
    // ONE comma-separated `ids`, in pick order — a repeated `id` would be
    // collapsed to its last value by AppAPI's PHP proxy, which answers 200 with
    // a bundle of one meeting rather than failing.
    expect(url.searchParams.get("ids")).toBe("b,a,c");
    expect(url.searchParams.getAll("id")).toEqual([]);
    expect(url.searchParams.get("format")).toBe("markdown");
  });

  it("hands back the response body untouched", async () => {
    // Byte-identity with the CLI is the point: anything this method did to the
    // body would be a second implementation of the format.
    const bundle = "# One\n\n- id: a\n\n---\n\n# Two\n\n- id: b\n";
    respondWith(bundle);

    await expect(new AppDataProvider().loadContextBundle([entry("a"), entry("b")])).resolves.toBe(
      bundle,
    );
  });

  it("bypasses the proxy's response cache", async () => {
    const fetchMock = respondWith("# Meeting a\n");

    await new AppDataProvider().loadContextBundle([entry("a")]);

    expect(fetchMock.mock.calls[0][1]).toMatchObject({ cache: "no-store" });
  });

  it("refuses an empty selection without asking", async () => {
    const fetchMock = respondWith("");

    await expect(new AppDataProvider().loadContextBundle([])).rejects.toThrow(
      "Pick at least one meeting first.",
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("repeats what the endpoint said was wrong with the request", async () => {
    // Go's http.Error writes the reason as one plain-text line, and it is the
    // only thing that knows the cap or which id was malformed.
    respondWith("a context bundle holds at most 20 meetings, got 25\n", { status: 400 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      "a context bundle holds at most 20 meetings, got 25",
    );
  });

  it("reads a JSON error envelope too", async () => {
    respondWith(JSON.stringify({ error: 'format must be "markdown" or "json"' }), { status: 400 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      'format must be "markdown" or "json"',
    );
  });

  it("does not paste a served error page into the panel", async () => {
    respondWith("<html><body>Gateway problem</body></html>", { status: 400 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      "Cassini could not read that request for a bundle.",
    );
  });

  it("says a meeting is unavailable without saying which of the two reasons", async () => {
    // Not the served body: `http.NotFound` writes "404 page not found", which
    // says nothing about meetings.
    respondWith("404 page not found\n", { status: 404 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      "One of these meetings is not available to you, or this deployment cannot assemble bundles.",
    );
  });

  it("names Nextcloud when the operator could not read it as this user", async () => {
    respondWith("", { status: 502 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      "Cassini could not read these meetings from Nextcloud.",
    );
  });

  it("falls back to the status for anything else", async () => {
    respondWith("", { status: 503 });

    await expect(new AppDataProvider().loadContextBundle([entry("a")])).rejects.toThrow(
      "Could not prepare the bundle (HTTP 503).",
    );
  });
});

describe("AppDataProvider insights", () => {
  // The DataProvider seam is how the browse list learns that this build has an
  // operator behind it (D-721). Everything about the request itself lives in
  // insights/client.ts, so what is asserted here is only that these two are
  // wired to it and relay what it returns.

  it("lists the caller's runs from the insight routes, whatever their status", () => {
    const fetchMock = respondWith(
      JSON.stringify({
        insights: [
          { id: "ins_0123456789abcdef", status: "running", meetingIds: ["a"] },
          { id: "ins_00000000000000ff", status: "succeeded", meetingIds: ["b"] },
        ],
      }),
    );

    return new AppDataProvider().listInsights().then((insights) => {
      expect(new URL(fetchMock.mock.calls[0][0] as string).pathname).toBe(
        `${new URL(PROXY_BASE).pathname}insights`,
      );
      // A queued or running run belongs in the list too: it is a record that
      // exists before its content does, and dropping it would put the card back
      // to materialising out of nowhere a minute later.
      expect(insights.map((insight) => insight.status)).toEqual(["running", "succeeded"]);
    });
  });

  it("fetches one insight's document on its own", async () => {
    // Not part of the listing: N insights must not carry N documents over the
    // wire.
    const fetchMock = respondWith(
      JSON.stringify({
        id: "ins_0123456789abcdef",
        status: "succeeded",
        document: "# What we decided\n",
      }),
    );

    await expect(
      new AppDataProvider().loadInsightDocument("ins_0123456789abcdef"),
    ).resolves.toBe("# What we decided\n");
    expect(new URL(fetchMock.mock.calls[0][0] as string).pathname).toBe(
      `${new URL(PROXY_BASE).pathname}insights/ins_0123456789abcdef`,
    );
  });
});

describe("AppDataProvider annotations", () => {
  const job = {
    id: "job_1",
    kind: "merge",
    tagId: "tag_a",
    into: "tag_b",
    state: "running",
    total: 3,
    done: 0,
    failed: [],
    actor: "alice",
    startedAtUtc: "2026-09-11T10:00:00Z",
  };
  const calls = (fetchMock: ReturnType<typeof respondWith>) =>
    (fetchMock.mock.calls as unknown as [string, RequestInit][]).map(([url, init]) => ({
      path: url.replace(PROXY_BASE, ""),
      method: init.method ?? "GET",
      body: init.body,
      cache: init.cache,
    }));

  it("reads and writes the topic library with a fresh request id per write", async () => {
    const fetchMock = respondWith(JSON.stringify({ topic: {}, revisions: [], rooms: [] }));
    const provider = new AppDataProvider();
    await provider.loadTopicLibrary();
    await provider.saveTopic({ label: "hiring", definition: "Recruiting." });
    await provider.saveTopic({ tagId: "tag_h", expectRevision: 2, status: "retired" });
    await expect(provider.loadTopicHistory("tag_h")).resolves.toEqual({ revisions: [] });
    await provider.loadTopicHistory("tag_h", 21);
    await provider.redactTopicRevision("tag_h", 1);
    await provider.loadTopicTagRooms("tag_h");
    const got = calls(fetchMock).map(({ path, method, body, cache }) => ({ path, method, body: body ? JSON.parse(String(body)) : undefined, cache }));
    expect(got.map((c) => [c.path, c.method])).toEqual([
      ["annotations/topics", "GET"],
      ["annotations/topics/library", "POST"],
      ["annotations/topics/library/tag_h", "POST"],
      ["annotations/topics/library/tag_h/history", "GET"],
      ["annotations/topics/library/tag_h/history?before=21", "GET"],
      ["annotations/topics/library/tag_h/history/1", "POST"],
      ["annotations/topics/library/tag_h/rooms", "GET"],
    ]);
    expect(got.every((c) => c.cache === "no-store")).toBe(true);
    expect(got[1].body).toMatchObject({ label: "hiring", definition: "Recruiting.", requestId: expect.stringMatching(/^req_/) });
    expect(got[2].body).toEqual({ requestId: expect.stringMatching(/^req_/), expectRevision: 2, status: "retired" });
    expect(got[2].body.requestId).not.toBe(got[1].body.requestId);
    expect(got[5].body).toEqual({ requestId: expect.stringMatching(/^req_/), action: "redact" });
  });

  it("reads a topic history from a server with topic suggestions off as no revisions", async () => {
    respondWith(JSON.stringify({ enabled: false }));
    await expect(new AppDataProvider().loadTopicHistory("tag_h")).resolves.toEqual({ revisions: [] });
  });

  it("reads the review queue with its filters and sends a batch decision", async () => {
    const fetchMock = respondWith(JSON.stringify({ groups: [], results: [] }));
    const provider = new AppDataProvider();
    await provider.loadReviewQueue();
    await provider.loadReviewQueue({ room: "r 1", cursor: "50", limit: 10 });
    await provider.decideSuggestionBatch({ requestId: "req_1", tagId: "tag_a", meetingIds: ["m1", "m2"], decision: "confirm" });
    await provider.loadMeetingSuggestions(entry("m 1"));
    await provider.decideSuggestion(entry("m 1"), "tag_a", "reject", "req_2");
    expect(calls(fetchMock).map(({ path, method, body }) => [path, method, body])).toEqual([
      ["annotations/topics/review", "GET", undefined],
      ["annotations/topics/review?room=r+1&cursor=50&limit=10", "GET", undefined],
      ["annotations/topics/review/batch", "POST", JSON.stringify({ requestId: "req_1", tagId: "tag_a", meetingIds: ["m1", "m2"], decision: "confirm" })],
      ["annotations/topics/meetings/m%201", "GET", undefined],
      ["annotations/topics/meetings/m%201/tag_a", "POST", JSON.stringify({ requestId: "req_2", decision: "reject" })],
    ]);
  });

  it("reads the vocabulary beside the published archive, past the proxy's cache", async () => {
    const fetchMock = respondWith(JSON.stringify({ tags: [], meetings: [], coverage: { visible: 0, indexed: 0 } }));

    await new AppDataProvider().loadTagVocabulary();

    expect(calls(fetchMock)).toEqual([
      { path: "annotations/tags", method: "GET", body: undefined, cache: "no-store" },
    ]);
  });

  it("reads and writes one meeting's marks by its catalog id", async () => {
    const fetchMock = respondWith(JSON.stringify({ meetingId: "m 1", revision: 1, annotations: null, resolved: null }));
    const provider = new AppDataProvider();
    const request = { ops: [{ op: "unmark" as const, itemId: "mk_1" }], expectRevision: 1 };

    await provider.loadMeetingAnnotations(entry("m 1"));
    await provider.applyAnnotationOps(entry("m 1"), request);

    expect(calls(fetchMock)).toEqual([
      { path: "annotations/meetings/m%201", method: "GET", body: undefined, cache: "no-store" },
      { path: "annotations/meetings/m%201", method: "POST", body: JSON.stringify(request), cache: "no-store" },
    ]);
  });

  it("sends one atomic batch for the selected meetings", async () => {
    const answer = { results: [], tags: [] };
    const fetchMock = respondWith(JSON.stringify(answer));
    const request = { meetingIds: ["a", "b"], requestId: "bulk-1", ops: [{ op: "mark" as const, tag: { label: "new" }, target: { kind: "meeting" as const } }] };
    await expect(new AppDataProvider().applyAnnotationBatch(request)).resolves.toEqual(answer);
    expect(calls(fetchMock)).toEqual([{ path: "annotations/batch", method: "POST", body: JSON.stringify(request), cache: "no-store" }]);
  });

  it("changes a tag across the archive and hands back the job doing it", async () => {
    const fetchMock = respondWith(JSON.stringify({ tag: {}, job }));
    const provider = new AppDataProvider();

    await provider.updateTag("tag_a", { color: "red" });
    await expect(provider.mergeTag("tag_a", "tag_b")).resolves.toEqual(job);
    await expect(provider.deleteTag("tag_a")).resolves.toEqual(job);

    expect(calls(fetchMock).map(({ path, method, body }) => [path, method, body])).toEqual([
      ["annotations/tags/tag_a", "POST", '{"color":"red"}'],
      ["annotations/tags/tag_a/merge", "POST", '{"into":"tag_b"}'],
      ["annotations/tags/tag_a/delete", "POST", "{}"],
    ]);
  });

  it("deletes a meeting through its action subpath (D-861)", async () => {
    const fetchMock = respondWith(JSON.stringify({ meetingId: "m 1", deleted: true }));

    await expect(new AppDataProvider().deleteMeeting(entry("m 1"))).resolves.toBeUndefined();
    expect(calls(fetchMock)).toEqual([
      { path: "annotations/meetings/m%201/delete", method: "POST", body: "{}", cache: "no-store" },
    ]);
  });

  it("polls the tag job, and reads no job as null", async () => {
    const fetchMock = respondWith(JSON.stringify({ job: null }));

    await expect(new AppDataProvider().loadTagJob()).resolves.toBeNull();
    expect(calls(fetchMock)).toEqual([
      { path: "annotations/tags/job", method: "GET", body: undefined, cache: "no-store" },
    ]);
  });

  it("carries the operator's error code, and the tag a label already belongs to", async () => {
    respondWith(JSON.stringify({ error: "label-exists", tagId: "tag_b" }), { status: 409 });

    await expect(new AppDataProvider().updateTag("tag_a", { label: "budget" })).rejects.toMatchObject({
      name: "AnnotationError",
      status: 409,
      code: "label-exists",
      tagId: "tag_b",
    });
  });

  it("carries the words a proposed topic's wording reuses", async () => {
    respondWith(JSON.stringify({ error: "terms-from-meetings", terms: ["parking", "kerbside"] }), { status: 409 });

    await expect(new AppDataProvider().decideTopicProposal("p1", { requestId: "r1", action: "approve", label: "Parking", definition: "Kerbside parking." }))
      .rejects.toMatchObject({ name: "AnnotationError", status: 409, code: "terms-from-meetings", terms: ["parking", "kerbside"] });
  });

  it("carries how long a rate-limited passage preview waits", async () => {
    respondWith(JSON.stringify({ error: "preview-rate-limited" }), { status: 429, headers: { "Retry-After": "42" } });

    await expect(new AppDataProvider().previewTopicMatches("Parking."))
      .rejects.toMatchObject({ name: "AnnotationError", status: 429, code: "preview-rate-limited", retryAfterMs: 42_000 });
  });

  it("keeps the status when the refusal is not JSON", async () => {
    respondWith("404 page not found\n", { status: 404 });

    await expect(new AppDataProvider().loadTagVocabulary()).rejects.toMatchObject({
      name: "AnnotationError",
      status: 404,
      code: "",
    });
  });
});

describe("AppDataProvider speaker edits", () => {
  const answer = {
    available: true, reason: "", revision: 4, appliedRevision: 3, state: "applying", lastError: "",
    doc: { format: "cassini.speaker-edits.v1", revision: 4, splits: [{ speakerId: "spk_room" }], merges: [], labels: [] },
    participants: [{ id: "spk_room", label: "Meeting room laptop" }], report: null,
  };
  const calls = (fetchMock: ReturnType<typeof respondWith>) =>
    (fetchMock.mock.calls as unknown as [string, RequestInit][]).map(([url, init]) => ({
      path: url.replace(PROXY_BASE, ""),
      method: init.method ?? "GET",
      body: init.body,
      cache: init.cache,
    }));

  it("reads and saves a meeting's speakers beside its marks, past the proxy's cache", async () => {
    const fetchMock = respondWith(JSON.stringify(answer));
    const provider = new AppDataProvider();
    const doc = { splits: [{ speakerId: "spk_room" }], merges: [], labels: [] };

    await expect(provider.loadSpeakerEdits(entry("m 1"))).resolves.toEqual(answer);
    await expect(provider.saveSpeakerEdits(entry("m 1"), 3, doc)).resolves.toEqual(answer);

    expect(calls(fetchMock)).toEqual([
      { path: "annotations/meetings/m%201/speakers", method: "GET", body: undefined, cache: "no-store" },
      {
        path: "annotations/meetings/m%201/speakers",
        method: "POST",
        body: JSON.stringify({ expectRevision: 3, doc }),
        cache: "no-store",
      },
    ]);
  });

  it.each([
    [409, { error: "revision-conflict", revision: 7 }, { code: "revision-conflict", revision: 7 }],
    [409, { error: "busy" }, { code: "busy" }],
    [400, { error: "invalid", message: "label too long" }, { code: "invalid", detail: "label too long" }],
    [503, { error: "diarization-unavailable" }, { code: "diarization-unavailable" }],
    // A split meeting whose participant audio has gone since.
    [409, { error: "unavailable", reason: "no-source-audio" }, { code: "unavailable", reason: "no-source-audio" }],
    // Too many saves by this person across all meetings.
    [429, { error: "rate-limited", retryAfterMs: 90_000 }, { code: "rate-limited", retryAfterMs: 90_000 }],
    [404, { error: "meeting not found" }, { code: "not-found" }],
    [500, { error: "database is locked" }, { code: "" }],
  ])("reports a %i refusal as its typed code", async (status, body, expected) => {
    respondWith(JSON.stringify(body), { status });

    await expect(
      new AppDataProvider().saveSpeakerEdits(entry("m1"), 1, { splits: [], merges: [], labels: [] }),
    ).rejects.toMatchObject({ name: "SpeakerEditsError", status, ...expected });
  });

  // A 429 from anything in front of the operator (a proxy) has no JSON body,
  // only Retry-After in seconds: it is still "too many changes", with that wait.
  it("reports a bodiless 429 as rate-limited, with its Retry-After", async () => {
    respondWith("Too Many Requests\n", { status: 429, headers: { "Retry-After": "120" } });

    await expect(
      new AppDataProvider().saveSpeakerEdits(entry("m1"), 1, { splits: [], merges: [], labels: [] }),
    ).rejects.toMatchObject({ name: "SpeakerEditsError", status: 429, code: "rate-limited", retryAfterMs: 120_000 });
  });

  it("calls an older operator that has no speakers route not found", async () => {
    respondWith("404 page not found\n", { status: 404 });

    await expect(new AppDataProvider().loadSpeakerEdits(entry("m1"))).rejects.toMatchObject({
      name: "SpeakerEditsError",
      code: "not-found",
    });
  });
});

// A meeting's summary as its readers ask for it (D-814).
describe("AppDataProvider summary requests", () => {
  const state = {
    available: true, hasSummary: false, canWrite: true, canRegenerate: false, calls: 1, words: 120,
    estimatedInputTokens: 900, provider: "Hosted", model: "summary-model", external: true, state: "idle",
  };
  const calls = (fetchMock: ReturnType<typeof respondWith>) =>
    (fetchMock.mock.calls as unknown as [string, RequestInit][]).map(([url, init]) => ({
      path: url.replace(PROXY_BASE, ""),
      method: init.method ?? "GET",
      body: init.body,
      cache: init.cache,
    }));

  it("reads what a summary would cost and asks for one, past the proxy's cache", async () => {
    const fetchMock = respondWith(JSON.stringify(state));
    const provider = new AppDataProvider();
    await expect(provider.loadSummaryRequestState(entry("m 1"))).resolves.toEqual(state);
    await expect(provider.requestSummary(entry("m 1"), true)).resolves.toEqual(state);
    expect(calls(fetchMock)).toEqual([
      { path: "annotations/meetings/m%201/summary", method: "GET", body: undefined, cache: "no-store" },
      { path: "annotations/meetings/m%201/summary", method: "POST", body: JSON.stringify({ replace: true }), cache: "no-store" },
    ]);
  });

  it("sends the speaker edits' summary choice only when there is one", async () => {
    const fetchMock = respondWith(JSON.stringify({}));
    const provider = new AppDataProvider();
    const doc = { splits: [], merges: [], labels: [] };
    await provider.saveSpeakerEdits(entry("m1"), 2, doc);
    await provider.saveSpeakerEdits(entry("m1"), 2, doc, "rewrite");
    expect(calls(fetchMock).map((call) => call.body)).toEqual([
      JSON.stringify({ expectRevision: 2, doc }),
      JSON.stringify({ expectRevision: 2, doc, summary: "rewrite" }),
    ]);
  });

  it.each([
    [409, { error: "busy" }, "busy"],
    [409, { error: "has-summary" }, "has-summary"],
    [409, { error: "unavailable", reason: "summaries_off" }, "unavailable"],
    // The operator's 403 carries a sentence; the status is the code.
    [403, { error: "only an administrator or a moderator of the room can replace this summary" }, "forbidden"],
    [429, { error: "rate-limited", retryAfterMs: 1000 }, "rate-limited"],
    [404, { error: "meeting not found" }, "not-found"],
  ])("reports a %i refusal of a summary request as %s", async (status, body, code) => {
    respondWith(JSON.stringify(body), { status });
    await expect(new AppDataProvider().requestSummary(entry("m1"), false)).rejects.toMatchObject({ status, code });
  });
});

describe("AppDataProvider.retryInsight", () => {
  it("posts to the run's own retry path and returns the run the operator answered with", async () => {
    // The viewer puts this record in the list in place of the failed one, so
    // it has to be the operator's answer and not an optimistic copy (D-749).
    const fetchMock = respondWith(
      JSON.stringify({
        id: "ins_0123456789abcdef",
        status: "queued",
        attemptNumber: 2,
        meetingIds: ["m1"],
        error: "",
      }),
    );
    const run = await new AppDataProvider().retryInsight("ins_0123456789abcdef");
    expect(run.status).toBe("queued");
    expect(run.attemptNumber).toBe(2);
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe(`${PROXY_BASE}insights/ins_0123456789abcdef/retry`);
    expect(init.method).toBe("POST");
  });

  it("reports a race against a running run in the operator's own sentence", async () => {
    respondWith(JSON.stringify({ error: "This insight is already running." }), { status: 409 });
    await expect(new AppDataProvider().retryInsight("ins_0123456789abcdef")).rejects.toThrow(
      "already running",
    );
  });
});

describe("AppDataProvider.renameInsight", () => {
  it("posts the name to the run's own name path and returns the run the operator answered with", async () => {
    // The viewer puts this record in the list in place of the old one, so the
    // headline every surface shows is the operator's answer (D-791).
    const fetchMock = respondWith(
      JSON.stringify({
        id: "ins_0123456789abcdef",
        status: "succeeded",
        attemptNumber: 1,
        meetingIds: ["m1"],
        name: "Design sync",
        error: "",
      }),
    );
    const run = await new AppDataProvider().renameInsight("ins_0123456789abcdef", " Design sync ");
    expect(run.name).toBe("Design sync");
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe(`${PROXY_BASE}insights/ins_0123456789abcdef/name`);
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({ name: "Design sync" });
  });

  it("repeats the operator's reason for refusing a name", async () => {
    respondWith(JSON.stringify({ error: "a name cannot contain control characters" }), { status: 400 });
    await expect(new AppDataProvider().renameInsight("ins_0123456789abcdef", "a\tb")).rejects.toThrow(
      "a name cannot contain control characters",
    );
  });
});

describe("AppDataProvider.insightFilesUrl", () => {
  const record = {
    id: "ins_0123456789abcdef",
    status: "succeeded",
    documentPath: "Cassini Insights/Design sync · 3 meetings #2.md",
    documentFileId: "4242",
  } as unknown as InsightRecord;

  it("takes Nextcloud's own root from the page's scripts when they are there", () => {
    vi.stubGlobal("window", {
      location: { origin: "https://host.example", pathname: "/apps/cloud/index.php/apps/app_api/embedded/gocassini/viewer" },
    });
    vi.stubGlobal("OC", { getRootPath: () => "/apps/cloud" });
    expect(new AppDataProvider().insightFilesUrl(record)).toBe(
      "https://host.example/apps/cloud/apps/files/files/4242?dir=%2FCassini%20Insights&opendetails",
    );
  });

  it("falls back to the page's own URL without them, and to the folder without a file id", () => {
    vi.stubGlobal("window", {
      location: { origin: "https://cloud.example", pathname: "/index.php/apps/app_api/proxy/gocassini/viewer" },
    });
    expect(new AppDataProvider().insightFilesUrl(record)).toBe(
      "https://cloud.example/apps/files/files/4242?dir=%2FCassini%20Insights&opendetails",
    );
    expect(new AppDataProvider().insightFilesUrl({ ...record, documentFileId: undefined })).toBe(
      "https://cloud.example/apps/files/files?dir=%2FCassini%20Insights",
    );
  });
});

describe("AppDataProvider.agentConnection", () => {
  it("puts the MCP endpoint beside the published archive, under the proxy", () => {
    vi.stubGlobal("OC", { getRootPath: () => "" });
    const connection = new AppDataProvider().agentConnection();
    // The manifest declares `^mcp\/?$` at the app's root, a sibling of
    // published/ — not under it.
    expect(connection.endpoint).toBe(`${PROXY_BASE}mcp`);
    expect(connection.appPasswordsUrl).toBe("https://cloud.example/index.php/settings/user/security");
  });

  it("finds the security settings under a Nextcloud served from a subdirectory", () => {
    vi.stubGlobal("OC", { getRootPath: () => "/apps/cloud" });
    expect(new AppDataProvider().agentConnection().appPasswordsUrl).toBe(
      "https://cloud.example/apps/cloud/index.php/settings/user/security",
    );
  });

  it("does not guess where app passwords are made when the page cannot say", () => {
    vi.stubGlobal("OC", undefined);
    expect(new AppDataProvider().agentConnection().appPasswordsUrl).toBeNull();
  });
});
