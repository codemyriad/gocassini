<script lang="ts">
  // The optional speaker separation model, as its own Settings card: people
  // run it from a meeting's participant list, so it is not a step of what
  // happens after each meeting (docs/speaker-separation.md). The card, and
  // how its model downloads, is the one topic suggestions uses.
  import { LL } from "cassini-viewer/i18n";
  import type { OperatorClient } from "./operator/client";
  import type { SpeechModelInventory } from "./operator/types";
  import OptionalModelCard from "./OptionalModelCard.svelte";
  import { voiceSeparationModel } from "./speechModels";
  export let client: OperatorClient | null = null;
  export let inventory: SpeechModelInventory | null = null;
  $: t = $LL.app.settings.voice_separation;
</script>

<OptionalModelCard {client} {inventory} model={voiceSeparationModel(inventory)} title={t.heading()} headingId="voice-separation-heading" progressLabel={t.progress_label()} on:refresh>{t.description()}</OptionalModelCard>
