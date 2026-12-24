import { createClassComponent } from "svelte/legacy";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page } from "vitest/browser";
import TopicInbox from "./TopicInbox.svelte";
import { AnnotationError } from "../../viewer/annotations";
import { get } from "svelte/store";
import { LL, locale, useLocale } from "../../i18n";
import { setLocale } from "../../i18n/i18n-svelte";
import { loadedLocales } from "../../i18n/i18n-util";
import { type Topic, type TopicProposal } from "../../viewer/topics";
import "../../app.css";

const STARTER_EDIT_WARNING = get(LL).viewer.topics.shared.starter_edit_warning();
const TOPICS_PREVIEW_NOTE = get(LL).viewer.topics.shared.preview_note();
const TOPIC_NOTICE = get(LL).viewer.topics.shared.topic_notice();

// Mounted through the class API, whose $set stands for the owner passing new props.
let app: ReturnType<typeof createClassComponent> | undefined;
let host: HTMLDivElement;
let proposals: TopicProposal[];
let actions: { id: string; action: Record<string, unknown> }[];

const proposal = (over: Partial<TopicProposal>): TopicProposal => ({
  id: "tp1", roomId: "r1", room: "Facilities", state: "open", draftName: "parking / garage", hints: ["parking", "garage", "permits"],
  flags: {}, meetings: 4, days: 4,
  evidence: [{ meetingId: "m1", title: "Office sync", date: "1 Oct", startMs: 0, endMs: 1000, quote: "the garage permits are late again" }],
  ...over,
});
const topics = [{ tagId: "tag_fac", label: "Facilities", status: "active", definition: "Office buildings and rooms.", revision: 3 } as Topic];
let saved: Record<string, unknown>[];

