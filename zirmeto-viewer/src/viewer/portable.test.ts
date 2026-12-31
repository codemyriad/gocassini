import { describe, expect, it } from "vitest";
import { gzipSync } from "node:zlib";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";

import {
  buildDisplayTranscriptFromArtifacts,
  buildReadableTranscriptFromPortable,
  buildTranscriptWordsFromPortable,
  describeMeeting,
  describeTranscript,
  getDefaultTranscriptId,
  listAvailableTranscripts,
  loadPortableTranscriptBody,
  pickDisplayForTranscript,
  readPortableAnnotations,
  readPortableSummaryMarkdown,
  readSplitDevices,
  sha256HexFallback,
  type PortableMeetingManifest,
  type PortablePayloadRef,
  type PortableTranscriptEntry,
} from "./portable";
import {
  buildTranscriptIndex,
  canonicalWordsForBlock,
  isLikelyCrosstalkTurn,
  validateDisplayTranscriptV1,
  validateReadableTranscriptV1,
  validateTranscriptWordsV1,
} from "../core/transcript";

// Mirrors scripts/export-static-meetings.test.ts — this module keeps an
// identical copy of describeMeeting for in-browser use.
describe("describeMeeting", () => {
  it("parses timestamped meeting ids", () => {
    expect(describeMeeting("daily-meeting--2026-03-05--12:38:29")).toEqual({
      title: "Daily Meeting",
      dateLabel: "2026-03-05 12:38",
    });
  });

  it("derives the date from ULID meeting ids instead of echoing the id", () => {
    // 01KKA70QN0 encodes 2026-03-09T21:11:00Z. That is a real UTC instant, so
    // it comes back as recordedAtUtc too and renders in the reader's clock;
    // the dateLabel keeps the legacy UTC digits.
    expect(describeMeeting("01KKA70QN0ABCDEFGHJKMNPQRS")).toEqual({
      title: "Untitled meeting",
      dateLabel: "2026-03-09 21:11",
      recordedAtUtc: "2026-03-09T21:11:00.000Z",
    });
  });

  it("handles ULID meeting ids with stt variant suffixes", () => {
    expect(describeMeeting("01KKA70QN0ABCDEFGHJKMNPQRS--stt-whisper-large-v3")).toEqual({
      title: "Untitled meeting",
      dateLabel: "2026-03-09 21:11",
      recordedAtUtc: "2026-03-09T21:11:00.000Z",
    });
  });

  it("gives a filename stamp no instant: its digits name no zone", () => {
    expect(describeMeeting("daily-meeting--2026-03-05--12:38:29")).not.toHaveProperty("recordedAtUtc");
    expect(describeMeeting("standup--20260918T152131")).not.toHaveProperty("recordedAtUtc");
  });

  it("keeps the plain-id fallback for ULID lookalikes with implausible timestamps", () => {
    expect(describeMeeting("00000000000000000000000000")).toEqual({
      title: "00000000000000000000000000",
      dateLabel: "00000000000000000000000000",
    });
  });

  it("does not treat lowercase ids as ULIDs", () => {
    // Operator job ids are always uppercase; lowercase stays a plain name.
    expect(describeMeeting("01kka70qn0abcdefghjkmnpqrs")).toEqual({
      title: "01kka70qn0abcdefghjkmnpqrs",
      dateLabel: "01kka70qn0abcdefghjkmnpqrs",
    });
  });

  it("does not treat 25- or 27-char Crockford strings as ULIDs", () => {
    expect(describeMeeting("01KKA70QN0ABCDEFGHJKMNPQR").dateLabel).toBe(
      "01KKA70QN0ABCDEFGHJKMNPQR",
    );
    expect(describeMeeting("01KKA70QN0ABCDEFGHJKMNPQRST").dateLabel).toBe(
      "01KKA70QN0ABCDEFGHJKMNPQRST",
    );
  });
});

