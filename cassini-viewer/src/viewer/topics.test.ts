import { describe, expect, it } from "vitest";
import { meetingNote, newRequestId, previewFailure, roomWarning, sharedTerms, termsNotice, topicRefusal, UNVALIDATED_NOTE, usageLine, type Topic } from "./topics";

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
    expect(said("definition must be 1-1000 characters", 400)).toContain("1 to 1000 characters");
    // None of the named refusals falls back to the line that only says "try again".
    for (const code of ["label-taken", "topic-retired", "label-exists", "busy", "revision-conflict", "rate-limited", "library-full", "disabled", "not-found"]) {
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
  });

  it("keeps checked for the worker and validated for the language", () => {
    expect(meetingNote({ enabled: true, state: "not-checked" })).toBe("Topic suggestions: this meeting has not been checked yet.");
    expect(UNVALIDATED_NOTE).toBe("Suggestions have not been validated for this meeting's language.");
  });

  it("makes request ids the operator accepts", () => {
    expect(newRequestId()).toMatch(/^req_[0-9a-f]{24}$/);
    expect(newRequestId()).not.toBe(newRequestId());
  });

  it("names the reused words and their room before they are shared", () => {
    expect(termsNotice(["parking", "permits"], "Facilities")).toBe("This wording reuses words from meetings in Facilities: parking, permits. Everyone who can tag will see them. Change the words, or save it as it is.");
    expect(termsNotice([], "")).toBe("This wording reuses words from the meetings. Everyone who can tag will see them. Change the words, or save it as it is.");
  });

  it("treats Indic vowel signs as part of a word", () => {
    expect(sharedTerms("परियोजना की समीक्षा", ["परियोजना / बजट"])).toEqual(["परियोजना"]);
  });
});
