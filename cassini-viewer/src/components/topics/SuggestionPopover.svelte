<script lang="ts">
  // One suggestion's evidence and decision (docs/topic-suggestions.md): what
  // the topic means, why it was suggested, the passages it rests on (from the
  // transcript already loaded), and Confirm or Not this meeting.
  import { createEventDispatcher } from "svelte";

  import { formatClockTime } from "../../core/transcript";
  import { COVERAGE_LIMITS, SUGGESTION_NOTE, TOPICS_PREVIEW_NOTE, UNRESOLVED_NOTE, UNVALIDATED_NOTE, whyLine, type TopicSuggestion } from "../../viewer/topics";
  import { popover } from "../tags/popover";

  export let suggestion: TopicSuggestion;
  export let anchor: HTMLElement;
  export let validatedLanguage = false;
  export let confirmable = true;
  export let busy = false;
  // The words of the loaded transcript in a time range.
  export let quote: (startMs: number, endMs: number) => string = () => "";

  // The parent keeps the draft while a timestamp opens the transcript.
  export let omitted: string[] | null = null;
  const dispatch = createEventDispatcher<{
    confirm: void; reject: void; seek: number; close: void;
    select: string[] | null; tag: { startMs: number; endMs: number }[];
  }>();
  const key = (p: { startMs: number; endMs: number }) => `${p.startMs}:${p.endMs}`;
  $: passages = suggestion.evidence;
  $: selected = passages.filter(p => p.endMs > p.startMs && !omitted?.includes(key(p)));

  function toggle(id: string) {
    if (omitted) dispatch("select", omitted.includes(id) ? omitted.filter(k => k !== id) : [...omitted, id]);
  }
</script>

<div use:popover={{ anchor, close: () => dispatch("close"), fitTo: anchor.closest<HTMLElement>(".meeting-viewer") }}
  role="dialog" aria-label={`Suggested topic: ${suggestion.label}`}
  class="tag-popover flex w-[min(360px,90vw)] flex-col overflow-hidden text-xs">
  <div class="grid min-h-0 gap-2 overflow-y-auto overscroll-contain p-3">
    <p class="text-sm font-semibold">{suggestion.label}</p>
    <p class="text-base-content/80">{suggestion.definition}</p>
    <p class="font-medium">{whyLine(suggestion)}</p>
    {#if passages.some(p => p.endMs > p.startMs)}
      <label class="flex items-center gap-2">
        <input type="checkbox" class="checkbox checkbox-sm" checked={omitted !== null} disabled={busy}
          on:change={() => dispatch("select", omitted === null ? [] : null)} /> Choose passages to tag
      </label>
    {/if}
    <ul class="grid gap-2">
      {#each passages as passage, i}
        {@const text = quote(passage.startMs, passage.endMs)}
        <li class="flex items-start gap-2">
          {#if omitted !== null}
            <input type="checkbox" class="checkbox checkbox-sm" aria-label={`Include passage ${i + 1} at ${formatClockTime(passage.startMs)}`}
              checked={passage.endMs > passage.startMs && !omitted.includes(key(passage))}
              disabled={busy || passage.endMs <= passage.startMs} on:change={() => toggle(key(passage))} />
          {/if}
          <div class="grid gap-0.5">
            <button type="button" class="link justify-self-start tabular-nums" aria-label={`Show transcript at ${formatClockTime(passage.startMs)}`}
              on:click={() => dispatch("seek", passage.startMs)}>{formatClockTime(passage.startMs)}</button>
            {#if text}<q class="text-base-content/75">{text}</q>{/if}
          </div>
        </li>
      {/each}
    </ul>
    <p class="text-base-content/60">{SUGGESTION_NOTE}</p>
    <p class="text-base-content/50">{COVERAGE_LIMITS}</p>
    <p class="text-base-content/60">{TOPICS_PREVIEW_NOTE}</p>
    {#if !validatedLanguage}<p class="text-warning-content/80" role="note">{UNVALIDATED_NOTE}</p>{/if}
    {#if !confirmable}<p class="text-error" role="note">{UNRESOLVED_NOTE}</p>{/if}
  </div>
  <div class="flex shrink-0 flex-wrap justify-end gap-2 border-t border-base-300 p-2">
    {#if omitted === null}
      <button type="button" class="btn btn-ghost btn-sm" disabled={busy} on:click={() => dispatch("reject")}>Not this meeting</button>
      <button type="button" class="btn btn-neutral btn-sm" disabled={busy || !confirmable} on:click={() => dispatch("confirm")}>Confirm meeting</button>
    {:else}
      {#if selected.length > 200}<span role="status">Choose up to 200 passages.</span>{/if}
      <button type="button" class="btn btn-ghost btn-sm" disabled={busy} on:click={() => dispatch("select", null)}>Cancel</button>
      <button type="button" class="btn btn-neutral btn-sm" disabled={busy || !confirmable || selected.length === 0 || selected.length > 200}
        on:click={() => dispatch("tag", selected.map(({ startMs, endMs }) => ({ startMs, endMs })))}>
        Tag {selected.length} {selected.length === 1 ? "passage" : "passages"}
      </button>
    {/if}
  </div>
</div>
