import { describe, expect, it } from "vitest";
import { get } from "svelte/store";

import { LL } from "../i18n";
import { meetingExportName, transcriptMarkdown, safeMeetingStem } from "./meetingExport";
import type { JudgedDisplaySegment } from "../core/transcript";

const segment = (id: string, speakerLabel: string, startMs: number, text: string): JudgedDisplaySegment => ({
  id,
  speaker: id,
  speakerLabel,
  startMs,
  endMs: startMs + 1000,
  text,
  tokens: [],
  words: [],
  sourceSegmentIds: [id],
});

describe("transcript export", () => {
  it("preserves the reader's visible prose and gives turns speaker and time context", () => {
    const text = transcriptMarkdown(
      { title: "Planning", dateLabel: "2026-09-24" },
      [segment("a", "Ana", 1000, "Let's ship this."), segment("b", "Ben", 9000, "Agreed.")],
    );
    expect(text).toBe("# Planning — 2026-09-24\n\n**Ana** [0:01]\n\nLet's ship this.\n\n**Ben** [0:09]\n\nAgreed.\n");
  });

  it("writes a known start in the reader's clock with its zone, not the UTC label", () => {
    const text = transcriptMarkdown(
      { title: "Planning", dateLabel: "2026-09-24 08:05", recordedAtUtc: "2026-09-24T08:05:00Z" },
      [segment("a", "Ana", 1000, "Let's ship this.")],
    );
    // Rome is UTC+2 in September (the suite's zone).
    expect(text.split("\n")[0]).toBe("# Planning — Thu, 24 Sept 2026, 10:05 CEST");
  });

  it("keeps Markdown syntax in meeting text literal", () => {
    const markdown = transcriptMarkdown(
      { title: "Review [draft]", dateLabel: "" },
      [segment("a", "A*na", 0, "Use *literal* and <tags>.")],
    );
    expect(markdown).toContain(String.raw`# Review \[draft\]`);
    expect(markdown).toContain(String.raw`**A\*na** [0:00]`);
    expect(markdown).toContain(String.raw`Use \*literal\* and \<tags\>.`);
  });

  it("names an empty transcript and makes distinct safe file names", () => {
    const t = get(LL).viewer.meeting.export;
    expect(transcriptMarkdown(null, [])).toBe(`# ${t.title_fallback()}\n\n${t.empty()}\n`);
    expect(t.title_fallback()).toBe("Meeting transcript");
    expect(safeMeetingStem({ title: "Review / launch", id: "id:1" })).toBe("Review-launch-id-1");
    expect(safeMeetingStem({ title: "Qualitätssicherung", id: "one" })).toBe("Qualitätssicherung-one");
    expect(safeMeetingStem({ title: "Daily Standup", id: "Daily-Standup--2026-03-13" })).toBe("Daily-Standup--2026-03-13");
    expect(safeMeetingStem({ title: "Review / launch", id: "id:2" })).not.toBe(
      safeMeetingStem({ title: "Review / launch", id: "id:1" }),
    );
  });

  it("names a Cassini meeting's downloads as its file in Nextcloud is named", () => {
    const id = "01M9G0VJMM3EXNX2B71Z06FHCT";
    const entry = { id, title: "Test meeting renames RENAMED", dateLabel: "2026-12-10 09:30", recordedAtUtc: "2026-12-10T08:30:00Z" };
    expect(safeMeetingStem(entry)).toBe("2026-12-10 Test meeting renames RENAMED (06FHCT)");
    expect(meetingExportName(entry, "transcript")).toBe("2026-12-10 Test meeting renames RENAMED (06FHCT) transcript.md");
    expect(meetingExportName(entry, "summary")).toBe("2026-12-10 Test meeting renames RENAMED (06FHCT) summary.md");
    // The same title rules as the operator: separators and emoji become
    // spaces, runs of space one, no trailing dot.
    expect(safeMeetingStem({ id, title: "Board: Q4 / review 🎉 ...", dateLabel: "2026-11-02" })).toBe("2026-11-02 Board Q4 review (06FHCT)");
    expect(safeMeetingStem({ id, title: "", recordedAtUtc: "2026-11-02T23:00:00Z" })).toBe("2026-11-02 Meeting (06FHCT)");
    expect(safeMeetingStem({ id, title: "Riunione" })).toBe("Riunione (06FHCT)");
    // At most 80 characters and 160 bytes of title.
    expect(safeMeetingStem({ id, title: "a".repeat(100), dateLabel: "2026-11-02" })).toBe(`2026-11-02 ${"a".repeat(80)} (06FHCT)`);
    expect(safeMeetingStem({ id, title: "会".repeat(70), dateLabel: "2026-11-02" })).toBe(`2026-11-02 ${"会".repeat(53)} (06FHCT)`);
  });

  it("keeps the dashed name for a meeting that is not Cassini's", () => {
    expect(meetingExportName({ title: "Daily Standup", id: "Daily-Standup--2026-03-13" }, "transcript")).toBe("Daily-Standup--2026-03-13-transcript.md");
  });
});
