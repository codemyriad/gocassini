import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import TagManager from "../tags/TagManager.svelte";
import { AnnotationError, type TagJob, type VocabularyTag } from "../../viewer/annotations";
import { colorFor, TAG_COLORS } from "../../viewer/tagPalette";
import { get } from "svelte/store";
import { LL } from "../../i18n";
import { type Topic, type TopicLibrary, type TopicRevision, type TopicSave } from "../../viewer/topics";
import { useFormatLocale } from "../../i18n/format";
import "../../app.css";

const STARTER_EDIT_WARNING = get(LL).viewer.topics.shared.starter_edit_warning();
const TOO_LONG_NOTE = get(LL).viewer.topics.shared.too_long_note();
const TOPICS_PREVIEW_NOTE = get(LL).viewer.topics.shared.preview_note();

const tag = (tagId: string, label: string): VocabularyTag => ({ tagId, namespace: "ns", label, meetings: 3, marks: 3, color: "", icon: "" });
const topic = (over: Partial<Topic>): Topic => ({
  tagId: "tag_budget", label: "budget", definition: "Budgets and spending.", color: null, icon: null, status: "active",
  revision: 1, updatedAt: "2026-10-14T10:00:00Z", preparing: false, broad: false, usage: { meetings: 4, pending: 2 }, ...over,
});

let app: ReturnType<typeof mount> | undefined;
let host: HTMLDivElement;
let library: TopicLibrary;
let saves: TopicSave[];
let saveError: AnnotationError | null;

function provider() {
  return {
    updateTag: vi.fn(), mergeTag: vi.fn(), loadTagJob: vi.fn(async () => null),
    deleteTag: vi.fn(async (tagId: string) => ({ id: "j", kind: "delete" as const, tagId, state: "finished", total: 1, done: 1, failed: [], actor: "a", startedAtUtc: "" }) as TagJob),
    loadTopicLibrary: vi.fn(async () => library),
    saveTopic: vi.fn(async (save: TopicSave) => {
      saves.push(save);
      if (saveError) throw saveError;
      return { topic: topic({ tagId: save.tagId ?? "tag_new", label: save.label ?? "x" }) };
    }),
    loadTopicHistory: vi.fn(async (_tagId: string, _before?: number): Promise<{ revisions: TopicRevision[]; earlier?: number }> => ({ revisions: [
      { revision: 1, kind: "create", label: "budget", definition: "Money words pasted from a meeting.", at: "2026-10-01T10:00:00Z", redacted: false, canRedact: true },
      { revision: 2, kind: "definition", label: "budget", definition: "Budgets and spending.", at: "2026-10-02T10:00:00Z", redacted: false, canRedact: false },
    ] })),
    redactTopicRevision: vi.fn(async () => {}),
    loadTopicTagRooms: vi.fn(async () => ({ rooms: ["Leadership 1:1"], roomCount: 1 })),
  };
}

beforeEach(() => {
  library = { enabled: true, ready: true, library: [topic({}), topic({ tagId: "tag_old", label: "travel", definition: "Trips and travel.", status: "retired" })] };
  saves = [];
  saveError = null;
  host = document.createElement("div");
  host.style.position = "relative";
  host.style.height = "900px";
  document.body.append(host);
});
afterEach(async () => {
  if (app) await unmount(app);
  app = undefined;
  host.remove();
});

function open(p = provider(), tags = [tag("tag_budget", "budget"), tag("tag_hiring", "hiring")], topicsOff = false) {
  app = mount(TagManager, { target: host, props: { tags, provider: p, open: true, topicsOff } });
  return p;
}

