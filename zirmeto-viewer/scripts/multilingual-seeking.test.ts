import { describe, expect, it } from "vitest";
import { buildTranscriptIndex, judgedDisplaySegments } from "../src/core/transcript";
import { tokensPreserveText, transcriptWordParts } from "../src/core/wordInteraction";
import {
  buildDisplayTranscriptFromArtifacts,
  buildTranscriptWordsFromPortable,
  buildReadableTranscriptFromPortable,
} from "../src/viewer/portable";
import { buildDisplayTranscriptFromArtifacts as exportDisplay } from "./export-static-meetings.mjs";

describe.each([
  ["portable viewer", buildDisplayTranscriptFromArtifacts],
  ["static export", exportDisplay],
] as const)("%s multilingual seeking", (_, project) => {
  function display(texts: string[], prose?: string, ends?: number[]) {
    const items = texts.map((text, i) => ({
      text, speaker: "maya", startMs: i * 500, endMs: ends?.[i] ?? i * 500 + 450,
    }));
    const portable = { transcript: { items } };
    const transcript = buildTranscriptWordsFromPortable(portable, "blob:local");
    const readable = buildReadableTranscriptFromPortable(portable, transcript);
    if (prose) readable.segments[0]!.text = prose;
    const result = project(transcript, readable);
    const blocks = judgedDisplaySegments(buildTranscriptIndex(transcript), result);
    for (const block of blocks) {
      expect(tokensPreserveText(block.text, block.tokens)).toBe(true);
      expect(block.referencesRejected).toBeFalsy();
    }
    const parts = blocks.flatMap(transcriptWordParts);
    return { block: result.blocks[0], targets: parts.filter((part) => part.startMs !== undefined) };
  }

  it("keeps repeated words and an unsplit mixed-script phrase at source precision", () => {
    const words = ["Lunch", "今天", "今天", "，", "我喝了茶,然后去office", "café"];
    const { targets, block } = display(words);
    expect(targets).toMatchObject([0, 1, 2, 4, 5].map((i) => ({
      text: words[i], startMs: i * 500, endMs: i * 500 + 450, alignment: "source",
    })));
    expect(block).toMatchObject({ wordCount: 5, timedWordCount: 5, timingCoverage: 1 });
  });

  it("keeps punctuation outside controls and combining marks inside", () => {
    const { targets } = display(["Hello,", "「你好！」", "don't", "U.S.", "cafe\u0301."]);
    expect(targets.map((target) => target.text)).toEqual(["Hello", "你好", "don't", "U.S", "cafe\u0301"]);
  });

  it("keeps adjacent source boundaries without inserting spaces", () => {
    const { targets } = display(["今天", "很好"], "今天很好");
    expect(targets.map((target) => target.startMs)).toEqual([0, 500]);
  });

  it("only attributes unchanged words in rewritten text to the source", () => {
    const { targets, block } = display(["早上好", "café"], "晚上好 café");
    expect(block.text).toBe("晚上好 café");
    expect(targets.filter((part) => part.alignment === "source")).toMatchObject([{ text: "café", startMs: 500 }]);
  });

  it("covers overlapping intervals without seeking into an inverted interval", () => {
    const { targets, block } = display(["今天", "好", "冷"], undefined, [1400, 900, 950]);
    expect(block).toMatchObject({ startMs: 0, endMs: 1400, timedWordCount: 2, timingCoverage: 2 / 3 });
    expect(targets.map((part) => part.text)).toEqual(["今天", "好"]);
  });
});
