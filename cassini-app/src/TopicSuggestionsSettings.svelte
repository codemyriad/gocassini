<script lang="ts">
  // Topic suggestions in Settings (docs/proposals/automatic-tagging): the
  // optional model, the switch that runs it after each meeting, checking past
  // meetings, and what is waiting or blocked. Counts are work counts only;
  // what was suggested is never shown here. Until the preview is unlocked on
  // the server (`cassini-operator topics-preview on`) the operator lists no
  // model and answers 404 here, and there is no card at all.
  import { onDestroy } from "svelte";
  import { dateFormat, LL } from "cassini-viewer/i18n";
  import { OperatorHttpError } from "./operator/client";
  import type { OperatorClient } from "./operator/client";
  import type { SpeechModelInventory, TopicSettingsStatus } from "./operator/types";
  import OptionalModelCard from "./OptionalModelCard.svelte";
  import { modelSize, topicSuggestionsModel } from "./speechModels";
  import { reasonText } from "cassini-viewer/topics";
  export let client: OperatorClient | null = null;
  export let inventory: SpeechModelInventory | null = null;
  // How often the counts refresh while the card is open.
  export let refreshMs = 10_000;

  // How many blocked meetings the card names; the rest are counted.
  const BLOCKED_SHOWN = 5;

  let status: TopicSettingsStatus | null = null;
  // The operator keeps topic suggestions locked: no card.
  let hidden = false;
  let busy = false;
  // Why the last refresh failed. The next one that works clears it.
  let loadError = "";
  // Why the last change was refused. It stays until the next change.
  let actionError = "";
  let since = "";
  let limit = 10;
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
      loadError = "";
      return true;
    } catch (e) {
      if (turn !== loads) return false;
      if (e instanceof OperatorHttpError && e.status === 404) {
        hidden = true;
        status = null;
        loadError = "";
        return false;
      }
      loadError = readFailure(e);
      return false;
    }
  }

  // A failed read with no sentence from the operator carries only its HTTP
  // status ("502 Bad Gateway"): say that this is what the server answered.
  function readFailure(e: unknown): string {
    const text = message(e);
    if (e instanceof OperatorHttpError && (text === "" || /^\d{3}\b/.test(text))) {
      return `the server answered ${text || e.status}.`;
    }
    return text;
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
      actionError = message(e) || "The request failed.";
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
    queuedNote = result.queued === 0
      ? "No additional meetings in this range were queued."
      : `Queued ${result.queued} past ${result.queued === 1 ? "meeting" : "meetings"}. About ${duration(result.estimateSeconds)} of work is waiting.`;
  });
  const retry = () => run((c) => c.retryTopicMeetings());

  function duration(seconds: number): string {
    if (seconds < 90) return "a minute";
    if (seconds < 5400) return `${Math.round(seconds / 60)} minutes`;
    return `${Math.round(seconds / 3600)} hours`;
  }
  // The waits of the whole worker: something every meeting needs did not
  // answer. No meeting uses an attempt meanwhile, and the worker tries
  // again on its own, waiting longer each time up to 15 minutes.
  const WORKER_HOLDS: Record<string, string> = {
    "archive-unavailable": "Paused: Nextcloud does not answer for the recordings folder. Cassini tries again on its own within 15 minutes; no meeting counts as failed meanwhile.",
    "definitions-failed": "Paused: the model could not read the topic definitions. Cassini tries again on its own within 15 minutes; no meeting counts as failed meanwhile.",
  };
  // worker.lastError joins what still fails with "; ": a failing gate fit
  // or rescore, and the definitions too long for the model. Each starts with
  // one of these words; a "; " inside one message (a wait's cause) does not.
  const PROBLEM_START = /; (?=fit topic gates:|rescore:|a definition is too long)/;
  // A wait's message is "<reason>: <cause>; no meeting is read until this is
  // over, and no attempt is used". It stays in lastError after the wait ends,
  // so the card drops it while the Paused line shows that wait, and otherwise
  // tells what did not answer in words, without the wait's present tense.
  const HOLD_MESSAGE = /^(archive-unavailable|definitions-failed|model-unavailable): (.*); no meeting is read until this is over, and no attempt is used$/s;
  const HOLD_WORDS: Record<string, string> = {
    "archive-unavailable": "Nextcloud did not answer for the recordings folder",
    "definitions-failed": "The model could not read the topic definitions",
    "model-unavailable": "The model was not available",
  };
  function workerProblems(lastError: string | undefined, shownHold: string): string[] {
    return (lastError ?? "").split(PROBLEM_START).map((p) => p.trim()).filter(Boolean)
      .flatMap((p) => {
        const wait = HOLD_MESSAGE.exec(p);
        if (!wait) return [p];
        return wait[1] === shownHold ? [] : [`${HOLD_WORDS[wait[1]]}: ${wait[2]}`];
      })
      .map((p) => {
        const text = p[0].toUpperCase() + p.slice(1);
        return /[.!?]$/.test(text) ? text : `${text}.`;
      });
  }
  const meetings = (n: number) => `${n} ${n === 1 ? "meeting" : "meetings"}`;
  // The operator's "2026-06-01" as a date in the reader's language.
  function day(value: string): string {
    const at = Date.parse(`${value}T00:00:00Z`);
    return Number.isNaN(at) ? value : dateFormat({ day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }).format(at);
  }

  $: counts = status?.counts ?? {};
  $: waiting = (counts.queued ?? 0) + (counts.running ?? 0);
  $: notChecked = counts.unavailable ?? 0;
  // The operator lists the newest blocked meetings only; the count has them all.
  $: blockedTotal = Math.max(counts.blocked ?? 0, status?.blocked.length ?? 0);
  $: blockedMore = blockedTotal - Math.min(status?.blocked.length ?? 0, BLOCKED_SHOWN);
  // Blocked meetings could not be checked either, as the viewer's coverage
  // line counts them; "blocked" names only the state Retry below acts on.
  $: reasons = [...new Set([...Object.keys(status?.unavailable ?? {}).map(reasonText), ...(blockedTotal ? ["checking failed"] : [])])].join(", ");
  $: countLine = [
    `Checked ${meetings(counts.done ?? 0)}`,
    waiting && `${meetings(waiting)} waiting`,
    (notChecked || blockedTotal) && `${meetings(notChecked + blockedTotal)} could not be checked${reasons ? ` (${reasons})` : ""}`,
  ].filter(Boolean).join(" · ") + ".";
  // Why nothing is checked now: the model (status.reason), or else a wait of
  // the whole worker after the archive or the definitions failed. The
  // operator reports such a wait as worker.paused; the reason field may
  // carry it too.
  $: hold = status?.reason || (status?.worker.paused && WORKER_HOLDS[status.worker.paused] ? status.worker.paused : "");
  $: pausedText = !hold || !status ? ""
    : unsupported ? "Paused: this server's Cassini build cannot run the model."
    : hold === "model-fault" ? "Paused: the model's check failed. Check it again above."
    : hold === "model-unavailable" ? "Paused until the model is installed and checked."
    : WORKER_HOLDS[hold] ?? "";
  $: problems = workerProblems(status?.worker.lastError, pausedText ? hold : "");
  $: switchDisabled = busy || !status?.available || (!status.enabled && !status.ready);
