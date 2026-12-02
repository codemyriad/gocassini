import { describe, expect, it } from "vitest";
import { get } from "svelte/store";
import { LL } from "../i18n";
import en_topics from "../i18n/en/viewer/topics";
import { passageDay, coverageLine, definitionRoom, meetingNote, newRequestId, previewFailure, queueWhy, requeuedItem, roomWarning, sharedTerms, termsNotice, topicRefusal, usageLine, whyLine, type Topic, type TopicSuggestion } from "./topics";

const UNVALIDATED_NOTE = get(LL).viewer.topics.meeting.unvalidated_note();

const topic = (meetings: number, pending: number) => ({ usage: { meetings, pending } }) as Topic;

describe("topic helpers", () => {
  it("says what a topic covers among the caller's meetings", () => {
    expect(usageLine(topic(1, 0))).toBe("On 1 meeting");
    expect(usageLine(topic(5, 2))).toBe("On 5 meetings · 2 to review");
  });

  it("warns before a tag seen in one room is described for everyone", () => {
    expect(roomWarning(null, false)).toBe("");
    expect(roomWarning(null, true)).toContain("shows its name to everyone");
    expect(roomWarning(null, false, true)).toContain("shows its name to everyone");
    expect(roomWarning({ rooms: ["Team", "Board"], roomCount: 2 }, false, true)).toBe("");
    expect(roomWarning({ rooms: ["Leadership 1:1"], roomCount: 1 }, false, true)).toContain("only on meetings from “Leadership 1:1”");
    expect(roomWarning({ rooms: ["Team", "Board"], roomCount: 2 }, true)).toContain("from “Team”, “Board”");
    // A room whose name the caller may not see is still a room.
    expect(roomWarning({ rooms: [], roomCount: 1 }, true)).toContain("only on meetings from one room that you can read");
  });

  it("gives every refusal the operator names a next step", () => {
    const fallback = "The topic could not be saved. Try again.";
    const said = (code: string, status = 409) => topicRefusal({ code, status }, "Hiring", fallback);
    expect(said("label-taken")).toBe("“Hiring” is already a topic. Choose another name.");
    expect(said("label-exists")).toBe("Another tag on your meetings is already called “Hiring”. Choose another name, or merge the two in the Tags tab.");
    expect(said("busy")).toContain("Wait for it to finish");
    expect(said("disabled")).toContain("switched off");
    expect(said("library-full")).toContain("Retire one first");
    expect(said("rate-limited", 429)).toContain("Try again later");
    expect(said("not-found", 404)).toContain("no longer in the library");
    expect(said("", 404)).toContain("no longer in the library");
    expect(said("the tag index is preparing; try again shortly", 503)).toContain("Try again in a moment");
    expect(said("label must be 1-64 characters", 400)).toContain("1 to 64 characters");
    expect(said("definition must be 1-1000 characters", 400)).toContain("1 to 1,000 characters");
    // None of the named refusals falls back to the line that only says "try again".
    expect(said("current-revision")).toContain("current wording");
    expect(said("not-allowed", 403)).toContain("Only the person who wrote this wording");
    expect(said("request-collision")).toBe("That change did not go through. Try again.");
    for (const code of ["label-taken", "topic-retired", "label-exists", "busy", "revision-conflict", "rate-limited", "library-full", "disabled", "not-found", "current-revision", "not-allowed", "request-collision"]) {
      expect(said(code)).not.toBe(fallback);
    }
    expect(said("")).toBe(fallback);
    expect(topicRefusal(null, "", fallback)).toBe(fallback);
    expect(topicRefusal({ code: "label-taken" }, "", fallback)).toBe("Another topic already has that name. Choose another name.");
  });

  it("tells a preview that will start by itself from one that needs a person", () => {
    for (const code of ["preview-waiting", "preview-preparing", "preview-busy"]) {
      expect(previewFailure({ code, status: 503 }).retry).toBe("auto");
    }
    for (const code of ["model-unavailable", "model-fault"]) {
      expect(previewFailure({ code, status: 503 })).toMatchObject({ retry: "none", text: expect.stringContaining("administrator") });
    }
    expect(previewFailure({ code: "definition-too-long", status: 422 }).retry).toBe("none");
    expect(previewFailure({ code: "", status: 404 }).retry).toBe("none");
    expect(previewFailure({ code: "preview-unavailable", status: 503 }).retry).toBe("manual");
    expect(previewFailure(null).retry).toBe("manual");
    // Too many new drafts: it passes by itself, after the server's wait.
    expect(previewFailure({ code: "preview-rate-limited", status: 429, retryAfterMs: 120_000 })).toEqual({
      retry: "auto", retryAfterMs: 120_000, text: "You have previewed many new definitions in a short time. The preview starts by itself in about 2 minutes.",
    });
    expect(previewFailure({ code: "preview-rate-limited", status: 429 }).retry).toBe("auto");
    expect(previewFailure({ code: "preview-unavailable", status: 503 }).text).not.toBe(previewFailure(null).text);
  });

  it("keeps checked for the worker and validated for the language", () => {
    expect(meetingNote({ enabled: true, state: "not-checked" })).toBe("Topic suggestions: this meeting has not been checked yet.");
    // One word for a meeting Cassini could not read, whatever the reason.
    expect(meetingNote({ enabled: true, state: "blocked" })).toBe("Topic suggestions: this meeting could not be checked (checking it failed). An administrator can retry it.");
    expect(UNVALIDATED_NOTE).toBe("Suggestions have not been validated for this meeting's language.");
  });

  it("counts the definition's characters with the right plural, and says how far over it is", () => {
    expect(definitionRoom("x".repeat(990))).toEqual({ left: 10, text: "10 characters left" });
    expect(definitionRoom("x".repeat(999))).toEqual({ left: 1, text: "1 character left" });
    expect(definitionRoom("x".repeat(1003))).toEqual({ left: -3, text: "3 characters over the limit" });
    expect(definitionRoom("x".repeat(1001)).text).toBe("1 character over the limit");
    expect(definitionRoom(`  ${"x".repeat(1000)}  `).left).toBe(0);
  });

  it("gives every number in the coverage and review lines a noun", () => {
    const coverage = { visible: 9, checked: 5, waiting: 0, notChecked: 0, unavailable: {}, blocked: 0, unvalidatedLanguage: 0, unknownLanguage: 3 };
    expect(coverageLine(coverage)).toBe("Checked 5 of the 9 meetings you can see · 3 meetings in an unknown language.");
    expect(coverageLine({ ...coverage, unknownLanguage: 0, unvalidatedLanguage: 1 })).toBe("Checked 5 of the 9 meetings you can see · 1 meeting in a language not yet validated.");
    expect(coverageLine({ ...coverage, unknownLanguage: 0, unvalidatedLanguage: 2 })).toContain("2 meetings in languages not yet validated");
    // The Settings card's words: a meeting that failed and one with no
    // transcript both could not be checked.
    expect(coverageLine({ ...coverage, unknownLanguage: 0, visible: 1, checked: 0, waiting: 1, notChecked: 1, unavailable: { "no-transcript": 1 }, blocked: 2 }))
      .toBe("Checked 0 of the 1 meeting you can see · 1 meeting waiting · 3 meetings could not be checked (no transcript, checking failed) · 1 meeting not checked yet.");
    expect(queueWhy({ rule: "supporting-words", supportWords: 90 })).toBe("90 words about this topic");
    expect(queueWhy({ rule: "supporting-words", supportWords: 1 })).toBe("1 word about this topic");
  });

  it("rebuilds a review row from the meeting's suggestions read after an undo", () => {
    const item = { meetingId: "m1", title: "Weekly", date: "14 Oct", rule: "supporting-words" as const, supportWords: 90, passages: 2, quote: "we ship it", quoteStartMs: 61_000 };
    const view = (evidence: { startMs: number; endMs: number }[]) => ({
      enabled: true,
      suggestions: [{ tagId: "t1", label: "T", definition: "", color: null, icon: null, rule: "short-strong" as TopicSuggestion["rule"], supportWords: 40, evidence: evidence.map((e) => ({ ...e, wordCount: 40, counted: true })) }],
    });
    expect(requeuedItem(item, { enabled: true, suggestions: [] }, "t1")).toBeNull();
    expect(requeuedItem(item, view([{ startMs: 0, endMs: 1 }]), "t2")).toBeNull();
    // Switched off meanwhile: the answer says nothing about the suggestion.
    expect(() => requeuedItem(item, { enabled: false }, "t1")).toThrow();
    // The suggestion reads as before and a passage still holds the quote.
    const asBefore = (evidence: { startMs: number; endMs: number }[]) => {
      const v = view(evidence);
      v.suggestions[0] = { ...v.suggestions[0], rule: "supporting-words", supportWords: 90 };
      return v;
    };
    expect(requeuedItem(item, asBefore([{ startMs: 60_000, endMs: 90_000 }, { startMs: 200_000, endMs: 230_000 }]), "t1")).toEqual(item);
    // Scored differently (a changed transcript or definition): a passage at
    // the quote's time may say something else now, so no quote.
    expect(requeuedItem(item, view([{ startMs: 60_000, endMs: 90_000 }]), "t1"))
      .toEqual({ ...item, rule: "short-strong", supportWords: 40, passages: 1, quote: undefined, quoteStartMs: undefined });
    // The passage that held the quote is gone: no quote rather than an old one.
    expect(requeuedItem(item, asBefore([{ startMs: 0, endMs: 30_000 }, { startMs: 200_000, endMs: 230_000 }]), "t1"))
      .toEqual({ ...item, quote: undefined, quoteStartMs: undefined });
  });

  it("counts every passage the popover lists in the why line", () => {
    const suggestion = (evidence: { startMs: number; endMs: number; counted: boolean }[]) =>
      ({ rule: "supporting-words", supportWords: 200, evidence: evidence.map((e) => ({ ...e, wordCount: 40 })) }) as TopicSuggestion;
    const long = { startMs: 0, endMs: 90_000, counted: true };
    const brief = { startMs: 100_000, endMs: 105_000, counted: false };
    expect(whyLine(suggestion([long, { ...long, startMs: 200_000, endMs: 290_000 }]))).toBe("Discussed for about 3 minutes across 2 passages");
    expect(whyLine(suggestion([long, { ...long, startMs: 200_000, endMs: 290_000 }, brief]))).toBe("Discussed for about 3 minutes across 2 passages, and mentioned briefly in 1 more passage");
    expect(whyLine(suggestion([long, brief, { ...brief, startMs: 300_000 }]))).toBe("Discussed for about 2 minutes, and mentioned briefly in 2 more passages");
  });

  it("writes a quoted meeting's day as the meeting list does", () => {
    expect(passageDay({ date: "2026-11-30 10:00" })).toBe("30 Nov 2026");
    // The instant wins over the zone-less label.
    expect(passageDay({ date: "2026-11-29 23:30", recordedAtUtc: "2026-11-30T12:00:00Z" })).toBe("30 Nov 2026");
    expect(passageDay({ date: "Tuesday" })).toBe("Tuesday");
  });

  it("makes request ids the operator accepts", () => {
    expect(newRequestId()).toMatch(/^req_[0-9a-f]{24}$/);
    expect(newRequestId()).not.toBe(newRequestId());
  });

  it("names the reused words and their room before they are shared", () => {
    expect(termsNotice(["parking", "permits"], "Facilities")).toBe("This wording reuses words from meetings in Facilities: parking, permits. Everyone who can tag will see them. Change the words, or save it as it is.");
    expect(termsNotice([], "")).toBe("This wording reuses words from the meetings. Everyone who can tag will see them. Change the words, or save it as it is.");
  });

  it("calls one concept by one name across the topic screens", () => {
    const strings = (node: unknown): string[] => (typeof node === "string" ? [node] : Object.values(node as object).flatMap(strings));
    const all = strings(en_topics);
    // Rejecting is always "Not this meeting", the worker's pass "checked" (the
    // preview "compared"), a recurring subject a "proposed topic", a Talk
    // room a "room", and a topic is not called a tag.
    for (const wrong of [/\bNot th(is|ese)\b(?! meetings?\b)/i, /\bindexed\b/i, /\btheme/i, /\bdraft/i, /\bNew topics\b/, /conversation/i, /under this tag/i, /\bDescribe one\b(?! subject)/]) {
      expect(all.filter((text) => wrong.test(text)), String(wrong)).toEqual([]);
    }
    // "Reopen" takes back an older decision on a suggestion and means nothing else.
    expect(all.filter((text) => /\breopen\b/i.test(text))).toEqual(["Reopen", "Reopen “{label}”", "Remove the tag to reopen"]);
    expect(en_topics.panel.new_topic).toBe("New topic");
    expect(en_topics.editor.create).toBe("Create topic");
    expect(en_topics.editor.restore).toBe("Restore");
    expect(en_topics.tag_manager.tab_proposed).toBe("Proposed topics");
    expect(en_topics.panel.built_in).toBe("Built-in");
  });

  it("treats Indic vowel signs as part of a word", () => {
    expect(sharedTerms("परियोजना की समीक्षा", ["परियोजना / बजट"])).toEqual(["परियोजना"]);
  });
});
