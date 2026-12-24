import { describe, expect, it } from "vitest";
import { render } from "svelte/server";
import { get } from "svelte/store";

import { LL } from "../i18n";

import { tagsByMeeting, type VocabularyTag } from "../viewer/annotations";
import MeetingList from "./MeetingList.svelte";
import { usePseudoLocale } from "../testing/pseudoLocale";
import meetingListSource from "./MeetingList.svelte?raw";

// Source-level assertions, for the reason MeetingView.transcript.test.ts gives:
// the suite runs in node with no DOM harness. The row is the product's main
// surface and D-626 rebuilt it, so what is asserted here is what that rebuild
// had to preserve.

describe("MeetingList rows", () => {
  it("keeps picking and opening as two separate controls", () => {
    // A checkbox cannot live inside a button, and demoting the row to a
    // click-handling div would cost it keyboard focus. So the row is a
    // container holding both: an input, and a button that still opens the
    // meeting from anywhere else on the row.
    expect(meetingListSource).toMatch(/<input\n\s+type="checkbox"/);
    expect(meetingListSource).toContain('class="row-open"');
    expect(meetingListSource).toContain('dispatch("select", meeting)');
    expect(meetingListSource).toContain('dispatch("pick", meeting)');
  });

  it("gives the checkbox a name of its own", () => {
    // No visible text sits beside it — the row's title is in the button next to
    // it — so the accessible name has to be stated.
    expect(meetingListSource).toContain("aria-label={text.select_meeting({ title: meeting.title })}");
    expect(get(LL).viewer.browse.meeting_list.select_meeting({ title: "Standup" })).toBe("Select Standup");
  });

  it("keeps the open state on the element the row's styling is keyed to", () => {
    // `.meeting-row[aria-current="page"]` is what this file and app.css's
    // high-contrast hover rule select on. Moving it off the row would silently
    // strip the open row's tint.
    expect(meetingListSource).toMatch(
      /class="meeting-row"[\s\S]{0,120}aria-current=\{meeting\.id === selectedMeetingId/,
    );
  });

  it("offers no checkbox where nothing can act on it", () => {
    // A standalone export has no operator behind it and cannot assemble a
    // bundle, so the shell passes selectable=false and the row renders exactly
    // what it rendered before D-626.
    expect(meetingListSource).toContain("export let selectable = false;");
    expect(meetingListSource).toContain("{#if selectable}");
  });

  it("keeps the whole row opening the meeting, its padding included", () => {
    // Before D-626 the row WAS the button, so its 20px side padding and 9px top
    // and bottom opened the meeting. The button now sits inside that padding,
    // which would leave a strip down each side of every row that highlights on
    // hover and does nothing when clicked — so the hit area is stretched back
    // over the whole row, with the checkbox held above it.
    expect(meetingListSource).toMatch(/\.row-open::before \{[^}]*inset: 0;/);
    expect(meetingListSource).toMatch(/\.row-pick \{[^}]*z-index: 1;/);
  });

  it("reports what it is showing, because its filter is its own", () => {
    // The shell cannot otherwise say how many picked meetings the current
    // narrowing hides — the text filter never leaves this component. The TYPE
    // filter has to count the same way: with Meetings switched off the list
    // draws no meeting rows at all, so reporting the search-filtered set would
    // leave the selection bar claiming nothing was hidden while every pick was.
    expect(meetingListSource).toContain(
      'dispatch("visible", types.meetings ? renderedMeetings : [])',
    );
  });
});

describe("MeetingList insights", () => {
  it("puts insight cards in the same stream as the meeting rows", () => {
    // Not a separate tab and not a second list: an insight belongs beside the
    // conversations it summarises, under the same month headings.
    expect(meetingListSource).toContain("{#each feedGroups as group (group.key)}");
    expect(meetingListSource).toContain("{#each group.items as item (item.key)}");
    expect(meetingListSource).toContain("<InsightCard");
  });

  it("never lets an insight card be picked into a bundle", () => {
    // A context bundle is made of meetings. The checkbox lives inside the
    // meeting branch, and the insight branch has no pick control at all.
    const insightBranch = meetingListSource.slice(
      meetingListSource.indexOf('{#if item.kind === "insight"}'),
      meetingListSource.indexOf("{@const meeting = item.meeting}"),
    );
    expect(insightBranch).not.toContain("<input");
    expect(insightBranch).not.toContain('dispatch("pick"');
    expect(insightBranch).toContain('dispatch("openInsight", item.insight)');
  });

  it("takes the type filter from the shell rather than owning one", () => {
    // The control moved into the rooms rail — both are narrowings of the same
    // archive and belong in the same column — so the shell owns the filter and
    // both surfaces read the one copy of it. See RoomsRail.test.ts for the
    // control itself.
    expect(meetingListSource).toContain("export let types: BrowseTypeFilter = ALL_BROWSE_TYPES;");
    expect(meetingListSource).not.toContain('class="typefilter"');
    expect(meetingListSource).not.toContain("toggleBrowseType");
  });

  it("reports what is behind each Show box, under the search only it knows", () => {
    // The rail draws the boxes and has to say what each one would bring back.
    // Counted BEFORE the type filter is applied: the question a box answers is
    // "what would I get if I ticked this?".
    expect(meetingListSource).toContain('dispatch("counts", {');
    expect(meetingListSource).toContain("meetings: visibleMeetings.length,");
    expect(meetingListSource).toContain("insights: visibleInsights.length,");
  });

  it("tells a failed listing apart from an empty one", () => {
    // Three states, and none of them is the other two: a count once a listing
    // has come back, the failure when it did not, and nothing while the first
    // is still in flight.
    expect(meetingListSource).toContain("{#if insightsError}");
    expect(meetingListSource).toContain("{text.insights_failed()}");
    expect(get(LL).viewer.browse.meeting_list.insights_failed()).toBe("Insights could not be listed.");
    expect(meetingListSource).toMatch(
      /\{#if insightsOffered && insightsLoaded\}[\s\S]{0,400}\{:else if insightsOffered && insightsError\}/,
    );
  });

  it("claims you have no insights only where it knows that", () => {
    // The claim is about the whole archive, so every narrowing has to be off
    // and the listing has to have come back: a room selected, a search typed, a
    // listing in flight or a listing that FAILED each make it false, and each
    // has its own words in the branch below it.
    expect(meetingListSource).toContain(
      "feedItems.length === 0 && insightsOnly && !trimmedFilter && " +
        "selectedRoomName === null && insightsLoaded && !insightsError && totalInsightCount === 0",
    );
  });

  it("names the search box after the kinds it is narrowing, and after what it can reach", () => {
    // It narrows insights too, and narrows insights ALONE when the Meetings
    // toggle is off — so the kinds stay in the label.
    //
    // What changed in D-736 is the second half: with an operator behind it the
    // box also searches what was SAID, and the placeholder has to say so or the
    // reader never learns the capability exists. Without one (a standalone
    // export) it must NOT say so, because there is nothing to ask and the
    // promise would be empty.
    expect(meetingListSource).toContain("$: searchLabels = text.search_label[kind];");
    const labels = get(LL).viewer.browse.meeting_list.search_label;
    expect(labels.both.said()).toBe("Search meetings or insights and what was said in them");
    expect(labels.insights.name_date()).toBe("Search insights by name or date");
    expect(labels.meetings.name_date()).toBe("Search meetings by name or date");
    expect(meetingListSource).toContain("searchOffered");
  });

  // A failure must never be rendered as an empty result: "nothing was said
  // about that" and "the archive is unreachable" are opposite answers.
  it("keeps a search failure visually distinct from nothing matching", () => {
    expect(meetingListSource).toContain("searchProblem");
    expect(meetingListSource).toContain('searchState === "rateLimited"');
    expect(meetingListSource).toContain('searchState === "indexUnavailable"');
    expect(meetingListSource).toContain('searchState === "failed"');
  });

  // A button inside a button is invalid markup browsers resolve by dropping
  // one, so the moments sit outside the row's own open button.
  it("renders matched moments outside the row open button", () => {
    const openButton = meetingListSource.indexOf('class="row-open"');
    const moments = meetingListSource.indexOf('class="row-moments"');
    const openButtonEnd = meetingListSource.indexOf("</button>", openButton);
    expect(openButton).toBeGreaterThan(-1);
    expect(moments).toBeGreaterThan(openButtonEnd);
  });

  it("counts an insight's sources with a number the shell resolved", () => {
    // Not insight.meetingIds.length: a source this caller may not read is
    // absent, and a count would disclose that it exists.
    expect(meetingListSource).toContain(
      "sourceCount={insightSourceCounts.get(item.insight.id) ?? 0}",
    );
  });

  // A promise the build cannot keep is worse than no promise: a standalone
  // export has no operator, so the box must not offer to search transcripts.
  it("gates the transcript promise on there being something to ask", () => {
    expect(meetingListSource).toContain("export let searchOffered = false;");
    // The label is built once and used for both placeholder and aria-label, so
    // assert the branch rather than the markup: without an operator the box
    // must offer names and dates and claim nothing about transcripts.
    expect(meetingListSource).toMatch(
      /searchBoxLabel = searchOffered[\s\S]{0,400}: searchLabels\.name_date\(\);/,
    );
    expect(meetingListSource).toContain("placeholder={searchBoxLabel}");
    expect(meetingListSource).toContain("aria-label={searchBoxLabel}");
  });

  // "Nothing matches" is a claim about the whole archive. After a failed search
  // it is a claim the search never got to make, and after a partial one it is
  // false — the design's invariant 4 is that coverage is never overstated.
  it("will not say nothing matched when the search could not say so", () => {
    expect(meetingListSource).toContain("searchCoveredEverything");
    const problemArm = "{:else if trimmedFilter && searchProblem && types.meetings}";
    expect(meetingListSource).toContain(problemArm);
    // Ahead of the tag and room arms, which would otherwise say no meeting
    // matched under a "Search could not finish" heading.
    expect(meetingListSource.indexOf(problemArm)).toBeLessThan(
      meetingListSource.indexOf("{:else if tagFilterCount > 0}"),
    );
    expect(meetingListSource).toContain("{:else if trimmedFilter && !searchCoveredEverything}");
  });

  it("forwards a card's retry to the shell with the record, and decides nothing", () => {
    // The shell owns the provider and the request; the list only says which
    // card asked (D-749).
    expect(meetingListSource).toContain('on:retry={() => dispatch("retryInsight", item.insight)}');
    expect(meetingListSource).toContain("canRetry={insightsRetryable}");
    expect(meetingListSource).toContain("retrying={retryingInsightId === item.insight.id}");
  });
});

// Who can see the recordings (D-756) moved to the rooms rail; the list must
// not state it a second time.
describe("MeetingList audience", () => {
  it("leaves the audience notice to the rooms rail", () => {
    expect(meetingListSource).not.toContain("audience");
  });
});

describe("MeetingList tags", () => {
  const tag = (tagId: string): VocabularyTag => ({
    tagId,
    namespace: "ns",
    label: `tag-${tagId}`,
    meetings: 1,
    marks: 1,
    color: "teal",
    icon: "",
    changedBy: "",
    changedAtUtc: "",
  });
  const tags = ["a", "b", "c", "d"].map(tag);
  const meetingTags = tagsByMeeting({
    tags,
    meetings: [
      {
        meetingId: "m1",
        tags: [
          { tagId: "a", whole: true, stretches: 0 },
          { tagId: "b", whole: false, stretches: 3 },
          { tagId: "c", whole: true, stretches: 0 },
          { tagId: "d", whole: false, stretches: 1 },
        ],
      },
    ],
    coverage: { visible: 1, indexed: 1 },
  });
  const meetings = [{ id: "m1", title: "Hiring sync", dateLabel: "2026-09-01" }];
  const html = (props: Record<string, unknown>) =>
    render(MeetingList as never, { props: { meetings, totalCount: 1, ...props } } as never).body;

  it("shows three chips on a row, whole-meeting tags first, then how many more", () => {
    const row = html({ meetingTags, tags });
    expect(row.match(/class="tag-chip[\s"]/g)).toHaveLength(3);
    // One look for every tag: where a tag sits in the meeting is the
    // transcript's to show, not the chip's.
    expect(row).not.toMatch(/class="tag-chip\s[^"]*\bwhole\b/);
    expect(row).not.toContain("stretches");
    expect(row).toMatch(/title="tag-d"[^>]*>(<span[^>]*>)?\+1</);
  });

  it("offers a tag button on each row only where tagging is", () => {
    expect(html({ meetingTags, tags })).toContain('aria-label="Tag Hiring sync"');
    const plain = html({});
    expect(plain).not.toContain("row-tag");
    expect(plain).not.toContain("tag-chip");
  });

  it("toggles whole-meeting tags from the row, ticking the ones already on it", () => {
    expect(meetingListSource).toContain("selected={wholeTagState(meetingTags, [meeting.id]).selected}");
    expect(meetingListSource).toContain('dispatch("tagMeeting", { meeting, pick: event.detail })');
  });

  it("offers retry for an unknown tag outcome and dismissal for a definite failure", () => {
    const retry = html({ tagNotice: "Could not confirm", tagRetryable: true });
    expect(retry).toContain("Retry tag update");
    expect(retry).not.toContain(">Dismiss</button>");
    const refused = html({ tagNotice: "Could not tag", tagRetryable: false });
    expect(refused).toContain(">Dismiss</button>");
    expect(refused).not.toContain("Retry tag update");
  });

  it("says when the tag filter is what emptied the list", () => {
    expect(html({ meetings: [], tagFilterCount: 2, tags })).toContain("No meeting here has those tags.");
  });
});

