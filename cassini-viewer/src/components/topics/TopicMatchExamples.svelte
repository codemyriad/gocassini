<script lang="ts">
  import { onDestroy } from "svelte";
  import { ExternalLink } from "@lucide/svelte";
  import { formatClockTime } from "../../core/transcript";
  import { LL, formatCount } from "../../i18n";
  import { AnnotationError } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { buildViewerHash } from "../../viewer/hashRouting";
  import { DEFINITION_LIMIT, passageDay, previewFailure, quoted, type PreviewFailure, type TopicMatchPreview } from "../../viewer/topics";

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

  $: t = $LL.viewer.topics.examples;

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
  <section class="grid gap-2 rounded-box border border-base-300 p-2.5 text-xs" aria-label={t.title()}>
    <h3 class="font-semibold">{t.title()}</h3>
    <p role="status" class="text-base-content/70">
      {#if failure}
        {failure.text}
        {#if failure.retry === "manual"}<button type="button" class="link" on:click={() => showPage(requestedPage)}>{$LL.common.action.try_again()}</button>{/if}
      {:else if loading && !result}{t.finding()}
      {:else if result && !result.checked}{t.no_meetings()}
      {:else if result}
        {#if result.matches.length < result.matched}
          {t.line_page({ first: formatCount(firstMatch), last: formatCount(firstMatch + result.matches.length - 1), matched: result.matched, checked: result.checked, available: result.available })}
        {:else}
          {t.line_all({ matched: result.matched, checked: result.checked, available: result.available })}
        {/if}
      {/if}
    </p>
    <!-- Outside the live region: what is announced is each answer, not each
         pause in typing. -->
    {#if loading && result && !failure}<p class="text-base-content/60">{t.updating()}</p>{/if}
    {#if result}
      {#each [ { title: t.matching(), rows: result.matches }, { title: t.missed(), rows: result.closest } ] as group, i}
        {#if group.rows.length}
          <div class="grid gap-1">
            <h4 class="font-semibold">{group.title}</h4>
            {#if i === 1}
              <p class="text-base-content/70">
                {#if result.starter}{$LL.viewer.topics.shared.starter_missed_note()}
                {:else}{t.missed_note()}{/if}
              </p>
            {/if}
            {#if i === 0 && result.page > 0}
              <nav class="flex flex-wrap items-center gap-2" aria-label={t.pages_label()}>
                <button type="button" class="btn btn-xs" disabled={loading || result.page <= 1} on:click={() => showPage(result!.page - 1)}>{t.previous()}</button>
                <select class="select select-xs w-auto" aria-label={t.page_label()} value={loading && requestedPage > 0 ? requestedPage : result.page} disabled={loading}
                  on:change={(event) => showPage(Number(event.currentTarget.value))}>
                  {#each Array.from({ length: pageCount }, (_, index) => index + 1) as page}
                    <option value={page}>{t.page_of({ page: formatCount(page), count: formatCount(pageCount) })}</option>
                  {/each}
                </select>
                <button type="button" class="btn btn-xs" disabled={loading || result.page >= pageCount} on:click={() => showPage(result!.page + 1)}>{t.next()}</button>
                <button type="button" class="link" disabled={loading} on:click={() => showPage(0)}>{t.back()}</button>
              </nav>
            {/if}
            <ul class="grid gap-2">
              {#each group.rows as p}
                <li>
                  <a class="link" href={buildViewerHash({ meeting: p.meetingId, timeMs: p.startMs })} target="_blank" rel="noopener">
                    {t.passage_link({ title: p.title, day: passageDay(p), time: formatClockTime(p.startMs) })}<ExternalLink
                      size={11} class="ml-0.5 inline align-baseline" aria-hidden="true" /><span class="sr-only"> {$LL.viewer.topics.shared.new_tab()}</span>
                  </a>
                  {#if p.quote}<p class="mt-0.5 text-base-content/80">{quoted(p.quote)}</p>{:else}<span class="text-base-content/60">{t.excerpt_unavailable()}</span>{/if}
                </li>
              {/each}
            </ul>
            {#if i === 0 && result.page === 0 && result.matched > result.matches.length}
              <button type="button" class="link justify-self-start" disabled={loading} on:click={() => showPage(1)}>{t.browse_all({ count: result.matched })}</button>
            {/if}
          </div>
        {/if}
      {/each}
    {/if}
  </section>
{/if}
