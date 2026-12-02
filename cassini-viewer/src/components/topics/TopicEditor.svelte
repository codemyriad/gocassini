<script lang="ts">
  // Describing a topic (docs/topic-suggestions.md): its name, the definition
  // Cassini compares transcripts with, and its colour. Creating one from an
  // existing tag keeps that tag's id, so its marks count as the topic's.
  import { createEventDispatcher, onMount } from "svelte";

  import { LL } from "../../i18n";
  import { colorFor, styleName, type TagColorId } from "../../viewer/tagPalette";
  import { definitionRoom, roomWarning, starterNote, topicRefusal, type Topic, type TopicSave, type TopicTagRooms } from "../../viewer/topics";
  import type { DataProvider } from "../../viewer/dataProvider";
  import TopicMatchExamples from "./TopicMatchExamples.svelte";
  import ColorSwatchPicker from "../tags/ColorSwatchPicker.svelte";

  // The topic being edited, or null for a new one.
  export let provider: Pick<DataProvider, "previewTopicMatches"> = {};
  export let topic: Topic | null = null;
  // Describing an existing tag: its id and label.
  export let fromTag: { tagId: string; label: string; color?: TagColorId | "" } | null = null;
  // Where the tag's visible meetings come from, for the warning.
  export let rooms: TopicTagRooms | null = null;
  // The last refusal: the server's status and code, and the tag it named.
  export let error: { code: string; status?: number; tagId?: string } | null = null;
  export let busy = false;
  // The caller's tags, to tell when a typed name is an existing tag's, and how
  // to ask where that tag's meetings come from.
  export let tags: readonly { tagId: string; label: string }[] = [];
  export let loadRooms: ((tagId: string) => Promise<TopicTagRooms | null>) | null = null;

  $: t = $LL.viewer.topics.editor;
  $: shared = $LL.viewer.topics.shared;
  $: starters = [
    { label: t.example_pricing_label(), definition: t.example_pricing_definition() },
    { label: t.example_naming_label(), definition: t.example_naming_definition() },
  ];

  const dispatch = createEventDispatcher<{ save: TopicSave; cancel: void; restore: string }>();
  let label = topic?.label ?? fromTag?.label ?? "";
  let definition = topic?.definition ?? "";
  // The colour the tag is shown in: its stored one or, without one (a starter,
  // a tag made by an agent), the one its id gives it.
  let color: TagColorId = topic?.color || fromTag?.color || colorFor({ tagId: topic?.tagId ?? fromTag?.tagId ?? label, color: "" });
  // Set once the person chooses a colour: only then does an edit write one.
  let picked = false;
  let choosing = false;
  // The revision the fields started from, and the one a save expects. Only a
  // save refused for a revision conflict moves it onto the topic as it is now:
  // a field the person did not touch follows the current revision, what they
  // typed stays, and the refusal shows the current name and definition. A
  // newer topic arriving for any other reason leaves it, so the server still
  // refuses a save that would overwrite someone else's change unseen.
  let base = topic;
  $: if (topic && base && topic.revision !== base.revision && error?.code === "revision-conflict") rebase(topic, base);
  function rebase(now: Topic, was: Topic) {
    if (label.trim() === was.label) label = now.label;
    if (definition.trim() === was.definition) definition = now.definition;
    if (!picked) color = now.color || colorFor({ tagId: now.tagId, color: "" });
    base = now;
  }
  let swatch: HTMLButtonElement;
  let input: HTMLInputElement;
  let textarea: HTMLTextAreaElement;
  // Ids that tie the fields to their hint, counter and error; several editors
  // can be open at once.
  const uid = `topic-editor-${Math.random().toString(36).slice(2, 10)}`;

  // Describing a tag keeps its name, so the definition is the first field.
  onMount(() => (fromTag && !topic ? textarea : input)?.focus());

  $: room = definitionRoom(definition);
  $: valid = label.trim() !== "" && definition.trim() !== "" && room.left >= 0;
  // A new topic whose name is an existing tag's adopts that tag.
  $: matched = !topic && !fromTag ? tags.find((t) => t.label.trim().toLowerCase() === label.trim().toLowerCase()) ?? null : null;
  let matchedRooms: TopicTagRooms | null = null;
  let roomsFor = "";
  $: if (matched && matched.tagId !== roomsFor) void fetchRooms(matched.tagId);
  async function fetchRooms(tagId: string) {
    roomsFor = tagId;
    matchedRooms = null;
    try {
      const found = (await loadRooms?.(tagId)) ?? null;
      if (roomsFor === tagId) matchedRooms = found;
    } catch {
      // The general warning stays.
    }
  }
  $: adopting = !!fromTag || !!matched;
  // A built-in topic keeps its phrase rules only on Cassini's own wording.
  $: builtIn = starterNote(base);
  $: leavingBuiltIn = !!builtIn && definition.trim() !== base?.definition;
  $: warning = roomWarning(fromTag ? rooms : matchedRooms, !!fromTag, adopting);
  // A refusal about the name is tied to the name field.
  $: nameRefused = !!error && ["label-taken", "label-exists", "topic-retired"].includes(error.code);
  // The worker found the saved definition too long for the model; a changed
  // one is not known to be, until it is saved and read again.
  $: tooLong = !!base?.definitionTooLong && definition.trim() === base.definition;
  // The counter is read out only near the limit, not at every keystroke.
  $: nearLimit = room.left < 100;

  function save(separate = false) {
    if (!valid || busy) return;
    if (base) {
      const update: TopicSave = { tagId: base.tagId, expectRevision: base.revision };
      if (label.trim() !== base.label) update.label = label.trim();
      if (definition.trim() !== base.definition) update.definition = definition.trim();
      if (picked && color !== base.color) update.color = color;
      if (Object.keys(update).length === 2) return dispatch("cancel");
      dispatch("save", update);
    } else {
      dispatch("save", { label: label.trim(), definition: definition.trim(), color, fromTagId: fromTag?.tagId, separate: separate || undefined });
    }
  }

  const message = (e: NonNullable<typeof error>): string =>
    e.code === "revision-conflict"
      ? shared.edit_conflict()
      : topicRefusal(e, label.trim(), t.save_failed());