describe("readPortableAnnotations", () => {
  const audio = "8e1f7499c6d5fba88c3bd9b69ecd3de1b07ae0cff65152c942c5e99062d01cbc";
  const v1 = () => ({
    format: "cassini.annotations.v1",
    revision: 4,
    audioOpusSha256: audio,
    tagNamespace: "urn:uuid:07e4eab6-4f5f-4cc4-8913-46432c5cd726",
    tags: [{ id: "tag_a", label: "hiring" }],
    items: [
      {
        id: "mk_1", tagId: "tag_a", target: { kind: "meeting" },
        createdAtUtc: "2026-09-10T11:23:54Z", actor: { kind: "person", id: "alice" }, operationId: "op_1",
      },
      {
        id: "mk_2", tagId: "tag_a", target: { kind: "time-range", startMs: 869000, endMs: 884000 },
        createdAtUtc: "2026-09-10T11:24:10Z", actor: { kind: "agent", id: "alice" }, operationId: "op_2",
      },
    ] as unknown[],
  });
  const manifestWith = (annotations: unknown): PortableMeetingManifest => ({
    integrity: { matchPolicy: "exact-opus-audio-v1", opusAudioSha256: audio },
    annotations,
  });

  it("reads a v1 document, both target kinds, resolved against this audio", () => {
    const got = readPortableAnnotations(manifestWith(v1()));
    expect(got).toEqual({
      format: "cassini.annotations.v1",
      revision: 4,
      audioOpusSha256: audio,
      tagNamespace: "urn:uuid:07e4eab6-4f5f-4cc4-8913-46432c5cd726",
      tags: [{ id: "tag_a", label: "hiring" }],
      items: [
        {
          id: "mk_1", tagId: "tag_a", target: { kind: "meeting" },
          createdAtUtc: "2026-09-10T11:23:54Z", actor: { kind: "person", id: "alice" }, operationId: "op_1",
        },
        {
          id: "mk_2", tagId: "tag_a", target: { kind: "time-range", startMs: 869000, endMs: 884000 },
          createdAtUtc: "2026-09-10T11:24:10Z", actor: { kind: "agent", id: "alice" }, operationId: "op_2",
        },
      ],
      resolved: true,
    });
  });

  it.each([
    { color: "purple", icon: "star" },
    { color: "teal", icon: "" },
    { color: "future-color", icon: "future-icon" },
  ])("preserves archived appearance %j", (appearance) => {
    const tag = { id: "tag_a", label: "hiring", ...appearance };
    const got = readPortableAnnotations(manifestWith({ ...v1(), tags: [tag] }));
    expect(got?.tags).toEqual([tag]);
    expect(got?.items).toHaveLength(2);
  });

  it("ignores malformed optional appearance without dropping tags or marks", () => {
    const got = readPortableAnnotations(manifestWith({
      ...v1(), tags: [{ id: "tag_a", label: "hiring", color: 42, icon: null }],
    }));
    expect(got?.tags).toEqual([{ id: "tag_a", label: "hiring" }]);
    expect(got?.items).toHaveLength(2);
  });

  it("reports marks made against other audio as unresolved", () => {
    const got = readPortableAnnotations(manifestWith({ ...v1(), audioOpusSha256: "e".repeat(64) }));
    expect(got?.resolved).toBe(false);
    // Still returned: unresolved marks are kept and flagged, not discarded.
    expect(got?.items).toHaveLength(2);
  });

  it("agrees with the Go reader that an upper-case binding does not resolve", () => {
    // internal/portable's Resolved lower-cases the recording's digest, not the
    // binding. The two readers must agree about which marks may be drawn.
    expect(readPortableAnnotations(manifestWith({ ...v1(), audioOpusSha256: audio.toUpperCase() }))?.resolved)
      .toBe(false);
  });

  it.each([
    ["absent", undefined],
    ["null", null],
    ["a string", "cassini.annotations.v1"],
    ["an array", [v1()]],
    ["an unknown format", { ...v1(), format: "cassini.annotations.v9" }],
    ["no format", { ...v1(), format: undefined }],
  ])("answers null for %s", (_label, annotations) => {
    expect(readPortableAnnotations(manifestWith(annotations))).toBeNull();
  });

  it("keeps what it can read of a damaged v1 document", () => {
    const doc = v1();
    doc.items.push(
      { id: "mk_orphan", tagId: "tag_missing", target: { kind: "meeting" } },
      { id: "mk_1", tagId: "tag_a", target: { kind: "meeting" } },
      { id: "mk_empty", tagId: "tag_a", target: { kind: "time-range", startMs: 10, endMs: 10 } },
      { id: "mk_negative", tagId: "tag_a", target: { kind: "time-range", startMs: -5, endMs: 10 } },
      { id: "mk_fraction", tagId: "tag_a", target: { kind: "time-range", startMs: 0.5, endMs: 10 } },
      { id: "mk_both", tagId: "tag_a", target: { kind: "meeting", startMs: 0 } },
      { id: "mk_speaker", tagId: "tag_a", target: { kind: "speaker" } },
      "not an object",
      { id: "mk_pipeline", tagId: "tag_a", target: { kind: "meeting" }, actor: { kind: "pipeline", id: "svc" } },
    );
    const got = readPortableAnnotations(manifestWith(doc));
    expect(got?.items.map((item) => item.id)).toEqual(["mk_1", "mk_2", "mk_pipeline"]);
    expect(got?.items[2]?.actor).toEqual({ kind: "pipeline", id: "svc" });
  });

  it("treats mistyped scalars as absent rather than failing", () => {
    const got = readPortableAnnotations(manifestWith({
      format: "cassini.annotations.v1", revision: "four", audioOpusSha256: 7, tags: "nope", items: {},
    }));
    expect(got).toMatchObject({ revision: 0, audioOpusSha256: "", tags: [], items: [], resolved: false });
  });

  it("does not alias the manifest it read", () => {
    const manifest = manifestWith(v1());
    const got = readPortableAnnotations(manifest);
    (manifest.annotations as { tags: Array<{ label: string }> }).tags[0]!.label = "changed";
    expect(got?.tags[0]?.label).toBe("hiring");
  });
});

