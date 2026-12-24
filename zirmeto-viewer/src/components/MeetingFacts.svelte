<script lang="ts">
  import { LL, dateFormat } from "../i18n";
  import { tick } from "svelte";
  import { get } from "svelte/store";
  import { slide } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { Calendar, Check, ChevronRight, Clock, Copy, MessageSquare, Users } from "@lucide/svelte";

  import { formatClockTime } from "../core/transcript";
  import { countPeople, type SpeakerGroup, type VoiceSample } from "../core/speakers";
  import { peopleCountText } from "../viewer/speakerEdits";
  import {
    formatMeetingStartDay,
    formatMeetingStartWithDay,
    hasMeetingStart,
    type MeetingTimeSource,
  } from "../viewer/meetingTime";
  import { popover } from "./tags/popover";
  import PeoplePanel from "./speakers/PeoplePanel.svelte";
  import type { SpeakersSession } from "./speakers/session";
  import type { ArtifactRecordingFacts, ArtifactTimingPrecision } from "../viewer/loadArtifact";

  // When the meeting started: the instant when known, else the legacy label
  // (meetingTime.ts decides which, and in which clock).
  export let start: MeetingTimeSource | null = null;
  export let room: string | null = null;
  export let durationMs = 0;
  // The meeting's devices with any voices separated from them (groupSpeakers).
  export let speakerGroups: SpeakerGroup[] = [];
  // Present only where speakers can be changed (MeetingView decides).
  export let speakerSession: SpeakersSession | null = null;
  export let voiceSamples: ReadonlyMap<string, VoiceSample> = new Map();
  export let playingSampleId: string | null = null;
  // Whether the meeting has a summary, and what rewriting it would cost, for
  // the People panel's choice at Save (D-814).
  export let hasSummary = false;
  export let summaryCost: string | null = null;
  export let transcriptStyle: "clean" | "verbatim" | undefined = undefined;
  export let recording: ArtifactRecordingFacts | null = null;
  export let timing: ArtifactTimingPrecision | null = null;

  let open = false;
  let anchor: HTMLButtonElement;
  let panel: HTMLDivElement;

  $: dated = hasMeetingStart(start);
  // The meeting's people are the same whichever transcript is shown, so the
  // header counts what the People panel lists.
  $: people = countPeople(speakerGroups);
  $: hasAny = dated || Boolean(room) || durationMs > 0 || people.voices > 0;
  $: peopleTitle = peopleCountText(people);
  $: transcribed = formatProcessed(recording?.processedAtUtc ?? null);
  $: model = recording?.model ?? "";
  $: size = [
    recording?.words != null ? countText(recording.words, "words") : "",
    recording?.passages != null ? countText(recording.passages, "passages") : "",
  ].filter(Boolean).join(" · ");
  $: roughTiming = timing && timing.level !== "word" ? timing : null;
  $: meetingId = recording?.meetingId ?? "";
  $: hasAbout = Boolean(transcriptStyle || transcribed || model || size || roughTiming || meetingId);

  let aboutOpen = false;
  let copied = false;
  let copiedTimer: ReturnType<typeof setTimeout> | undefined;

  const PROCESSED_OPTIONS: Intl.DateTimeFormatOptions = {
    day: "numeric",
    month: "short",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  };

  function formatProcessed(iso: string | null): string {
    if (!iso) return "";
    const date = new Date(iso);
    return Number.isNaN(date.getTime()) ? "" : dateFormat(PROCESSED_OPTIONS).format(date);
  }

  function countText(n: number, what: "words" | "passages"): string {
    const t = get(LL).viewer.meeting.facts;
    return what === "words" ? t.words({ count: n }) : t.passages({ count: n });
  }

  function shortId(id: string): string {
    return id.length > 16 ? `${id.slice(0, 8)}…${id.slice(-4)}` : id;
  }

  async function copyId() {
    try {
      await navigator.clipboard.writeText(meetingId);
      copied = true;
      clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => (copied = false), 1500);
    } catch {
      copied = false;
    }
  }

  async function toggle() {
    open = !open;
    if (open) {
      await tick();
      panel?.focus({ preventScroll: true });
    }
  }
</script>