</script>

<form class="grid gap-2" aria-label={topic ? t.edit_label({ label: topic.label }) : t.new_label()} on:submit|preventDefault={() => save()}>
  {#if !topic && !fromTag && !label && !definition}
    <fieldset class="flex flex-wrap gap-1">
      <legend class="mb-1 text-xs">{t.start_example()}</legend>
      {#each starters as starter}
        <button type="button" class="btn btn-xs" on:click={() => {
          label = starter.label;
          definition = starter.definition;
          input.focus();
        }}>{starter.label}</button>
      {/each}
    </fieldset>
  {/if}
  <label for={`${uid}-name`} class="text-xs font-medium text-base-content/80">{t.name()}</label>
  <div class="flex items-center gap-1.5" data-tag-color={color}>
    <input bind:this={input} bind:value={label} id={`${uid}-name`} type="text" maxlength="64" autocomplete="off"
      aria-invalid={nameRefused || undefined} aria-describedby={nameRefused ? `${uid}-error` : undefined}
      class="input input-sm min-w-0 flex-1 text-[14px]" disabled={!!fromTag && !topic} on:input={() => (error = null)} />
    <button bind:this={swatch} type="button" class="btn btn-square btn-ghost btn-sm" aria-label={t.colour({ name: styleName(color) })}
      aria-haspopup="true" aria-expanded={choosing} on:click={() => (choosing = !choosing)}>
      <span class="size-3.5 rounded-full bg-(--tag)" aria-hidden="true"></span>
    </button>
  </div>
  {#if builtIn}<p class="text-xs text-base-content/70" role="note">{builtIn}</p>{/if}
  <div class="grid gap-1 text-xs">
    <label for={`${uid}-definition`} class="font-medium text-base-content/80">{t.definition()}</label>
    <span id={`${uid}-hint`} class="text-base-content/70">{t.definition_hint()}</span>
    <textarea bind:this={textarea} bind:value={definition} id={`${uid}-definition`} rows="4" class="textarea textarea-sm w-full text-[13.5px]"
      aria-describedby={`${uid}-hint ${uid}-count${tooLong ? ` ${uid}-too-long` : ""}`} aria-invalid={room.left < 0 || tooLong || undefined}
      placeholder={t.definition_placeholder()}
      on:input={() => (error = null)}></textarea>
    <span id={`${uid}-count`} class="justify-self-end tabular-nums" class:text-error={room.left < 0} data-testid="definition-count">{room.text}</span>
    <span class="sr-only" aria-live="polite">{nearLimit ? room.text : ""}</span>
    {#if tooLong}<p id={`${uid}-too-long`} class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="note">{shared.too_long_note()}</p>{/if}
  </div>
  {#if leavingBuiltIn}<p class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="note">{shared.starter_edit_warning()}</p>{/if}
  <p class="text-xs text-base-content/70">{shared.topic_notice()}</p>
  {#if warning}<p class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="note">{warning}</p>{/if}
  {#if error}
    {@const refusal = error}
    <div id={`${uid}-error`} class="text-xs text-error" role="alert">
      {message(refusal)}
      {#if refusal.code === "topic-retired" && refusal.tagId}
        <button type="button" class="link ml-1 font-medium" on:click={() => dispatch("restore", refusal.tagId ?? "")}>{t.restore()}</button>
        <span class="text-base-content/60">{t.or()}</span>
        <button type="button" class="link font-medium" on:click={() => save(true)}>{t.create_separate()}</button>
      {/if}
      {#if refusal.code === "revision-conflict" && topic}
        {#if topic.label !== label.trim()}<span class="block text-base-content/80">{t.current_name({ label: topic.label })}</span>{/if}
        {#if topic.definition !== definition.trim()}<span class="block text-base-content/80">{shared.current_definition({ definition: topic.definition })}</span>{/if}
      {/if}
    </div>
  {/if}
  <div class="flex justify-end gap-2">
    <button type="button" class="btn btn-ghost btn-sm" on:click={() => dispatch("cancel")}>{$LL.common.action.cancel()}</button>
    <button type="submit" class="btn btn-neutral btn-sm px-4" disabled={!valid || busy}>{topic ? $LL.common.action.save() : t.create()}</button>
  </div>
  <!-- Below the buttons: a long list of passages does not push Save out of view. -->
  <TopicMatchExamples {provider} {definition} tagId={topic?.tagId} />
  {#if choosing}
    <ColorSwatchPicker value={color} anchor={swatch} label={t.colour_picker()} on:close={() => (choosing = false)}
      on:select={(event) => ((color = event.detail), (picked = true), (choosing = false), swatch.focus())} />
  {/if}
</form>