describe("buildReadableTranscriptFromPortable", () => {
  it("synthesizes source word ids for transcript artifact words that omit them", () => {
    const transcript = {
      version: "transcript.words.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000, sha256: "" },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          speaker: "spk_1",
          startMs: 1000,
          endMs: 2200,
          text: "hello there",
          words: [
            { text: "hello", startMs: 1000, endMs: 1500 },
            { text: "there", startMs: 1500, endMs: 2000 },
          ],
        },
      ],
    };
    const readable = {
      version: "transcript.readable.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000 },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "rseg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 2200,
          text: "Hello there.",
        },
      ],
    };

    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);

    expect(display.blocks[0]?.tokens[0]).toMatchObject({
      text: "Hello",
      sourceWordIds: ["seg_000000:w_0"],
      startMs: 1000,
      endMs: 1500,
      alignment: "source",
    });
    expect(display.blocks[0]?.tokens[1]).toMatchObject({
      text: "there",
      sourceWordIds: ["seg_000000:w_1"],
      startMs: 1500,
      endMs: 2000,
      alignment: "source",
    });
    expect(display.blocks[0]?.timingCoverage).toBe(1);
  });

  it("keeps an interrupted block whole even with exact transcript words (D-690)", () => {
    const chimaWords = [
      ["Actually,", 54_981, 55_381],
      ["I", 55_381, 55_541],
      ["was", 55_541, 55_701],
      ["wondering", 55_701, 56_182],
      ["if", 56_182, 56_342],
      ["I", 56_342, 56_582],
      ["should", 56_582, 56_822],
      ["have", 56_822, 57_062],
      ["pinged", 57_062, 57_462],
      ["you", 57_462, 57_702],
      ["in", 57_701, 57_941],
      ["the", 57_942, 58_102],
      ["afternoon,", 58_102, 58_742],
      ["and", 58_742, 58_901],
      ["I", 58_901, 59_061],
      ["didn't", 59_061, 59_462],
      ["because", 59_462, 59_861],
      ["I", 59_861, 60_022],
      ["was", 60_022, 60_261],
      ["busy", 60_261, 60_621],
      ["doing", 60_621, 61_021],
      ["something", 61_021, 61_541],
      ["else.", 61_541, 62_021],
      ["It's", 77_541, 77_861],
      ["a", 77_861, 78_021],
      ["pity,", 78_021, 78_502],
      ["Chris,", 78_501, 79_061],
      ["you're", 79_061, 79_542],
      ["ruining", 79_542, 80_102],
      ["everything.", 80_102, 80_742],
    ];
    const portable = {
      meeting: { durationMs: 110_000 },
      speakers: [
        { id: "spk_chima", label: "chima" },
        { id: "spk_silvio", label: "Silvio" },
      ],
      transcript: {
        items: [
          ...chimaWords.map(([text, startMs, endMs], index) => ({
            id: `seg_chima_${index}`,
            speaker: "spk_chima",
            startMs,
            endMs,
            text,
          })),
          ...[
            ["Telling", 64_837, 65_470],
            ["Mattia", 65_470, 66_102],
            ["off", 66_102, 66_735],
            ["about", 66_735, 67_368],
            ["homework.", 67_368, 68_001],
          ].map(([text, startMs, endMs], index) => ({
            id: `seg_silvio_${index}`,
            speaker: "spk_silvio",
            startMs,
            endMs,
            text,
          })),
        ],
      },
      readableTranscript: {
        version: "transcript.readable.v1",
        speakers: [
          { id: "spk_chima", label: "chima" },
          { id: "spk_silvio", label: "Silvio" },
        ],
        segments: [
          {
            id: "readable_000002",
            speaker: "spk_chima",
            startMs: 54_981,
            endMs: 83_541,
            text: "Actually, I was wondering if I should have pinged you in the afternoon, and I didn't because I was busy doing something else. It's a pity, Chris, you're ruining everything.",
            sourceSegmentIds: chimaWords.map((_, index) => `seg_chima_${index}`),
            words: [
              "Actually,","I","was","wondering","if","I","should","have","pinged","you","in","the","afternoon,","and","I","didn't","because","I","was","busy","doing","something","else.","It's","a","pity,","Chris,","you're","ruining","everything.",
            ].map((text, index, words) => ({
              text,
              startMs: 54_981 + Math.floor(((83_541 - 54_981) * index) / words.length),
              endMs: 54_981 + Math.floor(((83_541 - 54_981) * (index + 1)) / words.length),
            })),
          },
          {
            id: "readable_000003",
            speaker: "spk_silvio",
            startMs: 64_837,
            endMs: 78_757,
            text: "Telling Mattia off about homework.",
            sourceSegmentIds: [0, 1, 2, 3, 4].map((index) => `seg_silvio_${index}`),
          },
        ],
      },
    };

    const transcript = buildTranscriptWordsFromPortable(portable as never);
    const readable = buildReadableTranscriptFromPortable(portable as never, transcript);
    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);
    const chimaBlocks = display.blocks.filter((block) => block.speaker === "spk_chima");

    // Exact transcript words do not cut the readable block in two; the viewer
    // annotates the interruption without rewriting the cleaned prose.
    expect(chimaBlocks).toHaveLength(1);
    expect(chimaBlocks[0]?.text).toContain("doing something else.");
    expect(chimaBlocks[0]?.text).toContain("It's a pity, Chris, you're ruining everything.");
    expect(chimaBlocks[0]?.startMs).toBe(54_981);
    expect(chimaBlocks[0]?.endMs).toBe(80_742);
  });

  it("leaves fully rewritten cleaned blocks untimed at the word level", () => {
    const transcript = {
      version: "transcript.words.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000, sha256: "" },
      speakers: [{ id: "spk_1", label: "Silvio" }],
      segments: [
        {
          id: "seg_1",
          speaker: "spk_1",
          startMs: 127_398,
          endMs: 128_197,
          text: "Mexicans",
          words: [
            { id: "w_1", text: "Mexicans", startMs: 127_398, endMs: 128_197 },
          ],
        },
      ],
    };
    const readable = {
      version: "transcript.readable.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000 },
      speakers: [{ id: "spk_1", label: "Silvio" }],
      segments: [
        {
          id: "rseg_1",
          speaker: "spk_1",
          startMs: 127_398,
          endMs: 128_197,
          text: "Makes sense.",
          sourceSegmentIds: ["seg_1"],
        },
      ],
    };

    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);
    const wordTokens = display.blocks[0]?.tokens.filter((token) => token.kind === "word") ?? [];

    expect(wordTokens).toMatchObject([
      {
        text: "Makes",
        alignment: "none",
      },
      {
        text: "sense",
        alignment: "none",
      },
    ]);
    expect(wordTokens.every((token) => token.startMs === undefined && token.endMs === undefined)).toBe(true);
    expect(display.blocks[0]?.timedWordCount).toBe(0);
    expect(display.blocks[0]?.wordCount).toBe(2);
    expect(display.blocks[0]?.timingCoverage).toBe(0);
  });

  it("leaves inserted cleaned words untimed when the ASR gap has no lexical overlap", () => {
    const transcript = {
      version: "transcript.words.v1" as const,
      media: { src: "meeting.opus", durationMs: 6_000, sha256: "" },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "seg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 3500,
          text: "we should buy now",
          words: [
            { id: "w_1", text: "we", startMs: 1000, endMs: 1300 },
            { id: "w_2", text: "should", startMs: 1300, endMs: 1700 },
            { id: "w_3", text: "buy", startMs: 1700, endMs: 2200 },
            { id: "w_4", text: "now", startMs: 2700, endMs: 3200 },
          ],
        },
      ],
    };
    const readable = {
      version: "transcript.readable.v1" as const,
      media: { src: "meeting.opus", durationMs: 6_000 },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "rseg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 3500,
          text: "We should buy it now.",
          sourceSegmentIds: ["seg_1"],
        },
      ],
    };

    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);
    const insertedToken = display.blocks[0]?.tokens.find((token) => token.text === "it");

    expect(insertedToken?.alignment).toBe("none");
    expect(insertedToken?.sourceWordIds).toEqual([]);
    expect(insertedToken?.startMs).toBeUndefined();
    expect(insertedToken?.endMs).toBeUndefined();
    expect(display.blocks[0]?.timedWordCount).toBe(4);
    expect(display.blocks[0]?.wordCount).toBe(5);
    expect(display.blocks[0]?.timingCoverage).toBe(0.8);
  });

  it("leaves paraphrased runs untimed when exact anchor overlap is weak", () => {
    const transcript = {
      version: "transcript.words.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000, sha256: "" },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "seg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 2600,
          text: "to it if they need to",
          words: [
            { id: "w_1", text: "to", startMs: 1000, endMs: 1200 },
            { id: "w_2", text: "it", startMs: 1200, endMs: 1400 },
            { id: "w_3", text: "if", startMs: 1400, endMs: 1600 },
            { id: "w_4", text: "they", startMs: 1600, endMs: 1800 },
            { id: "w_5", text: "need", startMs: 1800, endMs: 2000 },
            { id: "w_6", text: "to", startMs: 2000, endMs: 2200 },
          ],
        },
      ],
    };
    const readable = {
      version: "transcript.readable.v1" as const,
      media: { src: "meeting.opus", durationMs: 4_000 },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "rseg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 2600,
          text: "To approach it using greenfield to determine.",
          sourceSegmentIds: ["seg_1"],
        },
      ],
    };

    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);
    const usingToken = display.blocks[0]?.tokens.find((token) => token.text === "using");
    const greenfieldToken = display.blocks[0]?.tokens.find((token) => token.text === "greenfield");

    expect(usingToken?.alignment).toBe("none");
    expect(usingToken?.startMs).toBeUndefined();
    expect(usingToken?.endMs).toBeUndefined();
    expect(greenfieldToken?.alignment).toBe("none");
    expect(greenfieldToken?.startMs).toBeUndefined();
    expect(greenfieldToken?.endMs).toBeUndefined();
  });

  it("leaves edge-only rewritten cleaned words untimed without two-sided anchors", () => {
    const transcript = {
      version: "transcript.words.v1" as const,
      media: { src: "meeting.opus", durationMs: 6_000, sha256: "" },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "seg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 3000,
          text: "yeah because it was fine",
          words: [
            { id: "w_1", text: "yeah", startMs: 1000, endMs: 1300 },
            { id: "w_2", text: "because", startMs: 1300, endMs: 1700 },
            { id: "w_3", text: "it", startMs: 1700, endMs: 1900 },
            { id: "w_4", text: "was", startMs: 1900, endMs: 2200 },
            { id: "w_5", text: "fine", startMs: 2200, endMs: 2600 },
          ],
        },
      ],
    };
    const readable = {
      version: "transcript.readable.v1" as const,
      media: { src: "meeting.opus", durationMs: 6_000 },
      speakers: [{ id: "spk_1", label: "Alice" }],
      segments: [
        {
          id: "rseg_1",
          speaker: "spk_1",
          startMs: 1000,
          endMs: 3000,
          text: "Please publish this. Yeah, because it was fine. Later extras.",
          sourceSegmentIds: ["seg_1"],
        },
      ],
    };

    const display = buildDisplayTranscriptFromArtifacts(transcript, readable);
    const wordTokens = display.blocks[0]?.tokens.filter((token) => token.kind === "word") ?? [];
    const publishToken = wordTokens.find((token) => token.text === "publish");
    const yeahToken = wordTokens.find((token) => token.text === "Yeah");
    const laterToken = wordTokens.find((token) => token.text === "Later");

    expect(publishToken?.startMs).toBeUndefined();
    expect(publishToken?.endMs).toBeUndefined();
    expect(publishToken?.alignment).toBe("none");
    expect(yeahToken).toMatchObject({
      startMs: 1000,
      endMs: 1300,
      alignment: "source",
    });
    expect(laterToken?.startMs).toBeUndefined();
    expect(laterToken?.endMs).toBeUndefined();
    expect(laterToken?.alignment).toBe("none");
    expect(display.blocks[0]?.timedWordCount).toBe(5);
    expect(display.blocks[0]?.wordCount).toBe(10);
    expect(display.blocks[0]?.timingCoverage).toBe(0.5);
  });
});