{#if hasAny}
  <button
    bind:this={anchor}
    type="button"
    class="mf-chip"
    aria-haspopup="dialog"
    aria-expanded={open}
    aria-label={$LL.viewer.meeting.facts.chip_label()}
    on:click={toggle}
  >
    {#if dated}
      <span class="mf-chip-part">
        <Calendar size={12} aria-hidden="true" />
        {formatMeetingStartDay(start)}
      </span>
    {:else if room}
      <span class="mf-chip-part min-w-0">
        <MessageSquare size={12} aria-hidden="true" />
        <span class="truncate">{room}</span>
      </span>
    {:else if durationMs > 0}
      <span class="mf-chip-part tabular-nums">
        <Clock size={12} aria-hidden="true" />
        {formatClockTime(durationMs)}
      </span>
    {/if}
    {#if people.voices > 0}
      <span class="mf-chip-part tabular-nums" title={peopleTitle}>
        <Users size={12} aria-hidden="true" />
        {people.voices}
      </span>
    {/if}
  </button>

  {#if open}
    <div
      bind:this={panel}
      use:popover={{ anchor, close: () => (open = false) }}
      class="tag-popover mf-panel"
      class:mf-wide={speakerSession !== null}
      role="dialog"
      aria-label={$LL.viewer.meeting.facts.panel_label()}
      tabindex="-1"
    >
      {#if dated || room || durationMs > 0}
        <dl class="mf-facts">
          {#if dated}
            <div class="mf-fact">
              <dt><Calendar size={14} aria-hidden="true" /><span class="sr-only">{$LL.viewer.meeting.facts.date()}</span></dt>
              <dd>{formatMeetingStartWithDay(start)}</dd>
            </div>
          {/if}
          {#if durationMs > 0}
            <div class="mf-fact">
              <dt><Clock size={14} aria-hidden="true" /><span class="sr-only">{$LL.viewer.meeting.facts.duration()}</span></dt>
              <dd class="tabular-nums">{formatClockTime(durationMs)}</dd>
            </div>
          {/if}
          {#if room}
            <div class="mf-fact">
              <dt><MessageSquare size={14} aria-hidden="true" /><span class="sr-only">{$LL.viewer.meeting.facts.room()}</span></dt>
              <dd class="truncate">{room}</dd>
            </div>
          {/if}
        </dl>
      {/if}
      {#if people.voices > 0}
        <PeoplePanel
          groups={speakerGroups}
          session={speakerSession}
          samples={voiceSamples}
          {playingSampleId}
          {hasSummary}
          {summaryCost}
          on:sample
          on:stopSample
          on:reload
        />
      {/if}
      {#if hasAbout}
        <div class="mf-about" class:open={aboutOpen}>
          <button
            type="button"
            class="mf-about-toggle"
            aria-expanded={aboutOpen}
            aria-controls="mf-about-rows"
            on:click={() => (aboutOpen = !aboutOpen)}
          >
            <span class="mf-about-label">{$LL.viewer.meeting.facts.about()}</span>
            <ChevronRight size={14} class="mf-about-caret" aria-hidden="true" />
          </button>
          {#if aboutOpen}
            <dl id="mf-about-rows" class="mf-about-rows" transition:slide={{ duration: 180, easing: cubicOut }}>
              {#if transcribed}
                <dt>{$LL.viewer.meeting.facts.transcribed()}</dt>
                <dd>{transcribed}</dd>
              {/if}
              {#if model}
                <dt>{$LL.viewer.meeting.facts.model()}</dt>
                <dd>{model}</dd>
              {/if}
              {#if transcriptStyle}
                <dt>{$LL.common.transcriptStyle.label()}</dt>
                <dd>{$LL.common.transcriptStyle[transcriptStyle]()}</dd>
              {/if}
              {#if size}
                <dt>{$LL.viewer.meeting.facts.size()}</dt>
                <dd class="tabular-nums">{size}</dd>
              {/if}
              {#if roughTiming}
                <dt>{$LL.viewer.meeting.facts.timing()}</dt>
                <dd title={roughTiming.detail}>{roughTiming.label}</dd>
              {/if}
              {#if meetingId}
                <dt>{$LL.viewer.meeting.facts.id()}</dt>
                <dd class="mf-id">
                  <code title={meetingId}>{shortId(meetingId)}</code>
                  <button type="button" class="mf-copy" aria-label={copied ? $LL.viewer.meeting.facts.id_copied() : $LL.viewer.meeting.facts.copy_id()} title={copied ? $LL.common.status.copied() : $LL.viewer.meeting.facts.copy_id()} on:click={copyId}>
                    {#if copied}<Check size={12} aria-hidden="true" />{:else}<Copy size={12} aria-hidden="true" />{/if}
                  </button>
                </dd>
              {/if}
            </dl>
          {/if}
        </div>
      {/if}
    </div>
  {/if}
{/if}

<style>
  .mf-chip {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 9px;
    max-width: 100%;
    margin-right: 6px;
    min-width: 0;
    box-sizing: border-box;
    height: 24px;
    padding: 0 8px;
    border: 1px solid var(--color-base-300);
    border-radius: 5px;
    font-size: 12px;
    font-weight: 550;
    line-height: 1;
    white-space: nowrap;
    color: color-mix(in oklch, var(--color-base-content) 75%, var(--color-base-200));
    cursor: pointer;
    transition:
      background-color 150ms ease,
      color 150ms ease;
  }
  .mf-chip:hover,
  .mf-chip[aria-expanded="true"] {
    background-color: color-mix(in oklch, var(--color-base-content) 8%, transparent);
    color: var(--color-base-content);
  }
  .mf-chip:focus-visible {
    outline: 2px solid var(--color-primary);
    outline-offset: 2px;
  }
  .mf-chip-part {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .mf-panel {
    display: flex;
    flex-direction: column;
    width: min(300px, calc(100vw - 16px));
    max-height: min(520px, calc(100vh - 16px));
    overflow-y: auto;
    overscroll-behavior: contain;
    font-size: 13px;
    --mf-strong: var(--color-base-content);
    --mf-muted: color-mix(in oklch, var(--color-base-content) 60%, transparent);
    --mf-tint: color-mix(in oklch, var(--color-base-content) 10%, transparent);
    color: var(--mf-strong);
  }
  /* Room for a name field beside each voice. */
  .mf-panel.mf-wide {
    width: min(360px, calc(100vw - 16px));
  }
  .mf-panel:focus {
    outline: none;
  }

  .mf-facts {
    flex: none;
    display: grid;
    gap: 6px;
    margin: 0;
    padding: 10px 12px;
  }
  .mf-fact {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }
  .mf-fact dt {
    flex: none;
    display: inline-flex;
    color: var(--mf-muted);
  }
  .mf-fact dd {
    margin: 0;
    min-width: 0;
  }

  /* The People section is its own component; it still sits under the facts
     on the same rule. */
  .mf-facts + :global(.mf-people) {
    border-top: 1px solid var(--color-base-300);
  }

  .mf-about {
    flex: none;
    border-top: 1px solid var(--color-base-300);
  }
  .mf-about-toggle {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 8px 12px;
    border: 0;
    background: none;
    font: inherit;
    font-size: 12px;
    font-weight: 600;
    text-align: left;
    color: var(--mf-muted);
    cursor: pointer;
    transition: color 150ms ease;
  }
  .mf-about-toggle:hover {
    color: var(--mf-strong);
  }
  .mf-about-toggle:focus-visible {
    outline: 2px solid var(--color-primary);
    outline-offset: -2px;
  }
  .mf-about :global(.mf-about-caret) {
    flex: none;
  }
  .mf-about-label {
    flex: 1;
  }
  .mf-about :global(.mf-about-caret) {
    transition: rotate 180ms ease;
  }
  .mf-about.open :global(.mf-about-caret) {
    rotate: 90deg;
  }
  .mf-about-rows {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: 6px 12px;
    margin: 0;
    padding: 0 12px 10px;
  }
  .mf-about-rows dt {
    font-size: 12px;
    line-height: 20px;
    color: var(--mf-muted);
  }
  .mf-about-rows dd {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
    line-height: 20px;
    color: var(--mf-strong);
  }
  .mf-id {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .mf-id code {
    font-size: 12px;
  }
  .mf-copy {
    display: inline-grid;
    flex: none;
    place-items: center;
    width: 20px;
    height: 20px;
    border: 0;
    border-radius: 5px;
    background: none;
    color: var(--mf-muted);
    cursor: pointer;
  }
  .mf-copy:hover {
    background-color: var(--mf-tint);
    color: var(--mf-strong);
  }
</style>
