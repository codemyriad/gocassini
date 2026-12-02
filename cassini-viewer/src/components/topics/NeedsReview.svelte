<script lang="ts">
  // The review queue across the meetings the caller can read
  // (docs/topic-suggestions.md): suggestions grouped by topic, decided one at a
  // time or several at once. Keyboard, on a meeting's checkbox: arrows move
  // between meetings, Space selects, C confirms, R rejects.
  //
  // A decision takes its rows out of the list here, without asking for the
  // queue again: every page already shown, the scroll position and the
  // keyboard focus stay where the reviewer left them. What it did is said in
  // one status line above the list, with an Undo.
  import { createEventDispatcher, tick } from "svelte";

  import { AnnotationError } from "../../viewer/annotations";
  import type { MeetingCatalogEntry } from "../../viewer/catalog";
  import { formatMeetingStartShort } from "../../viewer/meetingTime";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { colorFor } from "../../viewer/tagPalette";
  import { COVERAGE_LIMITS, MAX_BATCH, TOPICS_PREVIEW_NOTE, coverageLine, newRequestId, queueWhy, type TopicQueue, type TopicQueueGroup, type TopicQueueItem } from "../../viewer/topics";
  import { formatClockTime } from "../../core/transcript";
  import TagChip from "../tags/TagChip.svelte";
  import CloseButton from "../ui/CloseButton.svelte";
  import PreviewBadge from "../ui/PreviewBadge.svelte";
  import { claimEscape, escapeClaimed } from "../ui/escapeClaim";
  import { focusLayer } from "../ui/focusLayer";

  export let open = false;
  // Without decideSuggestion a decision cannot be taken back here, and no
  // Undo is offered.
  export let provider: Pick<DataProvider, "loadReviewQueue" | "decideSuggestionBatch" | "decideSuggestion">;
  // Limit the queue to one room's meetings: a room key from the rail.
  export let room = "";
  export let roomLabel = "";
  // How many suggestions wait in the rooms other than `room`: what the empty
  // state offers to show.
  export let otherRooms = 0;
  // The caller's catalog, for the meeting an Undo is sent for.
  export let meetings: readonly MeetingCatalogEntry[] = [];

  const dispatch = createEventDispatcher<{ close: void; openMeeting: { meetingId: string; startMs?: number }; changed: void }>();

  // How many undos run at once, as the operator bounds a batch.
  const UNDO_PARALLEL = 4;

  // One decided meeting: the row as it was and where it stood in its topic,
  // which is what Undo puts back.
  interface Decided {
    tagId: string;
    at: number;
    item: TopicQueueItem;
    // Names this row's undo, so a retried Undo replays its first answer.
    requestId: string;
  }

  // A topic that has no rows left keeps its place in `groups`, empty: a later
  // page or an Undo fills it where it was. Only topics with rows are drawn.
  let queue: TopicQueue | null = null;
  let loading = false;
  // Counts the loads, so that the answer of one asked before the last is
  // dropped (another room, or Show all rooms, while a page was on its way).
  let loads = 0;
  // Whether the reviewer asked to see every room's suggestions rather than
  // the selected room's.
  let allRooms = false;
  let error = "";
  let busy = false;
  // Counts the openings and restarts of the list. A decision or an Undo
  // answered after the list was closed or started afresh landed on the
  // server all the same, but leaves alone the list, `busy` and the status
  // line, which belong to the newer list.
  let generation = 0;
  // Selected meeting ids per topic.
  let selected: Record<string, Set<string>> = {};
  // What the last decision or undo did, and what Undo would take back.
  let report: { text: string; label: string; undo: Decided[] } | null = null;
  // A batch keeps its request id until it is answered, so sending it again
  // after a lost answer replays that answer.
  const requestIds = new Map<string, string>();
  // Where the arrows go from the status line: the place of the row that was
  // last decided, counted over every row shown.
  let resumeAt = 0;
  let sheet: HTMLElement;
  let statusLine: HTMLElement;

  $: meetingById = new Map(meetings.map((meeting) => [meeting.id, meeting]));
  $: shown = (queue?.groups ?? []).filter((group) => group.items.length > 0);

  // Opening, or another room, starts afresh: nothing selected out of sight.
  $: if (open) reset(room);
  else forget();
  function reset(_room: string) {
    allRooms = false;
    restart();
  }
  // A closed sheet keeps no list and nothing is busy in it.
  function forget() {
    generation++;
    busy = false;
    queue = null;
    allRooms = false;
  }
  function restart() {
    generation++;
    busy = false;
    selected = {};
    report = null;
    queue = null;
    void load();
  }
  function showAllRooms() {
    allRooms = true;
    restart();
  }

  async function load(cursor = "") {
    if (!provider.loadReviewQueue) return;
    const asked = ++loads;
    loading = true;
    error = "";
    try {
      const page = await provider.loadReviewQueue({ room: (allRooms ? "" : room) || undefined, cursor: cursor || undefined });
      if (asked !== loads) return;
      if (page.enabled === false) {
        queue = null;
        error = "Topic suggestions are switched off.";
        return;
      }
      queue = cursor && queue ? merge(queue, page) : page;
    } catch {
      if (asked === loads) error = "The suggestions could not be loaded.";
    } finally {
      if (asked === loads) loading = false;
    }
  }

  function merge(current: TopicQueue, page: TopicQueue): TopicQueue {
    const groups = [...current.groups];
    for (const group of page.groups) {
      const at = groups.findIndex((g) => g.tagId === group.tagId);
      if (at >= 0) {
        const known = new Set(groups[at].items.map((item) => item.meetingId));
        groups[at] = { ...groups[at], total: group.total, items: [...groups[at].items, ...group.items.filter((item) => !known.has(item.meetingId))] };
      }
      else groups.push(group);
    }
    return { ...page, groups };
  }

  function toggle(tagId: string, meetingId: string) {
    const set = new Set(selected[tagId] ?? []);
    if (set.has(meetingId)) set.delete(meetingId);
    else if (set.size < MAX_BATCH) set.add(meetingId);
    selected = { ...selected, [tagId]: set };
  }

  const quoted = (text: string) => `“${text}”`;
  // One meeting is named, several are counted.
  const named = (rows: TopicQueueItem[]) => (rows.length === 1 ? quoted(rows[0].title) : `${rows.length} meetings`);
  // The meeting's start as the meeting list shows it, in the reader's zone;
  // what the operator sends (its start as an instant when it has one) only
  // for a meeting the catalog does not know.
  const shownDate = (item: TopicQueueItem) => formatMeetingStartShort(meetingById.get(item.meetingId) ?? { dateLabel: item.date, recordedAtUtc: item.recordedAtUtc });
  const entryFor = (item: TopicQueueItem): MeetingCatalogEntry => meetingById.get(item.meetingId) ?? { id: item.meetingId, title: item.title, dateLabel: item.date };

  const reviewRows = (tagId?: string) =>
    [...sheet.querySelectorAll<HTMLElement>("[data-review-row]")].filter((row) => tagId === undefined || row.dataset.tag === tagId);
  const focused = () => (sheet.getRootNode() as Document | ShadowRoot).activeElement as HTMLElement | null;

  // decide confirms or rejects one topic on the given meetings. `from` says
  // where it was asked: on a row, or for the selection in the topic's header.
  async function decide(group: TopicQueueGroup, meetingIds: string[], decision: "confirm" | "reject", from: "row" | "selection") {
    if (!provider.decideSuggestionBatch || busy || meetingIds.length === 0) return;
    const ids = meetingIds.slice(0, MAX_BATCH);
    const held = focused();
    const key = JSON.stringify([group.tagId, decision, ids]);
    const requestId = requestIds.get(key) ?? newRequestId();
    requestIds.set(key, requestId);
    const asked = generation;
    busy = true;
    try {
      const { results } = await provider.decideSuggestionBatch({ requestId, tagId: group.tagId, meetingIds: ids, decision });
      requestIds.delete(key);
      const current = queue?.groups.find((g) => g.tagId === group.tagId);
      if (asked !== generation || !queue || !current) {
        // The list this was asked from is gone, but what was decided is
        // still news for the rail and the meeting list.
        if (results.some((result) => result.status === "confirmed" || result.status === "rejected")) dispatch("changed");
        return;
      }
      const answers = new Map(results.map((result) => [result.meetingId, result]));
      // Decided now; decided by someone else meanwhile; no longer the
      // caller's to read; blocked by old tags; failed for now.
      const done: Decided[] = [];
      const gone: TopicQueueItem[] = [];
      const missing: TopicQueueItem[] = [];
      const unresolved: TopicQueueItem[] = [];
      const failed: TopicQueueItem[] = [];
      let retired = false;
      current.items.forEach((item, at) => {
        const answer = answers.get(item.meetingId);
        if (!answer) return;
        if (answer.status === "confirmed" || answer.status === "rejected") done.push({ tagId: group.tagId, at, item, requestId: newRequestId() });
        else if (answer.status !== "error") missing.push(item);
        else if (answer.error === "already-decided" || answer.error === "not-pending") gone.push(item);
        else if (answer.error === "topic-retired") retired = true;
        else if (answer.error === "marks-unresolved") unresolved.push(item);
        else failed.push(item);
      });

      const parts: string[] = [];
      if (done.length) {
        const rows = done.map((row) => row.item);
        parts.push(decision === "confirm" ? `Confirmed ${quoted(group.label)} on ${named(rows)}.` : `${quoted(group.label)} will not be suggested for ${named(rows)}.`);
      }
      if (retired) parts.push(`${quoted(group.label)} was retired meanwhile, so it is no longer suggested.`);
      if (gone.length) parts.push(`${named(gone)} ${gone.length === 1 ? "was" : "were"} already decided by someone else.`);
      if (missing.length) parts.push(`${named(missing)} ${missing.length === 1 ? "is" : "are"} no longer available to you.`);
      if (unresolved.length) parts.push(`${named(unresolved)} ${unresolved.length === 1 ? "has" : "have"} old tags that need attention first.`);
      if (failed.length) parts.push(`${named(failed)} could not be changed. Try again.`);
      report = { text: parts.join(" "), label: group.label, undo: provider.decideSuggestion ? done : [] };

      // Whatever is no longer waiting leaves the list and the selection;
      // what failed stays, selected as it was.
      const left = new Set([...done.map((row) => row.item), ...gone, ...missing].map((item) => item.meetingId));
      if (left.size === 0 && !retired) {
        await restoreFocus(held);
        return;
      }
      const rows = reviewRows();
      const first = current.items.findIndex((item) => left.has(item.meetingId));
      resumeAt = Math.max(0, rows.indexOf(reviewRows(group.tagId)[Math.max(0, first)]));
      if (retired) {
        queue = { ...queue, total: Math.max(0, queue.total - current.total), groups: queue.groups.filter((g) => g.tagId !== group.tagId) };
      } else {
        const items = current.items.filter((item) => !left.has(item.meetingId));
        queue = {
          ...queue, total: Math.max(0, queue.total - left.size),
          groups: queue.groups.map((g) => (g.tagId === group.tagId ? { ...g, total: Math.max(items.length, g.total - left.size), items } : g)),
        };
      }
      const remaining = new Set(selected[group.tagId] ?? []);
      for (const id of left) remaining.delete(id);
      selected = { ...selected, [group.tagId]: retired ? new Set() : remaining };
      dispatch("changed");
      await tick();
      // After a row: the row that took its place in the same topic, or the one
      // before it. Never a row of another topic, where the same key would
      // decide something else. After a selection, and when the topic has no
      // rows left: the status line, where Undo is.
      const same = reviewRows(group.tagId);
      const next = from === "row" && !retired ? same[Math.min(first, same.length - 1)] : undefined;
      (next ?? statusLine).focus({ preventScroll: !next });
      // Rows of later pages take the place of a list decided to its end.
      if (!queue.groups.some((g) => g.items.length > 0) && queue.next) void load(queue.next);
    } catch {
      if (asked !== generation) return;
      report = { text: "That did not work. Try again.", label: group.label, undo: [] };
      await restoreFocus(held);
    } finally {
      if (asked === generation) busy = false;
    }
  }

  // The control that asked was disabled while the request ran; give it the
  // focus back when the list did not change under it.
  async function restoreFocus(held: HTMLElement | null) {
    busy = false;
    await tick();
    if (held?.isConnected && !held.matches(":disabled")) held.focus({ preventScroll: true });
  }

  // undo takes back the last decision, meeting by meeting, and puts back the
  // rows of those that are suggestions again.
  async function undo() {
    if (!report?.undo.length || !provider.decideSuggestion || !queue || busy) return;
    const { undo: rows, label } = report;
    const asked = generation;
    busy = true;
    const restored: Decided[] = [];
    const changed: Decided[] = [];
    const failed: Decided[] = [];
    let next = 0;
    const worker = async () => {
      while (next < rows.length) {
        const row = rows[next++];
        try {
          await provider.decideSuggestion!(entryFor(row.item), row.tagId, "undo", row.requestId);
          restored.push(row);
        } catch (e) {
          // The operator refuses what is no longer that decision; anything
          // else may work on a second try.
          (e instanceof AnnotationError && e.status === 409 ? changed : failed).push(row);
        }
      }
    };
    try {
      await Promise.all(Array.from({ length: Math.min(UNDO_PARALLEL, rows.length) }, worker));
    } finally {
      if (asked === generation) busy = false;
    }
    // Closed or started afresh meanwhile: the list loaded since already
    // holds what was put back; only the news is passed on.
    if (asked !== generation || !queue) {
      if (restored.length) dispatch("changed");
      return;
    }

    const groups = [...queue.groups];
    let back = 0;
    for (const row of restored.sort((a, b) => a.at - b.at)) {
      const at = groups.findIndex((g) => g.tagId === row.tagId);
      if (at < 0 || groups[at].items.some((item) => item.meetingId === row.item.meetingId)) continue;
      const items = [...groups[at].items];
      items.splice(Math.min(row.at, items.length), 0, row.item);
      groups[at] = { ...groups[at], total: groups[at].total + 1, items };
      back++;
    }
    queue = { ...queue, groups, total: queue.total + back };
    const items = (list: Decided[]) => list.map((row) => row.item);
    const parts: string[] = [];
    if (restored.length) parts.push(`Undone: ${quoted(label)} is suggested again for ${named(items(restored))}.`);
    if (changed.length) parts.push(`${named(items(changed))} changed again meanwhile and could not be undone.`);
    if (failed.length) parts.push(`${named(items(failed))} could not be undone. Try again.`);
    report = { text: parts.join(" "), label, undo: failed };
    if (restored.length) dispatch("changed");
    await tick();
    const row = restored[0] && reviewRows(restored[0].tagId).find((r) => r.dataset.meeting === restored[0].item.meetingId);
    (row ?? statusLine).focus({ preventScroll: !row });
  }

  async function onRowKey(event: KeyboardEvent, group: TopicQueueGroup, meetingId: string) {
    // Not a shortcut (Ctrl+C copies).
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    const key = event.key.toLowerCase();
    if (key === "arrowdown" || key === "arrowup") {
      event.preventDefault();
      const rows = reviewRows();
      rows[rows.indexOf(event.currentTarget as HTMLElement) + (key === "arrowdown" ? 1 : -1)]?.focus();
    } else if (key === "c" || key === "r") {
      event.preventDefault();
      // One press decides one meeting: a held key must not go on to decide
      // the rows that move up under it.
      if (!event.repeat) await decide(group, [meetingId], key === "c" ? "confirm" : "reject", "row");
    }
  }

  function onKeydown(event: KeyboardEvent) {
    if (event.key === "Escape" && !escapeClaimed(event)) {
      // Claimed, so the shell does not also act on it (closing the rail
      // drawer under the sheet).
      claimEscape(event);
      dispatch("close");
    } else if (event.target === statusLine && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
      // Back into the list, at the place the last decision left.
      event.preventDefault();
      const rows = reviewRows();
      (rows[Math.min(resumeAt - (event.key === "ArrowUp" ? 1 : 0), rows.length - 1)] ?? rows[0])?.focus();
    }
  }