function encodeTranscriptBodyAsTags(
  bodyJSON: unknown,
  prefix: string,
  chunkSize = 4096,
): { tags: Record<string, string>; payloadRef: PortablePayloadRef } {
  const json = JSON.stringify(bodyJSON);
  const raw = new TextEncoder().encode(json);
  const gzip = gzipSync(raw);
  const b64url = Buffer.from(gzip)
    .toString("base64")
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "");
  const chunks: string[] = [];
  for (let offset = 0; offset < b64url.length; offset += chunkSize) {
    chunks.push(b64url.slice(offset, offset + chunkSize));
  }
  const tags: Record<string, string> = {};
  chunks.forEach((chunk, index) => {
    tags[`${prefix}${String(index).padStart(3, "0")}`] = chunk;
  });
  const sha256 = createHash("sha256").update(raw).digest("hex");
  return {
    tags,
    payloadRef: {
      prefix,
      chunkCount: chunks.length,
      sha256,
      rawBytes: raw.byteLength,
      gzipBytes: gzip.byteLength,
      mime: "application/vnd.cassini.transcript-words+json",
      encoding: "base64url+gzip+utf8json",
    },
  };
}

describe("loadPortableTranscriptBody", () => {
  it("round-trips a transcript body through the chunk set and verifies sha256", async () => {
    const body = {
      format: "cassini.words.v1",
      language: "en",
      wordCount: 2,
      items: [
        { speaker: "speaker_0", startMs: 0, endMs: 400, text: "hello" },
        { speaker: "speaker_0", startMs: 400, endMs: 800, text: "world" },
      ],
    };
    const { tags, payloadRef } = encodeTranscriptBodyAsTags(body, "CASSINI_TX_PARAKEET_PAYLOAD_");

    const decoded = await loadPortableTranscriptBody(tags, payloadRef);

    expect(decoded).toEqual(body);
  });

  it("has a pure sha256 fallback for HTTP origins without WebCrypto subtle", () => {
    const raw = new TextEncoder().encode("portable transcript body");
    expect(sha256HexFallback(raw)).toBe(
      createHash("sha256").update(raw).digest("hex"),
    );
  });

  it("throws when sha256 in payloadRef does not match the decoded body", async () => {
    const body = { format: "cassini.words.v1", wordCount: 0, items: [] };
    const { tags, payloadRef } = encodeTranscriptBodyAsTags(body, "CASSINI_TX_CANARY_PAYLOAD_");
    const tampered: PortablePayloadRef = {
      ...payloadRef,
      sha256: "0".repeat(64),
    };

    await expect(loadPortableTranscriptBody(tags, tampered)).rejects.toThrow(/sha256 mismatch/);
  });

  it("throws when a numbered chunk is missing from the tag map", async () => {
    const body = { format: "cassini.words.v1", wordCount: 0, items: [] };
    const { tags, payloadRef } = encodeTranscriptBodyAsTags(body, "CASSINI_TX_PARAKEET_PAYLOAD_");
    delete tags[`${payloadRef.prefix}000`];

    await expect(loadPortableTranscriptBody(tags, payloadRef)).rejects.toThrow(
      /missing transcript payload chunk/,
    );
  });

  it("rejects payloadRef with non-positive chunkCount", async () => {
    const ref: PortablePayloadRef = {
      prefix: "CASSINI_TX_BAD_PAYLOAD_",
      chunkCount: 0,
      sha256: "0".repeat(64),
      rawBytes: 0,
      gzipBytes: 0,
      mime: "application/json",
      encoding: "base64url+gzip+utf8json",
    };
    await expect(loadPortableTranscriptBody({}, ref)).rejects.toThrow(/invalid chunkCount/);
  });
});

