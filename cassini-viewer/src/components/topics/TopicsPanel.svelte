<script lang="ts">
  // The Topics tab of Manage tags (docs/topic-suggestions.md): the topics
  // people described, with what they cover among the meetings the caller can
  // read, and their edit history.
  import { createEventDispatcher } from "svelte";

  import { AnnotationError, type VocabularyTag } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { LL } from "../../i18n";
  import { dateFormat } from "../../i18n/format";
  import { colorFor } from "../../viewer/tagPalette";
  import { starterNote, topicRefusal, usageLine, type Topic, type TopicLibrary, type TopicRevision, type TopicSave, type TopicTagRooms } from "../../viewer/topics";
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
  $: t = $LL.viewer.topics.panel;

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
  function explanation(topic: Topic, shown: string): string {
    if (shown === `${topic.tagId} built-in`) return starterNote(topic);
    if (shown === `${topic.tagId} preparing`) return t.preparing_note();
    if (shown === `${topic.tagId} broad`) return t.broad_note();
    if (shown === `${topic.tagId} too-long`) return $LL.viewer.topics.shared.too_long_note();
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
      notice = t.retired_while_editing({ label: now.label });
    }
  }

  async function save(change: TopicSave) {
    if (!editing || !provider.saveTopic) return;
    busy = true;
    editing = { ...editing, error: null };
    try {
      const result = await provider.saveTopic(change);
      // A job rewrites the caller's meetings that carry the tag: say with what.
      // A rename or new look saved in the library whose rewrite of the
      // caller's recordings did not start leaves them showing the old one.
      notice = result.filesUnchanged ? t.saved_files_unchanged()
        : !result.job ? t.saved() : change.label !== undefined ? t.saved_renaming() : t.saved_recolouring();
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
      notice = status === "retired" ? t.retired_done({ label: topic.label }) : t.restored_done({ label: topic.label });
      dispatch("changed");
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      notice = refusal?.code === "label-taken" ? t.label_taken({ label: topic.label })
        : refusal?.code === "revision-conflict" ? t.changed_meanwhile({ label: topic.label })
        : topicRefusal(refusal, topic.label, $LL.viewer.topics.shared.did_not_work());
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
      if (history?.topic.tagId === topic.tagId) history = { ...history, error: t.history_failed(), loaded: true };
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
      if (history?.topic.tagId === topic.tagId) history = { ...history, error: t.earlier_failed(), loadingEarlier: false };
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
      if (history) history = { ...history, error: topicRefusal(refusal, "", t.redact_failed()), removing: undefined };
    } finally {
      busy = false;
    }
  }

  async function restoreRevision(topic: Topic, revision: TopicRevision) {
    if (!provider.saveTopic || busy) return;
    busy = true;
    try {
      const result = await provider.saveTopic({ tagId: topic.tagId, expectRevision: topic.revision, label: revision.label, definition: revision.definition });
      notice = (result.filesUnchanged ? t.back_to_revision_files_unchanged : t.back_to_revision)({ label: topic.label, revision: revision.revision });
      history = null;
      dispatch("changed");
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      const code = refusal?.code ?? "";
      if (history) {
        history = { ...history, error: code === "revision-conflict" ? t.history_conflict()
          : code === "label-taken" || code === "label-exists" ? t.version_name_taken({ name: revision.label ?? "" })
          : topicRefusal(refusal, revision.label ?? topic.label, t.version_failed()) };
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
    <p class="text-xs text-base-content/70">{$LL.viewer.topics.shared.preview_note()}</p>
  </div>
  <p class="text-xs text-base-content/70">
    {t.intro()}
  </p>
  {#if library.ready === false}
    <p class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="status">{t.paused()}</p>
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
    <button type="button" class="btn btn-sm justify-self-start" on:click={() => (editing = { topic: null, fromTag: null, rooms: null, error: null })}>{t.new_topic()}</button>
  {/if}
  {#if active.length === 0 && !editing}
    <p class="py-4 text-sm text-base-content/60">{t.empty()}</p>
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
            {#if topic.starter}<button type="button" class="badge badge-ghost badge-sm cursor-pointer" aria-expanded={explained === `${topic.tagId} built-in`} on:click={() => explain(topic, "built-in")}>{t.built_in()}</button>{/if}
            {#if topic.preparing && !topic.definitionTooLong}<button type="button" class="badge badge-ghost badge-sm cursor-pointer" aria-expanded={explained === `${topic.tagId} preparing`} on:click={() => explain(topic, "preparing")}>{t.preparing()}</button>{/if}
            {#if topic.definitionTooLong}<button type="button" class="badge badge-error badge-soft badge-sm cursor-pointer text-base-content" aria-expanded={explained === `${topic.tagId} too-long`} on:click={() => explain(topic, "too-long")}>{t.too_long()}</button>{/if}
            {#if topic.broad}<button type="button" class="badge badge-warning badge-soft badge-sm cursor-pointer text-base-content" aria-expanded={explained === `${topic.tagId} broad`} on:click={() => explain(topic, "broad")}>{t.broad()}</button>{/if}
            <!-- One group: on a narrow panel the three buttons move to the next line together. -->
            <span class="ml-auto flex gap-2">
              <button type="button" class="btn btn-ghost btn-xs" aria-label={t.edit_label({ label: topic.label })} on:click={() => (editing = { topic, fromTag: null, rooms: null, error: null })}>{$LL.common.action.edit()}</button>
              <button type="button" class="btn btn-ghost btn-xs" aria-label={t.history_label({ label: topic.label })} aria-expanded={history?.topic.tagId === topic.tagId} on:click={() => openHistory(topic)}>{t.history()}</button>
              <button type="button" class="btn btn-ghost btn-xs" aria-label={t.retire_label({ label: topic.label })} disabled={busy} on:click={() => setStatus(topic, "retired")}>{t.retire()}</button>
            </span>
          </div>
          {#if explanation(topic, explained)}<p class="text-xs text-base-content/70" role="note">{explanation(topic, explained)}</p>{/if}
          <p class="line-clamp-3 text-[13px] text-base-content/80">{topic.definition}</p>
        {/if}
        {#if history?.topic.tagId === topic.tagId}
          {@const shown = history}
          <div class="rounded-box border border-base-300 p-2 text-xs" role="region" aria-label={t.history_label({ label: topic.label })}>
            {#if shown.error}<p class="text-error" role="alert">{shown.error}</p>{/if}
            {#if !shown.loaded}<p class="text-base-content/60" role="status">{t.loading_history()}</p>{/if}
            <ol class="grid gap-1.5">
              {#each [...shown.revisions].reverse() as revision (revision.revision)}
                <li class="grid gap-0.5">
                  <span class="text-base-content/60">{(revision.byCassini ? (revision.kind === "create" ? t.revision_added : t.revision_reworded) : t.revision)({ revision: revision.revision, when: when(revision.at) })}</span>
                  {#if revision.redacted}
                    <span class="italic text-base-content/60">{t.removed()}</span>
                  {:else}
                    <span><strong>{revision.label}</strong>: {revision.definition}</span>
                    <span class="flex gap-2">
                      {#if revision.revision !== topic.revision}
                        <button type="button" class="link" on:click={() => restoreRevision(topic, revision)}>{t.use_version()}</button>
                      {/if}
                      {#if revision.canRedact && shown.removing !== revision.revision}
                        <button type="button" class="link text-error" on:click={() => history && (history = { ...history, removing: revision.revision })}>{t.remove_from_history()}</button>
                      {/if}
                    </span>
                    {#if shown.removing === revision.revision}
                      <span class="flex flex-wrap items-center gap-2" role="group" aria-label={t.remove_label({ revision: revision.revision })}>
                        <span>{t.remove_question()}</span>
                        <button type="button" class="btn btn-error btn-xs" disabled={busy} on:click={() => redact(revision)}>{$LL.common.action.remove()}</button>
                        <button type="button" class="btn btn-ghost btn-xs" on:click={() => history && (history = { ...history, removing: undefined })}>{t.keep()}</button>
                      </span>
                    {/if}
                  {/if}
                </li>
              {/each}
            </ol>
            {#if shown.earlier}
              <button type="button" class="link mt-1.5" disabled={shown.loadingEarlier} on:click={() => loadEarlier(topic)}>{t.show_earlier()}</button>
            {/if}
          </div>
        {/if}
      </li>
    {/each}
  </ul>
  {#if retired.length}
    <details class="text-sm">
      <summary class="cursor-pointer text-xs text-base-content/70">{t.retired({ count: retired.length })}</summary>
      <ul class="mt-1 grid gap-1">
        {#each retired as topic (topic.tagId)}
          <li class="flex items-center gap-2 px-1 py-1">
            <TagChip label={topic.label} color={colorFor({ tagId: topic.tagId, color: topic.color ?? "" })} icon={topic.icon ?? ""} />
            <span class="flex-1 truncate text-xs text-base-content/60">{topic.definition}</span>
            <button type="button" class="btn btn-ghost btn-xs" aria-label={t.restore_label({ label: topic.label })} disabled={busy} on:click={() => setStatus(topic, "active")}>{t.restore()}</button>
          </li>
        {/each}
      </ul>
    </details>
  {/if}
</div>
