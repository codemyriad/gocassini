import { describe, expect, it } from "vitest";
import { findTargetToken } from "./audit-portable-token-audio.mjs";
import { findTokenSpan } from "./inspect-portable-token-timing.mjs";

describe("portable token diagnostics", () => {
  const tokens = ["昨天", "今天", "今天", "我喝了茶,然后去office", "café"].map((text, i) => ({
    text, spaceBefore: i >= 3, startMs: i * 500, endMs: i * 500 + 450,
  }));
  const block = { text: "昨天今天今天 我喝了茶,然后去office café", tokens };
  const manifest = { displayTranscript: { blocks: [block] } };

  it("audits the requested occurrence without collapsing different Chinese words", () => {
    expect(findTargetToken(manifest, "今天", "今天", 2).token.startMs).toBe(1000);
    expect(findTargetToken(manifest, "café", "cafe\u0301", 1).token.startMs).toBe(2000);
    expect(() => findTargetToken(manifest, "café", "caf", 1)).toThrow(/could not find/);
  });

  it("inspects adjacent words and a phrase with internal punctuation as recorded", () => {
    expect(findTokenSpan(tokens, "今天今天 我喝了茶,然后去office")).toEqual({ startIndex: 1, endIndex: 3 });
    expect(findTokenSpan(tokens, "今天昨")).toBeNull();
  });

  it("uses Unicode tokenization for older exports without spacing metadata", () => {
    expect(findTokenSpan([{ text: "今天" }, { text: "café" }], "今天 café"))
      .toEqual({ startIndex: 0, endIndex: 1 });
  });
});
