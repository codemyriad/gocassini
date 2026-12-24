<script lang="ts">
  import { claimEscape, escapeClaimed } from "../ui/escapeClaim";
  import { createEventDispatcher, onDestroy, tick } from "svelte";
  import { fade } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { Ellipsis, History } from "@lucide/svelte";
  import CloseButton from "../ui/CloseButton.svelte";

  import { LL } from "../../i18n";
  import { AnnotationError, type TagPick, type TagUpdate, type VocabularyTag } from "../../viewer/annotations";
  import { changedLine, confirmLine, countsLine, createJobTracker, jobStatus, type TagAction, type TagProvider } from "../../viewer/tagManager";
  import { colorFor } from "../../viewer/tagPalette";
  import TagChip from "./TagChip.svelte";
  import TagPicker from "./TagPicker.svelte";
  import TagEditor from "./manager/TagEditor.svelte";
  import { popover, stepIndex } from "./popover";
  import TopicsPanel from "../topics/TopicsPanel.svelte";
  import TopicInbox from "../topics/TopicInbox.svelte";
  import type { DataProvider } from "../../viewer/dataProvider";
  import type { TopicLibrary } from "../../viewer/topics";

  export let tags: VocabularyTag[] = [];
  export let provider: TagProvider & Partial<Pick<DataProvider, "previewTopicMatches" | "loadTopicLibrary" | "saveTopic" | "loadTopicHistory" | "redactTopicRevision" | "loadTopicTagRooms" | "loadTopicProposals" | "decideTopicProposal">>;
  export let open = false;
  // The operator said topic suggestions are off (or locked): the library is
  // not asked for, and no topic tab or library error is shown.
  export let topicsOff = false;

  $: text = $LL.viewer.browse.tags;
  $: topicText = $LL.viewer.topics.tag_manager;
  $: MENU = [["rename", text.menu_rename()], ["color", text.menu_colour()], ["describe", topicText.describe()], ["merge", text.menu_merge()], ["delete", text.menu_delete()]] as const;
  type MenuId = "rename" | "color" | "describe" | "merge" | "delete";
  // The topic library, when this operator serves one with suggestions on.
  let library: TopicLibrary | null = null;
  let tab: "tags" | "topics" | "new" = "tags";
  let describing: VocabularyTag | null = null;
  // Also retire the topic of a tag being deleted.
  let retireToo = true;
  let retireFailed = "";
  $: topicsOn = !!library?.enabled;
  $: topicIds = new Set((library?.library ?? []).filter((t) => t.status === "active").map((t) => t.tagId));

  let libraryLoads = 0;
  // Set when the library could not be read and none was read before: the
  // topic tabs are missing, and the Tags tab says why.
  let libraryFailed = false;
  // Set when a reload failed and the topic tabs show the library read before.
  let libraryStale = false;
  async function loadLibrary() {
    if (!provider.loadTopicLibrary) return;
    if (topicsOff) {
      ++libraryLoads;
      library = null;
      libraryFailed = libraryStale = false;
      return;
    }
    const load = ++libraryLoads;
    try {
      const loaded = await provider.loadTopicLibrary();
      if (load === libraryLoads) {
        library = loaded;
        libraryFailed = libraryStale = false;
      }
    } catch {
      // The last library stays: dropping it would close a topic being edited,
      // and the notice of what was just saved.
      if (load === libraryLoads) {
        libraryFailed = !library;
        libraryStale = !!library;
      }
    }
  }
  const dispatch = createEventDispatcher<{ close: void; changed: void }>();
  // A rename, a new look or a merge of a tag changes its topic too.
  const jobs = createJobTracker(provider, () => {
    void loadLibrary();
    dispatch("changed");
  });
  onDestroy(jobs.stop);

  let sheet: HTMLElement;
  let menuEl: HTMLElement;
  let menu: { tag: VocabularyTag; anchor: HTMLElement } | null = null;
  let merging: typeof menu = null;
	let history: { tag: VocabularyTag; anchor: HTMLElement; line: string } | null = null;
  let editing: { tagId: string; choosing: "color" | null; conflict: { tagId: string; label: string } | null } | null = null;
  let confirming: { action: TagAction; title: string; verb: string } | null = null;

  $: if (open) void opened();
  else menu = merging = editing = confirming = null;

  function opened() {
    void loadLibrary();
    return jobs.refresh();
  }

  function choose(id: MenuId) {
    if (!menu) return;
    const { tag, anchor } = menu;
    menu = null;
    if (id === "merge") merging = { tag, anchor };
    else if (id === "describe") {
      describing = tag;
      tab = "topics";
    } else if (id === "delete") {
      // Each delete asks afresh: unticking the box once is not a setting.
      retireToo = true;
      confirming = { action: { kind: "delete", tagId: tag.tagId }, title: text.delete_title({ name: tag.label }), verb: $LL.common.action.delete() };
    } else editing = { tagId: tag.tagId, choosing: id === "color" ? "color" : null, conflict: null };
  }

  function pickInto({ detail }: CustomEvent<TagPick>) {
    if (!merging || !("tagId" in detail)) return;
    const { tag } = merging;
    merging = null;
    confirming = { action: { kind: "merge", tagId: tag.tagId, into: detail.tagId }, title: text.merge_title({ name: tag.label, into: detail.label }), verb: text.merge() };
  }

  async function run(action: TagAction) {
    confirming = null;
    let retired = "";
    // Deleting a described tag keeps its topic unless asked to retire it.
    if (action.kind === "delete" && retireToo && topicIds.has(action.tagId) && provider.saveTopic) {
      const topic = library?.library?.find((t) => t.tagId === action.tagId);
      if (topic) {
        retired = topic.label;
        try {
          await provider.saveTopic({ tagId: topic.tagId, expectRevision: topic.revision, status: "retired" });
        } catch {
          // Asked to retire it too: nothing is deleted when that fails.
          retireFailed = topicText.retire_failed({ label: topic.label });
          void loadLibrary();
          return new AnnotationError(0, "retire-failed");
        }
        void loadLibrary();
      }
    }
    retireFailed = "";
    const error = await jobs.run(action);
    // The topic was retired first, so that nothing is deleted when that fails;
    // a refused delete leaves it retired, and says so.
    if (error && retired) retireFailed = topicText.retired_not_deleted({ label: retired });
    if (!error) {
      editing = null;
      refocus(action.tagId);
    }
    return error;
  }

  async function save(tag: VocabularyTag, update: TagUpdate) {
    const error = await run({ kind: "update", tagId: tag.tagId, update });
    if (error?.code !== "label-exists" || !editing) return;
    const label = tags.find((other) => other.tagId === error.tagId)?.label ?? update.label ?? "";
    editing = { ...editing, conflict: { tagId: error.tagId ?? "", label } };
  }

  function dismiss() {
    const tagId = editing?.tagId ?? confirming?.action.tagId ?? "";
    editing = confirming = null;
    refocus(tagId);
  }

  // What held focus has gone; keep it inside the sheet.
  async function refocus(tagId: string) {
    await tick();
    const row = sheet?.querySelector<HTMLElement>(`[data-tag-menu="${CSS.escape(tagId)}"]`);
    (row ?? sheet?.querySelector<HTMLElement>("[data-close]"))?.focus();
  }

  // Whether a control is rendered. A browser without checkVisibility (Safari
  // before 17.4) is asked for its boxes, and whether a closed <details> other
  // than its own summary's holds it.
  function shown(item: HTMLElement): boolean {
    if (typeof item.checkVisibility === "function") return item.checkVisibility();
    const closed = item.closest("details:not([open])");
    if (closed && !(item.tagName === "SUMMARY" && item.parentElement === closed)) return false;
    return item.getClientRects().length > 0;
  }

  function onKeydown(event: KeyboardEvent) {
    if (event.key === "Tab") {
      // Every control that takes focus and is shown: not one inside a closed
      // <details>, nor a tab other than the selected one.
      const items = [...sheet.querySelectorAll<HTMLElement>("button, input, textarea, select, a[href], summary")]
        .filter((item) => !(item as HTMLButtonElement).disabled && item.tabIndex >= 0 && shown(item));
      const [edge, next] = event.shiftKey ? [items[0], items.at(-1)] : [items.at(-1), items[0]];
      if ((sheet.getRootNode() as Document | ShadowRoot).activeElement === edge) {
        event.preventDefault();
        next?.focus();
      }
    } else if (event.key === "Escape" && !escapeClaimed(event)) {
      claimEscape(event);
      if (editing || confirming) dismiss();
      else dispatch("close");
    }
  }

  // The tabs, in order. Arrow keys, Home and End move between them, and only
  // the selected one is in the Tab order (the APG tabs pattern).
  $: TABS = tabsFor(provider, topicsOn, topicText);
  const tabsFor = (p: typeof provider, on: boolean, words: typeof topicText): [typeof tab, string][] =>
    !on ? [] : [["tags", words.tab_tags()], ["topics", words.tab_topics()], ...(p.loadTopicProposals && p.decideTopicProposal ? [["new", words.tab_proposed()] as [typeof tab, string]] : [])];
  let tablist: HTMLElement;
  function onTabKeydown(event: KeyboardEvent) {
    const at = TABS.findIndex(([id]) => id === tab);
    const to = event.key === "ArrowRight" ? (at + 1) % TABS.length : event.key === "ArrowLeft" ? (at - 1 + TABS.length) % TABS.length
      : event.key === "Home" ? 0 : event.key === "End" ? TABS.length - 1 : -1;
    if (to < 0) return;
    event.preventDefault();
    tab = TABS[to][0];
    void tick().then(() => tablist?.querySelector<HTMLElement>(`#tm-tab-${tab}`)?.focus());
  }

  function onMenuKeydown(event: KeyboardEvent) {
    const items = [...menuEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)")];
    const next = stepIndex(items.indexOf(event.target as HTMLButtonElement), event.key, items.length);
    if (next !== null) {
      event.preventDefault();
      items[next].focus();
    }
  }

  // Focus moves in on open, and back to what opened the sheet on close.
  function modal(node: HTMLElement) {
    let back = document.activeElement;
    while (back?.shadowRoot?.activeElement) back = back.shadowRoot.activeElement;
    node.querySelector<HTMLElement>("[data-close]")?.focus();
    return { destroy: () => (back as HTMLElement | null)?.focus() };
  }

  const matches = (query: string) => typeof window !== "undefined" && window.matchMedia(query).matches;

  // The shell's own overlay timing (App.svelte): this sheet opens over the
  // same surface, so it moves with it rather than on a clock of its own.
  const OVERLAY_MS = 260;

  function sheetSlide(_node: Element) {
    if (matches("(prefers-reduced-motion: reduce)")) return { duration: 0 };
    const axis = matches("(max-width: 720px)") ? "Y" : "X";
    return { duration: OVERLAY_MS, easing: cubicOut, css: (_t: number, u: number) => `transform: translate${axis}(${u * 100}%)` };
  }

  const scrimFade = () =>
    matches("(prefers-reduced-motion: reduce)")
      ? { duration: 0 }
      : { duration: OVERLAY_MS, easing: cubicOut };

  const focus = (node: HTMLElement, on = true) => {
    if (on) node.focus();
  };