function makeTranscriptEntry(
  overrides: Partial<PortableTranscriptEntry> & { id: string },
): PortableTranscriptEntry {
  return {
    format: "cassini.words.v1",
    payloadRef: {
      prefix: `CASSINI_TX_${overrides.id.toUpperCase()}_PAYLOAD_`,
      chunkCount: 1,
      sha256: "0".repeat(64),
    },
    ...overrides,
  };
}

describe("listAvailableTranscripts / describeTranscript", () => {
  it("distinguishes empty completed results from unfinished jobs and old style labels", () => {
    const url = new URL(
      "../../../zirmeto-go-recorder/internal/transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json",
      import.meta.url,
    );
    const { emptyResultCases } = JSON.parse(readFileSync(url, "utf8"));
    expect(emptyResultCases).toHaveLength(17);
    for (const test of emptyResultCases) {
      const transcripts = Object.keys(test.payloads).map((id) => {
        const entry = makeTranscriptEntry({ id, wordCount: 0, default: id === test.defaultId });
        entry.payloadRef.sha256 = test.payloads[id];
        return entry;
      });
      const styles = listAvailableTranscripts({ transcripts, transcript: { items: [] }, x: test.x });
      const selected = styles.find(entry => entry.id === test.selectedId);
      expect.soft(selected?.style, test.id).toBe(test.expected.style);
    }
  });

  it("uses the same saved styles as the recorder across adoption and body replacements", () => {
    const url = new URL(
      "../../../zirmeto-go-recorder/internal/transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json",
      import.meta.url,
    );
    const { portableFileCases } = JSON.parse(readFileSync(url, "utf8"));
    expect(portableFileCases).toHaveLength(14);
    for (const test of portableFileCases) {
      for (const id of Object.keys(test.payloads)) {
        const entry = makeTranscriptEntry({ id });
        entry.payloadRef.sha256 = test.payloads[id];
        const descriptor = describeTranscript(entry, { x: test.x }, id === test.defaultId);
        expect(descriptor.style ?? null, test.id + "/" + id).toBe(test.expected[id]);
      }
    }
  });

  it("rejects a manifest without transcript descriptors", () => {
    expect(() => listAvailableTranscripts({} as PortableMeetingManifest)).toThrow(
      /no transcripts/,
    );
    expect(() => getDefaultTranscriptId({} as PortableMeetingManifest)).toThrow(
      /no transcripts/,
    );
  });

  it("labels published transcripts from the transcript id, not the engine name", () => {
    const manifest: PortableMeetingManifest = {
      version: 1,
      transcripts: [
        makeTranscriptEntry({ id: "parakeet" }),
        makeTranscriptEntry({ id: "canary", default: true }),
      ],
      provenance: {
        speechToText: {
          parakeet: { engine: "sherpa-onnx", model: "parakeet-model" },
          canary: { engine: "sherpa-onnx", model: "canary-model" },
        },
      } as unknown,
    };
    const list = listAvailableTranscripts(manifest);
    // Labels come from the transcript id so they stay distinct even when both
    // entries share an engine — this is the parakeet+canary demo case.
    expect(list.map((entry) => entry.label)).toEqual(["Parakeet", "Canary"]);
    // Engine/model/backend land in description for the tooltip.
    expect(list[0]?.description).toContain("sherpa-onnx");
    expect(list[0]?.description).toContain("parakeet-model");
    expect(list[1]?.description).toContain("canary-model");
    expect(getDefaultTranscriptId(manifest)).toBe("canary");
  });

  it("uses the published indexed shape", () => {
    const manifest: PortableMeetingManifest = {
      version: 1,
      integrity: {
        matchPolicy: "exact-opus-audio-v1",
        opusAudioSha256: "a".repeat(64),
      },
      transcripts: [makeTranscriptEntry({ id: "parakeet", default: true })],
    };
    expect(listAvailableTranscripts(manifest).map((entry) => entry.id)).toEqual(["parakeet"]);
    expect(getDefaultTranscriptId(manifest)).toBe("parakeet");
  });

  it("keeps labels unique when two transcripts share engine, backend, and model fields", () => {
    // Regression: an older version of describeTranscript labeled by engine
    // first, so two sherpa-onnx transcripts both rendered as "sherpa-onnx".
    const manifest: PortableMeetingManifest = {
      version: 1,
      transcripts: [
        makeTranscriptEntry({ id: "tx-a" }),
        makeTranscriptEntry({ id: "tx-b" }),
      ],
      provenance: {
        speechToText: {
          "tx-a": { engine: "shared", backend: "shared", model: "shared" },
          "tx-b": { engine: "shared", backend: "shared", model: "shared" },
        },
      } as unknown,
    };
    const labels = listAvailableTranscripts(manifest).map((entry) => entry.label);
    expect(new Set(labels).size).toBe(2);
    expect(labels).toEqual(["Tx A", "Tx B"]);
  });

  it("humanizes transcript ids that contain hyphens and underscores", () => {
    const entry = makeTranscriptEntry({ id: "whisper-large-v3_en" });
    const descriptor = describeTranscript(entry, { version: 1 } as PortableMeetingManifest, false);
    expect(descriptor.label).toBe("Whisper Large V3 En");
    expect(descriptor.description).toBe("");
  });
});

