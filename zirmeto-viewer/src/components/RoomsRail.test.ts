import { describe, expect, it } from "vitest";
import { render } from "svelte/server";
import { get } from "svelte/store";

import { LL } from "../i18n";

import type { VocabularyTag } from "../viewer/annotations";
import RoomsRail from "./RoomsRail.svelte";
import { usePseudoLocale } from "../testing/pseudoLocale";
import roomsRailSource from "./RoomsRail.svelte?raw";

describe("RoomsRail Show filter", () => {
  it("holds the type filter beside the rooms, not over the list", () => {
    // Both are narrowings of the same archive, so they belong in the same
    // column — which is the design prototype's own arrangement. It was in the
    // list header while `types` was list-local state.
    expect(roomsRailSource).toContain(">{text.show_heading()}</h2>");
    expect(get(LL).viewer.browse.rooms_rail.show_heading()).toBe("Show");
    expect(roomsRailSource).toContain('data-type="meetings"');
    expect(roomsRailSource).toContain('data-type="insights"');
  });

  it("offers no Show section where insights cannot exist", () => {
    // A standalone export's provider cannot list them, and a control that
    // narrows to a kind of thing which cannot exist here is a promise the build
    // cannot keep.
    expect(roomsRailSource).toContain("export let insightsOffered = false;");
    expect(roomsRailSource).toMatch(/\{#if insightsOffered\}[\s\S]{0,200}>\{text\.show_heading\(\)\}<\/h2>/);
  });

  it("cannot be narrowed down to showing nothing at all", () => {
    // Everything hidden is indistinguishable on screen from nothing being here,
    // and from here it is one click away.
    expect(roomsRailSource).toContain('disabled={isLastBrowseType(types, "meetings")}');
    expect(roomsRailSource).toContain('disabled={isLastBrowseType(types, "insights")}');
  });

  it("reports what is behind each box", () => {
    // A count under the current room AND the current search: the question a box
    // answers is "is there anything there?".
    expect(roomsRailSource).toContain("export let meetingCount = 0;");
    expect(roomsRailSource).toContain("export let insightCount = 0;");
  });

  it("checks both Show boxes in the same neutral colour", () => {
    expect(roomsRailSource).toContain(
      '.type-row input[data-type]:checked {\n    background-color: var(--color-base-content);',
    );
  });

  it("decides nothing itself", () => {
    // Presentational, like the room list above it: the shell owns which kinds
    // are showing and derives every count here.
    expect(roomsRailSource).toContain('dispatch("toggleType", "meetings")');
    expect(roomsRailSource).not.toContain("toggleBrowseType");
  });
});

describe("RoomsRail tag filter", () => {
  const tag = (tagId: string, meetings: number, color: VocabularyTag["color"]): VocabularyTag => ({
    tagId,
    namespace: "ns",
    label: tagId,
    meetings,
    marks: meetings,
    color,
    icon: "",
    changedBy: "",
    changedAtUtc: "",
  });
  const tags = [tag("budget", 2, "teal"), tag("hiring", 5, "red")];
  const html = (props: Record<string, unknown>) =>
    render(RoomsRail as never, { props: { tagsOffered: true, tags, ...props } } as never).body;

  it("lists every tag alphabetically in its colour with its meeting count, none ticked", () => {
    const rail = html({});
    expect(rail).toMatch(/data-tag-color="teal"[\s\S]*>budget<[\s\S]*>2<[\s\S]*data-tag-color="red"[\s\S]*>hiring</);
    expect(rail).not.toContain(" checked");
    expect(rail).toContain("Manage tags");
  });

  it("offers any or all only once two tags are ticked", () => {
    expect(html({ selectedTagIds: ["hiring"] })).not.toContain("of the ticked tags");
    expect(html({ selectedTagIds: ["hiring", "budget"] })).toMatch(/aria-pressed="true"[^>]*aria-label="any of the ticked tags"[^>]*>any</);
  });

  it("says quietly when tags are unavailable", () => {
    expect(html({ tags: null, tagsFailed: true })).toContain("Tags are unavailable right now.");
  });

  it("offers no tag filter where the build cannot tag", () => {
    const rail = render(RoomsRail as never, { props: {} } as never).body;
    expect(rail).not.toContain(">Tags</h2>");
    expect(rail).not.toContain("Manage tags");
  });

  it("asks the shell to open the tag manager", () => {
    expect(roomsRailSource).toContain('dispatch("manageTags")');
  });
});

// Who can see the recordings (D-756), beside the Rooms heading. It is shown to
// every reader, administrator or not, and says the same to both: D-670 exists
// because the previous behaviour was to say nothing.
describe("RoomsRail audience notice", () => {
  const html = (audience: string) => render(RoomsRail as never, { props: { audience } } as never).body;

  it("names each audience in two words and explains it on hover, focus or tap", () => {
    const participants = html("participants");
    expect(participants).toContain("Shared with participants");
    // The default grant is the room's participant list at publish, not who was
    // present in the call (talk_participants.go, audience_test.go), so the
    // wording must not say "in the call" for this mode.
    expect(participants).toContain("whether they were present on the call or not");
    expect(participants).not.toContain("in each call");
  });

  it("names the call-attendee audience when the operator shares only with attendees", () => {
    const attendees = html("attendees");
    expect(attendees).toContain("Shared with call attendees");
    expect(attendees).toContain("only with the people who were in the call while it was being recorded");
    expect(attendees).not.toContain("whether they were present on the call or not");
  });

  it("names the moderator audience when the operator shares only with moderators", () => {
    const moderators = html("moderators");
    expect(moderators).toContain("Shared with moderators");
    expect(moderators).toContain("only with the Talk room's owner and moderators");
    expect(moderators).not.toContain("who were in the call while it was being recorded");
  });

  it("points readers to Nextcloud Files for each recording's access", () => {
    for (const audience of ["participants", "attendees", "moderators"]) {
      expect(html(audience)).toContain("Nextcloud Files controls who can read each recording.");
    }
  });

  it("never names the storage mode", () => {
    expect(roomsRailSource).not.toContain("access_controlled");
  });

  it("renders nothing when nobody said", () => {
    const rail = html("");
    expect(rail).not.toContain("Visible to all users");
    expect(rail).not.toContain("Shared with participants");
  });
});

describe("RoomsRail needs review", () => {
  it("offers the review queue only when topic suggestions are on", () => {
    expect(render(RoomsRail as never, { props: {} } as never).body).not.toContain("Needs review");
    const rail = render(RoomsRail as never, { props: { reviewCount: 4 } } as never).body;
    expect(rail).toContain("Needs review");
    // Marked as a preview, between the name and the count; no room is.
    expect(rail).toMatch(/Needs review<\/span>\s*<span class="preview-badge[^"]*">Preview<\/span>(<!---->)?\s*<span aria-hidden="true" class="room-count[^"]*">4</);
    expect(rail.match(/>Preview</g)).toHaveLength(1);
  });

  it("says what the count counts, and over which rooms", () => {
    expect(render(RoomsRail as never, { props: { reviewCount: 4 } } as never).body).toContain("4 suggestions in all rooms");
    expect(render(RoomsRail as never, { props: { reviewCount: 1, reviewRoom: "Design" } } as never).body).toContain("1 suggestion in Design");
  });

  it("takes its words from the dictionary", () => {
    const restore = usePseudoLocale();
    try {
      const rail = render(RoomsRail as never, { props: { reviewCount: 4, reviewRoom: "Design" } } as never).body;
      expect(rail).toContain(">⟪Needs review⟫</span>");
      expect(rail).toContain("⟪Preview⟫");
      expect(rail).toContain("⟪4 suggestions in Design⟫");
    } finally {
      restore();
    }
  });
});

describe("RoomsRail Help (D-910)", () => {
  it("shows Help in the footer only when the shell offers it", () => {
    // A standalone export has nothing to download, so no Help at all.
    expect(render(RoomsRail as never, { props: {} } as never).body).not.toContain("rail-foot");
    const offered = render(RoomsRail as never, { props: { helpOffered: true } } as never).body;
    expect(offered).toMatch(/class="rail-foot[^"]*"[\s\S]*lucide-life-buoy[\s\S]*Help<\/button>/);
  });

  it("puts Help before Connect an agent in the one footer", () => {
    const both = render(RoomsRail as never, { props: { helpOffered: true, agentOffered: true } } as never).body;
    expect(both.match(/class="rail-foot /g)).toHaveLength(1);
    expect(both.indexOf("Help</button>")).toBeLessThan(both.indexOf("Connect an agent"));
  });

  it("opens the sheet and closes the drawer", () => {
    expect(roomsRailSource).toMatch(/dispatch\("openSupport"\);\s*dispatch\("close"\);/);
    expect(roomsRailSource).toContain("aria-expanded={supportOpen}");
  });
});