</script>

{#if open}
  <button type="button" tabindex="-1" class="absolute inset-0 z-41 cursor-pointer bg-black/55 backdrop-blur-[3px]" aria-label="Close Needs review"
    on:click={() => dispatch("close")}></button>
  <div bind:this={sheet} use:focusLayer role="dialog" aria-modal="true" aria-labelledby="needs-review-title" tabindex="-1" on:keydown={onKeydown}
    class="absolute inset-y-0 right-0 z-42 flex w-[min(640px,100%)] flex-col border-base-300 bg-base-100 shadow-2xl min-[721px]:border-l max-[720px]:top-auto max-[720px]:h-[92%] max-[720px]:w-full max-[720px]:rounded-t-box max-[720px]:border-t">
    <header class="flex items-center gap-2.5 border-b border-base-300 px-5 pb-3 pt-4">
      <h2 id="needs-review-title" class="flex flex-1 items-center gap-2.5 text-[17px] font-semibold">
        Needs review{#if roomLabel && !allRooms}<span class="text-base-content/60"> · {roomLabel}</span>{/if} {#if queue}<span class="badge badge-outline badge-sm font-medium">{queue.total}</span>{/if} <PreviewBadge />
      </h2>
      <CloseButton label="Close" on:click={() => dispatch("close")} />
    </header>
    <!-- One line for every decision, outside the topics: a topic decided to
         its end takes its rows away, and what was done must not go with them.
         The live region is there before it has anything to say, so that what
         it says is announced. -->
    <div bind:this={statusLine} tabindex="-1" data-testid="review-status" class="review-status flex items-center gap-3 border-b border-base-300 px-5 py-2 text-sm" class:sr-only={!report}>
      <p role="status" class="min-w-0 flex-1">{report?.text ?? ""}</p>
      {#if report?.undo.length}
        <button type="button" class="btn btn-xs" disabled={busy} on:click={undo}>Undo</button>
      {/if}
    </div>
    <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 pb-8 pt-2">
      <p class="mb-1 text-xs text-base-content/70">{TOPICS_PREVIEW_NOTE}</p>
      {#if queue}
        <p class="text-xs text-base-content/70" data-testid="coverage-line">{coverageLine(queue.coverage)}</p>
        <p class="mt-0.5 text-xs text-base-content/50">{COVERAGE_LIMITS}</p>
        <!-- Of no use on the phone layout, where it costs two lines. -->
        <p class="mt-1 text-xs text-base-content/50 max-[720px]:hidden" data-testid="review-keys">Arrows move, Space selects, C confirms, R says “not this meeting”.</p>
      {/if}
      {#if error}<p class="mt-2 text-sm text-error" role="alert">{error}</p>{/if}
      {#if !queue && loading}
        <p class="py-6 text-sm text-base-content/60" data-testid="review-loading">Loading suggestions…</p>
      {/if}
      {#if queue && shown.length === 0 && !queue.next}
        <p class="py-6 text-sm text-base-content/60" data-testid="review-empty">
          {#if room && !allRooms && otherRooms > 0}
            Nothing to review in {roomLabel || "this room"}. {otherRooms === 1 ? "1 suggestion waits" : `${otherRooms} suggestions wait`} in other rooms.
            <button type="button" class="btn btn-xs ml-1" on:click={showAllRooms}>Show all rooms</button>
          {:else if queue.coverage.waiting}
            Meetings are waiting to be checked. Reopen Needs review after processing finishes.
          {:else if queue.coverage.visible === 0}
            No meetings to review here.
          {:else if queue.coverage.checked === 0 && queue.coverage.notChecked > 0}
            An administrator can check past meetings in Settings.
          {:else}
            Nothing to review. To try another topic, open Manage tags → Topics.
          {/if}
        </p>
      {/if}
      {#each shown as group (group.tagId)}
        {@const listed = new Set(group.items.map((item) => item.meetingId))}
        {@const chosen = [...(selected[group.tagId] ?? [])].filter((id) => listed.has(id))}
        {@const full = chosen.length >= MAX_BATCH}
        <div role="group" class="mt-4 grid gap-1" aria-label={`Suggested: ${group.label}`}>
          <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
            <h3 class="flex items-center gap-2">
              <TagChip suggested label={group.label} color={colorFor({ tagId: group.tagId, color: group.color ?? "" })} icon={group.icon ?? ""} />
              <span class="text-xs font-normal text-base-content/60">{group.total === 1 ? "1 meeting" : `${group.total} meetings`}</span>
            </h3>
            <!-- One piece, so that where the two do not fit beside the name
                 they go under it together. -->
            <div class="ml-auto flex gap-1">
              <button type="button" class="btn btn-xs" disabled={busy || chosen.length === 0} on:click={() => decide(group, chosen, "confirm", "selection")}>Confirm selected{chosen.length ? ` (${chosen.length})` : ""}</button>
              <button type="button" class="btn btn-ghost btn-xs" disabled={busy || chosen.length === 0} on:click={() => decide(group, chosen, "reject", "selection")}>Not these meetings</button>
            </div>
          </div>
          <label class="inline-flex w-fit items-center gap-2 px-2 text-xs">
            <input type="checkbox" class="checkbox checkbox-xs" disabled={busy}
              checked={chosen.length > 0 && chosen.length === Math.min(listed.size, MAX_BATCH)}
              indeterminate={chosen.length > 0 && chosen.length < Math.min(listed.size, MAX_BATCH)}
              on:change={(event) => selected = { ...selected, [group.tagId]: event.currentTarget.checked ? new Set([...listed].slice(0, MAX_BATCH)) : new Set() }} />
            {listed.size > MAX_BATCH ? `Select first ${MAX_BATCH} meetings` : "Select all shown meetings"}
          </label>
          {#if full}<p class="text-xs text-base-content/60">At most {MAX_BATCH} meetings at once.</p>{/if}
          <ul class="grid gap-0.5">
            {#each group.items as item (item.meetingId)}
              {@const picked = chosen.includes(item.meetingId)}
              <li class="review-row grid grid-cols-[auto_minmax(0,1fr)_auto] items-start gap-x-2 gap-y-1 rounded-box px-2 py-1.5 max-[720px]:grid-cols-[auto_minmax(0,1fr)]">
                <!-- The row's keys are the checkbox's: it is what has focus on
                     a row, and it says whether the meeting is selected. It
                     stays focusable when the selection is full, so the arrows
                     and C and R still reach its row. The label around it is
                     the larger target for a finger. -->
                <label class="-m-1 flex p-1">
                  <input type="checkbox" data-review-row data-tag={group.tagId} data-meeting={item.meetingId} class="checkbox checkbox-xs mt-0.5"
                    aria-label={`Select ${item.title} for ${group.label}`} aria-keyshortcuts="C R"
                    checked={picked} aria-disabled={full && !picked}
                    on:click={(event) => { if (full && !picked) event.preventDefault(); }}
                    on:change={() => toggle(group.tagId, item.meetingId)}
                    on:keydown={(event) => onRowKey(event, group, item.meetingId)} />
                </label>
                <div class="min-w-0">
                  <button type="button" class="link block max-w-full truncate text-left text-sm font-medium" title={item.title} on:click={() => dispatch("openMeeting", { meetingId: item.meetingId })}>{item.title}</button>
                  <p class="text-xs text-base-content/60">{[shownDate(item), item.room, queueWhy(item)].filter(Boolean).join(" · ")}</p>
                  {#if item.quote && item.quoteStartMs != null}
                    <button type="button" class="link text-xs tabular-nums" aria-label={`Open passage at ${formatClockTime(item.quoteStartMs)}`}
                      on:click={() => dispatch("openMeeting", { meetingId: item.meetingId, startMs: item.quoteStartMs })}>Passage at {formatClockTime(item.quoteStartMs)}</button>
                  {/if}
                  {#if item.quote}<q class="line-clamp-2 text-xs text-base-content/75">{item.quote}</q>{/if}
                </div>
                <!-- Under the text on the phone layout, where beside it they
                     would leave the title a few letters. -->
                <div class="flex gap-1 max-[720px]:col-start-2">
                  <button type="button" class="btn btn-xs max-[720px]:btn-sm" disabled={busy} aria-label={`Confirm ${group.label} on ${item.title}`} on:click={() => decide(group, [item.meetingId], "confirm", "row")}>Confirm</button>
                  <button type="button" class="btn btn-ghost btn-xs max-[720px]:btn-sm" disabled={busy} aria-label={`Not this meeting: ${group.label} on ${item.title}`} on:click={() => decide(group, [item.meetingId], "reject", "row")}>Not this meeting</button>
                </div>
              </li>
            {/each}
          </ul>
        </div>
      {/each}
      {#if queue?.next}
        <button type="button" class="btn btn-sm mt-4" disabled={loading} on:click={() => load(queue?.next)}>Show more</button>
      {/if}
    </div>
  </div>
{/if}

<style>
  /* Focus is on the row's checkbox; the whole row shows it. */
  .review-row:has([data-review-row]:focus-visible) {
    outline: 2px solid color-mix(in oklch, var(--color-base-content) 40%, transparent);
  }
  .review-row:hover {
    background: color-mix(in oklch, var(--color-base-content) 4%, transparent);
  }
  .review-status:focus-visible {
    outline: 2px solid color-mix(in oklch, var(--color-base-content) 40%, transparent);
    outline-offset: -2px;
  }
</style>