describe("readPortableSummaryMarkdown", () => {
  // The producer writes base64.StdEncoding (padded), so mirror that exactly.
  const summaryMarkdown = "# Summary\n\n- Décidé: ship it\n";
  const summaryAttachment = {
    name: "summary.md",
    mime: "text/markdown",
    contentBase64: Buffer.from(summaryMarkdown, "utf8").toString("base64"),
  };

  it("decodes the summary.md attachment as UTF-8 markdown", () => {
    expect(readPortableSummaryMarkdown({ attachments: [summaryAttachment] })).toBe(summaryMarkdown);
  });

  it("matches by name only, tolerating case and mime", () => {
    const manifest = {
      attachments: [
        { name: "notes.txt", mime: "text/plain", contentBase64: Buffer.from("no").toString("base64") },
        { ...summaryAttachment, name: " SUMMARY.MD ", mime: "application/octet-stream" },
      ],
    };
    expect(readPortableSummaryMarkdown(manifest)).toBe(summaryMarkdown);
  });

  it("returns null when the file carries no summary", () => {
    expect(readPortableSummaryMarkdown({})).toBeNull();
    expect(readPortableSummaryMarkdown({ attachments: [] })).toBeNull();
    expect(
      readPortableSummaryMarkdown({
        attachments: [{ name: "notes.txt", contentBase64: Buffer.from("no").toString("base64") }],
      }),
    ).toBeNull();
  });

  it("returns null for an empty or undecodable attachment instead of throwing", () => {
    expect(
      readPortableSummaryMarkdown({ attachments: [{ name: "summary.md", contentBase64: "" }] }),
    ).toBeNull();
    expect(
      readPortableSummaryMarkdown({
        attachments: [{ name: "summary.md", contentBase64: Buffer.from("   \n").toString("base64") }],
      }),
    ).toBeNull();
    expect(
      readPortableSummaryMarkdown({ attachments: [{ name: "summary.md", contentBase64: "%%% not base64 %%%" }] }),
    ).toBeNull();
    // Valid base64 of bytes that are not UTF-8.
    expect(
      readPortableSummaryMarkdown({
        attachments: [{ name: "summary.md", contentBase64: Buffer.from([0xff, 0xfe, 0xc0]).toString("base64") }],
      }),
    ).toBeNull();
    expect(readPortableSummaryMarkdown({ attachments: [{ name: "summary.md" }] })).toBeNull();
  });
});

describe("pickDisplayForTranscript", () => {
  const manifest: PortableMeetingManifest = {
    version: 1,
    readableTranscripts: [
      {
        id: "readable-paired-canary",
        role: "display",
        format: "transcript.display.v1",
        sourceTranscriptId: "canary",
        payloadRef: { prefix: "X_", chunkCount: 1, sha256: "0".repeat(64) },
      },
      {
        id: "readable-default",
        role: "display",
        format: "transcript.display.v1",
        default: true,
        sourceTranscriptId: "parakeet",
        payloadRef: { prefix: "Y_", chunkCount: 1, sha256: "0".repeat(64) },
      },
    ],
  };

  it("matches sourceTranscriptId", () => {
    expect(pickDisplayForTranscript(manifest, "canary")?.id).toBe("readable-paired-canary");
  });

  it("matches another transcript to its own readable body", () => {
    expect(pickDisplayForTranscript(manifest, "parakeet")?.id).toBe("readable-default");
  });

  it("does not substitute a body derived from another transcript", () => {
    expect(pickDisplayForTranscript(manifest, "whisper")).toBeNull();
  });

  it("prefers the flagged default after filtering by role and source", () => {
    const paired = manifest.readableTranscripts![0]!;
    const withVariants = {
      ...manifest,
      readableTranscripts: [
        { ...paired, id: "cleanup", role: "readable-cleanup", default: true },
        paired,
        { ...paired, id: "display-later", default: true },
      ],
    };
    expect(pickDisplayForTranscript(withVariants, "canary")?.id).toBe("display-later");
  });

  it("returns null when no readable transcripts are present", () => {
    expect(pickDisplayForTranscript({} as PortableMeetingManifest, "anything")).toBeNull();
  });
});

