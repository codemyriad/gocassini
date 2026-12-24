<script lang="ts">
  import { Pencil } from "@lucide/svelte";
  import { createEventDispatcher } from "svelte";
  import { fade } from "svelte/transition";
  import { LifeBuoy, Lock, Plug, Settings } from "@lucide/svelte";
  import { LL } from "../i18n";
  import type { RoomBucket } from "../viewer/rooms";
  import { isLastBrowseType, type BrowseType, type BrowseTypeFilter } from "../viewer/insights";
  import { matchTags, type VocabularyTag } from "../viewer/annotations";
  import type { TagMatch } from "../viewer/listTags";
  import { colorFor } from "../viewer/tagPalette";
  import TagChip from "./tags/TagChip.svelte";
  import PreviewBadge from "./ui/PreviewBadge.svelte";

  // The rooms nav (D-654), and under it the two kinds the list holds.
  //
  // Presentational: the shell owns which room is selected, which kinds are
  // showing, and derives every count here; this renders them and reports
  // clicks.
  //
  // Show lives here rather than over the list because both are narrowings of
  // the same archive and belong in the same column — which is what the design
  // prototype does. It was in the list header while `types` was list-local
  // state; the shell owns it now, and the counts ride down from the list,
  // because they have to answer "is there anything behind that box?" under the
  // CURRENT search as well as the current room.
  //
  // On narrow viewports it IS the drawer — parked off-canvas and slid in on
  // `open` — rather than there being a second, phone-shaped room list to keep
  // in step with this one.
  export let rooms: RoomBucket[] = [];
  export let editable = false;
  export let selectedRoomKey: string | null = null;
  export let totalCount = 0;
  export let open = false;

  // Whether this build has insights at all. False for a standalone export,
  // whose provider cannot list them — and then there is no Show section,
  // because a control that narrows to a kind of thing which cannot exist here
  // is a promise the build cannot keep.
  export let insightsOffered = false;
  export let types: BrowseTypeFilter = { meetings: true, insights: true };
  // What each kind would contribute under the current room and search.
  export let meetingCount = 0;
  export let insightCount = 0;

  export let tagsOffered = false;
  // Null until the vocabulary loads; the operator answers 503 while it first indexes.
  export let tags: readonly VocabularyTag[] | null = null;
  export let tagsFailed = false;
  export let roomsLoading = false;
  export let tagsLoading = false;
  export let insightsLoading = false;
  export let selectedTagIds: readonly string[] = [];
  export let tagMatch: TagMatch = "any";
  // Topic suggestions waiting for review over the caller's meetings, or over
  // the selected room's when reviewRoom names one (the sheet then opens on that
  // room); null where there are none to offer.
  export let reviewCount: number | null = null;
  export let reviewRoom = "";

  // Whether this build serves an MCP endpoint (D-813), and whether its panel is
  // open. The footer is the way in: setting up an agent is done once, so it
  // sits under the narrowings rather than beside them.
  export let agentOffered = false;
  export let agentOpen = false;
  // Help (D-910), in the footer: offered only when the shell has something to put
  // in the sheet; a standalone export does not.
  export let helpOffered = false;
  export let supportOpen = false;

  const dispatch = createEventDispatcher<{
    select: string | null;
    rename: string;
    close: void;
    toggleType: BrowseType;
    toggleTag: string;
    tagMatch: TagMatch;
    manageTags: void;
    needsReview: void;
    connectAgent: void;
    openSupport: void;
  }>();

  const TAG_MATCHES: TagMatch[] = ["any", "all"];
  $: tagRows = tags ? matchTags(tags, "") : null;

  const SWAP_MS = 200;
  const ROOMS_KEY = "cassini:rail:rooms";
  const TAGS_KEY = "cassini:rail:tags";
  const SKELETON_WIDTHS = [62, 48, 70, 54, 40, 66, 58, 44];

  function reviewTitle(count: number | null, room: string): string {
    const t = $LL.viewer.topics.rail;
    return room ? t.count_room({ count: count ?? 0, room }) : t.count_all({ count: count ?? 0 });
  }

  function swapOut(node: HTMLElement) {
    const { offsetTop, offsetLeft } = node;
    const width = node.getBoundingClientRect().width;
    node.style.position = "absolute";
    node.style.top = `${offsetTop}px`;
    node.style.left = `${offsetLeft}px`;
    node.style.width = `${width}px`;
    node.style.pointerEvents = "none";
    return { duration: SWAP_MS, css: (t: number) => `opacity: ${t}` };
  }

  function rememberedCount(key: string, fallback: number): number {
    try {
      const stored = localStorage.getItem(key);
      if (stored === null) return fallback;
      const value = Number(stored);
      return Number.isInteger(value) && value >= 0 && value <= 50 ? value : fallback;
    } catch {
      return fallback;
    }
  }

  function remember(key: string, count: number) {
    try {
      localStorage.setItem(key, String(count));
    } catch {
      return;
    }
  }

  const roomPlaceholders = rememberedCount(ROOMS_KEY, 4);
  const tagPlaceholders = rememberedCount(TAGS_KEY, 3);
  $: if (!roomsLoading) remember(ROOMS_KEY, rooms.length);
  $: if (tagRows) remember(TAGS_KEY, tagRows.length);

  export let audience: "" | "participants" | "attendees" | "moderators" | "mixed" = "";
  $: text = $LL.viewer.browse.rooms_rail;
  $: AUDIENCE = {
    participants: {
      label: text.audience_participants(),
      // The same points as "Who can see recordings" in Operator › Publish
      // pipeline (cassini-app DirectShareAccessPanel.svelte): common.audience.
      points: [$LL.common.audience.point_participants(), $LL.common.audience.point_guests(), $LL.common.audience.point_public_links()],
    },
    attendees: {
      label: text.audience_attendees(),
      points: [
        $LL.common.audience.point_attendees(),
        $LL.common.audience.point_guests(),
        $LL.common.audience.point_public_links(),
      ],
    },
    moderators: {
      label: text.audience_moderators(),
      points: [
        $LL.common.audience.point_moderators(),
        $LL.common.audience.point_guests(),
        $LL.common.audience.point_no_reshare(),
      ],
    },
    mixed: {
      label: text.audience_mixed(),
      points: [
        $LL.common.audience.point_mixed(),
        $LL.common.audience.point_guests(),
        $LL.common.audience.point_public_links(),
      ],
    },
  } as const;
  $: AUDIENCE_LEAD = $LL.common.audience.intro();
  let audienceEl: HTMLElement;
  let audienceOpen = false;
  // Placed from the label each time it shows: the rail scrolls, so a popover
  // positioned inside it would be clipped at its edge.
  let audienceAt: { top: number; left: number } | null = null;
  function placeAudience() {
    const rect = audienceEl?.getBoundingClientRect();
    if (rect) audienceAt = { top: rect.bottom + 4, left: rect.left + 8 };
  }

  function closeAudienceOutside(event: MouseEvent) {
    if (audienceOpen && !event.composedPath().includes(audienceEl)) audienceOpen = false;
  }

  function select(key: string | null) {
    dispatch("select", key);
    // Picking a room is the drawer's whole purpose, so it closes behind you.
    // A no-op on desktop, where the rail is not a drawer.
    dispatch("close");
  }
