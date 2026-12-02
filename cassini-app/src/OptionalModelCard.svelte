<script lang="ts">
  // An optional model as its own Settings card: voice separation and topic
  // suggestions. Neither is a step of transcription, and both always install
  // and run on the CPU, whatever transcribes. Download, check, cancel and
  // retry work like a speech model; the inventory is the one the transcript
  // step polls: this never fetches it, it acts and asks the panel to refresh
  // ("refresh"), so the row moves before the next poll. The default slot says
  // what the model is for.
  import { createEventDispatcher } from "svelte";
  import { LL } from "cassini-viewer/i18n";
  import type { OperatorClient } from "./operator/client";
  import type { SpeechModel, SpeechModelInventory } from "./operator/types";
  import PreviewBadge from "cassini-viewer/ui/PreviewBadge.svelte";
  import ModelStatusRow from "./ModelStatusRow.svelte";
  import { jobRunning, jobStepText, mebibytes, modelJob } from "./speechModels";
  export let client: OperatorClient | null = null;
  export let inventory: SpeechModelInventory | null = null;
  export let model: SpeechModel | undefined;
  export let title: string;
  export let headingId: string;
  // Names the download's progress bar.
  export let progressLabel: string;
  // Marks the card's feature as a preview beside its title.
  export let preview = false;
  const dispatch = createEventDispatcher<{ refresh: void }>();
  let busy = false;
  let error = "";
  $: job = modelJob(inventory, model, "cpu");
  $: running = jobRunning(job);
  $: unsupported = model?.runtime_supported === false;
  $: words = $LL.app.settings.model_download;
  // What both cards say alike; the dictionary keeps it with voice separation.
  $: t = $LL.app.settings.voice_separation;
  $: state = !model ? "" : running && job ? jobStepText(job)
    : model.ready ? words.ready()
    : unsupported ? t.state_unsupported()
    : model.installed ? t.state_installed()
    : job?.state === "cancelled" ? words.cancelled()
    : words.not_installed();
  async function act(kind: "install" | "cancel" | "retry") {
    if (!client || !model || busy) return;
    busy = true;
    error = "";
    try {
      if (kind === "install") await client.installSpeechModel(model.id, model.revision, "cpu");
      else if (job) await client.speechModelJobAction(job.id, kind);
      dispatch("refresh");
    } catch (e) { error = e instanceof Error ? e.message : String(e); }
    finally { busy = false; }
  }
</script>

{#if model}
  <section class="op-tint optional-card" aria-labelledby={headingId}>
    <div>
      <h2 id={headingId} class="set-row-name op-card-title">{title} <span class="optional">{t.optional()}</span> {#if preview}<PreviewBadge />{/if}</h2>
      <p class="set-row-sub"><slot /></p>
    </div>
    <ModelStatusRow name={model.name} size={mebibytes(model.download_bytes)} {state} quiet>
      <svelte:fragment slot="action">
        {#if running && job}
          <button type="button" class="btn btn-xs" disabled={busy} on:click={() => act("cancel")}>{$LL.common.action.cancel()}</button>
        {:else if !model.ready && !unsupported && (model.installed || inventory?.downloads_allowed)}
          <button type="button" class="btn btn-xs" disabled={busy} on:click={() => act(job ? "retry" : "install")}>{model.installed ? words.check() : job ? $LL.common.action.retry() : words.download()}</button>
        {/if}
      </svelte:fragment>
      {#if running && job && job.state === "downloading" && job.progress.total_bytes > 0}
        <progress max={job.progress.total_bytes} value={job.progress.completed_bytes} aria-label={progressLabel}></progress>
      {/if}
      {#if error || job?.error}<p class="model-error" role="status">{error || job?.error}</p>{/if}
    </ModelStatusRow>
    <slot name="after" />
  </section>
{/if}

<style>
  /* Same inset as the other settings cards (.pipe-step). */
  .optional-card { display: grid; gap: 12px; padding: 16px 18px 18px; }
  .optional { margin-left: 4px; font-size: 0.85em; font-weight: 400; color: color-mix(in oklch, var(--color-base-content) 60%, transparent); }
  progress { display: block; width: 100%; }
  /* The colour a speech model's row gives a failed download (SpeechModelCell). */
  .model-error { margin: 0; color: var(--color-warning); }
</style>
