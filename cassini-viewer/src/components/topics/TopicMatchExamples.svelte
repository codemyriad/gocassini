<script lang="ts">
  import { onDestroy } from "svelte";
  import { formatClockTime } from "../../core/transcript";
  import { AnnotationError } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { buildViewerHash } from "../../viewer/hashRouting";
  import { DEFINITION_LIMIT, type TopicMatchPreview } from "../../viewer/topics";

  export let provider: Pick<DataProvider, "previewTopicMatches">;
  export let definition: string;
  export let tagId: string | undefined = undefined;

  let result: TopicMatchPreview | null = null;
  let error = "";
  let loading = false;
  let timer: ReturnType<typeof setTimeout>;
  let request: AbortController | undefined;

  function cancel() {
    clearTimeout(timer);
    request?.abort();
  }

  function schedule(source: typeof provider, text: string, id: string | undefined) {
    cancel();
    result = null;
    error = "";
    loading = false;
    if (!source.previewTopicMatches || !text || [...text].length > DEFINITION_LIMIT || typeof window === "undefined") return;
    const controller = new AbortController();
    request = controller;
    loading = true;
    timer = setTimeout(async () => {
      try {
        const response = await source.previewTopicMatches!(text, id, controller.signal);
        if (!controller.signal.aborted) result = response;
      } catch (e) {
        if (!controller.signal.aborted) {
          error = e instanceof AnnotationError && e.status === 422
            ? "Shorten the definition to preview matches."
            : "Passage preview is temporarily unavailable.";
        }
      } finally {
        if (!controller.signal.aborted) loading = false;
      }
    }, 550);
  }
  $: schedule(provider, definition.trim(), tagId);
  onDestroy(cancel);
</script>

{#if loading || error || result}
  <section class="grid gap-2 rounded-box border border-base-300 p-2.5 text-xs" aria-label="Passage preview">
    <strong>Passage preview</strong>
    <p role="status" class="text-base-content/70">
      {#if loading}Finding passages…
      {:else if error}{error} <button type="button" class="link" on:click={() => schedule(provider, definition.trim(), tagId)}>Retry</button>
      {:else if result && !result.checked}No indexed meetings available to preview.
      {:else if result}
        {result.matched} matching {result.matched === 1 ? "passage" : "passages"} · {result.checked} of {result.available} indexed {result.available === 1 ? "meeting" : "meetings"} checked.
      {/if}
    </p>
    {#if result}
      {#each [ { title: "Matching passages", rows: result.matches }, { title: "Closest passages below the tagging rules", rows: result.closest } ] as group}
        {#if group.rows.length}
          <div class="grid gap-1">
            <h4 class="font-semibold">{group.title}</h4>
            <ul class="grid gap-2">
              {#each group.rows as p}
                <li>
                  <a class="link" href={buildViewerHash({ meeting: p.meetingId, timeMs: p.startMs })} target="_blank" rel="noopener">
                    {p.title} · {p.date} · {formatClockTime(p.startMs)}
                  </a>
                  {#if p.quote}<p class="mt-0.5 text-base-content/80">“{p.quote}”</p>{:else}<span class="text-base-content/60">Excerpt unavailable</span>{/if}
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      {/each}
    {/if}
  </section>
{/if}
