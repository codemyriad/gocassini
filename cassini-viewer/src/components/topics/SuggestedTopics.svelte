<script lang="ts">
  // Suggested topics on the meeting page (docs/topic-suggestions.md): after
  // the meeting's tags, the topics Cassini suggests from its transcript. A
  // person confirms one (it becomes an ordinary tag, credited to them) or says
  // "Not this meeting"; either can be undone from the message that follows,
  // and from "Decided for this meeting" later. Nothing is shown where the
  // provider has no topics.
  import { createEventDispatcher, onDestroy, tick } from "svelte";
  import { ChevronDown } from "@lucide/svelte";

  import { AnnotationError, labelKey, type AnnotationResult } from "../../viewer/annotations";
  import type { DataProvider, MeetingCatalogEntry } from "../../viewer/dataProvider";
  import { colorFor } from "../../viewer/tagPalette";
  import { meetingNote, newRequestId, topicRefusal, type MeetingSuggestions, type TopicDecided, type TopicDecision, type TopicPassageRange, type TopicSuggestion } from "../../viewer/topics";
  import TagChip from "../tags/TagChip.svelte";
  import PreviewBadge from "../ui/PreviewBadge.svelte";
  import SuggestionPopover from "./SuggestionPopover.svelte";

  export let entry: MeetingCatalogEntry;
  export let provider: Pick<DataProvider, "loadMeetingSuggestions" | "decideSuggestion">;
  export let quote: (startMs: number, endMs: number) => string = () => "";
  export let seek: (ms: number) => void = () => {};
  // How long the Undo message stays once nobody points at it or has focus in it.
  export let toastMs = 8000;
  // The meeting's annotation revision: when its marks change (old marks
  // sorted out, a tag removed), what can be confirmed or reopened changes.
  export let marksRevision: number | null = null;
  // The tags with a mark on this meeting, or null where that is not known.
  export let carried: readonly { id: string; label: string }[] | null = null;

  const dispatch = createEventDispatcher<{ evidence: { startMs: number; endMs: number }[]; annotations: AnnotationResult }>();

  // More suggestions than this stay behind "Show N more suggestions".
  const CHIP_LIMIT = 10;

  let view: MeetingSuggestions | null = null;
  let loadedFor = "";
  let loads = 0;
  // The last read failed and `view` is the answer before it.
  let stale = false;
  let open: { suggestion: TopicSuggestion; anchor: HTMLElement } | null = null;
  // The suggestion whose passages are drawn in the transcript: the one opened
  // last. It outlives its popover, so the passages are still marked when a
  // timestamp, or a click on the transcript, takes the reader to them.
  let shown: TopicSuggestion | null = null;
  let escaped = false;
  let every = false;
  let draft: { tagId: string; omitted: string[] } | null = null;
  let busy = false;
  let error: { tagId: string; text: string } | null = null;
  let toast: { text: string; tagId: string; label: string; entry: MeetingCatalogEntry } | null = null;
  let toastTimer: ReturnType<typeof setTimeout> | undefined;
  let group: HTMLElement | undefined;
  let toastEl: HTMLElement | undefined;
  // One request id per (topic, decision) attempt, kept across a retry.
  const requestIds = new Map<string, string>();

  $: if (entry.id !== loadedFor) switchTo(entry);
  // Reload when the meeting's marks change under us. A revision that comes
  // with another meeting is no change: the load for that meeting covers it.
  // Nor is one a decision of ours made, while that decision's own reload is
  // to come. The revision the meeting's marks first arrive with, while its
  // suggestions load, is covered by that read. A later change during a read
  // is not: the read was asked before it, so one more read follows it.
  let seenRevision = marksRevision;
  let revisionOf = entry.id;
  let reloadDue = false;
  // The meeting a read is on its way for, or "".
  let loadingFor = "";
  // The marks changed while that read was on its way.
  let changedDuringLoad = false;
  $: noteRevision(entry.id, marksRevision);
  function noteRevision(id: string, revision: number | null) {
    const first = seenRevision === null;
    const changed = id === revisionOf && revision !== null && revision !== seenRevision;
    seenRevision = revision;
    revisionOf = id;
    if (!changed || busy || reloadDue) return;
    if (loadingFor !== id) void load(entry);
    else if (!first) changedDuringLoad = true;
  }

  // Another meeting: nothing of the last one may act on this one.
  function switchTo(meeting: MeetingCatalogEntry) {
    clearTimeout(toastTimer);
    toast = null;
    error = null;
    requestIds.clear();
    draft = null;
    view = null;
    shown = null;
    every = false;
    void load(meeting);
  }
  $: dispatch("evidence", shown ? shown.evidence.map(({ startMs, endMs }) => ({ startMs, endMs })) : []);
  onDestroy(() => clearTimeout(toastTimer));

  async function load(meeting: MeetingCatalogEntry) {
    loadedFor = meeting.id;
    const turn = ++loads;
    loadingFor = meeting.id;
    changedDuringLoad = false;
    open = null;
    try {
      const next = (await provider.loadMeetingSuggestions?.(meeting)) ?? null;
      if (turn !== loads) return;
      view = next;
      stale = false;
      const drawn = shown?.tagId;
      if (drawn) shown = next?.suggestions?.find((s) => s.tagId === drawn) ?? null;
    } catch {
      // What was decided, and the way to undo it, do not go with one failed
      // read: the last answer stays, marked as possibly out of date. A first
      // read that fails shows nothing, as a server without topics does.
      if (turn === loads) stale = view !== null;
    } finally {
      if (turn === loads) {
        loadingFor = "";
        if (changedDuringLoad && meeting.id === entry.id) void load(meeting);
      }
    }
  }

  // The view as a decision leaves it, so it is right even when the read that
  // follows fails. A topic that is pending again comes back with that read.
  function settle(tagId: string, label: string, decision: TopicDecision) {
    if (!view) return;
    const others = (view.decided ?? []).filter((d) => d.tagId !== tagId);
    if (decision === "undo" || decision === "reopen") {
      view = { ...view, decided: others };
      return;
    }
    const verdict = decision === "reject" ? "rejected" : "confirmed";
    view = {
      ...view,
      suggestions: (view.suggestions ?? []).filter((s) => s.tagId !== tagId),
      decided: [{ tagId, label, verdict, source: "review", at: new Date().toISOString() }, ...others],
    };
  }

  const focused = () => (group?.getRootNode() as Document | ShadowRoot | undefined)?.activeElement ?? null;
  const focusLost = () => {
    const active = focused();
    return !active || active === document.body;
  };

  async function decide(meeting: MeetingCatalogEntry, tagId: string, label: string, decision: TopicDecision, passages?: TopicPassageRange[]) {
    if (!provider.decideSuggestion || busy) return;
    // A decision made from here takes its own control away: the popover
    // closes, the chip or the row goes. Focus then moves on with the reader.
    const fromHere = !!group?.contains(focused());
    busy = true;
    error = null;
    const key = JSON.stringify([tagId, decision, passages]);
    const requestId = requestIds.get(key) ?? newRequestId();
    requestIds.set(key, requestId);
    let ok = false;
    // The message this decision put up, if any: only that one takes the focus.
    let said: typeof toast = null;
    try {
      const result = await provider.decideSuggestion(meeting, tagId, decision, requestId, passages);
      requestIds.delete(key);
      // The answer belongs to the meeting it was asked for.
      if (meeting.id !== entry.id) return;
      ok = reloadDue = true;
      if (result.annotations) dispatch("annotations", result.annotations);
      open = null;
      draft = null;
      if (shown?.tagId === tagId) shown = null;
      settle(tagId, label, decision);
      if (decision === "confirm") said = showToast(`Confirmed “${label}”.`, tagId, label);
      else if (passages) said = showToast(`Tagged ${passages.length} ${passages.length === 1 ? "passage" : "passages"} with “${label}”.`, tagId, label);
      else if (decision === "reject") said = showToast(`“${label}” won't be suggested for this meeting.`, tagId, label);
      // Taken back: its own Undo has nothing left to undo; another topic's stays.
      else if (toast?.tagId === tagId) toast = null;
    } catch (e) {
      if (meeting.id !== entry.id) return;
      const refusal = e instanceof AnnotationError ? e : null;
      const code = refusal?.code ?? "";
      const text = code === "evidence-changed" ? "The suggested passages changed. Open the topic to review them again." : code === "marks-unresolved"
        ? "This meeting's old tags need attention before a topic can be confirmed."
        : code === "already-decided" || code === "not-pending"
          ? "Someone decided this meanwhile."
          : code === "confirmed"
            ? `“${label}” is still a tag on this meeting. Remove the tag first.`
            : code === "topic-retired"
              ? `“${label}” has been retired, so it is no longer suggested.`
              : code === "disabled"
                ? topicRefusal(refusal, label, "")
                : "That did not work. Try again.";
      error = { tagId, text };
      if (decision === "undo") said = showToast(`The change to “${label}” could not be undone.`, tagId, label);
      // What was refused for good: the suggestions are read again, and show
      // what changed (a retired topic's chip goes; switched off, they all do).
      if (["evidence-changed", "already-decided", "not-pending", "confirmed", "topic-retired", "disabled"].includes(code)) {
        draft = null;
        requestIds.delete(key);
        ok = reloadDue = true;
      }
    } finally {
      busy = false;
    }
    if (meeting.id !== entry.id) {
      reloadDue = false;
      return;
    }
    // An older message still on screen is left alone: a failed decision keeps
    // the focus in its popover, beside the error that explains it.
    if (fromHere && said && toast === said) {
      await tick();
      toastEl?.focus({ preventScroll: true });
    }
    reloadDue = false;
    if (ok) await load(meeting);
    if (!fromHere || meeting.id !== entry.id) return;
    await tick();
    if (focusLost()) (chipOf(tagId) ?? group)?.focus({ preventScroll: true });
  }

  const chipOf = (tagId: string) => [...(group?.querySelectorAll<HTMLElement>("[data-topic]") ?? [])].find((chip) => chip.dataset.topic === tagId);

  function showToast(text: string, tagId: string, label: string) {
    toast = { text, tagId, label, entry };
    startToastTimer();
    return toast;
  }

  function startToastTimer() {
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => (toast = null), toastMs);
  }

  // The message waits while the pointer is over it or focus is inside it, so
  // Undo is never taken from under someone reaching for it.
  function holdToast() {
    clearTimeout(toastTimer);
  }
  function releaseToast() {
    // After the event: a window that loses focus leaves it where it was.
    setTimeout(() => {
      if (!toast || !toastEl || toastEl.matches(":hover") || toastEl.contains(focused())) return;
      startToastTimer();
    });
  }

  function undo() {
    // One decision at a time: the message stays for when this one is through.
    if (!toast || toast.entry.id !== entry.id || busy) return;
    const { tagId, label, entry: meeting } = toast;
    clearTimeout(toastTimer);
    toast = null;
    void decide(meeting, tagId, label, "undo");
  }

  function toggle(suggestion: TopicSuggestion, anchor: HTMLElement) {
    if (open?.suggestion.tagId === suggestion.tagId) {
      open = null;
      shown = null;
      return;
    }
    error = null;
    escaped = false;
    open = { suggestion, anchor };
    shown = suggestion;
  }

  // Esc puts the suggestion away for good, passages included. A popover that
  // closes for another reason (a click on the transcript, focus moving on)
  // leaves them drawn.
  function closePopover() {
    if (error?.tagId === open?.suggestion.tagId) error = null;
    open = null;
    if (escaped) shown = null;
    escaped = false;
  }
  function watchEscape(node: HTMLElement) {
    const note = (event: KeyboardEvent) => {
      if (event.key === "Escape") escaped = open !== null;
    };
    node.addEventListener("keydown", note, true);
    return { destroy: () => node.removeEventListener("keydown", note, true) };
  }

  // What takes a decision back. A rejection is reopened. A confirm made in
  // review is undone, which removes the tag it wrote. A topic the meeting
  // carries for another reason can be reopened only once that tag is off the
  // meeting, so until then there is nothing to offer but saying so.
  function wayBack(d: TopicDecided, tags: typeof carried): "reopen" | "undo" | null {
    if (d.verdict === "rejected") return "reopen";
    const onMeeting = tags === null || tags.some((tag) => tag.id === d.tagId || labelKey(tag.label) === labelKey(d.label));
    if (!onMeeting) return "reopen";
    return d.source === "review" ? "undo" : null;
  }

  $: suggestions = view?.suggestions ?? [];
  $: chips = every ? suggestions : suggestions.slice(0, CHIP_LIMIT);
  $: hidden = suggestions.length - CHIP_LIMIT;
  $: decided = view?.decided ?? [];
  $: note = view?.enabled && suggestions.length === 0 ? meetingNote(view) : "";

  // Show fewer takes away the chips past the tenth, and with one of them its
  // popover and its passages: no chip would be left to put them away.
  function showMoreOrFewer() {
    every = !every;
    if (every) return;
    open = null;
    const kept = suggestions.slice(0, CHIP_LIMIT);
    if (shown && !kept.some((s) => s.tagId === shown?.tagId)) shown = null;
  }
