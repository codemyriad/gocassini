<script lang="ts">
  import { onDestroy } from "svelte";
  import { ExternalLink } from "@lucide/svelte";
  import { formatClockTime } from "../../core/transcript";
  import { AnnotationError } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { buildViewerHash } from "../../viewer/hashRouting";
  import { DEFINITION_LIMIT, passageDay, previewFailure, STARTER_MISSED_NOTE, type PreviewFailure, type TopicMatchPreview } from "../../viewer/topics";

  export let provider: Pick<DataProvider, "previewTopicMatches">;
  export let definition: string;
  export let tagId: string | undefined = undefined;
  // How long the preview waits before it asks again after a refusal that
  // passes by itself (a recording, a busy server).
  export let retryMs = 20_000;

  let result: TopicMatchPreview | null = null;
  // The definition and topic the shown result was found for. It stays on
  // screen while the next wording is compared, so the list does not jump; a
  // refusal for another wording drops it, so its passages never stand under
  // the refusal as if they matched the new wording.
  let resultFor = "";
  let failure: PreviewFailure | null = null;
  let loading = false;
  let timer: ReturnType<typeof setTimeout>;
  let request: AbortController | undefined;

  function cancel() {
    clearTimeout(timer);
    request?.abort();
  }

  let requestedPage = 0;
  $: pageCount = result ? Math.ceil(result.matched / result.pageSize) : 0;
  $: firstMatch = result && result.page > 0 ? (result.page - 1) * result.pageSize + 1 : 1;

  // again: the preview asking by itself after a refusal, whose line stays
  // until the answer.
  function load(source: typeof provider, text: string, id: string | undefined, page: number, debounce = false, again = false) {
    cancel();
    if (!again) failure = null;
    loading = false;
    requestedPage = page;
    if (!source.previewTopicMatches || !text || [...text].length > DEFINITION_LIMIT || typeof window === "undefined") {
      result = null;
      return;
    }
    const key = `${id ?? ""}\n${text}`;
    const controller = new AbortController();
    request = controller;
    loading = !again;
    const fetchPage = async () => {
      try {
        const response = await source.previewTopicMatches!(text, id, controller.signal, page || undefined);
        if (controller.signal.aborted) return;
        result = response;
        resultFor = key;
        failure = null;
      } catch (e) {
        if (controller.signal.aborted) return;
        if (resultFor !== key) result = null;
        failure = previewFailure(e instanceof AnnotationError ? e : null);
        // The server's Retry-After when it gave one, never sooner than retryMs.
        if (failure.retry === "auto") timer = setTimeout(() => load(source, text, id, page, false, true), Math.max(retryMs, failure.retryAfterMs ?? 0));
      } finally {
        if (!controller.signal.aborted) loading = false;
      }
    };
    if (debounce) timer = setTimeout(fetchPage, 550);
    else void fetchPage();
  }
  function showPage(page: number) {
    load(provider, definition.trim(), tagId, page);
  }
  $: load(provider, definition.trim(), tagId, 0, true);
  onDestroy(cancel);
</script>

{#if loading || failure || result}
  <section class="grid gap-2 rounded-box border border-base-300 p-2.5 text-xs" aria-label="Passage preview">
    <h3 class="font-semibold">Passage preview</h3>
    <p role="status" class="text-base-content/70">
      {#if failure}
        {failure.text}
        {#if failure.retry === "manual"}<button type="button" class="link" on:click={() => showPage(requestedPage)}>Try again</button>{/if}
      {:else if loading && !result}Finding passages…
      {:else if result && !result.checked}No indexed meetings available to preview.
      {:else if result}
        {#if result.matches.length < result.matched}
          Showing {firstMatch}–{firstMatch + result.matches.length - 1} of {result.matched} matching passages
        {:else}
          {result.matched} matching {result.matched === 1 ? "passage" : "passages"}
        {/if}
        · {result.checked} of {result.available} indexed {result.available === 1 ? "meeting" : "meetings"} compared.
      {/if}
    </p>
    <!-- Outside the live region: what is announced is each answer, not each
         pause in typing. -->
    {#if loading && result && !failure}<p class="text-base-content/60">Updating…</p>{/if}
    {#if result}
      {#each [ { title: "Matching passages", rows: result.matches }, { title: "Possible missed matches", rows: result.closest } ] as group, i}
        {#if group.rows.length}
          <div class="grid gap-1">
            <h4 class="font-semibold">{group.title}</h4>
            {#if i === 1}
              <p class="text-base-content/70">
                {#if result.starter}{STARTER_MISSED_NOTE}
                {:else}Of the passages Cassini would skip, these are the most similar to your definition. If one belongs under this tag, try adjusting the definition.{/if}
              </p>
            {/if}
            {#if i === 0 && result.page > 0}
              <nav class="flex flex-wrap items-center gap-2" aria-label="Matching passage pages">
                <button type="button" class="btn btn-xs" disabled={loading || result.page <= 1} on:click={() => showPage(result!.page - 1)}>Previous</button>
                <select class="select select-xs w-auto" aria-label="Match page" value={loading && requestedPage > 0 ? requestedPage : result.page} disabled={loading}
                  on:change={(event) => showPage(Number(event.currentTarget.value))}>
                  {#each Array.from({ length: pageCount }, (_, index) => index + 1) as page}
                    <option value={page}>Page {page} of {pageCount}</option>
                  {/each}
                </select>
                <button type="button" class="btn btn-xs" disabled={loading || result.page >= pageCount} on:click={() => showPage(result!.page + 1)}>Next</button>
                <button type="button" class="link" disabled={loading} on:click={() => showPage(0)}>Back to preview</button>
              </nav>
            {/if}
            <ul class="grid gap-2">
              {#each group.rows as p}
                <li>
                  <a class="link" href={buildViewerHash({ meeting: p.meetingId, timeMs: p.startMs })} target="_blank" rel="noopener">
                    {p.title} · {passageDay(p)} · at {formatClockTime(p.startMs)}<ExternalLink
                      size={11} class="ml-0.5 inline align-baseline" aria-hidden="true" /><span class="sr-only"> (opens in a new tab)</span>
                  </a>
                  {#if p.quote}<p class="mt-0.5 text-base-content/80">“{p.quote}”</p>{:else}<span class="text-base-content/60">Excerpt unavailable</span>{/if}
                </li>
              {/each}
            </ul>
            {#if i === 0 && result.page === 0 && result.matched > result.matches.length}
              <button type="button" class="link justify-self-start" disabled={loading} on:click={() => showPage(1)}>Browse all {result.matched} matches</button>
            {/if}
          </div>
        {/if}
      {/each}
    {/if}
  </section>
{/if}