</script>

{#if !hidden}
<OptionalModelCard {client} {inventory} {model} title="Topic suggestions" headingId="topic-suggestions-heading" progressLabel="Topic suggestions download progress" preview on:refresh>
  {#if unsupported}
    Cassini suggests topics for meetings from their transcripts with this model. It reads transcripts on the server's CPU; no text leaves the server.
  {:else}
    For Cassini to suggest topics for meetings from their transcripts, download this model. It reads transcripts on this server's CPU; no text leaves the server. Downloading it does not switch suggestions on.
  {/if}
  <div slot="after" class="topics-after">
    {#if status && !status.available}
      <p class="set-row-sub">Topic suggestions need Cassini running as a Nextcloud app.</p>
    {:else if status}
      <p class="set-row-sub">{$LL.viewer.topics.shared.preview_note()}</p>
      <label class="topics-switch">
        <input type="checkbox" class="toggle toggle-sm" checked={status.enabled} disabled={switchDisabled}
          on:change={(e) => toggle(e.currentTarget)} />
        <span>Suggest topics after each meeting</span>
      </label>
      {#if unsupported}
        <p class="set-row-sub">This server's Cassini build cannot run this model, so topic suggestions cannot work here. Only Cassini's amd64 (x86-64) build can run it.</p>
      {:else if !status.enabled && !status.ready}
        <p class="set-row-sub">Download the model and let its check pass first.</p>
      {/if}
      {#if status.enabled}
        {#if pausedText}<p class="set-row-sub topics-warn" role="status">{pausedText}</p>{/if}
        {#if problems.length}
          <div class="topics-problems" data-testid="topic-problems">
            <p class="set-row-sub topics-warn">{problems.length === 1 ? "A problem" : `${problems.length} problems`} while checking meetings:</p>
            <ul>{#each problems as problem}<li>{problem}</li>{/each}</ul>
          </div>
        {/if}
        <p class="set-row-sub" data-testid="topic-counts">
          {countLine}
          {#if status.backfillSince === "all"}Past meetings are included.{:else if status.backfillSince}Meetings recorded since {day(status.backfillSince)} are included.{:else}Use Check past meetings to include earlier recordings.{/if}
        </p>
        <div class="topics-backfill">
          <label>Recorded on or after <input type="date" class="input input-xs" bind:value={since} /></label>
          <label>How many <select class="select select-xs" bind:value={limit}>
            <option value={10}>The 10 most recent meetings not checked yet</option>
            <option value={0}>All matching meetings</option>
          </select></label>
          <button type="button" class="btn btn-xs" disabled={busy} on:click={backfill}>Check past meetings</button>
        </div>
        <p class="set-row-sub">Checking a meeting takes about {status.estimateSecondsPerMeeting} {status.estimateSecondsPerMeeting === 1 ? "second" : "seconds"} of this server's CPU.</p>
        <p class="set-row-sub">Open Needs review to find decisions, follow-ups, open questions and meeting phases. You can edit or retire the built-in topics in Manage tags → Topics.</p>
        {#if queuedNote}<p class="set-row-sub" role="status">{queuedNote}</p>{/if}
        {#if status.vectorsBytes > 0}<p class="set-row-sub">Topic suggestions use {modelSize(status.vectorsBytes)} of this server's storage.</p>{/if}
        {#if blockedTotal}
          <div class="topics-blocked">
            <p class="set-row-sub">{blockedTotal === 1 ? "1 meeting is blocked: checking it failed several times." : `${blockedTotal} meetings are blocked: checking them failed several times.`}</p>
            <ul>
              {#each status.blocked.slice(0, BLOCKED_SHOWN) as row}<li><code>{row.meeting}</code>: {row.error || row.reason}</li>{/each}
              {#if blockedMore}<li>and {blockedMore} more {blockedMore === 1 ? "meeting" : "meetings"}</li>{/if}
            </ul>
            <button type="button" class="btn btn-xs" disabled={busy} on:click={retry}>{blockedTotal === 1 ? "Retry" : `Retry all ${blockedTotal} meetings`}</button>
          </div>
        {/if}
      {/if}
    {:else if !loadError}
      <p class="set-row-sub" role="status">Loading the topic suggestions status…</p>
    {/if}
    {#if loadError}<p class="set-row-sub topics-warn" role="status">{status ? "Cannot refresh" : "Cannot read"} the topic suggestions status: {loadError}</p>{/if}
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
  /* As the panel marks a failed refresh of its models (.pipe-warn). */
  .topics-warn { color: var(--color-warning); }
</style>
