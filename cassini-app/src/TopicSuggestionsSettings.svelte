<script lang="ts">
  // Topic suggestions in Settings (docs/proposals/automatic-tagging): the
  // optional model, the switch that runs it after each meeting, checking past
  // meetings, and what is waiting or could not be checked. Counts are work
  // counts only; what was suggested is never shown here. Until the preview is
  // unlocked on the server (`cassini-operator topics-preview on`) the operator
  // lists no model and answers 404 here, and there is no card at all.
  import { onDestroy } from "svelte";
  import { dateFormat, LL } from "cassini-viewer/i18n";
  import { OperatorHttpError } from "./operator/client";
  import type { OperatorClient } from "./operator/client";
  import type { SpeechModelInventory, TopicSettingsStatus } from "./operator/types";
  import OptionalModelCard from "./OptionalModelCard.svelte";
  import { modelSize, topicSuggestionsModel } from "./speechModels";
  export let client: OperatorClient | null = null;
  export let inventory: SpeechModelInventory | null = null;
  // How often the counts refresh while the card is open.
  export let refreshMs = 10_000;

  // How many blocked meetings the card names; the rest are counted.
  const BLOCKED_SHOWN = 5;
  // How many meetings one bounded check of past meetings queues.
  const RECENT_LIMIT = 10;

  let status: TopicSettingsStatus | null = null;
  // The operator keeps topic suggestions locked: no card.
  let hidden = false;
  let busy = false;
  // Why the last refresh failed: the operator's sentence, or, when it sent
  // none, the HTTP status it answered. The next refresh that works clears it.
  let loadError: { text: string; http: boolean } | null = null;
  // Why the last change was refused. It stays until the next change.
  let actionError = "";
  let since = "";
  let limit = RECENT_LIMIT;
  let queuedNote = "";
  let timer: ReturnType<typeof setInterval> | undefined;
  // What the status was last asked for: this client, with the model ready or not.
  let asked: { client: OperatorClient; ready: boolean } | null = null;
  let loads = 0;

  $: model = topicSuggestionsModel(inventory);
  // This server's Cassini build cannot run the model: nothing to download.
  $: unsupported = model?.runtime_supported === false;
  $: watch(client, !!model, !!model?.ready);

  // Asks for the status when the model is first listed and again when it
  // becomes ready, then every refreshMs for as long as it is listed. The
  // panel replaces the inventory on each of its own polls, far more often,
  // so this compares the two facts it reads from it and not the object.
  function watch(current: OperatorClient | null, listed: boolean, ready: boolean) {
    if (!current || !listed) {
      stop();
      return;
    }
    if (asked?.client === current && asked.ready === ready) return;
    asked = { client: current, ready };
    void load();
    if (!timer && refreshMs > 0) timer = setInterval(() => void load(), refreshMs);
  }
  function stop() {
    if (timer) clearInterval(timer);
    timer = undefined;
    asked = null;
  }
  onDestroy(stop);

  const message = (e: unknown) => (e instanceof Error ? e.message : String(e)).trim();

  // Reports whether `status` now holds this read's answer: false when the
  // read failed, or when a newer read was asked for before it came back.
  async function load(): Promise<boolean> {
    if (!client) return false;
    // Only the newest answer counts: an older one can arrive after it.
    const turn = ++loads;
    try {
      const next = await client.getTopicSettings();
      if (turn !== loads) return false;
      status = next;
      hidden = false;
      loadError = null;
      return true;
    } catch (e) {
      if (turn !== loads) return false;
      if (e instanceof OperatorHttpError && e.status === 404) {
        hidden = true;
        status = null;
        loadError = null;
        return false;
      }
      loadError = readFailure(e);
      return false;
    }
  }

  // A failed read with no sentence from the operator carries only its HTTP
  // status ("502 Bad Gateway"): the card says that this is what the server
  // answered.
  function readFailure(e: unknown): { text: string; http: boolean } {
    const text = message(e);
    if (e instanceof OperatorHttpError && (text === "" || /^\d{3}\b/.test(text))) {
      return { text: text || String(e.status), http: true };
    }
    return { text, http: false };
  }

  // Runs one change, then reads the status again. Reports whether the change
  // went through, and whether `status` now holds the read made after it.
  async function run(action: (client: OperatorClient) => Promise<unknown>): Promise<{ ok: boolean; fresh: boolean }> {
    if (busy || !client) return { ok: false, fresh: false };
    busy = true;
    actionError = "";
    queuedNote = "";
    let ok = true;
    try {
      await action(client);
    } catch (e) {
      ok = false;
      actionError = message(e) || $LL.app.settings.topic_suggestions.request_failed();
    }
    // Also after a refusal: what changed on the server is often why it refused.
    const fresh = await load();
    busy = false;
    return { ok, fresh };
  }

  async function toggle(input: HTMLInputElement) {
    const { ok, fresh } = await run((c) => c.putTopicSettings({ enabled: input.checked }));
    // The click moved the switch. Put it where the server has it, which is
    // not where the click left it when the change was refused. When the
    // change went through but the read after it did not land, the status the
    // card holds predates the change, so the switch stays where the click put
    // it; the next read that lands moves it if the server disagrees.
    if (!ok || fresh) input.checked = !!status?.enabled;
  }
  const backfill = () => run(async (c) => {
    const result = await c.startTopicBackfill(since || undefined, limit);
    const words = $LL.app.settings.topic_suggestions;
    const count = result.queued;
    queuedNote = count === 0
      ? words.queued_none()
      : cpuTime(result.estimateSeconds, {
        seconds: (seconds) => words.queued_seconds({ count, seconds }),
        minutes: (minutes) => words.queued_minutes({ count, minutes }),
        hours: (hours) => words.queued_hours({ count, hours }),
      });
  });
  const retry = () => run((c) => c.retryTopicMeetings());

  // A sentence about a length of CPU time, as round as an estimate is, in the
  // unit that suits it. Each unit has a sentence of its own that writes the
  // unit's word itself, so the word is always in the sentence's language, also
  // when a translation leaves the sentence to English.
  function cpuTime(seconds: number, say: { seconds: (n: number) => string; minutes: (n: number) => string; hours: (n: number) => string }): string {
    if (seconds < 90) return say.seconds(Math.round(seconds));
    if (seconds < 5400) return say.minutes(Math.round(seconds / 60));
    return say.hours(Math.round(seconds / 3600));
  }
  // An operator's free text, trimmed; "" when it sent none or not a string.
  function text(value: unknown): string {
    return typeof value === "string" ? value.trim() : "";
  }
  // The operator's "2026-06-01" as a date in the reader's language.
  function day(value: string): string {
    const at = Date.parse(`${value}T00:00:00Z`);
    return Number.isNaN(at) ? value : dateFormat({ day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(at);
  }

  $: t = $LL.app.settings.topic_suggestions;
  // Why a meeting could not be checked, by the operator's reason code.
  $: reasonWords = {
    "no-transcript": t.reason.no_transcript(),
    "transcript-has-no-words": t.reason.transcript_has_no_words(),
    "transcript-integrity": t.reason.transcript_integrity(),
    "unsupported-format": t.reason.unsupported_format(),
    "recording-missing": t.reason.recording_missing(),
    "transcription-disabled": t.reason.transcription_disabled(),
  } as Record<string, string>;
  // The waits of the whole worker: something every meeting needs did not
  // answer. No meeting uses an attempt meanwhile, and the worker tries
  // again on its own, waiting longer each time up to 15 minutes.
  $: workerHolds = {
    "archive-unavailable": t.paused_archive_unavailable(),
    "definitions-failed": t.paused_definitions_failed(),
  } as Record<string, string>;

  $: counts = status?.counts ?? {};
  $: waiting = (counts.queued ?? 0) + (counts.running ?? 0);
  $: notChecked = counts.unavailable ?? 0;
  // The operator lists the newest blocked meetings only; the count has them all.
  $: blockedTotal = Math.max(counts.blocked ?? 0, status?.blocked.length ?? 0);
  $: blockedMore = blockedTotal - Math.min(status?.blocked.length ?? 0, BLOCKED_SHOWN);
  // Blocked meetings could not be checked either, as the viewer's coverage
  // line counts them; the list below names the ones Retry acts on.
  $: reasons = [...new Set([
    ...Object.keys(status?.unavailable ?? {}).map((r) => reasonWords[r] ?? t.reason.other()),
    ...(blockedTotal ? [t.reason.checking_failed()] : []),
  ])].join(", ");
  $: countLine = t.counts_line({ parts: [
    t.count_checked({ count: counts.done ?? 0 }),
    waiting && t.count_waiting({ count: waiting }),
    (notChecked || blockedTotal) && (reasons
      ? t.count_not_checked_why({ count: notChecked + blockedTotal, reasons })
      : t.count_not_checked({ count: notChecked + blockedTotal })),
  ].filter(Boolean).join(" · ") });
  $: worker = status?.worker;
  // Why nothing is checked now: the model (status.reason, which also
  // carries a wait of the whole worker when the model itself can run), or
  // else the worker's wait (worker.hold, or worker.paused from an older
  // operator). An operator that sends hold or problems leaves hold out once
  // the wait ran out, while its worker.paused still names that wait until
  // the next pass: there, worker.paused is not read. From such an operator a
  // worker's wait is shown only while worker.hold names it, also when
  // status.reason names it: worker.hold is the one that says the wait is in
  // force now.
  $: reason = structured && status?.reason && workerHolds[status.reason] && worker?.hold?.reason !== status.reason ? "" : status?.reason;
  $: hold = reason
    || (worker?.hold && workerHolds[worker.hold.reason] ? worker.hold.reason : "")
    || (!structured && worker?.paused && workerHolds[worker.paused] ? worker.paused : "");
  $: pausedText = !hold || !status ? ""
    : unsupported ? t.paused_unsupported()
    : hold === "model-fault" ? t.paused_model_fault()
    : hold === "model-unavailable" ? t.paused_model_unavailable()
    : workerHolds[hold] ?? "";
  // The error that started the wait the Paused line shows.
  $: holdCause = pausedText && !unsupported && worker?.hold?.reason === hold ? text(worker.hold.cause) : "";
  // What still fails now, one sentence each. An operator that sends neither
  // hold nor problems is older: it has only its last error, shown as it came.
  $: structured = worker?.hold !== undefined || worker?.problems !== undefined;
  $: problems = (Array.isArray(worker?.problems) ? worker.problems : []).map(text).filter(Boolean);
  $: lastError = structured ? "" : text(worker?.lastError);
  // An older operator records the start of a worker wait as its last error,
  // "<reason>: <cause>; …", and names the same reason in worker.paused. While
  // the Paused line says that wait, the error would only repeat it in English.
  $: shownError = lastError && pausedText && worker?.paused && lastError.startsWith(`${worker.paused}: `) ? "" : lastError;
  $: switchDisabled = busy || !status?.available || (!status.enabled && !status.ready);
</script>

{#if !hidden}
<OptionalModelCard {client} {inventory} {model} title={t.heading()} headingId="topic-suggestions-heading" progressLabel={t.progress_label()} preview on:refresh>
  {#if unsupported}{t.description_unsupported()}{:else}{t.description()}{/if}
  <div slot="after" class="topics-after">
    {#if status && !status.available}
      <p class="set-row-sub">{t.needs_nextcloud()}</p>
    {:else if status}
      <p class="set-row-sub">{t.preview_note()}</p>
      <label class="topics-switch">
        <input type="checkbox" class="toggle toggle-sm" checked={status.enabled} disabled={switchDisabled}
          on:change={(e) => toggle(e.currentTarget)} />
        <span>{t.switch_label()}</span>
      </label>
      {#if unsupported}
        <p class="set-row-sub">{t.unsupported()}</p>
      {:else if !status.enabled && !status.ready}
        <p class="set-row-sub">{t.not_ready()}</p>
      {/if}
      {#if status.enabled}
        {#if pausedText}
          <p class="set-row-sub topics-warn" role="status">{pausedText}</p>
          {#if holdCause}<p class="set-row-sub topics-cause" data-testid="topic-hold-cause">{t.hold_cause({ cause: holdCause })}</p>{/if}
        {/if}
        {#if problems.length}
          <div class="topics-problems" data-testid="topic-problems">
            <p class="set-row-sub topics-warn">{t.problems({ count: problems.length })}</p>
            <ul>{#each problems as problem}<li>{problem}</li>{/each}</ul>
          </div>
        {:else if shownError}
          <p class="set-row-sub topics-warn topics-cause" data-testid="topic-last-error">{t.last_error({ error: shownError })}</p>
        {/if}
        <p class="set-row-sub" data-testid="topic-counts">
          {countLine}
          {#if status.backfillSince === "all"}{t.past_all()}{:else if status.backfillSince}{t.past_since({ date: day(status.backfillSince) })}{:else}{t.past_none()}{/if}
        </p>
        <div class="topics-backfill">
          <label>{t.since_label()} <input type="date" class="input input-xs" bind:value={since} /></label>
          <label>{t.limit_label()} <select class="select select-xs" bind:value={limit}>
            <option value={RECENT_LIMIT}>{t.limit_recent({ count: RECENT_LIMIT })}</option>
            <option value={0}>{t.limit_all()}</option>
          </select></label>
          <button type="button" class="btn btn-xs" disabled={busy} on:click={backfill}>{t.check_past()}</button>
        </div>
        <p class="set-row-sub" data-testid="topic-cost">{cpuTime(status.estimateSecondsPerMeeting, { seconds: (seconds) => t.cost_seconds({ seconds }), minutes: (minutes) => t.cost_minutes({ minutes }), hours: (hours) => t.cost_hours({ hours }) })}</p>
        <p class="set-row-sub">{t.where_to_review()}</p>
        {#if queuedNote}<p class="set-row-sub" role="status">{queuedNote}</p>{/if}
        {#if status.vectorsBytes > 0}<p class="set-row-sub">{t.storage({ size: modelSize(status.vectorsBytes) })}</p>{/if}
        {#if blockedTotal}
          <div class="topics-blocked">
            <p class="set-row-sub">{t.blocked({ count: blockedTotal })}</p>
            <ul>
              {#each status.blocked.slice(0, BLOCKED_SHOWN) as row}<li><code>{row.meeting}</code>: {row.error || row.reason}</li>{/each}
              {#if blockedMore}<li>{t.blocked_more({ count: blockedMore })}</li>{/if}
            </ul>
            <button type="button" class="btn btn-xs" disabled={busy} on:click={retry}>{blockedTotal === 1 ? $LL.common.action.retry() : t.retry_all({ count: blockedTotal })}</button>
          </div>
        {/if}
      {/if}
    {:else if !loadError}
      <p class="set-row-sub" role="status">{t.loading()}</p>
    {/if}
    {#if loadError}
      <p class="set-row-sub topics-warn" role="status">{status
        ? (loadError.http ? t.cannot_refresh_http({ status: loadError.text }) : t.cannot_refresh({ error: loadError.text }))
        : (loadError.http ? t.cannot_read_http({ status: loadError.text }) : t.cannot_read({ error: loadError.text }))}</p>
    {/if}
    {#if actionError}<div class="err-box" role="alert">{actionError}</div>{/if}
  </div>
</OptionalModelCard>
{/if}

<style>
  .topics-after { display: grid; gap: 8px; }
  .topics-switch { display: flex; gap: 8px; align-items: center; font-size: 13.5px; font-weight: 500; }
  /* The size of the card's other lines (.set-row-sub). */
  .topics-backfill { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; font-size: 12.5px; }
  .topics-backfill label { display: flex; gap: 6px; align-items: center; white-space: nowrap; }
  .topics-blocked ul, .topics-problems ul { margin: 4px 0 8px 1.2em; list-style: disc; font-size: 12.5px; }
  .topics-problems ul { margin-bottom: 0; overflow-wrap: anywhere; }
  /* A server's error text can be one long word (a path, a URL). */
  .topics-cause { overflow-wrap: anywhere; }
  /* As the panel marks a failed refresh of its models (.pipe-warn). */
  .topics-warn { color: var(--color-warning); }
</style>