describe("MeetingList tag filter over insights", () => {
  it("says why a tag filter empties a list showing only insights", () => {
    const body = render(MeetingList as never, {
      props: {
        meetings: [],
        totalCount: 1,
        insightsOffered: true,
        insightsLoaded: true,
        totalInsightCount: 2,
        types: { meetings: false, insights: true },
        tagFilterCount: 1,
      },
    } as never).body;
    expect(body).toContain("Insights carry no tags, so a tag filter hides them.");
    expect(body).not.toContain("No meeting here has");
  });

  // D-772: the box finds meetings by the names of their tags, not only by
  // title, date and what was said.
  it("unions tag-name matches into what the list shows", () => {
    expect(meetingListSource).toContain("filterByTagLabel(meetings, meetingTags, filter)");
    // Filtering the narrowed array by an id set, rather than concatenating two
    // results: keeps catalog order and cannot list a meeting twice when it
    // matched both ways.
    expect(meetingListSource).toContain("localMatchIds.has(meeting.id)");
  });

  it("names tags in the box only where there are tags to find", () => {
    // An install with no tags would otherwise promise something that cannot
    // match — the same empty promise searchOffered avoids.
    expect(meetingListSource).toContain("tagsSearchable = tags === null ? rememberedTagsSearchable : meetingTags.size > 0");
    expect(meetingListSource).toContain("searchLabels.said_and_tags()");
    expect(meetingListSource).toContain("searchLabels.name_date_tag()");
    expect(get(LL).viewer.browse.meeting_list.search_label.meetings.said_and_tags()).toBe(
      "Search meetings, their tags and what was said in them",
    );
  });
});