</script>

{#if view?.enabled}
  <div bind:this={group} use:watchEscape class="suggested flex flex-wrap items-center gap-1.5 text-xs" role="group" tabindex="-1" aria-label="Suggested topics">
    {#if suggestions.length}
      <span class="text-base-content/60">Suggested</span>
      <PreviewBadge size="xs" />
      {#each chips as suggestion (suggestion.tagId)}
        <button type="button" class="suggested-chip" data-topic={suggestion.tagId} aria-haspopup="dialog" aria-expanded={open?.suggestion.tagId === suggestion.tagId}
          aria-label={`Suggested topic ${suggestion.label}`}
          on:click={(event) => toggle(suggestion, event.currentTarget)}>
          <TagChip suggested label={suggestion.label} color={colorFor({ tagId: suggestion.tagId, color: suggestion.color ?? "" })} icon={suggestion.icon ?? ""} />
        </button>
        <!-- Right after its chip, so Tab goes from the chip into it. Tab past
             its last control closes it; the next chip then follows. -->
        {#if open && open.suggestion.tagId === suggestion.tagId}
          {@const current = open}
          <SuggestionPopover suggestion={current.suggestion} anchor={current.anchor} {quote} {busy}
            validatedLanguage={!!view.validatedLanguage} confirmable={view.confirmable !== false}
            error={error?.tagId === suggestion.tagId ? error.text : ""}
            omitted={draft?.tagId === suggestion.tagId ? draft.omitted : null}
            on:select={(e) => (draft = e.detail === null ? null : { tagId: suggestion.tagId, omitted: e.detail })}
            on:tag={(e) => decide(entry, suggestion.tagId, suggestion.label, "confirm-passages", e.detail)}
            on:close={closePopover} on:seek={(e) => { open = null; seek(e.detail); }}
            on:confirm={() => decide(entry, suggestion.tagId, suggestion.label, "confirm")}
            on:reject={() => decide(entry, suggestion.tagId, suggestion.label, "reject")} />
        {/if}
      {/each}
      {#if suggestions.length > CHIP_LIMIT}
        <button type="button" class="link text-base-content/60" aria-expanded={every}
          on:click={showMoreOrFewer}>
          {every ? "Show fewer" : `Show ${hidden} more ${hidden === 1 ? "suggestion" : "suggestions"}`}
        </button>
      {/if}
    {:else if note || decided.length}
      <!-- Only beside something; a checked meeting with nothing to show stays empty. -->
      <PreviewBadge size="xs" />
    {/if}
    {#if note}<span class="text-base-content/60" role="note">{note}</span>{/if}
    {#if decided.length}
      <details class="decided">
        <summary class="inline-flex cursor-pointer items-center gap-0.5 text-base-content/60">Decided for this meeting ({decided.length})<ChevronDown size={12} aria-hidden="true" /></summary>
        <ul class="mt-1 grid gap-1">
          {#each decided as d (d.tagId)}
            {@const back = wayBack(d, carried)}
            <li class="flex flex-wrap items-center gap-x-2">
              <span>{d.label}</span>
              <span class="text-base-content/60">{d.verdict === "confirmed" ? (d.source === "direct" ? "already tagged" : "confirmed") : "not this meeting"}</span>
              {#if back === "reopen"}
                <button type="button" class="link" aria-label={`Reopen “${d.label}”`} disabled={busy} on:click={() => decide(entry, d.tagId, d.label, "reopen")}>Reopen</button>
              {:else if back === "undo"}
                <button type="button" class="link" aria-label={`Undo confirming “${d.label}”`} disabled={busy} on:click={() => decide(entry, d.tagId, d.label, "undo")}>Undo</button>
              {:else}
                <span class="text-base-content/60">Remove the tag to reopen</span>
              {/if}
            </li>
          {/each}
        </ul>
      </details>
    {/if}
    {#if stale}
      <span class="problem" role="status">Suggestions could not be refreshed. <button type="button" class="link font-medium" on:click={() => load(entry)}>Retry</button></span>
    {/if}
    {#if error && error.tagId !== open?.suggestion.tagId}<span class="problem" role="alert">{error.text}</span>{/if}
    {#if toast}
      {@const said = toast}
      <span bind:this={toastEl} class="toast-inline" role="status" tabindex="-1"
        on:pointerenter={holdToast} on:pointerleave={releaseToast} on:focusin={holdToast} on:focusout={releaseToast}>{said.text} <button type="button" class="link font-medium" aria-disabled={busy} on:click={undo}>Undo</button></span>
    {/if}
  </div>
{:else if view && error}
  <!-- Switched off while a decision was sent: the suggestions are gone, and
       this says why. -->
  <p class="problem text-xs" role="alert">{error.text}</p>
{/if}

<style>
  .suggested:focus {
    outline: none;
  }
  .suggested-chip {
    display: inline-flex;
    cursor: pointer;
  }
  /* The open list takes a row of its own, under the chips. */
  .decided[open] {
    flex-basis: 100%;
  }
  .toast-inline {
    padding: 2px 8px;
    border-radius: 6px;
    background: color-mix(in oklch, var(--color-base-content) 8%, transparent);
  }
  /* In the text colour with an error-coloured rule: the theme's error colour
     is too pale to read as small text on a light surface. */
  .problem {
    padding-left: 6px;
    color: var(--color-base-content);
    border-left: 3px solid var(--color-error);
  }
</style>
