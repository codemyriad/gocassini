<script lang="ts">
  import { createEventDispatcher } from "svelte";
  import { X } from "@lucide/svelte";

  import { LL } from "../../i18n";
  import type { TagColorId, TagIconId } from "../../viewer/tagPalette";
  import TagIcon from "./TagIcon.svelte";

  export let label: string;
  export let color: TagColorId;
  export let icon: TagIconId | "" = "";
  export let removable = false;
  export let disabled = false;
  // A suggestion nobody has confirmed: dashed, with no fill, so it never
  // reads as a tag the meeting carries.
  export let suggested = false;

  const dispatch = createEventDispatcher<{ remove: void }>();
</script>

<!-- One look wherever a tag is shown. A tag on the whole meeting and a tag on
     sections of it were a block and a pill with a count, a difference nobody
     could read; where the sections are is the transcript's to show. -->
<!-- The mark sits inside the label's line rather than beside it, so
     vertical-align: middle centres it on the label's x-height in every browser,
     whether or not it supports text-box. As a separate flex item it was centred
     on the label's box instead, which sits higher wherever text-box is not
     trimming it. -->
<span class="tag-chip" class:suggested data-tag-color={color}>
  <span class="tag-chip-label"
    ><span class="tag-chip-mark">{#if icon}<TagIcon {icon} size={11} />{:else}<TagIcon size={8} />{/if}</span
    >{label}</span
  >
  {#if removable}
    <button
      type="button"
      class="tag-chip-remove"
      {disabled}
      aria-label={$LL.viewer.browse.tags.remove_named({ name: label })}
      on:click|stopPropagation={() => dispatch("remove")}
    >
      <X size={12} aria-hidden="true" />
    </button>
  {/if}
</span>

<style>
  .tag-chip {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 3px;
    max-width: 100%;
    min-width: 0;
    box-sizing: border-box;
    height: 18px;
    padding: 0 5px;
    font-size: 11.5px;
    font-weight: 550;
    line-height: 1;
    white-space: nowrap;
    color: var(--tag);
    background: color-mix(in srgb, var(--tag) 18%, transparent);
    border: 1px solid transparent;
    border-radius: 5px;
  }
  .tag-chip.suggested {
    background: transparent;
    border: 1px dashed color-mix(in srgb, var(--tag) 70%, transparent);
  }
  .tag-chip-mark {
    display: inline-flex;
    margin-right: 3px;
    vertical-align: middle;
  }
  .tag-chip-mark :global(span.tag-dot) {
    margin-right: 2px;
    background: currentColor;
  }
  .tag-chip-label {
    padding-block: 3px;
    margin-block: -3px;
    overflow: hidden;
    text-overflow: ellipsis;
    text-box: trim-both ex alphabetic;
    translate: 0 0.5px;
  }
  /* Without text-box (Firefox) the label is centred on its whole line box, which
     leaves the letters about a pixel low; lift them to where trimming puts them. */
  @supports not (text-box: trim-both ex alphabetic) {
    .tag-chip-label {
      translate: 0 -0.5px;
    }
  }
  .tag-chip-remove {
    display: inline-flex;
    margin: -2px -3px -2px 0;
    padding: 0 0 0 2px;
    color: inherit;
    background: none;
    border: 0;
    cursor: pointer;
    opacity: 0.7;
  }
  .tag-chip-remove:hover:not(:disabled) {
    opacity: 1;
  }
  .tag-chip-remove:disabled {
    cursor: default;
    opacity: 0.4;
  }
</style>
