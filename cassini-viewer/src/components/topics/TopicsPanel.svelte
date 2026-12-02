<script lang="ts">
  // The Topics tab of Manage tags (docs/topic-suggestions.md): the topics
  // people described, with what they cover among the meetings the caller can
  // read, and their edit history.
  import { createEventDispatcher } from "svelte";

  import { AnnotationError, type VocabularyTag } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { dateFormat } from "../../i18n/format";
  import { colorFor } from "../../viewer/tagPalette";
  import { starterNote, TOO_LONG_NOTE, TOPICS_PREVIEW_NOTE, topicRefusal, usageLine, type Topic, type TopicLibrary, type TopicRevision, type TopicSave, type TopicTagRooms } from "../../viewer/topics";
  import TagChip from "../tags/TagChip.svelte";
  import PreviewBadge from "../ui/PreviewBadge.svelte";
  import TopicEditor from "./TopicEditor.svelte";

  type TopicProvider = Pick<DataProvider, "previewTopicMatches" | "saveTopic" | "loadTopicHistory" | "redactTopicRevision" | "loadTopicTagRooms">;

  export let library: TopicLibrary;
  export let provider: TopicProvider;
  // A tag the Tags tab asked to describe.
  export let describe: VocabularyTag | null = null;
  // The caller's tags, so a typed name that is a tag's gets the warning.
  export let tags: readonly VocabularyTag[] = [];

  const dispatch = createEventDispatcher<{ changed: void; describeDone: void }>();

  type Editing = { topic: Topic | null; fromTag: VocabularyTag | null; rooms: TopicTagRooms | null; error: { code: string; status?: number; tagId?: string } | null };
  let editing: Editing | null = null;
  let busy = false;
  // loaded: the revisions have arrived; removing: the revision asked to be
  // removed from the history, until the person confirms it.
  // earlier: older revisions are on the server, read from that revision down.
  let history: { topic: Topic; revisions: TopicRevision[]; error: string; loaded?: boolean; removing?: number; earlier?: number; loadingEarlier?: boolean } | null = null;
  let notice = "";
  // The badge whose meaning is shown under its row: "<tagId> <badge>".
  let explained = "";
  const explain = (topic: Topic, badge: string) => (explained = explained === `${topic.tagId} ${badge}` ? "" : `${topic.tagId} ${badge}`);
  const BROAD_NOTE = "Very common: suggested or confirmed on most of the meetings you can read. The definition may be too general.";
  // A rename or new look saved in the library whose rewrite of the caller's
  // recordings did not start: they still show the old one.
  const FILES_UNCHANGED_AFTER = "Your meetings still show the old name or colour: updating them did not start. Change the tag again in the Tags tab to update them.";
  const FILES_UNCHANGED = `Saved. ${FILES_UNCHANGED_AFTER}`;
  const PREPARING_NOTE ="Preparing: Cassini has not read this definition yet. The topic is suggested once it has.";
  function explanation(topic: Topic, shown: string): string {
    if (shown === `${topic.tagId} built-in`) return starterNote(topic);
    if (shown === `${topic.tagId} preparing`) return PREPARING_NOTE;
    if (shown === `${topic.tagId} broad`) return BROAD_NOTE;
    if (shown === `${topic.tagId} too-long`) return TOO_LONG_NOTE;
    return "";
  }

  $: topics = library.library ?? [];
  $: active = topics.filter((t) => t.status === "active");
  $: retired = topics.filter((t) => t.status === "retired");
  $: if (describe) void startDescribe(describe);

  async function startDescribe(tag: VocabularyTag) {
    describe = null;
    dispatch("describeDone");
    editing = { topic: null, fromTag: tag, rooms: null, error: null };
    try {
      const rooms = await provider.loadTopicTagRooms?.(tag.tagId);
      if (editing?.fromTag?.tagId === tag.tagId && rooms) editing = { ...editing, rooms };
    } catch {
      // No room list: the generic notice still shows.
    }
  }

  // A save refused because the topic changed meanwhile asks for the library
  // again. When it arrives, the editor moves onto the current revision and
  // keeps what was typed.
  $: if (editing?.topic && editing.error?.code === "revision-conflict") rebase(library, editing.topic);

  function rebase(current: TopicLibrary, stale: Topic) {
    const now = (current.library ?? []).find((t) => t.tagId === stale.tagId);
    if (!editing || !now || now.revision === stale.revision) return;
    if (now.status === "active") {
      editing = { ...editing, topic: now };
    } else {
      editing = null;
      notice = `“${now.label}” was retired while you were editing it. Restore it under Retired to edit it.`;
    }
  }

  async function save(change: TopicSave) {
    if (!editing || !provider.saveTopic) return;
    busy = true;
    editing = { ...editing, error: null };
    try {
      const result = await provider.saveTopic(change);
      // A job rewrites the caller's meetings that carry the tag: say with what.
      notice = result.filesUnchanged ? FILES_UNCHANGED
        : !result.job ? "Saved." : change.label !== undefined ? "Saved. Renaming it in your meetings…" : "Saved. Changing its colour in your meetings…";
      editing = null;
      dispatch("changed");
    } catch (e) {
      const err = e instanceof AnnotationError ? e : null;
      if (editing) editing = { ...editing, error: { code: err?.code ?? "", status: err?.status, tagId: err?.tagId } };
      if (err?.code === "revision-conflict") dispatch("changed");
    } finally {
      busy = false;
    }
  }

  async function setStatus(topic: Topic, status: "active" | "retired") {
    if (!provider.saveTopic || busy) return;
    busy = true;
    notice = "";
    try {
      await provider.saveTopic({ tagId: topic.tagId, expectRevision: topic.revision, status });
      notice = status === "retired" ? `“${topic.label}” is retired: no new suggestions. Its tags stay on meetings.` : `“${topic.label}” is restored.`;
      dispatch("changed");
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      notice = refusal?.code === "label-taken" ? `Another topic is already called “${topic.label}”. Rename or retire that one first.`
        : refusal?.code === "revision-conflict" ? `“${topic.label}” was changed meanwhile. The list is up to date now: try again.`
        : topicRefusal(refusal, topic.label, "That did not work. Try again.");
      // The list is no longer what the server has.
      if (refusal?.code === "revision-conflict" || refusal?.status === 404) dispatch("changed");
    } finally {
      busy = false;
    }
  }

  async function restoreByID(tagId: string) {
    const topic = topics.find((t) => t.tagId === tagId);
    editing = null;
    if (topic) await setStatus(topic, "active");
  }

  async function openHistory(topic: Topic) {
    if (history?.topic.tagId === topic.tagId) {
      history = null;
      return;
    }
    history = { topic, revisions: [], error: "" };
    await loadHistory(topic);
  }

  // One page of a topic's history. A server with suggestions switched off
  // answers without revisions.
  async function historyPage(topic: Topic, before?: number): Promise<{ revisions: TopicRevision[]; earlier?: number }> {
    const page = await provider.loadTopicHistory?.(topic.tagId, before);
    return { revisions: page?.revisions ?? [], earlier: page?.earlier };
  }

  // The newest page, then the pages below it down to revision downTo, so a
  // reload keeps the earlier revisions the person already opened.
  async function loadHistory(topic: Topic, downTo?: number) {
    try {
      let page = await historyPage(topic);
      const revisions = [...page.revisions];
      while (downTo !== undefined && page.earlier && page.earlier > downTo) {
        const before = page.earlier;
        page = await historyPage(topic, before);
        if (!page.revisions.length) break;
        revisions.unshift(...page.revisions.filter((r) => r.revision < before));
      }
      if (history?.topic.tagId === topic.tagId) history = { ...history, revisions, earlier: page.earlier, loaded: true };
    } catch {
      if (history?.topic.tagId === topic.tagId) history = { ...history, error: "The history could not be loaded.", loaded: true };
    }
  }

  // The page of revisions before the oldest one shown.
  async function loadEarlier(topic: Topic) {
    const before = history?.earlier;
    if (!before || !history || history.loadingEarlier) return;
    history = { ...history, loadingEarlier: true, error: "" };
    try {
      const page = await historyPage(topic, before);
      if (history?.topic.tagId !== topic.tagId || history.earlier !== before) return;
      const known = new Set(history.revisions.map((r) => r.revision));
      history = { ...history, revisions: [...page.revisions.filter((r) => !known.has(r.revision)), ...history.revisions], earlier: page.earlier, loadingEarlier: false };
    } catch {
      if (history?.topic.tagId === topic.tagId) history = { ...history, error: "The earlier revisions could not be loaded.", loadingEarlier: false };
    }
  }

  // A redaction also clears copies of the removed words in other revisions,
  // so every revision shown is read again, down to the oldest one shown.
  async function redact(revision: TopicRevision) {
    if (!history || !provider.redactTopicRevision || busy) return;
    const topic = history.topic;
    const oldest = Math.min(...history.revisions.map((r) => r.revision));
    busy = true;
    try {
      await provider.redactTopicRevision(topic.tagId, revision.revision);
      if (history?.topic.tagId === topic.tagId) history = { ...history, removing: undefined, error: "" };
      await loadHistory(topic, oldest);
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      if (history) history = { ...history, error: topicRefusal(refusal, "", "That revision could not be removed. Try again."), removing: undefined };
    } finally {
      busy = false;
    }
  }

  async function restoreRevision(topic: Topic, revision: TopicRevision) {
    if (!provider.saveTopic || busy) return;
    busy = true;
    try {
      const result = await provider.saveTopic({ tagId: topic.tagId, expectRevision: topic.revision, label: revision.label, definition: revision.definition });
      notice = `“${topic.label}” is back to revision ${revision.revision}.${result.filesUnchanged ? ` ${FILES_UNCHANGED_AFTER}` : ""}`;
      history = null;
      dispatch("changed");
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      const code = refusal?.code ?? "";
      if (history) {
        history = { ...history, error: code === "revision-conflict" ? "Someone changed this topic meanwhile. The history is up to date now: choose the version again."
          : code === "label-taken" || code === "label-exists" ? `The name “${revision.label ?? ""}” now belongs to another tag or topic. Edit this topic instead of using that version.`
          : topicRefusal(refusal, revision.label ?? topic.label, "That version could not be restored. Try again.") };
      }
      if (code === "revision-conflict") {
        dispatch("changed");
        await loadHistory(topic);
      }
    } finally {
      busy = false;
    }
  }

  // In the reader's locale, as every date in the app (i18n/format.ts).
  const when = (iso: string) => dateFormat({ dateStyle: "medium", timeStyle: "short" }).format(new Date(iso));
