// A small archive with topic suggestions waiting, for browser tests that
// mount the whole viewer: eight meetings in three rooms, a tag vocabulary and
// a review queue (fakeReviewQueue) that shrinks as it is decided.

import type { TagVocabulary } from "../viewer/annotations";
import type { MeetingCatalogEntry } from "../viewer/catalog";
import { StaticCatalogProvider } from "../viewer/dataProvider";
import { fakeReviewQueue, type FakeSuggestion, type FakeTopic } from "./fakeReviewQueue";

const room = (roomId: string, roomName: string) => ({ roomId, roomName });
const PRODUCT = room("r-product", "Product team");
const ENGINEERING = room("r-eng", "Engineering");
const CUSTOMERS = room("r-customers", "Customer calls");

export const LONG_TITLE = "Customer call: Northwind renewal and onboarding of their second team";

export function reviewMeetings(): MeetingCatalogEntry[] {
  const meeting = (id: string, title: string, recordedAtUtc: string, where: { roomId: string; roomName: string }): MeetingCatalogEntry =>
    ({ id, title, dateLabel: recordedAtUtc.slice(0, 16).replace("T", " "), recordedAtUtc, audioPath: `${id}.opus`, speakerCount: 3, digestDurationMs: 120_000, ...where });
  return [
    meeting("m1", "Product weekly", "2026-11-30T09:00:00Z", PRODUCT),
    meeting("m2", "Engineering standup", "2026-11-27T08:30:00Z", ENGINEERING),
    meeting("m3", "Engineering standup", "2026-11-26T08:30:00Z", ENGINEERING),
    meeting("m4", LONG_TITLE, "2026-11-25T14:00:00Z", CUSTOMERS),
    meeting("m5", "Hiring sync", "2026-11-24T13:00:00Z", PRODUCT),
    meeting("m6", "Product weekly", "2026-11-23T09:00:00Z", PRODUCT),
    meeting("m7", "Engineering standup", "2026-11-20T08:30:00Z", ENGINEERING),
    meeting("m8", "Roadmap review", "2026-11-18T15:00:00Z", PRODUCT),
  ];
}

export const REVIEW_TOPICS: FakeTopic[] = [
  { tagId: "tag_decisions", label: "Decisions", color: "amber" },
  { tagId: "tag_pricing", label: "Pricing", color: "teal" },
];

export function reviewPending(): FakeSuggestion[] {
  return [
    { tagId: "tag_decisions", meetingId: "m1", quote: "So we agreed to ship the importer first and the editor after.", quoteStartMs: 62_000 },
    { tagId: "tag_decisions", meetingId: "m2", rule: "short-strong" },
    { tagId: "tag_decisions", meetingId: "m6", quote: "Then it is decided: the free tier stays as it is.", quoteStartMs: 415_000 },
    { tagId: "tag_pricing", meetingId: "m1", quote: "Two of them said the free tier is the only reason they tried it.", quoteStartMs: 10_000 },
    { tagId: "tag_pricing", meetingId: "m4", supportWords: 140, quote: "They asked whether the annual discount still applies to the second team.", quoteStartMs: 754_000 },
    { tagId: "tag_pricing", meetingId: "m8", rule: "short-strong", quote: "We should not ship the roadmap item before we know what it costs.", quoteStartMs: 1_312_000 },
  ];
}

const VOCABULARY: TagVocabulary = {
  tags: [
    { tagId: "tag_followup", namespace: "", label: "Follow-up", meetings: 1, marks: 1, color: "amber", icon: "" },
    { tagId: "tag_hiring", namespace: "", label: "Hiring", meetings: 2, marks: 2, color: "blue", icon: "" },
  ],
  meetings: [
    { meetingId: "m1", tags: [{ tagId: "tag_hiring", whole: true, stretches: 0 }] },
    { meetingId: "m5", tags: [{ tagId: "tag_followup", whole: true, stretches: 0 }, { tagId: "tag_hiring", whole: true, stretches: 0 }] },
  ],
  coverage: { visible: 8, indexed: 8 },
};

// reviewApp is a provider for the whole viewer over that archive, and the
// queue behind it.
export function reviewApp(options: { pending?: FakeSuggestion[]; pageSize?: number } = {}) {
  const meetings = reviewMeetings();
  const queue = fakeReviewQueue({ meetings, topics: REVIEW_TOPICS, pending: options.pending ?? reviewPending(), pageSize: options.pageSize });
  const provider = Object.assign(new StaticCatalogProvider(), {
    loadCatalog: async () => ({ version: "cassini.viewer.catalog.v1" as const, meetings }),
    loadMeetingSummary: async () => null,
    loadMeetingForEntry: () => new Promise<never>(() => {}),
    loadContextBundle: async () => "",
    loadTagVocabulary: async () => VOCABULARY,
    ...queue.provider,
  });
  return { meetings, provider, queue: queue.state };
}
