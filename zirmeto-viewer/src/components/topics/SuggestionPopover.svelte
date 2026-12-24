<script lang="ts">
  // One suggestion's evidence and decision (docs/topic-suggestions.md): what
  // the topic means, why it was suggested, the passages it rests on (from the
  // transcript already loaded), and Confirm or Not this meeting. Focus moves
  // into it when it opens, so Esc and Tab act on it and not on the page
  // behind; a decision that fails is reported here, beside its buttons.
  import { createEventDispatcher, onMount, tick } from "svelte";

  import { formatClockTime } from "../../core/transcript";
  import { LL } from "../../i18n";
  import { whyLine, type TopicSuggestion } from "../../viewer/topics";
  import { popover } from "../tags/popover";

  export let suggestion: TopicSuggestion;
  export let anchor: HTMLElement;
  export let validatedLanguage = false;
  export let confirmable = true;
  export let busy = false;
  // Why the last decision on this suggestion did not go through, or "".
  export let error = "";
  // The words of the loaded transcript in a time range.
  export let quote: (startMs: number, endMs: number) => string = () => "";

  // The parent keeps the draft while a timestamp opens the transcript.
  export let omitted: string[] | null = null;
  const dispatch = createEventDispatcher<{
    confirm: void; reject: void; seek: number; close: void;
    select: string[] | null; tag: { startMs: number; endMs: number }[];
  }>();
  const key = (p: { startMs: number; endMs: number }) => `${p.startMs}:${p.endMs}`;
  // The most passages one decision tags, as the operator bounds it.
  const MAX_PASSAGES = 200;
  $: t = $LL.viewer.topics.popover;
  $: notes = $LL.viewer.topics.meeting;
  $: passages = suggestion.evidence;
  $: selected = passages.filter(p => p.endMs > p.startMs && !omitted?.includes(key(p)));

  function toggle(id: string) {
    if (omitted) dispatch("select", omitted.includes(id) ? omitted.filter(k => k !== id) : [...omitted, id]);
  }

  let dialog: HTMLDivElement;
  let definition: HTMLParagraphElement;
  // A long definition is cut to a few lines, so the passages stay in view.
  let long = false;
  let whole = false;
  // The control last focused in here: where focus returns after a decision
  // that did not go through.
  let last: HTMLElement | null = null;
  const focused = () => (dialog.getRootNode() as Document | ShadowRoot).activeElement;

  onMount(() => {
    long = definition.scrollHeight > definition.clientHeight + 1;
    dialog.focus({ preventScroll: true });
    const note = (event: FocusEvent) => {
      if (event.target instanceof HTMLElement && event.target !== dialog) last = event.target;
    };
    dialog.addEventListener("focusin", note);
    return () => dialog.removeEventListener("focusin", note);
  });

  // The buttons are disabled while a decision is sent, and a disabled button
  // gives up the focus. The dialog holds it meanwhile, so an Esc still closes
  // this and not the meeting, and hands it back when the buttons return.
  let sending = busy;
  $: if (busy !== sending) {
    sending = busy;
    void holdFocus(busy);
  }
  async function holdFocus(held: boolean) {
    await tick();
    if (!dialog?.isConnected) return;
    const active = focused();
    const lost = !active || active === document.body;
    if (held || !last?.isConnected || last.matches(":disabled")) {
      if (lost) dialog.focus({ preventScroll: true });
    } else if (lost || active === dialog) {
      last.focus({ preventScroll: true });
    }
  }
  // Cancel goes away with the choice it cancels: the dialog takes its focus.
  function cancelChoice() {
    dispatch("select", null);
    void holdFocus(true);
  }
</script>