describe("the Topics tab", () => {
  it("leaves the library unasked, and says nothing of it, once the server said topics are off", async () => {
    const p = provider();
    p.loadTopicLibrary.mockRejectedValue(new Error("502"));
    open(p, undefined, true);
    await expect.element(page.getByRole("heading", { name: /Manage tags/ })).toBeVisible();
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(p.loadTopicLibrary).not.toHaveBeenCalled();
    expect(page.getByRole("tab", { name: "Topics" }).query()).toBeNull();
    expect(host.textContent).not.toMatch(/Topics could not/);
  });

  it("says the library could not be read while topics are not known to be off", async () => {
    const p = provider();
    p.loadTopicLibrary.mockRejectedValue(new Error("502"));
    open(p);
    await vi.waitFor(() => expect(p.loadTopicLibrary).toHaveBeenCalled());
    await expect.poll(() => host.textContent).toMatch(/Topics could not/);
  });

  it("is absent while topic suggestions are off", async () => {
    library = { enabled: false };
    const p = open();
    await vi.waitFor(() => expect(p.loadTopicLibrary).toHaveBeenCalled());
    await expect.element(page.getByRole("heading", { name: /Manage tags/ })).toBeVisible();
    expect(page.getByRole("tab", { name: "Topics" }).query()).toBeNull();
  });

  it("marks the Topics tab as a preview, and not the Tags tab", async () => {
    const p = open();
    Object.assign(p, { loadTopicProposals: vi.fn(async () => ({ enabled: true, proposals: [] })), decideTopicProposal: vi.fn() });
    await expect.element(page.getByRole("tab", { name: "Tags" })).toBeVisible();
    await expect.element(page.getByRole("tab", { name: "Proposed topics" })).toBeVisible();
    expect(page.getByRole("tab", { name: "New topics" }).query()).toBeNull();
    expect(page.getByText("Preview", { exact: true }).query()).toBeNull();
    expect(page.getByText(TOPICS_PREVIEW_NOTE).query()).toBeNull();
    await page.getByRole("tab", { name: "Topics", exact: true }).click();
    await expect.element(page.getByText("Preview", { exact: true })).toBeVisible();
    await expect.element(page.getByText(TOPICS_PREVIEW_NOTE)).toBeVisible();
  });

  it("lists topics with their usage and creates one", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await expect.element(page.getByText("On 4 meetings · 2 to review")).toBeVisible();
    await expect.element(page.getByText("Budgets and spending.")).toBeVisible();
    await page.getByRole("button", { name: "New topic" }).click();
    await page.getByLabelText("Topic name").fill("Hiring");
    await expect.element(page.getByRole("button", { name: "Create topic" })).toBeDisabled();
    await page.getByLabelText("What is this topic about?").fill("Recruiting: job descriptions, interviews and offers.");
    await expect.element(page.getByText("People who can tag meetings can see this topic’s name and definition.", { exact: false })).toBeVisible();
    await page.getByRole("button", { name: "Create topic" }).click();
    await vi.waitFor(() => expect(saves).toHaveLength(1));
    expect(saves[0]).toMatchObject({ label: "Hiring", definition: "Recruiting: job descriptions, interviews and offers." });
    expect(p.loadTopicLibrary.mock.calls.length).toBeGreaterThan(1);
  });

  it("counts the characters left in the singular and says how far over the limit a definition is", async () => {
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    await page.getByLabelText("Topic name").fill("Hiring");
    const counter = page.getByTestId("definition-count");
    await page.getByLabelText("What is this topic about?").fill("x".repeat(999));
    await expect.element(counter).toHaveTextContent(/^1 character left$/);
    await page.getByLabelText("What is this topic about?").fill("x".repeat(1003));
    await expect.element(counter).toHaveTextContent(/^3 characters over the limit$/);
    await expect.element(page.getByRole("button", { name: "Create topic" })).toBeDisabled();
  });

  it("names the fields by their visible labels and reads the counter out only near the limit", async () => {
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    const definition = page.getByRole("textbox", { name: "What is this topic about?", exact: true });
    await expect.element(page.getByRole("textbox", { name: "Topic name", exact: true })).toBeVisible();
    await expect.element(definition).toHaveAccessibleDescription(/Describe one subject in the language people use in your meetings\. 1,000 characters left/);
    const live = host.querySelector('[aria-live="polite"]')!;
    await definition.fill("Budgets.");
    expect(live.textContent).toBe("");
    await definition.fill("x".repeat(950));
    await expect.poll(() => live.textContent).toBe("50 characters left");
    await definition.fill("x".repeat(1001));
    await expect.element(definition).toHaveAttribute("aria-invalid", "true");
  });

  it("ties a refusal about the name to the name field", async () => {
    saveError = new AnnotationError(409, "label-exists", "tag_hiring");
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("Topic name").fill("hiring");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    const name = page.getByRole("textbox", { name: "Topic name" });
    await expect.element(name).toHaveAttribute("aria-invalid", "true");
    await expect.element(name).toHaveAccessibleDescription(/Another tag on your meetings is already called “hiring”/);
  });

  it("puts the cursor in the definition when a tag is described, its name being fixed", async () => {
    open();
    await page.getByRole("button", { name: "Actions for hiring" }).click();
    await page.getByRole("menuitem", { name: "Describe as topic…" }).click();
    await expect.element(page.getByRole("textbox", { name: "What is this topic about?" })).toHaveFocus();
  });

  it("lets a reviewer edit a starter before adding it", async () => {
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    await page.getByRole("button", { name: "Pricing" }).click();
    await expect.element(page.getByLabelText("Topic name")).toHaveValue("Pricing");
    await expect.element(page.getByLabelText("What is this topic about?")).toHaveValue("Deciding what to charge customers: price points, a free tier versus paid plans, subscriptions, discounts and what customers are willing to pay.");
    expect(saves).toHaveLength(0);
    await page.getByLabelText("Topic name").fill("Support pricing");
    await page.getByRole("button", { name: "Create topic" }).click();
    await vi.waitFor(() => expect(saves[0]?.label).toBe("Support pricing"));
  });

  it("offers Restore or a separate topic when the name belongs to a retired one", async () => {
    saveError = new AnnotationError(409, "topic-retired", "tag_old");
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    await page.getByLabelText("Topic name").fill("travel");
    await page.getByLabelText("What is this topic about?").fill("Trips.");
    await page.getByRole("button", { name: "Create topic" }).click();
    await expect.element(page.getByText("“travel” was a topic that has been retired.", { exact: false })).toBeVisible();
    await page.getByRole("button", { name: "create a separate topic" }).click();
    await vi.waitFor(() => expect(saves.at(-1)).toMatchObject({ separate: true }));
    saveError = null;
    await page.getByRole("button", { name: "Restore", exact: true }).click();
    await vi.waitFor(() => expect(saves.at(-1)).toEqual({ tagId: "tag_old", expectRevision: 1, status: "active" }));
  });

  it.each([
    { code: "label-exists", says: "Another tag on your meetings is already called “hiring”. Choose another name, or merge the two in the Tags tab." },
    { code: "busy", says: "Another tag change of yours is still running. Wait for it to finish, then try again." },
    { code: "disabled", says: "Topic suggestions were switched off on this server" },
  ])("says what to do when a rename is refused with $code", async ({ code, says }) => {
    saveError = new AnnotationError(409, code, "tag_hiring");
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("Topic name").fill("hiring");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(page.getByRole("alert")).toHaveTextContent(says);
    expect(page.getByRole("alert").element().textContent).not.toContain("could not be saved");
  });

  it("says why Retire or Use this version was refused", async () => {
    library = { enabled: true, ready: true, library: [topic({ revision: 2 })] };
    saveError = new AnnotationError(409, "busy");
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await page.getByRole("button", { name: "Use this version" }).first().click();
    await expect.element(page.getByRole("region", { name: "History of budget" }).getByRole("alert")).toHaveTextContent("Another tag change of yours is still running");
    saveError = new AnnotationError(409, "disabled");
    await page.getByRole("button", { name: "Retire budget" }).click();
    await expect.element(page.getByRole("status").filter({ hasText: "switched off" })).toBeVisible();
  });

  it("describes an existing tag with the one-room warning", async () => {
    const p = open();
    await page.getByRole("button", { name: "Actions for hiring" }).click();
    await page.getByRole("menuitem", { name: "Describe as topic…" }).click();
    await expect.element(page.getByLabelText("Topic name")).toHaveValue("hiring");
    await expect.element(page.getByText("only on meetings from “Leadership 1:1”", { exact: false })).toBeVisible();
    await page.getByLabelText("What is this topic about?").fill("Recruiting.");
    await page.getByRole("button", { name: "Create topic" }).click();
    await vi.waitFor(() => expect(saves[0]).toMatchObject({ fromTagId: "tag_hiring", label: "hiring" }));
    // The tag has no stored colour: the topic takes the one the tag is shown in.
    expect(saves[0].color).toBe(colorFor({ tagId: "tag_hiring", color: "" }));
    expect(TAG_COLORS).toContain(saves[0].color);
    expect(p.loadTopicTagRooms).toHaveBeenCalledWith("tag_hiring");
    // A tag that already is a topic is not offered again.
    await page.getByRole("tab", { name: "Tags" }).click();
    await page.getByRole("button", { name: "Actions for budget" }).click();
    expect(page.getByRole("menuitem", { name: "Describe as topic…" }).query()).toBeNull();
  });

  it("shows the history and removes a revision", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await expect.element(page.getByText("Money words pasted from a meeting.", { exact: false })).toBeVisible();
    // Removing is for good, so it is asked first, and Keep it changes nothing.
    await page.getByRole("button", { name: "Remove from history" }).click();
    await expect.element(page.getByText("Remove this wording from the history for good?")).toBeVisible();
    await page.getByRole("button", { name: "Keep it" }).click();
    expect(p.redactTopicRevision).not.toHaveBeenCalled();
    await page.getByRole("button", { name: "Remove from history" }).click();
    let finish!: () => void;
    p.redactTopicRevision.mockImplementationOnce(() => new Promise<void>((resolve) => { finish = resolve; }));
    await page.getByRole("button", { name: "Remove", exact: true }).dblClick();
    await vi.waitFor(() => expect(p.redactTopicRevision).toHaveBeenCalledWith("tag_budget", 1));
    finish();
    expect(p.redactTopicRevision).toHaveBeenCalledTimes(1);
  });

  it("keeps the notice about a retired topic in view while the list scrolls", async () => {
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Retire budget" }).click();
    const notice = page.getByRole("status").filter({ hasText: "is retired" });
    await expect.element(notice).toBeVisible();
    expect(getComputedStyle(notice.element()).position).toBe("sticky");
  });

  it("says who may remove a wording when the server refuses", async () => {
    const p = open();
    p.redactTopicRevision.mockRejectedValueOnce(new AnnotationError(403, "not-allowed"));
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await page.getByRole("button", { name: "Remove from history" }).click();
    await page.getByRole("button", { name: "Remove", exact: true }).click();
    await expect.element(page.getByRole("region", { name: "History of budget" }).getByRole("alert")).toHaveTextContent("Only the person who wrote this wording, or an administrator, can remove it");
  });

  it("reads the earlier revisions of a long history page by page", async () => {
    library = { enabled: true, ready: true, library: [topic({ revision: 3 })] };
    const p = provider();
    const rev = (revision: number): TopicRevision => ({ revision, kind: "definition", label: "budget", definition: `Wording ${revision}.`, at: "2026-10-01T10:00:00Z", redacted: false, canRedact: false });
    p.loadTopicHistory.mockImplementation(async (_tagId: string, before?: number) => (before === 2 ? { revisions: [rev(1)] } : { revisions: [rev(2), rev(3)], earlier: 2 }));
    open(p);
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    const history = page.getByRole("region", { name: "History of budget" });
    await expect.element(history.getByText("Wording 2.", { exact: false })).toBeVisible();
    expect(history.getByText("Wording 1.", { exact: false }).query()).toBeNull();
    await history.getByRole("button", { name: "Show earlier revisions" }).click();
    await expect.element(history.getByText("Wording 1.", { exact: false })).toBeVisible();
    expect(p.loadTopicHistory).toHaveBeenLastCalledWith("tag_budget", 2);
    // Newest first, and nothing older left to ask for.
    expect([...history.element().querySelectorAll("li > span:first-child")].map((s) => s.textContent?.split(" · ")[0])).toEqual(["Revision 3", "Revision 2", "Revision 1"]);
    expect(history.getByRole("button", { name: "Show earlier revisions" }).query()).toBeNull();
  });

  it("says when a saved rename did not reach the meetings", async () => {
    const p = open();
    p.saveTopic.mockImplementation(async (save: TopicSave) => {
      saves.push(save);
      return { topic: topic({ label: "finance" }), job: null, filesUnchanged: true };
    });
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("Topic name").fill("finance");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(page.getByRole("status").filter({ hasText: "Saved." })).toHaveTextContent(
      "Saved. Your meetings still show the old name or colour: updating them did not start. Change the tag again in the Tags tab to update them.");
  });

  it("says when an older version brought back did not reach the meetings", async () => {
    const p = open();
    p.saveTopic.mockImplementation(async (save: TopicSave) => {
      saves.push(save);
      return { topic: topic({ revision: 3 }), job: null, filesUnchanged: true };
    });
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await page.getByRole("button", { name: "Use this version" }).click();
    await expect.element(page.getByRole("status").filter({ hasText: "is back to revision 2" })).toHaveTextContent(
      "“budget” is back to revision 2. Your meetings still show the old name or colour: updating them did not start. Change the tag again in the Tags tab to update them.");
  });

  it("shows an empty history when the server answers with suggestions switched off", async () => {
    const p = open();
    // What the app's provider reads from {"enabled": false} if it does not default the list.
    p.loadTopicHistory.mockImplementation(async () => ({}) as { revisions: TopicRevision[] });
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    const history = page.getByRole("region", { name: "History of budget" });
    await expect.element(history).toBeVisible();
    await vi.waitFor(() => expect(history.getByRole("status").query()).toBeNull());
    expect(history.getByRole("alert").query()).toBeNull();
    expect(history.element().querySelectorAll("li")).toHaveLength(0);
  });

  it("keeps the earlier revisions shown after one of them is removed", async () => {
    library = { enabled: true, ready: true, library: [topic({ revision: 3 })] };
    const p = provider();
    let removed = false;
    const rev = (revision: number): TopicRevision => (removed && revision === 1
      ? { revision, kind: "redacted", at: "2026-10-01T10:00:00Z", redacted: true, canRedact: false }
      : { revision, kind: "definition", label: "budget", definition: `Wording ${revision}.`, at: "2026-10-01T10:00:00Z", redacted: false, canRedact: revision === 1 });
    p.loadTopicHistory.mockImplementation(async (_tagId: string, before?: number) => (before === 2 ? { revisions: [rev(1)] } : { revisions: [rev(2), rev(3)], earlier: 2 }));
    p.redactTopicRevision.mockImplementation(async () => { removed = true; });
    open(p);
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    const history = page.getByRole("region", { name: "History of budget" });
    await history.getByRole("button", { name: "Show earlier revisions" }).click();
    await history.getByRole("button", { name: "Remove from history" }).click();
    await history.getByRole("button", { name: "Remove", exact: true }).click();
    await expect.element(history.getByText("Removed from the history.")).toBeVisible();
    expect([...history.element().querySelectorAll("li > span:first-child")].map((s) => s.textContent?.split(" · ")[0])).toEqual(["Revision 3", "Revision 2", "Revision 1"]);
    expect(history.getByText("Wording 1.", { exact: false }).query()).toBeNull();
    expect(history.getByRole("button", { name: "Show earlier revisions" }).query()).toBeNull();
  });

  it("marks a topic whose definition is too long for Cassini, in the list and in its editor", async () => {
    library = { enabled: true, ready: true, library: [topic({ definitionTooLong: true, preparing: true }), topic({ tagId: "tag_ok", label: "hiring", definition: "Recruiting." })] };
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    const badge = page.getByRole("button", { name: "Too long", exact: true });
    expect(page.getByRole("button", { name: "Too long", exact: true }).elements()).toHaveLength(1);
    // The operator sends such a topic as preparing too; it reads as too long only.
    expect(page.getByRole("button", { name: "Preparing", exact: true }).query()).toBeNull();
    await badge.click();
    await expect.element(page.getByRole("note").filter({ hasText: TOO_LONG_NOTE })).toBeVisible();
    await page.getByRole("button", { name: "Edit budget" }).click();
    const definition = page.getByRole("textbox", { name: "What is this topic about?" });
    await expect.element(definition).toHaveAccessibleDescription(new RegExp(TOO_LONG_NOTE.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
    // A shorter wording takes the warning away.
    await definition.fill("Budgets.");
    expect(page.getByText(TOO_LONG_NOTE).query()).toBeNull();
  });

  it("says while the history loads", async () => {
    const p = open();
    p.loadTopicHistory.mockImplementationOnce(() => new Promise(() => {}));
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await expect.element(page.getByRole("region", { name: "History of budget" })).toHaveTextContent("Loading the history…");
  });

  it("writes a revision's date in the reader's locale", async () => {
    useFormatLocale(["de-DE"]);
    try {
      open();
      await page.getByRole("tab", { name: "Topics" }).click();
      await page.getByRole("button", { name: "History of budget" }).click();
      const history = page.getByRole("region", { name: "History of budget" });
      await expect.element(history.getByText(/^Revision 1 · 01\.10\.2026, \d\d:\d\d$/)).toBeVisible();
    } finally {
      useFormatLocale([]);
    }
  });

  it("marks a built-in topic, says how it is found and warns before its definition changes", async () => {
    const wording = "Closing the meeting: asking for anything else, thanking everyone, saying goodbye and when people will talk next.";
    library = { enabled: true, ready: true, library: [topic({}), topic({ tagId: "tag_wrap", label: "Wrapping up", definition: wording, revision: 2, starter: { position: "closing" } })] };
    const p = provider();
    p.loadTopicHistory = vi.fn(async () => ({ revisions: [
      { revision: 1, kind: "create", label: "Wrapping up", definition: "An earlier wording.", at: "2026-10-01T10:00:00Z", redacted: false, canRedact: false, byCassini: true },
      { revision: 2, kind: "definition", label: "Wrapping up", definition: wording, at: "2026-12-02T10:00:00Z", redacted: false, canRedact: false, byCassini: true },
    ] }));
    open(p);
    await page.getByRole("tab", { name: "Topics" }).click();
    await expect.element(page.getByText("Built-in", { exact: true })).toBeVisible();
    expect(page.getByText("Built-in", { exact: true }).elements()).toHaveLength(1);
    await page.getByRole("button", { name: "History of Wrapping up" }).click();
    const history = page.getByRole("region", { name: "History of Wrapping up" });
    await expect.element(history.getByText(/Revision 2 · .* · reworded by Cassini/)).toBeVisible();
    await expect.element(history.getByText(/Revision 1 · .* · added by Cassini/)).toBeVisible();
    await page.getByRole("button", { name: "Edit Wrapping up" }).click();
    await expect.element(page.getByText(/Built-in topic\. Cassini looks for typical English phrases near the end of the meeting/)).toBeVisible();
    expect(page.getByText(STARTER_EDIT_WARNING).query()).toBeNull();
    await page.getByLabelText("What is this topic about?").fill("How we end our calls.");
    await expect.element(page.getByText(STARTER_EDIT_WARNING)).toBeVisible();
    await page.getByLabelText("What is this topic about?").fill(wording);
    await vi.waitFor(() => expect(page.getByText(STARTER_EDIT_WARNING).query()).toBeNull());
  });

  it("says what each badge means to keyboard and touch users too", async () => {
    library = { enabled: true, ready: true, library: [topic({ preparing: true, broad: true, starter: { position: "anywhere" } })] };
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    for (const [badge, says] of [["Preparing", "Cassini has not read this definition yet"], ["Very common", "The definition may be too general"], ["Built-in", "Built-in topic. Cassini looks for typical English phrases"]]) {
      const button = page.getByRole("button", { name: badge, exact: true });
      await button.click();
      await expect.element(button).toHaveAttribute("aria-expanded", "true");
      await expect.element(page.getByRole("note").filter({ hasText: says })).toBeVisible();
    }
    await page.getByRole("button", { name: "Built-in", exact: true }).click();
    expect(page.getByRole("note").query()).toBeNull();
  });

  it("writes a colour only when the person picks one", async () => {
    const p = open();
    p.saveTopic.mockImplementation(async (save: TopicSave) => {
      saves.push(save);
      return { topic: topic({}), job: save.color ? ({ id: "j", kind: "restyle", tagId: "tag_budget", state: "running", total: 1, done: 0, failed: [], actor: "", startedAtUtc: "" } as TagJob) : null };
    });
    await page.getByRole("tab", { name: "Topics" }).click();
    // Nothing changed: no request, although the topic has no stored colour.
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(page.getByRole("button", { name: "Edit budget" })).toBeVisible();
    expect(saves).toEqual([]);
    // A new definition is sent alone.
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("What is this topic about?").fill("Budgets, spending and forecasts.");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(saves).toEqual([{ tagId: "tag_budget", expectRevision: 1, definition: "Budgets, spending and forecasts." }]));
    await expect.element(page.getByRole("status").filter({ hasText: "Saved." })).toHaveTextContent(/^Saved\.$/);
    // A picked colour is sent, and the notice says what happens to the meetings.
    const other = TAG_COLORS.find((c) => c !== colorFor({ tagId: "tag_budget", color: "" }))!;
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByRole("button", { name: /^Colour: / }).click();
    await page.getByRole("radiogroup", { name: "Topic colour" }).element().querySelector<HTMLElement>(`[data-tag-color="${other}"]`)!.click();
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(saves.at(-1)).toEqual({ tagId: "tag_budget", expectRevision: 1, color: other }));
    await expect.element(page.getByRole("status").filter({ hasText: "Saved." })).toHaveTextContent("Saved. Changing its colour in your meetings…");
  });

  it("shows a topic as it is after its tag was renamed in the Tags tab", async () => {
    const p = open();
    p.updateTag.mockImplementation(async () => {
      library = { enabled: true, ready: true, library: [topic({ label: "finance", revision: 2 })] };
      return { job: null };
    });
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Rename" }).click();
    await page.getByLabelText("Tag name").fill("finance");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(p.updateTag).toHaveBeenCalledWith("tag_budget", { label: "finance" }));
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit finance" }).click();
    await page.getByLabelText("What is this topic about?").fill("Budgets, spending and forecasts.");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(saves).toEqual([{ tagId: "tag_budget", expectRevision: 2, definition: "Budgets, spending and forecasts." }]));
  });

  it("keeps what was typed after a revision conflict and saves it on the current revision", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("What is this topic about?").fill("Budgets, spending and forecasts.");
    // Someone else renamed and reworded it meanwhile.
    library = { enabled: true, ready: true, library: [topic({ label: "finance", definition: "Money.", revision: 2 })] };
    saveError = new AnnotationError(409, "revision-conflict");
    const loads = p.loadTopicLibrary.mock.calls.length;
    await page.getByRole("button", { name: "Save", exact: true }).click();
    const refusal = page.getByRole("alert");
    await expect.element(refusal).toHaveTextContent("What you typed is kept");
    await expect.element(refusal).toHaveTextContent("Current definition: Money.");
    expect(refusal.element().textContent).not.toContain("Close it");
    expect(p.loadTopicLibrary.mock.calls.length).toBeGreaterThan(loads);
    // The typed definition stays; the name nobody typed follows the current one.
    await expect.element(page.getByLabelText("What is this topic about?")).toHaveValue("Budgets, spending and forecasts.");
    await expect.element(page.getByLabelText("Topic name")).toHaveValue("finance");
    saveError = null;
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(saves.at(-1)).toEqual({ tagId: "tag_budget", expectRevision: 2, definition: "Budgets, spending and forecasts." }));
  });

  it("keeps the revision it started from when the library reloads for another reason", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("What is this topic about?").fill("My own wording.");
    // Someone else reworded it; restoring another topic reloads the library.
    library = { ...library, library: [topic({ definition: "Their wording.", revision: 2 }), topic({ tagId: "tag_old", label: "travel", definition: "Trips and travel.", status: "retired" })] };
    const loads = p.loadTopicLibrary.mock.calls.length;
    await page.getByText("Retired (1)").click();
    await page.getByRole("button", { name: "Restore travel" }).click();
    await vi.waitFor(() => expect(p.loadTopicLibrary.mock.calls.length).toBeGreaterThan(loads));
    await expect.element(page.getByLabelText("What is this topic about?")).toHaveValue("My own wording.");
    // The save still expects revision 1, so the server can say it changed.
    saveError = new AnnotationError(409, "revision-conflict");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await vi.waitFor(() => expect(saves.at(-1)).toEqual({ tagId: "tag_budget", expectRevision: 1, definition: "My own wording." }));
    await expect.element(page.getByRole("alert")).toHaveTextContent("Current definition: Their wording.");
  });

  it("brings the history up to date after a revision conflict on Use this version", async () => {
    library = { enabled: true, ready: true, library: [topic({ revision: 2 })] };
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    library = { enabled: true, ready: true, library: [topic({ revision: 3 })] };
    saveError = new AnnotationError(409, "revision-conflict");
    await page.getByRole("button", { name: "Use this version" }).first().click();
    const history = page.getByRole("region", { name: "History of budget" });
    await expect.element(history.getByRole("alert")).toHaveTextContent("The history is up to date now");
    await vi.waitFor(() => expect(p.loadTopicHistory).toHaveBeenCalledTimes(2));
    saveError = null;
    await page.getByRole("button", { name: "Use this version" }).first().click();
    await vi.waitFor(() => expect(saves.at(-1)).toMatchObject({ tagId: "tag_budget", expectRevision: 3 }));
  });

  it("keeps the Topics tab when a reload of the library fails", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "Edit budget" }).click();
    await page.getByLabelText("What is this topic about?").fill("Budgets, spending and forecasts.");
    p.loadTopicLibrary.mockRejectedValue(new Error("down"));
    saveError = new AnnotationError(409, "revision-conflict");
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(page.getByRole("alert")).toHaveTextContent("What you typed is kept");
    await expect.element(page.getByLabelText("What is this topic about?")).toHaveValue("Budgets, spending and forecasts.");
    // The list may be out of date, and says so with a way to read it again.
    const stale = page.getByRole("status").filter({ hasText: "Topics could not be refreshed" });
    await expect.element(stale).toBeVisible();
    p.loadTopicLibrary.mockImplementation(async () => library);
    await stale.getByRole("button", { name: "Try again" }).click();
    await expect.element(stale).not.toBeInTheDocument();
    await expect.element(page.getByLabelText("What is this topic about?")).toHaveValue("Budgets, spending and forecasts.");
  });

  it("retires the topic of a deleted tag when asked", async () => {
    const p = open();
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    await expect.element(page.getByRole("checkbox", { name: /Also retire this topic/ })).toBeChecked();
    await page.getByRole("button", { name: "Delete", exact: true }).click();
    await vi.waitFor(() => expect(p.deleteTag).toHaveBeenCalledWith("tag_budget"));
    expect(saves).toEqual([{ tagId: "tag_budget", expectRevision: 1, status: "retired" }]);
  });

  it("restores an earlier revision from the history", async () => {
    library = { enabled: true, ready: true, library: [topic({ revision: 2 })] };
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "History of budget" }).click();
    await page.getByRole("button", { name: "Use this version" }).click();
    await vi.waitFor(() => expect(saves).toEqual([{ tagId: "tag_budget", expectRevision: 2, label: "budget", definition: "Money words pasted from a meeting." }]));
  });

  it("does not delete a tag whose topic could not be retired", async () => {
    saveError = new AnnotationError(409, "revision-conflict");
    const p = open();
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    await page.getByRole("button", { name: "Delete", exact: true }).click();
    await expect.element(page.getByText("could not be retired, so the tag was not deleted", { exact: false })).toBeVisible();
    expect(p.deleteTag).not.toHaveBeenCalled();
  });

  it("asks again whether to retire the topic at each delete", async () => {
    open();
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    await page.getByRole("checkbox", { name: /Also retire this topic/ }).click();
    await page.getByRole("button", { name: "Cancel" }).click();
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    await expect.element(page.getByRole("checkbox", { name: /Also retire this topic/ })).toBeChecked();
  });

  it("says the topic stays retired when the delete after it is refused", async () => {
    const p = open();
    p.deleteTag.mockRejectedValueOnce(new AnnotationError(409, "busy"));
    await page.getByRole("button", { name: "Actions for budget" }).click();
    await page.getByRole("menuitem", { name: "Delete…" }).click();
    await page.getByRole("button", { name: "Delete", exact: true }).click();
    await expect.element(page.getByText("The tag was not deleted, but “budget” is now retired.", { exact: false })).toBeVisible();
  });

  it("says when the topics could not be loaded, and loads them on Try again", async () => {
    const p = provider();
    p.loadTopicLibrary.mockRejectedValueOnce(new Error("down"));
    open(p);
    await expect.element(page.getByRole("alert")).toHaveTextContent("Topics could not be loaded.");
    expect(page.getByRole("tab", { name: "Topics" }).query()).toBeNull();
    await page.getByRole("button", { name: "Try again" }).click();
    await expect.element(page.getByRole("tab", { name: "Topics" })).toBeVisible();
    expect(page.getByText("Topics could not be loaded.", { exact: false }).query()).toBeNull();
  });

  it("moves between the tabs with the arrow keys, and only the chosen tab is in the Tab order", async () => {
    const p = open();
    Object.assign(p, { loadTopicProposals: vi.fn(async () => ({ enabled: true, proposals: [] })), decideTopicProposal: vi.fn() });
    const tags = page.getByRole("tab", { name: "Tags" });
    await expect.element(tags).toHaveAttribute("tabindex", "0");
    await expect.element(page.getByRole("tab", { name: "Topics", exact: true })).toHaveAttribute("tabindex", "-1");
    await expect.element(page.getByRole("tabpanel", { name: "Tags" })).toBeVisible();
    (tags.element() as HTMLElement).focus();
    await userEvent.keyboard("{ArrowRight}");
    await expect.element(page.getByRole("tab", { name: "Topics", exact: true })).toHaveFocus();
    await expect.element(page.getByRole("tab", { name: "Topics", exact: true })).toHaveAttribute("aria-selected", "true");
    await expect.element(page.getByRole("tabpanel", { name: "Topics" })).toBeVisible();
    await userEvent.keyboard("{End}");
    await expect.element(page.getByRole("tab", { name: "Proposed topics" })).toHaveFocus();
    await userEvent.keyboard("{ArrowRight}");
    await expect.element(page.getByRole("tab", { name: "Tags" })).toHaveFocus();
  });

  it("keeps Tab inside the sheet when the last control is a link or a text box", async () => {
    open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    const definition = page.getByRole("textbox", { name: "What is this topic about?" });
    await expect.element(definition).toBeVisible();
    // The folded Retired list is the last control shown: the Restore buttons
    // inside it are not, so Tab from it goes back to the top of the sheet.
    const sheet = host.querySelector<HTMLElement>('[role="dialog"]')!;
    (page.getByText("Retired (1)").element() as HTMLElement).focus();
    await userEvent.keyboard("{Tab}");
    expect(sheet.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).toBe(sheet.querySelector("[data-close]"));
  });

  it("keeps Tab inside the sheet in a browser without checkVisibility", async () => {
    const checkVisibility = Element.prototype.checkVisibility;
    // @ts-expect-error: a browser that predates it (Safari before 17.4).
    delete Element.prototype.checkVisibility;
    try {
      open();
      await page.getByRole("tab", { name: "Topics" }).click();
      const sheet = host.querySelector<HTMLElement>('[role="dialog"]')!;
      (page.getByText("Retired (1)").element() as HTMLElement).focus();
      await userEvent.keyboard("{Tab}");
      expect(document.activeElement).toBe(sheet.querySelector("[data-close]"));
      await userEvent.keyboard("{Shift>}{Tab}{/Shift}");
      expect(document.activeElement).toBe(page.getByText("Retired (1)").element());
    } finally {
      Element.prototype.checkVisibility = checkVisibility;
    }
  });

  it("warns when a typed name is an existing tag's", async () => {
    const p = open();
    await page.getByRole("tab", { name: "Topics" }).click();
    await page.getByRole("button", { name: "New topic" }).click();
    await page.getByLabelText("Topic name").fill("Hiring");
    await expect.element(page.getByText("only on meetings from “Leadership 1:1”", { exact: false })).toBeVisible();
    expect(p.loadTopicTagRooms).toHaveBeenCalledWith("tag_hiring");
  });
});