</script>

<svelte:window on:click={closeAudienceOutside} />

<nav aria-label={text.nav_label()} class="rooms-rail" data-open={open}>
  <div class="rail-head rail-head-row rooms-head">
    <h2>{text.rooms_heading()}</h2>
    {#if audience}
      <span class="audience" bind:this={audienceEl} on:mouseenter={placeAudience} on:focusin={placeAudience}>
        <button
          type="button"
          class="audience-note"
          aria-expanded={audienceOpen}
          aria-describedby="audience-detail"
          on:click={() => {
            placeAudience();
            audienceOpen = !audienceOpen;
          }}
          on:keydown={(event) => {
            if (event.key === "Escape") audienceOpen = false;
          }}
        >
          <Lock size={11} aria-hidden="true" />
          {AUDIENCE[audience].label}
        </button>
        <span
          id="audience-detail"
          role="tooltip"
          class="tag-popover audience-detail"
          class:open={audienceOpen}
          style:top={audienceAt ? `${audienceAt.top}px` : undefined}
          style:left={audienceAt ? `${audienceAt.left}px` : undefined}
        >
          <!-- The rule first, then how it plays out. -->
          <span class="audience-lead">{AUDIENCE_LEAD}</span>
          {#each AUDIENCE[audience].points as point (point)}
            <span class="audience-point">{point}</span>
          {/each}
        </span>
      </span>
    {/if}
  </div>

  <div class="rail-list">
    <button
      type="button"
      on:click={() => select(null)}
      aria-pressed={selectedRoomKey === null}
      class="room-button"
    >
      <span class="room-name">{text.all_meetings()}</span>
      <span class="room-count">{roomsLoading ? "" : totalCount}</span>
    </button>

    {#if roomsLoading}
      <div class="rail-skeleton-group" aria-hidden="true" out:swapOut>
        {#each SKELETON_WIDTHS.slice(0, roomPlaceholders) as width, index (index)}
          <div class="room-button rail-skeleton">
            <span class="room-name"><span class="skeleton-bar" style:width="{width}%">&nbsp;</span></span>
          </div>
        {/each}
      </div>
    {/if}
    {#each rooms as room (room.key)}
      <div class="room-row" in:fade={{ duration: SWAP_MS }}>
        <button type="button" on:click={() => select(room.key)} aria-pressed={selectedRoomKey === room.key}
          class="room-button" class:room-none={!room.hasRoom}>
          <span class="room-name">{room.name}</span>
          <span class="room-count">{room.count}</span>
        </button>
        {#if editable && room.roomId}
          <button type="button" class="room-edit" aria-label={text.rename_room_named({ name: room.name })} title={text.rename_room()}
            on:click={() => dispatch("rename", room.roomId!)}><Pencil size={14} aria-hidden="true" /></button>
        {/if}
      </div>
    {/each}
  </div>

  {#if reviewCount !== null}
    <!-- The count is of suggestions, not of meetings as beside the rooms:
         its unit is said to whoever cannot see the context. -->
    <button type="button" class="room-button needs-review" on:click={() => dispatch("needsReview")}
      title={reviewTitle(reviewCount, reviewRoom)}>
      <span class="room-name">{$LL.viewer.topics.rail.needs_review()}</span>
      <PreviewBadge size="xs" />
      <span aria-hidden="true" class="room-count">{reviewCount}</span>
      <span class="sr-only">{reviewTitle(reviewCount, reviewRoom)}</span>
    </button>
  {/if}
  {#if tagsOffered}
    <div class="rail-head rail-head-sub rail-head-row">
      <h2>{text.tags_heading()}</h2>
      <button
        type="button"
        class="manage-tags"
        aria-label={text.manage_tags()}
        title={text.manage_tags()}
        on:click={() => dispatch("manageTags")}
      >
        <Settings size={14} aria-hidden="true" />
      </button>
    </div>
    {#if tagRows}
      <div class="rail-list" role="group" aria-label={text.filter_by_tag()}>
        {#each tagRows as tag (tag.tagId)}
          <label class="type-row" data-tag-color={colorFor(tag)} in:fade={{ duration: SWAP_MS }}>
            <input
              type="checkbox"
              class="cassini-check tag-box"
              checked={selectedTagIds.includes(tag.tagId)}
              on:change={() => dispatch("toggleTag", tag.tagId)}
            />
            <span class="rail-tag">
              <TagChip label={tag.label} color={colorFor(tag)} icon={tag.icon} />
            </span>
            <span class="room-count">{tag.meetings}</span>
          </label>
        {:else}
          <p class="rail-note">{text.no_tags()}</p>
        {/each}
      </div>
      {#if selectedTagIds.length >= 2}
        <div class="tag-match">
          <span class="tag-match-label" aria-hidden="true">{text.match()}</span>
          <div class="segmented" role="group" aria-label={text.match_group()}>
            {#each TAG_MATCHES as mode}
              <button
                type="button"
                aria-pressed={tagMatch === mode}
                aria-label={mode === "any" ? text.match_any_label() : text.match_all_label()}
                class="segment"
                on:click={() => dispatch("tagMatch", mode)}>{mode === "any" ? text.match_any() : text.match_all()}</button
              >
            {/each}
          </div>
        </div>
      {/if}
    {:else if tagsFailed}
      <p class="rail-note">{text.tags_unavailable()}</p>
    {:else if tagsLoading}
      <div class="rail-list" aria-hidden="true" out:swapOut>
        {#each SKELETON_WIDTHS.slice(0, tagPlaceholders) as width, index (index)}
          <div class="type-row rail-skeleton">
            <span class="skeleton-box"></span>
            <span class="room-name"><span class="skeleton-bar" style:width="{width}%">&nbsp;</span></span>
          </div>
        {/each}
      </div>
    {/if}
  {/if}

  {#if insightsOffered}
    <h2 class="rail-head rail-head-sub">{text.show_heading()}</h2>
    <div class="rail-list" role="group" aria-label={text.show_heading()}>
      <!-- The last one standing cannot be turned off: an empty list is not a
           filter state anyone wants to land in, and it is reached in one click
           from here. -->
      <label class="type-row">
        <input
          type="checkbox"
          class="cassini-check"
          data-type="meetings"
          checked={types.meetings}
          disabled={isLastBrowseType(types, "meetings")}
          on:change={() => dispatch("toggleType", "meetings")}
        />
        <span class="room-name">{text.show_meetings()}</span>
        <span class="room-count">{roomsLoading ? "" : meetingCount}</span>
      </label>
      <label class="type-row">
        <input
          type="checkbox"
          class="cassini-check"
          data-type="insights"
          checked={types.insights}
          disabled={isLastBrowseType(types, "insights")}
          on:change={() => dispatch("toggleType", "insights")}
        />
        <span class="room-name">{text.show_insights()}</span>
        <span class="room-count">{insightsLoading ? "" : insightCount}</span>
      </label>
    </div>
  {/if}

  {#if helpOffered || agentOffered}
    <!-- Help and Connect an agent share the footer: both are things done
         once in a while, not ways through the archive, so they sit below
         every list rather than as a section among them (D-910). -->
    <div class="rail-foot">
      {#if helpOffered}
        <button
          type="button"
          class="rail-foot-link"
          aria-haspopup="dialog"
          aria-expanded={supportOpen}
          on:click={() => {
            dispatch("openSupport");
            dispatch("close");
          }}
        >
          <LifeBuoy size={14} aria-hidden="true" />
          {text.help()}
        </button>
      {/if}
      {#if agentOffered}
        <button
          type="button"
          class="rail-foot-link rail-foot-end"
          aria-haspopup="dialog"
          aria-expanded={agentOpen}
          on:click={() => {
            dispatch("connectAgent");
            dispatch("close");
          }}
        >
          <Plug size={14} aria-hidden="true" />
          {text.connect_agent()}
        </button>
      {/if}
    </div>
  {/if}
</nav>

<style>
  .room-row { position: relative; }
  .room-row:has(.room-edit) .room-button { padding-right: 44px; }
  .room-edit { position: absolute; right: 8px; top: 50%; transform: translateY(-50%); display: grid; place-items: center; width: 28px; height: 28px; border-radius: 4px; opacity: 0; cursor: pointer; }
  .room-row:hover .room-edit, .room-row:focus-within .room-edit { opacity: 1; }
  .room-edit:hover { background: color-mix(in oklch, var(--color-base-content) 12%, transparent); }
  @media (hover: none) { .room-edit { opacity: 1; } }

  /* Plain CSS rather than Tailwind utilities: aria-pressed drives two
     properties at once (fill and the inset marker), which reads
     better as one rule than as a stack of aria-[pressed=true]: variants, and
     the narrow-viewport drawer needs a media query either way. */
  .rooms-rail {
    position: relative;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 16px 0 0.875rem;
    overflow-y: auto;
    overscroll-behavior: contain;
    background-color: var(--color-base-200);
    border-right: 1px solid var(--color-base-300);
  }

  .rail-head {
    flex: none;
    padding: 0 1rem 0.25rem;
    font-size: 10px;
    font-weight: 600;
    line-height: 1;
    letter-spacing: 0.09em;
    text-transform: uppercase;
    color: color-mix(in oklch, var(--color-base-content) 55%, transparent);
  }

  /* A real gap, not a nudge: Rooms and Show are two different narrowings, and
     at 10px the Show heading read as another room. */
  .rail-head-sub {
    margin-top: 1.5rem;
  }

  .rail-list {
    position: relative;
    display: flex;
    flex-direction: column;
  }

  /* Same geometry as a room row, so the two lists read as one column of
     narrowings rather than a nav with a form stuck under it. */
  .type-row {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 6px 16px;
    cursor: pointer;
    color: var(--color-base-content);
    font-size: 0.875rem;
    line-height: 20px;
  }
  .type-row:hover {
    background-color: color-mix(in oklch, var(--color-base-content) 6%, transparent);
  }
  .type-row:has(input:disabled) {
    cursor: default;
    opacity: 0.75;
  }
  .type-row:has(input:disabled):hover {
    background: none;
  }

  .type-row input[data-type]:checked {
    background-color: var(--color-base-content);
    border-color: var(--color-base-content);
  }
  .type-row input[data-type]:checked::after {
    border-color: var(--color-base-100);
  }
  .type-row input.tag-box:checked {
    background-color: var(--tag);
    border-color: var(--tag);
  }
  .type-row input.tag-box:checked::after {
    border-color: var(--color-base-100);
  }
  .rail-tag {
    display: flex;
    flex: 1;
    min-width: 0;
  }
  .rail-tag :global(span.tag-chip) {
    flex: 0 1 auto;
  }

  .tag-match {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 2px 16px 4px;
  }
  .tag-match-label {
    font-size: 0.75rem;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
  }
  .segmented {
    flex: 1;
    display: flex;
    gap: 3px;
    padding: 4px;
    background-color: color-mix(in oklch, var(--color-base-content) 8%, transparent);
    border-radius: var(--radius-field, 0.5rem);
  }
  .segment {
    flex: 1;
    padding: 2px 8px;
    cursor: pointer;
    background: none;
    border: 0;
    border-radius: calc(var(--radius-field, 0.5rem) - 4px);
    font-size: 0.75rem;
    font-weight: 500;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
    transition: background-color 0.12s ease, color 0.12s ease;
  }
  .segment:hover {
    color: var(--color-base-content);
  }
  .segment[aria-pressed="true"] {
    background-color: var(--color-base-200);
    color: var(--color-base-content);
    box-shadow:
      0 1px 2px oklch(0% 0 0 / 0.12),
      0 0 0 1px color-mix(in oklch, var(--color-base-content) 8%, transparent);
  }
  @media (prefers-reduced-motion: reduce) {
    .segment {
      transition: none;
    }
  }

  /* The chip drops under the heading when both don't fit on one line
     (German "Unterhaltungen" + "Mit Teilnehmern geteilt"), rather than
     breaking its own text across lines. */
  .rail-head-row.rooms-head {
    position: relative;
    flex-wrap: wrap;
    gap: 6px;
  }
  .audience {
    max-width: 100%;
  }
  .audience-note {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    max-width: 100%;
    white-space: nowrap;
    margin: -3px 0;
    padding: 2px 6px;
    cursor: help;
    background-color: color-mix(in oklch, var(--color-base-content) 7%, transparent);
    border: 0;
    border-radius: 5px;
    font-size: 10.5px;
    font-weight: 500;
    line-height: 14px;
    letter-spacing: normal;
    text-transform: none;
    color: color-mix(in oklch, var(--color-base-content) 55%, transparent);
  }
  .audience-note:hover,
  .audience-note[aria-expanded="true"] {
    background-color: color-mix(in oklch, var(--color-base-content) 12%, transparent);
    color: var(--color-base-content);
  }
  .audience-detail {
    display: none;
    /* Fixed, at the label (placeAudience), and wider than the rail, over the
       list beside it: the lead line fits on one line and the points don't
       stack into a narrow column. */
    position: fixed;
    width: min(22rem, calc(100vw - 24px));
    padding: 8px 10px;
    font-size: 12px;
    font-weight: 400;
    line-height: 1.45;
    letter-spacing: normal;
    text-transform: none;
    text-wrap: pretty;
    color: var(--color-base-content);
  }
  .audience-lead {
    display: block;
    margin-bottom: 6px;
    font-weight: 600;
  }
  /* A tooltip is phrasing content, so these are spans drawn as a list. */
  .audience-point {
    position: relative;
    display: block;
    padding-left: 12px;
  }
  .audience-point + .audience-point {
    margin-top: 4px;
  }
  .audience-point::before {
    content: "•";
    position: absolute;
    left: 2px;
  }
  .audience:hover .audience-detail,
  .audience:focus-within .audience-detail,
  .audience-detail.open {
    display: block;
  }

  .rail-head-row {
    display: flex;
    align-items: center;
    gap: 2px;
  }
  .manage-tags {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 22px;
    height: 22px;
    margin: -6px 0;
    padding: 0;
    cursor: pointer;
    background: none;
    border: 0;
    border-radius: var(--radius-selector, 0.25rem);
    color: inherit;
  }
  .manage-tags:hover {
    color: var(--color-base-content);
    background-color: color-mix(in oklch, var(--color-base-content) 6%, transparent);
  }
  /* Pinned to the rail's bottom edge whatever the lists above it hold: pushed
     there by the auto margin when they are short, held there by sticky when
     they scroll. */
  .rail-foot {
    position: sticky;
    bottom: 0;
    margin-top: auto;
    display: flex;
    align-items: center;
    gap: 4px;
    padding: 6px 10px 0;
    background-color: var(--color-base-200);
  }
  .rail-foot-link {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 4px 8px;
    cursor: pointer;
    background: none;
    border: 0;
    border-radius: 6px;
    font-size: 0.78rem;
    color: color-mix(in oklch, var(--color-base-content) 70%, transparent);
  }
  /* Connect an agent keeps the right-hand corner it always had; Help, when
     offered, takes the left. */
  .rail-foot-end { margin-left: auto; }
  .rail-foot-link:hover,
  .rail-foot-link[aria-expanded="true"] {
    background-color: color-mix(in oklch, var(--color-primary) 18%, transparent);
    color: var(--color-base-content);
  }
  .rail-note {
    padding: 4px 16px;
    font-size: 0.8125rem;
    color: color-mix(in oklch, var(--color-base-content) 55%, transparent);
  }

  .room-button {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 6px 16px;
    text-align: left;
    cursor: pointer;
    background: none;
    border: 0;
    color: var(--color-base-content);
    font-size: 0.875rem;
  }
  .room-button:hover {
    background-color: color-mix(in oklch, var(--color-base-content) 6%, transparent);
  }
  .room-button[aria-pressed="true"] {
    background-color: color-mix(in oklch, var(--color-primary) 35%, transparent);
    box-shadow: inset 3px 0 0 var(--color-primary);
  }

  /* "No room" is the absence of a room, not a room — italic so it does not read
     as a conversation someone could open. */
  .rail-skeleton {
    cursor: default;
    pointer-events: none;
  }
  .skeleton-bar {
    display: inline-block;
    max-width: 100%;
    border-radius: 4px;
    background-color: color-mix(in oklch, var(--color-base-content) 5%, transparent);
    line-height: 12px;
    vertical-align: middle;
  }
  .skeleton-box {
    flex: none;
    width: 16px;
    height: 16px;
    border-radius: 4px;
    background-color: color-mix(in oklch, var(--color-base-content) 5%, transparent);
  }

  .room-none .room-name {
    font-style: italic;
    opacity: 0.75;
  }
  .room-button[aria-pressed="true"].room-none .room-name {
    opacity: 1;
  }

  .room-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .room-count {
    flex: none;
    font-size: 0.6875rem;
    font-variant-numeric: tabular-nums;
    color: color-mix(in oklch, var(--color-base-content) 55%, transparent);
  }

  /* Narrow: the rail becomes the drawer. visibility (not just the transform)
     is what keeps a parked rail out of the tab order and the accessibility
     tree; it is delayed by the transition duration on the way out so the slide
     is still visible. */
  @media (max-width: 720px) {
    .rooms-rail {
      position: absolute;
      top: 0;
      bottom: 0;
      left: 0;
      z-index: 40;
      width: min(268px, 82vw);
      box-shadow: 6px 0 24px oklch(0% 0 0 / 0.18);
      transform: translateX(-100%);
      visibility: hidden;
      transition:
        transform 0.3s cubic-bezier(0.32, 0.72, 0, 1),
        visibility 0s linear 0.3s;
    }
    .rooms-rail[data-open="true"] {
      transform: none;
      visibility: visible;
      transition:
        transform 0.3s cubic-bezier(0.32, 0.72, 0, 1),
        visibility 0s;
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .rooms-rail {
      transition: none;
    }
  }
</style>