// Attribution provenance rides on the raw-asr items of a portable manifest
// (optional attributionGapDb / lowConfidenceSpeaker keys; null = not
// measured). The re-projection into canonical words must keep it, or every
// meeting opened from a .opus loses the crosstalk evidence.
describe("buildTranscriptWordsFromPortable attribution carry", () => {
  const manifestWithItem = (item: Record<string, unknown>) => ({
    meeting: { durationMs: 5000 },
    speakers: [
      { id: "spk_ana", label: "Ana" },
      { id: "spk_ben", label: "Ben" },
    ],
    transcript: {
      items: [
        { speaker: "spk_ana", startMs: 0, endMs: 500, text: "we" },
        item,
      ],
    },
  });

  it("rejects a transcript body item containing more than one word", () => {
    expect(() => buildTranscriptWordsFromPortable(
      manifestWithItem({ speaker: "spk_ben", startMs: 900, endMs: 1400, text: "two words" }) as never,
    )).toThrow("portable transcript item 1 must contain exactly one word");
  });

  it("copies attributionGapDb and lowConfidenceSpeaker from an item onto its word", () => {
    const transcript = buildTranscriptWordsFromPortable(
      manifestWithItem({
        speaker: "spk_ben",
        startMs: 900,
        endMs: 1400,
        text: "yeah",
        attributionGapDb: 31.7,
        lowConfidenceSpeaker: true,
      }) as never,
    );
    expect(transcript.segments[1]?.words[0]).toMatchObject({
      text: "yeah",
      attributionGapDb: 31.7,
      lowConfidenceSpeaker: true,
    });
    // The unflagged item's word carries neither key.
    expect(transcript.segments[0]?.words[0]).not.toHaveProperty("attributionGapDb");
    expect(transcript.segments[0]?.words[0]).not.toHaveProperty("lowConfidenceSpeaker");
  });

  it("round-trips a flagged item into an index the crosstalk judgement fires on", () => {
    const transcript = validateTranscriptWordsV1(
      buildTranscriptWordsFromPortable(
        manifestWithItem({
          speaker: "spk_ben",
          startMs: 900,
          endMs: 1400,
          text: "yeah",
          attributionGapDb: 31.7,
          lowConfidenceSpeaker: true,
        }) as never,
      ) as unknown,
    );
    const index = buildTranscriptIndex(transcript);
    expect(isLikelyCrosstalkTurn(index.segments[1]!.words)).toBe(true);
    expect(isLikelyCrosstalkTurn(index.segments[0]!.words)).toBe(false);
  });

  it("treats null attribution values as not measured and still validates", () => {
    const transcript = buildTranscriptWordsFromPortable(
      manifestWithItem({
        speaker: "spk_ben",
        startMs: 900,
        endMs: 1400,
        text: "yeah",
        attributionGapDb: null,
        lowConfidenceSpeaker: null,
      }) as never,
    );
    const word = transcript.segments[1]?.words[0];
    expect(word).not.toHaveProperty("attributionGapDb");
    expect(word).not.toHaveProperty("lowConfidenceSpeaker");
    expect(() => validateTranscriptWordsV1(transcript as unknown)).not.toThrow();
  });

  it("drops non-finite or non-numeric gaps so the validator never sees them", () => {
    for (const gap of [Number.NaN, Number.POSITIVE_INFINITY, "loud"]) {
      const transcript = buildTranscriptWordsFromPortable(
        manifestWithItem({
          speaker: "spk_ben",
          startMs: 900,
          endMs: 1400,
          text: "yeah",
          attributionGapDb: gap,
        }) as never,
      );
      expect(transcript.segments[1]?.words[0]).not.toHaveProperty("attributionGapDb");
      expect(() => validateTranscriptWordsV1(transcript as unknown)).not.toThrow();
    }
  });

});

// The JSON-directory shape: canonical words already carry ids and flags, and
// readable segments reference the REAL canonical segment ids. The display
// judgement must fire here through the same canonicalWordsForBlock mapping the
// portable path uses.
describe("display judgement over the JSON-directory artifacts", () => {
  it("carries per-word flags from canonical words into the display-block judgement", () => {
    const rawTranscript = {
      version: "transcript.words.v1",
      media: { src: "meeting.webm", durationMs: 10_000 },
      speakers: [
        { id: "spk_ana", label: "Ana" },
        { id: "spk_ben", label: "Ben" },
      ],
      segments: [
        {
          id: "seg_000000",
          speaker: "spk_ana",
          startMs: 0,
          endMs: 2000,
          text: "hello there ben",
          words: [
            { id: "seg_000000:w_0", text: "hello", startMs: 0, endMs: 500, attributionGapDb: -22.4 },
            { id: "seg_000000:w_1", text: "there", startMs: 500, endMs: 1200, attributionGapDb: -19.1 },
            { id: "seg_000000:w_2", text: "ben", startMs: 1200, endMs: 2000, attributionGapDb: -25.0 },
          ],
        },
        {
          id: "seg_000001",
          speaker: "spk_ben",
          startMs: 2600,
          endMs: 3600,
          text: "budget approved",
          words: [
            {
              id: "seg_000001:w_0",
              text: "budget",
              startMs: 2600,
              endMs: 3100,
              attributionGapDb: 14.2,
              lowConfidenceSpeaker: true,
            },
            {
              id: "seg_000001:w_1",
              text: "approved",
              startMs: 3100,
              endMs: 3600,
              attributionGapDb: 15.8,
              lowConfidenceSpeaker: true,
            },
          ],
        },
      ],
    };
    const rawReadable = {
      version: "transcript.readable.v1",
      media: { src: "meeting.webm", durationMs: 10_000 },
      speakers: rawTranscript.speakers,
      sourceTranscriptVersion: "transcript.words.v1",
      segments: [
        {
          id: "r_seg_000000",
          speaker: "spk_ana",
          startMs: 0,
          endMs: 2000,
          text: "Hello there, Ben.",
          sourceSegmentIds: ["seg_000000"],
        },
        {
          id: "r_seg_000001",
          speaker: "spk_ben",
          startMs: 2600,
          endMs: 3600,
          text: "Budget approved.",
          sourceSegmentIds: ["seg_000001"],
        },
      ],
    };

    const display = validateDisplayTranscriptV1(
      buildDisplayTranscriptFromArtifacts(rawTranscript as never, rawReadable as never) as unknown,
    );
    const index = buildTranscriptIndex(validateTranscriptWordsV1(rawTranscript));

    const judged = display.blocks.map((block) => ({
      speaker: block.speaker,
      words: canonicalWordsForBlock(index, block).length,
      crosstalk: isLikelyCrosstalkTurn(canonicalWordsForBlock(index, block)),
    }));
    expect(judged).toEqual([
      { speaker: "spk_ana", words: 3, crosstalk: false },
      { speaker: "spk_ben", words: 2, crosstalk: true },
    ]);
  });
});