</script>

{#snippet staleLine()}
  <p role="status" class="mx-2.5 my-1.5 text-xs text-base-content/75">{topicText.stale()} <button type="button" class="link font-medium" on:click={loadLibrary}>{$LL.common.action.try_again()}</button></p>
{/snippet}

{#if open}
  <button type="button" tabindex="-1" class="absolute inset-0 z-41 cursor-pointer bg-black/55 backdrop-blur-[3px]" aria-label={text.manager_close_scrim()}
    transition:fade={scrimFade()} on:click={() => dispatch("close")}></button>
  <div bind:this={sheet} use:modal role="dialog" aria-modal="true" aria-labelledby="tag-manager-title" tabindex="-1"
    transition:sheetSlide on:keydown={onKeydown}
    class="absolute inset-y-0 right-0 z-42 flex w-[min(560px,100%)] flex-col border-base-300 bg-base-100 shadow-2xl min-[721px]:border-l max-[720px]:top-auto max-[720px]:h-[92%] max-[720px]:w-full max-[720px]:rounded-t-box max-[720px]:border-t">
    <header class="tm-head flex items-center gap-2.5 border-b border-base-300 px-5 pb-3 pt-4 max-[720px]:px-4">
      <h2 id="tag-manager-title" class="flex flex-1 items-center gap-2.5 text-[17px] font-semibold">
        {text.manager_title()} <span class="badge badge-outline badge-sm font-medium"
          >{text.manager_count({ count: tags.length })}</span
        >
      </h2>
      <CloseButton label={$LL.common.action.close()} data-close on:click={() => dispatch("close")} />
    </header>
    {#if topicsOn}
      <div bind:this={tablist} role="tablist" aria-label={topicText.tabs_label()} class="tabs tabs-border px-3">
        {#each TABS as [id, name] (id)}
          <button type="button" role="tab" id={`tm-tab-${id}`} class="tab" class:tab-active={tab === id} aria-selected={tab === id} aria-controls="tm-panel"
            tabindex={tab === id ? 0 : -1} on:click={() => (tab = id)} on:keydown={onTabKeydown}>{name}</button>
        {/each}
      </div>
    {/if}
    {#if topicsOn && tab === "new" && library}
      <div id="tm-panel" role="tabpanel" aria-labelledby="tm-tab-new" class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 pb-8 pt-1.5 max-[720px]:px-2">
        {#if libraryStale}{@render staleLine()}{/if}
        <TopicInbox {provider} topics={(library.library ?? []).filter((t) => t.status === "active")}
          on:changed={() => { void loadLibrary(); dispatch("changed"); }} />
      </div>
    {:else if topicsOn && tab === "topics" && library}
      <div id="tm-panel" role="tabpanel" aria-labelledby="tm-tab-topics" class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 pb-8 pt-1.5 max-[720px]:px-2">
        {#if libraryStale}{@render staleLine()}{/if}
        <TopicsPanel {library} {provider} {tags} describe={describing} on:describeDone={() => (describing = null)}
          on:changed={() => { void loadLibrary(); dispatch("changed"); }} />
      </div>
    {:else}
    <div id={topicsOn ? "tm-panel" : undefined} role={topicsOn ? "tabpanel" : undefined} aria-labelledby={topicsOn ? "tm-tab-tags" : undefined}
      class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 pb-8 pt-1.5 max-[720px]:px-2">
      {#if libraryFailed}
        <p role="alert" class="my-1.5 text-xs text-base-content/75">{topicText.load_failed()} <button type="button" class="link font-medium" on:click={loadLibrary}>{$LL.common.action.try_again()}</button></p>
      {/if}
      {#if retireFailed}<p role="alert" class="alert alert-error alert-soft my-1.5 py-2 text-sm">{retireFailed}</p>{/if}
      {#if $jobs.notice}<p role="alert" class="alert alert-warning alert-soft sticky top-0 z-10 my-1.5 py-2 text-sm text-base-content">{$jobs.notice}</p>{/if}
      {#if tags.length === 0}<p class="px-2.5 py-6 text-sm text-base-content/60">{text.none_yet()}</p>{/if}
      <ul>
        {#each tags as tag (tag.tagId)}
          {@const status = jobStatus($jobs, tag.tagId)}
			{@const changed = changedLine(tag)}
          <li class="tm-row relative flex min-h-13 flex-wrap items-center gap-x-2.5 gap-y-0.5 py-2 pl-2.5 pr-1" data-tag-color={colorFor(tag)}>
            {#if editing?.tagId === tag.tagId}
              <div class="basis-full py-0.5">
                <TagEditor {tag} conflict={editing.conflict} choosing={editing.choosing} on:save={(event) => save(tag, event.detail)}
                  on:cancel={dismiss} on:merge={(event) => run({ kind: "merge", tagId: tag.tagId, into: event.detail })} />
              </div>
            {:else}
              <!-- The chip is the tag, so it is what opens the tag's own
                   colour, icon and name. The menu still holds the same Rename,
                   and everything else a chip cannot say. -->
              <button type="button" class="tm-chip flex min-w-0 flex-1 cursor-pointer items-center" aria-label={text.edit_named({ name: tag.label })}
                on:click={() => (editing = { tagId: tag.tagId, choosing: null, conflict: null })}>
                <TagChip label={tag.label} color={colorFor(tag)} icon={tag.icon} />
              </button>
              <span class="whitespace-nowrap text-xs tabular-nums text-base-content/65">{countsLine(tag)}</span>
				{#if changed}
					<button type="button" class="btn btn-square btn-ghost btn-sm text-base-content/55" aria-label={text.last_change({ name: tag.label })}
						aria-haspopup="dialog" aria-expanded={history?.tag.tagId === tag.tagId}
						on:click={(event) => (history = history?.anchor === event.currentTarget ? null : { tag, anchor: event.currentTarget, line: changed })}>
						<History size={15} />
					</button>
				{/if}
              <button type="button" data-tag-menu={tag.tagId} class="btn btn-square btn-ghost btn-sm" aria-label={text.actions_for({ name: tag.label })} aria-haspopup="menu"
                aria-expanded={menu?.tag.tagId === tag.tagId} on:click={(event) => (menu = menu?.anchor === event.currentTarget ? null : { tag, anchor: event.currentTarget })}>
                <Ellipsis size={16} />
              </button>
            {/if}
            {#if status}
              {@const rerun = status.rerun}
              <p role="status" class="order-2 basis-full text-xs text-base-content/75">
                {status.text}{#if status.failed.length > 0}: {status.failed.join(", ")}{/if}
                {#if rerun}<button type="button" class="link ml-1 font-medium" on:click={() => run(rerun)}>{text.run_again()}</button>{/if}
              </p>
            {/if}
            {#if confirming?.action.tagId === tag.tagId}
              {@const pending = confirming}
              <div class="order-2 my-1 grid basis-full gap-1 rounded-box border border-base-300 bg-base-200 p-3">
                <p class="font-medium">{pending.title}</p>
                <p class="text-xs text-base-content/65">{confirmLine(tag.meetings)}</p>
                {#if pending.action.kind === "merge" && topicIds.has(tag.tagId)}
                  <p class="text-xs text-base-content/65">{topicText.merge_note({ label: tag.label })}</p>
                {/if}
                {#if pending.action.kind === "delete" && topicIds.has(tag.tagId)}
                  <label class="flex items-center gap-2 text-xs"><input type="checkbox" class="checkbox checkbox-xs" bind:checked={retireToo} /> {topicText.retire_too()}</label>
                {/if}
                <div class="mt-1 flex justify-end gap-2">
                  <button type="button" class="btn btn-ghost btn-sm" on:click={dismiss}>{$LL.common.action.cancel()}</button>
                  <button type="button" use:focus class="btn btn-sm {pending.action.kind === 'delete' ? 'btn-error' : 'btn-neutral'}"
                    on:click={() => run(pending.action)}>{pending.verb}</button>
                </div>
              </div>
            {/if}
          </li>
        {/each}
      </ul>
    </div>
    {/if}
    {#if menu}
      <div bind:this={menuEl} use:popover={{ anchor: menu.anchor, close: () => (menu = null) }} role="menu" tabindex="-1"
        aria-label={text.actions_for({ name: menu.tag.label })} class="tag-popover grid w-max min-w-44 max-w-[calc(100vw-24px)] p-1" on:keydown={onMenuKeydown}>
        {#each MENU.filter(([id]) => id !== "describe" || (topicsOn && menu && !topicIds.has(menu.tag.tagId))) as [id, itemText], index (id)}
          <button type="button" role="menuitem" use:focus={index === 0} disabled={id === "merge" && tags.length < 2} class:text-error={id === "delete"}
            class="rounded-field px-2.5 py-1.5 text-left text-sm whitespace-nowrap hover:bg-base-content/8 focus-visible:bg-base-content/8 focus-visible:outline-none disabled:opacity-40"
            on:click={() => choose(id)}>{itemText}</button>
        {/each}
      </div>
    {/if}
		{#if history}
			{@const shown = history}
			<div use:popover={{ anchor: shown.anchor, close: () => (history = null) }} role="dialog"
				aria-label={text.last_change({ name: shown.tag.label })} class="tag-popover w-56 p-2.5 text-xs">
				{shown.line}
			</div>
		{/if}
    {#if merging}
      {@const from = merging.tag}
      <TagPicker tags={tags.filter((tag) => tag.tagId !== from.tagId)} creatable={false} label={text.merge_into({ name: from.label })}
        anchor={merging.anchor} on:pick={pickInto} on:close={() => (merging = null)} />
    {/if}
  </div>
{/if}

<style>
  /* Drawn between the content, not the row box: the row is padded so the chip
     and the menu button sit inside it, and a border on the box itself ran past
     both of them. */
  .tm-row:not(:last-child)::after {
    content: "";
    position: absolute;
    left: 10px;
    right: 4px;
    bottom: 0;
    border-bottom: 1px solid var(--tm-line, color-mix(in oklch, var(--color-base-content) 7%, transparent));
  }

  .tm-chip {
    justify-content: flex-start;
  }
  .tm-chip:hover :global(.tag-chip),
  .tm-chip:focus-visible :global(.tag-chip) {
    box-shadow: 0 0 0 1px var(--tag);
  }

  .tm-chip :global(.tag-chip) {
    height: 22px;
    gap: 4px;
    padding: 0 7px;
    font-size: 12.5px;
  }
</style>