<div bind:this={dialog} use:popover={{ anchor, close: () => dispatch("close"), fitTo: anchor.closest<HTMLElement>(".meeting-viewer") }}
  role="dialog" tabindex="-1" aria-label={t.label({ label: suggestion.label })}
  class="tag-popover suggestion-popover flex w-[min(360px,90vw)] flex-col overflow-hidden text-xs">
  <div class="grid min-h-0 gap-2 overflow-y-auto overscroll-contain p-3">
    <p class="text-sm font-semibold">{suggestion.label}</p>
    <p bind:this={definition} class="text-base-content/80" class:line-clamp-4={!whole}>{suggestion.definition}</p>
    {#if long}
      <button type="button" class="link justify-self-start" aria-expanded={whole} on:click={() => (whole = !whole)}>{whole ? t.show_less() : t.show_whole()}</button>
    {/if}
    <p class="font-medium">{whyLine(suggestion)}</p>
    {#if passages.some(p => p.endMs > p.startMs)}
      <label class="flex items-center gap-2">
        <input type="checkbox" class="checkbox checkbox-sm" checked={omitted !== null} disabled={busy}
          on:change={() => dispatch("select", omitted === null ? [] : null)} /> {t.choose_passages()}
      </label>
    {/if}
    <ul class="grid gap-2">
      {#each passages as passage, i}
        {@const text = quote(passage.startMs, passage.endMs)}
        <li class="flex items-start gap-2">
          {#if omitted !== null}
            <input type="checkbox" class="checkbox checkbox-sm" aria-label={t.include_passage({ number: i + 1, time: formatClockTime(passage.startMs) })}
              checked={passage.endMs > passage.startMs && !omitted.includes(key(passage))}
              disabled={busy || passage.endMs <= passage.startMs} on:change={() => toggle(key(passage))} />
          {/if}
          <div class="grid gap-0.5">
            <button type="button" class="link justify-self-start tabular-nums" aria-label={t.show_transcript_at({ time: formatClockTime(passage.startMs) })}
              on:click={() => dispatch("seek", passage.startMs)}>{formatClockTime(passage.startMs)}</button>
            <!-- The why line's "mentioned briefly": a passage the rule did not count. -->
            {#if suggestion.rule === "supporting-words" && !passage.counted}<span class="text-base-content/60">{t.brief_mention()}</span>{/if}
            {#if text}<q class="text-base-content/75">{text}</q>{/if}
          </div>
        </li>
      {/each}
    </ul>
    <p class="text-base-content/60">{notes.suggestion_note()}</p>
    <p class="text-base-content/60">{$LL.viewer.topics.shared.preview_note()}</p>
    {#if !validatedLanguage}<p class="caution" role="note">{notes.unvalidated_note()}</p>{/if}
    {#if !confirmable}<p class="caution stop" role="note">{notes.unresolved_note()}</p>{/if}
  </div>
  <div class="flex shrink-0 flex-wrap items-center justify-end gap-2 border-t border-base-300 p-2">
    {#if error}<p class="caution stop basis-full" role="alert">{error}</p>{/if}
    {#if omitted === null}
      <button type="button" class="btn btn-ghost btn-sm" disabled={busy} on:click={() => dispatch("reject")}>{t.not_this_meeting()}</button>
      <button type="button" class="btn btn-neutral btn-sm" disabled={busy || !confirmable} on:click={() => dispatch("confirm")}>{t.confirm()}</button>
    {:else}
      {#if selected.length > MAX_PASSAGES}<span role="status">{t.choose_up_to({ max: MAX_PASSAGES })}</span>{/if}
      <button type="button" class="btn btn-ghost btn-sm" disabled={busy} on:click={cancelChoice}>{$LL.common.action.cancel()}</button>
      <button type="button" class="btn btn-neutral btn-sm" disabled={busy || !confirmable || selected.length === 0 || selected.length > MAX_PASSAGES}
        on:click={() => dispatch("tag", selected.map(({ startMs, endMs }) => ({ startMs, endMs })))}>
        {t.tag_passages({ count: selected.length })}
      </button>
    {/if}
  </div>
</div>

<style>
  .suggestion-popover:focus {
    outline: none;
  }
  /* A caveat in the text colour with a coloured rule beside it. The themes'
     warning and error colours are fills: as ink for small text they are too
     pale on a light surface, and their "content" colours are black. */
  .caution {
    padding-left: 8px;
    color: var(--color-base-content);
    border-left: 3px solid var(--color-warning);
  }
  .caution.stop {
    border-left-color: var(--color-error);
  }
</style>
