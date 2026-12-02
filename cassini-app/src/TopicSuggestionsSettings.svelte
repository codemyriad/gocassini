<script lang="ts">
  // Topic suggestions in Settings (docs/proposals/automatic-tagging): the
  // optional model, the switch that runs it after each meeting, checking past
  // meetings, and what is waiting or blocked. Counts are work counts only;
  // what was suggested is never shown here. Until the preview is unlocked on
  // the server (`cassini-operator topics-preview on`) the operator lists no
  // model and answers 404 here, and there is no card at all.
  import { onDestroy } from "svelte";
  import { OperatorHttpError } from "./operator/client";
  import type { OperatorClient } from "./operator/client";
  import type { SpeechModelInventory, TopicSettingsStatus } from "./operator/types";
  import OptionalModelCard from "./OptionalModelCard.svelte";
  import { topicSuggestionsModel } from "./speechModels";
  import { TOPICS_PREVIEW_NOTE } from "cassini-viewer/topics";
  export let client: OperatorClient | null = null;
  export let inventory: SpeechModelInventory | null = null;
  // How often the counts refresh while the card is open.
  export let refreshMs = 10_000;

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

  async function load() {
    if (!client) return;
    // Only the newest answer counts: an older one can arrive after it.
    const turn = ++loads;
    try {
      const next = await client.getTopicSettings();
      if (turn !== loads) return;
      status = next;
      hidden = false;
      loadError = "";
    } catch (e) {
      if (turn !== loads) return;
      if (e instanceof OperatorHttpError && e.status === 404) {
        hidden = true;
        status = null;
        loadError = "";
        return;
      }
      loadError = message(e);
    }
  }

  async function run(action: (client: OperatorClient) => Promise<unknown>) {
    if (busy || !client) return;
    busy = true;
    actionError = "";
    queuedNote = "";
    try {
      await action(client);
    } catch (e) {
      actionError = message(e) || "The request failed.";
    }
    // Also after a refusal: what changed on the server is often why it refused.
    await load();
    busy = false;
  }

  async function toggle(input: HTMLInputElement) {
    await run((c) => c.putTopicSettings({ enabled: input.checked }));
    // The click moved the switch. Put it where the server has it, which is
    // not where the click left it when the change was refused.
    input.checked = !!status?.enabled;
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

  $: counts = status?.counts ?? {};
  $: waiting = (counts.queued ?? 0) + (counts.running ?? 0);
  $: notChecked = counts.unavailable ?? 0;
  $: countLine = [
    `Checked ${counts.done ?? 0}`,
    waiting && `${waiting} waiting`,
    notChecked && `${notChecked} could not be checked`,
    counts.blocked && `${counts.blocked} blocked`,
  ].filter(Boolean).join(" · ") + ".";
  $: pausedText = !status?.reason ? ""
    : unsupported ? "Paused: this server's Cassini build cannot run the model."
    : status.reason === "model-fault" ? "Paused: the model's check failed. Check it again above."
    : status.reason === "model-unavailable" ? "Paused until the model is installed and checked." : "";
  $: switchDisabled = busy || !status?.available || (!status.enabled && !status.ready);
</script>

{#if !hidden}
<OptionalModelCard {client} {inventory} {model} title="Topic suggestions" headingId="topic-suggestions-heading" progressLabel="Topic suggestions download progress" preview>
  {#if unsupported}
    Cassini suggests topics for meetings from their transcripts with this model. It reads transcripts on the server's CPU; no text leaves the server.
  {:else}
    For Cassini to suggest topics for meetings from their transcripts, download this model. It reads transcripts on this server's CPU; no text leaves the server. Downloading it does not switch suggestions on.
  {/if}
  <div slot="after" class="topics-after">
    {#if status && !status.available}
      <p class="set-row-sub">Topic suggestions need Cassini running as a Nextcloud app.</p>
    {:else if status}
      <p class="set-row-sub">{TOPICS_PREVIEW_NOTE}</p>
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
        <p class="set-row-sub" data-testid="topic-counts">
          {countLine}
          {#if status.backfillSince === "all"}Past meetings are included.{:else if status.backfillSince}Meetings since {status.backfillSince} are included.{:else}Use Check past meetings to include earlier recordings.{/if}
        </p>
        <div class="topics-backfill">
          <label>From <input type="date" class="input input-xs" bind:value={since} aria-label="Check meetings recorded on or after" /></label>
          <label>Batch <select class="select select-xs" bind:value={limit}>
            <option value={10}>Up to 10 meetings</option>
            <option value={0}>All matching meetings</option>
          </select></label>
          <button type="button" class="btn btn-xs" disabled={busy} on:click={backfill}>Check past meetings</button>
        </div>
        <p class="set-row-sub">Open Needs review to find decisions, follow-ups, open questions and meeting phases. You can edit or retire the starter topics in Manage tags → Topics.</p>
        {#if queuedNote}<p class="set-row-sub" role="status">{queuedNote}</p>{/if}
        {#if status.blocked.length}
          <div class="topics-blocked">
            <p class="set-row-sub">{status.blocked.length} {status.blocked.length === 1 ? "meeting" : "meetings"} could not be checked after several tries.</p>
            <ul>
              {#each status.blocked.slice(0, 5) as row}<li><code>{row.meeting}</code>: {row.error || row.reason}</li>{/each}
            </ul>
            <button type="button" class="btn btn-xs" disabled={busy} on:click={retry}>Retry</button>
          </div>
        {/if}
      {/if}
    {/if}
    {#if loadError}<p class="set-row-sub topics-warn" role="status">Cannot refresh the topic suggestions status: {loadError}</p>{/if}
    {#if actionError}<div class="err-box" role="alert">{actionError}</div>{/if}
  </div>
</OptionalModelCard>
{/if}

<style>
  .topics-after { display: grid; gap: 8px; }
  .topics-switch { display: flex; gap: 8px; align-items: center; font-weight: 500; }
  .topics-backfill { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
  .topics-backfill label { display: flex; gap: 6px; align-items: center; }
  .topics-blocked ul { margin: 4px 0 8px 1.2em; list-style: disc; font-size: 0.9em; }
  /* As the panel marks a failed refresh of its models (.pipe-warn). */
  .topics-warn { color: var(--color-warning); }
</style>