// D-885: the shell can put something in place of "No meetings yet", and above
// a list that has meetings. A slot cannot be provided conditionally and one
// that renders nothing still replaces the fallback, so the empty state is
// gated on a bit the host sets, not on the slot's presence.
describe("MeetingList's host slots", () => {
  const empty = { meetings: [], totalCount: 0, insightsOffered: false, totalInsightCount: 0 };

  it("keeps its own empty state unless the host says it fills the slot", () => {
    expect(render(MeetingList, { props: { ...empty } } as never).body).toContain("No meetings yet");
    expect(render(MeetingList, { props: { ...empty, listEmptyFilled: false } } as never).body).toContain("No meetings yet");
    expect(render(MeetingList, { props: { ...empty, listEmptyFilled: true } } as never).body).not.toContain("No meetings yet");
  });

  it("puts the host's notice above the list only where there is a list", () => {
    expect(meetingListSource).toMatch(
      /\{#if totalCount > 0 \|\| totalInsightCount > 0\}[\s\S]{0,400}<slot name="list-notice" \/>[\s\S]{0,40}\{\/if\}/,
    );
    expect(meetingListSource).toMatch(
      /\{#if totalCount === 0 && totalInsightCount === 0\}\s*\{#if listEmptyFilled\}\s*<slot name="list-empty" \/>\s*\{:else\}/,
    );
  });
});

describe("MeetingList suggested badge", () => {
  const meetings = [{ id: "m1", title: "Hiring sync", dateLabel: "2026-09-01" }, { id: "m2", title: "Budget", dateLabel: "2026-09-02" }];
  it("marks rows with suggestions to review, dashed and apart from tags", () => {
    const body = render(MeetingList as never, { props: { meetings, totalCount: 2, suggestedCounts: { m1: 2 } } } as never).body;
    expect(body).toContain('class="row-suggested');
    expect(body.match(/2 suggested/g)).toHaveLength(1);
  });

  it("takes its words from the dictionary", () => {
    const restore = usePseudoLocale();
    try {
      const body = render(MeetingList as never, { props: { meetings, totalCount: 2, suggestedCounts: { m1: 2 } } } as never).body;
      expect(body).toContain("⟪2 suggested⟫");
    } finally {
      restore();
    }
  });
});