// After a shared device is separated, the file's one roster lists its voices
// while the original transcript kept beside the separated one still credits
// the device. Switching to the original must not fail on an unknown speaker.
describe("buildTranscriptWordsFromPortable original transcript after separation", () => {
  const separatedRoster = [
    { id: "spk_room~1", label: "Room laptop · Speaker 1" },
    { id: "spk_room~2", label: "Mira" },
    { id: "spk_ben", label: "Ben" },
  ];
  const original = (speakers: Array<Record<string, unknown>>) => ({
    meeting: { durationMs: 5000 },
    speakers,
    transcript: {
      items: [
        { speaker: "spk_room", startMs: 0, endMs: 400, text: "hello" },
        { speaker: "spk_ben", startMs: 900, endMs: 1300, text: "hi" },
      ],
    },
  });

  it("names the device from its voices' default labels", () => {
    const transcript = validateTranscriptWordsV1(
      buildTranscriptWordsFromPortable(original(separatedRoster) as never),
    );
    // The device goes just before its voices, not after everyone else.
    expect(transcript.speakers).toEqual([
      { id: "spk_room", label: "Room laptop" },
      ...separatedRoster,
    ]);
  });

  it("puts the device before its first voice wherever that is in the roster", () => {
    const roster = [
      { id: "spk_ana", label: "Ana" },
      { id: "spk_room~2", label: "Room laptop · Speaker 2" },
      { id: "spk_ben", label: "Ben" },
      { id: "spk_room~1", label: "Room laptop · Speaker 1" },
    ];
    const transcript = validateTranscriptWordsV1(buildTranscriptWordsFromPortable(original(roster) as never));
    expect(transcript.speakers.map((speaker) => speaker.id)).toEqual([
      "spk_ana", "spk_room", "spk_room~2", "spk_ben", "spk_room~1",
    ]);
  });

  it("still appends a speaker that is neither in the roster nor a split device", () => {
    const transcript = validateTranscriptWordsV1(
      buildTranscriptWordsFromPortable(original([{ id: "spk_ben", label: "Ben" }]) as never),
    );
    expect(transcript.speakers).toEqual([
      { id: "spk_ben", label: "Ben" },
      { id: "spk_room", label: "spk_room" },
    ]);
  });

  // The producer keeps the device in the roster, marked with the voices that
  // replace it, so readers before this change still find every speaker.
  const keptRoster = [
    { id: "spk_room", label: "Meeting room laptop", "x-separatedInto": ["spk_room~1", "spk_room~2"] },
    { id: "spk_room~1", label: "Leo" },
    { id: "spk_room~2", label: "Mira" },
    { id: "spk_ben", label: "Ben" },
  ];

  it("lists the device the roster keeps only on the transcript that credits it", () => {
    const originalTranscript = validateTranscriptWordsV1(buildTranscriptWordsFromPortable(original(keptRoster) as never));
    expect(originalTranscript.speakers).toEqual([
      { id: "spk_room", label: "Meeting room laptop" },
      { id: "spk_room~1", label: "Leo" },
      { id: "spk_room~2", label: "Mira" },
      { id: "spk_ben", label: "Ben" },
    ]);
    const separatedTranscript = validateTranscriptWordsV1(
      buildTranscriptWordsFromPortable({
        ...original(keptRoster),
        transcript: { items: [{ speaker: "spk_room~1", startMs: 0, endMs: 400, text: "hello" }] },
      } as never),
    );
    expect(separatedTranscript.speakers.map((speaker) => speaker.id)).toEqual(["spk_room~1", "spk_room~2", "spk_ben"]);
    expect(readSplitDevices(keptRoster)).toEqual([{ id: "spk_room", label: "Meeting room laptop" }]);
    expect(readSplitDevices(separatedRoster)).toEqual([]);
  });

  it("falls back to the device id when every voice has been renamed", () => {
    const renamed = [
      { id: "spk_room~1", label: "Leo" },
      { id: "spk_room~2", label: "Mira" },
      { id: "spk_ben", label: "Ben" },
    ];
    const transcript = validateTranscriptWordsV1(buildTranscriptWordsFromPortable(original(renamed) as never));
    expect(transcript.speakers).toContainEqual({ id: "spk_room", label: "spk_room" });
  });

  // Found on the installed stack: switching to "raw-asr" loaded the words but
  // failed on "readable segment r_seg_000000 references unknown speaker", as
  // the readable paragraphs took their speakers from the roster alone.
  it("builds readable paragraphs that credit the device too", () => {
    const manifest = original(separatedRoster) as never;
    const transcript = validateTranscriptWordsV1(buildTranscriptWordsFromPortable(manifest));
    const readable = validateReadableTranscriptV1(buildReadableTranscriptFromPortable(manifest, transcript));
    expect(readable.segments.map((segment) => segment.speaker)).toEqual(["spk_room", "spk_ben"]);
    expect(readable.speakers).toEqual([{ id: "spk_room", label: "Room laptop" }, ...separatedRoster]);
  });
});

describe("transcript switcher labels", () => {
  it("names the separated and original transcripts for a reader", () => {
    const manifest = { version: 1 } as PortableMeetingManifest;
    expect(describeTranscript(makeTranscriptEntry({ id: "separated-voices" }), manifest, true).label).toBe("Separated voices");
    expect(describeTranscript(makeTranscriptEntry({ id: "raw-asr" }), manifest, false).label).toBe("Original");
  });
});