beforeEach(() => {
  proposals = [proposal({}), proposal({ id: "tp2", draftName: "thanks / everyone", flags: { edges: true } }), proposal({ id: "tp3", draftName: "old idea", state: "dismissed" })];
  actions = [];
  saved = [];
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(async () => {
  app?.$destroy();
  app = undefined;
  host.remove();
});

function show(events: Record<string, (e: CustomEvent) => void> = {}) {
  const provider = {
    loadTopicProposals: vi.fn(async () => ({ enabled: true, proposals })),
    decideTopicProposal: vi.fn(async (id: string, action: Record<string, unknown>) => {
      actions.push({ id, action });
      return { proposal: { id, state: "approved" } };
    }),
    saveTopic: vi.fn(async (save: Record<string, unknown>) => {
      saved.push(save);
      return { topic: topics[0] };
    }),
  };
  app = createClassComponent({ component: TopicInbox, target: host, props: { provider, topics } });
  for (const [name, heard] of Object.entries(events)) app.$on(name, heard);
  return provider;
}

describe("Proposed topics", () => {
  it("shows proposed topics with their words and quotes, flagged ones collapsed", async () => {
    show();
    await expect.element(page.getByText("Preview", { exact: true })).toBeVisible();
    await expect.element(page.getByText(TOPICS_PREVIEW_NOTE)).toBeVisible();
    await expect.element(page.getByText("parking / garage").first()).toBeVisible();
    await expect.element(page.getByText("Words from meetings in Facilities: parking, garage, permits").first()).toBeVisible();
    await expect.element(page.getByText("the garage permits are late again").first()).toBeVisible();
    await expect.element(page.getByText("mostly greetings and wrap-ups", { exact: false })).toBeVisible();
    expect((host.querySelector('[aria-label="Proposed topic: thanks / everyone"]') as HTMLDetailsElement).open).toBe(false);
    // The words of the feature: a proposed topic, never a draft or a theme.
    await expect.element(page.getByText("Proposed", { exact: true }).first()).toBeVisible();
    await expect.element(page.getByText("4 meetings on 4 days · Facilities").first()).toBeVisible();
    expect(host.textContent).not.toMatch(/\bdraft\b|\btheme/i);
  });

  it("says while the proposed topics load", async () => {
    const provider = { loadTopicProposals: vi.fn(() => new Promise<never>(() => {})), decideTopicProposal: vi.fn(), saveTopic: vi.fn() };
    app = createClassComponent({ component: TopicInbox, target: host, props: { provider, topics } });
    await expect.element(page.getByRole("status")).toHaveTextContent("Loading proposed topics…");
  });

  it("gives the name and definition the card's full width", async () => {
    show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    const name = page.getByRole("textbox", { name: "Topic name" }).element() as HTMLElement;
    const definition = page.getByRole("textbox", { name: "Definition" }).element() as HTMLElement;
    const box = name.parentElement!;
    const inner = box.clientWidth - parseFloat(getComputedStyle(box).paddingLeft) - parseFloat(getComputedStyle(box).paddingRight);
    expect(name.getBoundingClientRect().width).toBeCloseTo(inner, 0);
    expect(definition.getBoundingClientRect().width).toBeCloseTo(inner, 0);
  });

  it("writes a quoted meeting's day as the meeting list does", async () => {
    proposals = [proposal({ evidence: [{ meetingId: "m1", title: "Office sync", date: "2026-10-01 09:00", startMs: 0, endMs: 1000, quote: "the garage" }] })];
    show();
    await expect.element(page.getByText("1 Oct 2026", { exact: true })).toBeVisible();
    expect(host.textContent).not.toContain("2026-10-01");
  });

  it("creates a topic with one suggested keyword on the first save", async () => {
    proposals = [proposal({ draftName: "trademark", hints: ["trademark"] })];
    show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("textbox", { name: "Topic name" })).toHaveValue("");
    await page.getByRole("textbox", { name: "Topic name" }).fill("Trademark");
    await page.getByRole("textbox", { name: "Definition" }).fill("Registering a trademark.");
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("status")).toHaveTextContent("is a topic now");
    expect(actions).toHaveLength(1);
    expect(actions[0].action).toMatchObject({ label: "Trademark", definition: "Registering a trademark.", confirmTerms: false });
  });

  it("names the reused meeting words before they go to the shared library, and resets when the wording changes", async () => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking permits");
    await page.getByRole("textbox", { name: "Definition" }).fill("Staff car parking and the permits for it.");
    const confirmTerms = () => provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "terms-from-meetings"));
    confirmTerms();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("button", { name: "Create topic anyway" })).toBeVisible();
    // The question says which words, from which room, and who will see them.
    await expect.element(page.getByRole("status")).toHaveTextContent("This wording reuses words from meetings in Facilities: parking, permits. Everyone who can tag will see them.");
    await expect.element(page.getByText(TOPIC_NOTICE)).toBeVisible();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking at work");
    await expect.element(page.getByRole("button", { name: "Create topic", exact: true }).first()).toBeVisible();
    confirmTerms();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("status")).toHaveTextContent("reuses words from meetings in Facilities: parking, permits.");
    await page.getByRole("button", { name: "Create topic anyway" }).click();
    await vi.waitFor(() => expect(actions.at(-1)?.action).toMatchObject({ action: "approve", label: "Parking at work", confirmTerms: true }));
  });

  it("names the words the server objected to, not a guess of its own", async () => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking permits");
    await page.getByRole("textbox", { name: "Definition" }).fill("Kerbside spaces and the permits for them.");
    // A pass renamed the proposal since the list loaded: the server checks
    // the wording against its words now.
    const refusal = new AnnotationError(409, "terms-from-meetings");
    refusal.terms = ["kerbside", "spaces"];
    provider.decideTopicProposal.mockRejectedValueOnce(refusal);
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("status")).toHaveTextContent("reuses words from meetings in Facilities: kerbside, spaces.");
  });

  it("links, dismisses and restores", async () => {
    show();
    await page.getByRole("button", { name: "Link to topic" }).first().click();
    await page.getByRole("combobox", { name: "Topic to link to" }).selectOptions("tag_fac");
    await page.getByRole("button", { name: "Link", exact: true }).click();
    await vi.waitFor(() => expect(actions.at(-1)?.action).toMatchObject({ action: "link", tagId: "tag_fac" }));
    await page.getByRole("button", { name: "Dismiss" }).first().click();
    await vi.waitFor(() => expect(actions.at(-1)?.action).toMatchObject({ action: "dismiss" }));
    await page.getByText("Dismissed (1)").click();
    await page.getByRole("button", { name: "Restore" }).click();
    await vi.waitFor(() => expect(actions.at(-1)).toMatchObject({ id: "tp3", action: { action: "restore" } }));
  });

  it.each([
    { definition: "A parking space for staff parking.", confirmation: false },
    { definition: "Office buildings, rooms and the parking garage.", confirmation: true },
  ])("saves a linked definition with confirmation=$confirmation", async ({ definition, confirmation }) => {
    show();
    await page.getByRole("button", { name: "Link to topic" }).first().click();
    await page.getByRole("combobox", { name: "Topic to link to" }).selectOptions("tag_fac");
    await page.getByRole("button", { name: "Link", exact: true }).click();
    await page.getByRole("textbox", { name: "New definition" }).fill(definition);
    await page.getByRole("button", { name: "Save definition" }).click();
    if (confirmation) {
      await expect.element(page.getByRole("group", { name: "Definition of Facilities" }).getByRole("status")).toHaveTextContent("This wording reuses words from meetings in Facilities: parking, garage. Everyone who can tag will see them.");
      await page.getByRole("button", { name: "Save definition anyway" }).click();
    }
    await vi.waitFor(() => expect(saved).toEqual([{ tagId: "tag_fac", expectRevision: 3, definition }]));
  });

  it("shows the proposed name beside the fields", async () => {
    show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByText("Proposed as:", { exact: false }).first()).toHaveTextContent("parking / garage");
  });

  it("puts the proposed name, in bold, where the translation places it", async () => {
    const before = get(locale);
    const kept = loadedLocales.hr;
    const dictionary = structuredClone(loadedLocales.en);
    dictionary.viewer.topics.inbox.proposed_as = "{name} is what Cassini proposes";
    loadedLocales.hr = dictionary;
    setLocale("hr");
    try {
      show();
      await page.getByRole("button", { name: "Create topic" }).first().click();
      const line = page.getByText("is what Cassini proposes", { exact: false }).first();
      await expect.element(line).toHaveTextContent(/^parking \/ garage is what Cassini proposes · /);
      expect(line.element().querySelector("strong")?.textContent).toBe("parking / garage");
    } finally {
      loadedLocales.hr = kept;
      setLocale("hr");
      useLocale([before]);
    }
  });

  it("says why Create topic is off when the definition is too long", async () => {
    show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    await page.getByRole("textbox", { name: "Definition" }).fill("x".repeat(1002));
    await expect.element(page.getByText("2 characters over the limit")).toBeVisible();
    await expect.element(page.getByRole("button", { name: "Create topic" }).first()).toBeDisabled();
  });

  it("says when rooms are looked at while nothing is proposed", async () => {
    proposals = [];
    show();
    await expect.element(page.getByText("No proposed topics right now. Cassini looks at each room again after new meetings, and once a night.")).toBeVisible();
  });

  it("shows an action's error on the card acted on, even while creating another", async () => {
    proposals = [proposal({}), proposal({ id: "tp5", draftName: "budget / invoices" })];
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).nth(1).click();
    provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "proposal-dismissed"));
    await page.getByRole("button", { name: "Dismiss" }).first().click();
    const card = page.getByRole("group", { name: "Proposed topic: parking / garage" });
    await expect.element(card.getByRole("alert")).toHaveTextContent("Someone else already decided about this proposed topic");
    await expect.element(page.getByRole("textbox", { name: "Topic name" })).toBeVisible();
  });

  it.each([
    { error: new AnnotationError(409, "label-taken", "tag_x"), says: "“Parking” is already a topic. Choose another name." },
    { error: new AnnotationError(409, "topic-retired", "tag_x"), says: "Restore it in the Topics tab, choose another name, or create a separate topic with this name." },
    { error: new AnnotationError(429, "rate-limited"), says: "Try again later." },
    { error: new AnnotationError(409, "library-full"), says: "Retire one first." },
    { error: new AnnotationError(409, "disabled"), says: "switched off on this server" },
    { error: new AnnotationError(409, "proposal-dismissed"), says: "To keep what you typed, copy it" },
  ])("says what to do when creating is refused with $error.code, and keeps the form", async ({ error, says }) => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    await page.getByRole("textbox", { name: "Definition" }).fill("Where staff leave their cars.");
    provider.decideTopicProposal.mockRejectedValueOnce(error);
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("alert")).toHaveTextContent(says);
    await expect.element(page.getByRole("textbox", { name: "Definition" })).toHaveValue("Where staff leave their cars.");
    // The refusal is tied to the fields it is about.
    await expect.element(page.getByRole("textbox", { name: "Topic name" })).toHaveAccessibleDescription(new RegExp(says.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
  });

  it("says that a linked topic was retired and asks for the topics again", async () => {
    let changed = 0;
    const provider = show({ changed: () => changed++ });
    await page.getByRole("button", { name: "Link to topic" }).first().click();
    await page.getByRole("combobox", { name: "Topic to link to" }).selectOptions("tag_fac");
    provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "topic-retired"));
    await page.getByRole("button", { name: "Link", exact: true }).click();
    await expect.element(page.getByRole("alert")).toHaveTextContent("That topic has been retired meanwhile. Choose another topic.");
    expect(changed).toBe(1);
  });

  it("keeps a sharpened definition through a revision conflict", async () => {
    let changed = 0;
    const provider = show({ changed: () => changed++ });
    await page.getByRole("button", { name: "Link to topic" }).first().click();
    await page.getByRole("combobox", { name: "Topic to link to" }).selectOptions("tag_fac");
    await page.getByRole("button", { name: "Link", exact: true }).click();
    await page.getByRole("textbox", { name: "New definition" }).fill("Office buildings and car parks.");
    changed = 0;
    provider.saveTopic.mockRejectedValueOnce(new AnnotationError(409, "revision-conflict"));
    await page.getByRole("button", { name: "Save definition" }).click();
    await expect.element(page.getByRole("alert")).toHaveTextContent("What you typed is kept");
    expect(changed).toBe(1);
    // The owner answers with the library as it is now.
    app!.$set({ topics: [{ ...topics[0], definition: "Buildings.", revision: 4 }] });
    await expect.element(page.getByRole("alert")).toHaveTextContent("Current definition: Buildings.");
    await expect.element(page.getByRole("textbox", { name: "New definition" })).toHaveValue("Office buildings and car parks.");
    await page.getByRole("button", { name: "Save definition" }).click();
    await vi.waitFor(() => expect(saved.at(-1)).toEqual({ tagId: "tag_fac", expectRevision: 4, definition: "Office buildings and car parks." }));
  });

  it("warns before sharpening turns a built-in topic into an ordinary one", async () => {
    const builtIn = { tagId: "tag_act", label: "Action items", status: "active", definition: "Who will do what by when.", revision: 1, starter: { position: "anywhere" } } as Topic;
    proposals = [proposal({ nearest: { tagId: "tag_act", label: "Action items" } })];
    show();
    app!.$set({ topics: [...topics, builtIn] });
    await page.getByRole("button", { name: "Link to topic" }).click();
    await page.getByRole("button", { name: "Link", exact: true }).click();
    const box = page.getByRole("group", { name: "Definition of Action items" });
    await expect.element(box.getByText(/Built-in topic\. Cassini looks for typical English phrases anywhere in the meeting/)).toBeVisible();
    expect(page.getByText(STARTER_EDIT_WARNING).query()).toBeNull();
    await page.getByRole("textbox", { name: "New definition" }).fill("Who will do what by when, including follow-ups for the release.");
    await expect.element(box.getByText(STARTER_EDIT_WARNING)).toBeVisible();
    await page.getByRole("textbox", { name: "New definition" }).fill("Who will do what by when.");
    await vi.waitFor(() => expect(page.getByText(STARTER_EDIT_WARNING).query()).toBeNull());
  });

  it("keeps every room in the selector while one is chosen", async () => {
    proposals = [proposal({}), proposal({ id: "tp4", roomId: "r2", room: "Finance", draftName: "budget" })];
    const provider = show();
    provider.loadTopicProposals.mockImplementation(async (room?: string) => ({ enabled: true, proposals: proposals.filter((p) => !room || room === `id:${p.roomId}`) }));
    await page.getByRole("combobox", { name: "Room" }).selectOptions("r2");
    await expect.element(page.getByText("budget").first()).toBeVisible();
    const options = [...host.querySelectorAll<HTMLOptionElement>('select[aria-label="Room"] option')].map((o) => o.textContent?.trim());
    expect(options).toEqual(expect.arrayContaining(["Facilities", "Finance"]));
  });

  it("lists linked proposed topics folded, with the topic they went to, and restores one", async () => {
    proposals = [proposal({}), proposal({ id: "tp4", roomId: "r2", room: "Finance", draftName: "budget" }), proposal({ id: "tp5", roomId: "r3", room: "Legal", draftName: "contracts", state: "linked", linked: { tagId: "tag_fac", label: "Facilities" } })];
    show();
    await expect.element(page.getByText("budget").first()).toBeVisible();
    // A room whose proposals are all linked is offered too: its linked ones are listed.
    const options = [...host.querySelectorAll<HTMLOptionElement>('select[aria-label="Room"] option')].map((o) => o.textContent?.trim());
    expect(options).toEqual(["All rooms", "Facilities", "Finance", "Legal"]);
    // Not among the open cards.
    expect(page.getByRole("group", { name: "Proposed topic: contracts" }).query()).toBeNull();
    await page.getByText("Linked (1)").click();
    await expect.element(page.getByText("linked to “Facilities”")).toBeVisible();
    await page.getByRole("button", { name: "Restore contracts" }).click();
    await vi.waitFor(() => expect(actions.at(-1)).toMatchObject({ id: "tp5", action: { action: "restore" } }));
    await expect.element(page.getByRole("status")).toHaveTextContent("Restored: “contracts” is a proposed topic again.");
  });

  it("creates a separate topic beside a retired one that has the name", async () => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    await page.getByRole("textbox", { name: "Definition" }).fill("Where staff leave their cars.");
    provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "topic-retired", "tag_old"));
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("alert")).toHaveTextContent("“Parking” was a topic that has been retired.");
    await page.getByRole("button", { name: "Create a separate topic" }).click();
    await vi.waitFor(() => expect(actions.at(-1)?.action).toMatchObject({ action: "approve", label: "Parking", separate: true }));
    // The first try did not ask for one.
    expect(actions.filter((a) => a.action.separate)).toHaveLength(1);
  });

  it("offers a separate topic only while the name is the retired topic's", async () => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    await page.getByRole("textbox", { name: "Definition" }).fill("Where staff leave their cars.");
    provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "topic-retired", "tag_old"));
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await expect.element(page.getByRole("button", { name: "Create a separate topic" })).toBeVisible();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Car parking");
    expect(page.getByRole("button", { name: "Create a separate topic" }).query()).toBeNull();
  });

  it("offers a separate topic only for a definition the server would accept", async () => {
    const provider = show();
    await page.getByRole("button", { name: "Create topic" }).first().click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    const definition = page.getByRole("textbox", { name: "Definition" });
    await definition.fill("Where staff leave their cars.");
    provider.decideTopicProposal.mockRejectedValueOnce(new AnnotationError(409, "topic-retired", "tag_old"));
    await page.getByRole("button", { name: "Create topic" }).first().click();
    const separate = page.getByRole("button", { name: "Create a separate topic" });
    await expect.element(separate).toBeEnabled();
    await definition.fill("");
    await expect.element(separate).toBeDisabled();
    await definition.fill("x".repeat(2000));
    await expect.element(separate).toBeDisabled();
  });

  it("says when the list could not be loaded", async () => {
    const provider = show();
    provider.loadTopicProposals.mockRejectedValue(new Error("down"));
    await page.getByRole("button", { name: "Dismiss" }).first().click();
    await expect.element(page.getByRole("alert")).toHaveTextContent("Proposed topics could not be loaded.");
    provider.loadTopicProposals.mockResolvedValue({ enabled: true, proposals });
    await page.getByRole("button", { name: "Try again" }).click();
    await expect.element(page.getByText("parking / garage").first()).toBeVisible();
  });

  it("opens a quoted meeting in another tab, so a typed name and definition stay", async () => {
    proposals = [proposal({ evidence: [{ meetingId: "m9", title: "Quiet meeting", date: "2 Oct", startMs: 5000, endMs: 6000, quote: "" }] })];
    show();
    await page.getByRole("button", { name: "Create topic" }).click();
    await page.getByRole("textbox", { name: "Topic name" }).fill("Parking");
    // A link the browser opens beside this page: following it leaves the form alone.
    const link = page.getByRole("link", { name: "Quiet meeting (opens in a new tab)" });
    await expect.element(link).toHaveAttribute("href", "#meeting=m9&t=5000ms");
    await expect.element(link).toHaveAttribute("target", "_blank");
    expect(page.getByRole("button", { name: "Quiet meeting" }).query()).toBeNull();
    await expect.element(page.getByRole("textbox", { name: "Topic name" })).toHaveValue("Parking");
  });
});