</script>

<div class="grid gap-2 px-2.5 py-2">
  <div class="flex items-start gap-2">
    <PreviewBadge />
    <p class="text-xs text-base-content/70">{TOPICS_PREVIEW_NOTE}</p>
  </div>
  <p class="text-xs text-base-content/70">
    Cassini suggests these topics for meetings by comparing transcripts with each definition. Someone confirms every suggestion before it becomes a tag.
  </p>
  {#if library.ready === false}
    <p class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="status">Suggestions are paused on this server; definitions are kept.</p>
  {/if}
  <!-- Stays in view while the list scrolls: the row it is about may be far down, or gone. -->
  {#if notice}<p class="sticky top-0 z-10 bg-base-100 py-1 text-xs" role="status">{notice}</p>{/if}
  {#if editing && !editing.topic}
    <div class="rounded-box border border-base-300 bg-base-200 p-3">
      <TopicEditor {provider} fromTag={editing.fromTag} rooms={editing.rooms} error={editing.error} {busy} {tags}
        loadRooms={provider.loadTopicTagRooms ? (id) => provider.loadTopicTagRooms?.(id) ?? Promise.resolve(null) : null}
        on:save={(e) => save(e.detail)} on:cancel={() => (editing = null)} on:restore={(e) => restoreByID(e.detail)} />
    </div>
  {:else}
    <button type="button" class="btn btn-sm justify-self-start" on:click={() => (editing = { topic: null, fromTag: null, rooms: null, error: null })}>New topic</button>
  {/if}
  {#if active.length === 0 && !editing}
    <p class="py-4 text-sm text-base-content/60">No topics yet. Describe one, or describe an existing tag from the Tags tab.</p>
  {/if}
  <ul class="grid gap-1">
    {#each active as topic (topic.tagId)}
      <li class="topic-row grid gap-1 rounded-box px-1 py-2" data-tag-color={colorFor({ tagId: topic.tagId, color: topic.color ?? "" })}>
        {#if editing?.topic?.tagId === topic.tagId}
          <TopicEditor {provider} {topic} error={editing.error} {busy} on:save={(e) => save(e.detail)} on:cancel={() => (editing = null)} />
        {:else}
          <div class="flex flex-wrap items-center gap-2">
            <TagChip label={topic.label} color={colorFor({ tagId: topic.tagId, color: topic.color ?? "" })} icon={topic.icon ?? ""} />
            <span class="text-xs tabular-nums text-base-content/65">{usageLine(topic)}</span>
            <!-- Each badge is a button that shows what it means under the row,
                 for keyboard and touch as well as the mouse. A definition too
                 long for the model is sent as preparing too: it shows as too long. -->
            {#if topic.starter}<button type="button" class="badge badge-ghost badge-sm cursor-pointer" aria-expanded={explained === `${topic.tagId} built-in`} on:click={() => explain(topic, "built-in")}>Built-in</button>{/if}
            {#if topic.preparing && !topic.definitionTooLong}<button type="button" class="badge badge-ghost badge-sm cursor-pointer" aria-expanded={explained === `${topic.tagId} preparing`} on:click={() => explain(topic, "preparing")}>Preparing</button>{/if}
            {#if topic.definitionTooLong}<button type="button" class="badge badge-error badge-soft badge-sm cursor-pointer text-base-content" aria-expanded={explained === `${topic.tagId} too-long`} on:click={() => explain(topic, "too-long")}>Too long</button>{/if}
            {#if topic.broad}<button type="button" class="badge badge-warning badge-soft badge-sm cursor-pointer text-base-content" aria-expanded={explained === `${topic.tagId} broad`} on:click={() => explain(topic, "broad")}>Very common</button>{/if}
            <!-- One group: on a narrow panel the three buttons move to the next line together. -->
            <span class="ml-auto flex gap-2">
              <button type="button" class="btn btn-ghost btn-xs" aria-label={`Edit ${topic.label}`} on:click={() => (editing = { topic, fromTag: null, rooms: null, error: null })}>Edit</button>
              <button type="button" class="btn btn-ghost btn-xs" aria-label={`History of ${topic.label}`} aria-expanded={history?.topic.tagId === topic.tagId} on:click={() => openHistory(topic)}>History</button>
              <button type="button" class="btn btn-ghost btn-xs" aria-label={`Retire ${topic.label}`} disabled={busy} on:click={() => setStatus(topic, "retired")}>Retire</button>
            </span>
          </div>
          {#if explanation(topic, explained)}<p class="text-xs text-base-content/70" role="note">{explanation(topic, explained)}</p>{/if}
          <p class="line-clamp-3 text-[13px] text-base-content/80">{topic.definition}</p>
        {/if}
        {#if history?.topic.tagId === topic.tagId}
          {@const shown = history}
          <div class="rounded-box border border-base-300 p-2 text-xs" role="region" aria-label={`History of ${topic.label}`}>
            {#if shown.error}<p class="text-error" role="alert">{shown.error}</p>{/if}
            {#if !shown.loaded}<p class="text-base-content/60" role="status">Loading the history…</p>{/if}
            <ol class="grid gap-1.5">
              {#each [...shown.revisions].reverse() as revision (revision.revision)}
                <li class="grid gap-0.5">
                  <span class="text-base-content/60">Revision {revision.revision} · {when(revision.at)}{revision.byCassini ? (revision.kind === "create" ? " · added by Cassini" : " · reworded by Cassini") : ""}</span>
                  {#if revision.redacted}
                    <span class="italic text-base-content/60">Removed from the history.</span>
                  {:else}
                    <span><strong>{revision.label}</strong>: {revision.definition}</span>
                    <span class="flex gap-2">
                      {#if revision.revision !== topic.revision}
                        <button type="button" class="link" on:click={() => restoreRevision(topic, revision)}>Use this version</button>
                      {/if}
                      {#if revision.canRedact && shown.removing !== revision.revision}
                        <button type="button" class="link text-error" on:click={() => history && (history = { ...history, removing: revision.revision })}>Remove from history</button>
                      {/if}
                    </span>
                    {#if shown.removing === revision.revision}
                      <span class="flex flex-wrap items-center gap-2" role="group" aria-label={`Remove revision ${revision.revision}`}>
                        <span>Remove this wording from the history for good? It cannot be brought back.</span>
                        <button type="button" class="btn btn-error btn-xs" disabled={busy} on:click={() => redact(revision)}>Remove</button>
                        <button type="button" class="btn btn-ghost btn-xs" on:click={() => history && (history = { ...history, removing: undefined })}>Keep it</button>
                      </span>
                    {/if}
                  {/if}
                </li>
              {/each}
            </ol>
            {#if shown.earlier}
              <button type="button" class="link mt-1.5" disabled={shown.loadingEarlier} on:click={() => loadEarlier(topic)}>Show earlier revisions</button>
            {/if}
          </div>
        {/if}
      </li>
    {/each}
  </ul>
  {#if retired.length}
    <details class="text-sm">
      <summary class="cursor-pointer text-xs text-base-content/70">Retired ({retired.length})</summary>
      <ul class="mt-1 grid gap-1">
        {#each retired as topic (topic.tagId)}
          <li class="flex items-center gap-2 px-1 py-1">
            <TagChip label={topic.label} color={colorFor({ tagId: topic.tagId, color: topic.color ?? "" })} icon={topic.icon ?? ""} />
            <span class="flex-1 truncate text-xs text-base-content/60">{topic.definition}</span>
            <button type="button" class="btn btn-ghost btn-xs" aria-label={`Restore ${topic.label}`} disabled={busy} on:click={() => setStatus(topic, "active")}>Restore</button>
          </li>
        {/each}
      </ul>
    </details>
  {/if}
</div>
