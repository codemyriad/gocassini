<script lang="ts">
  // Proposed topics (docs/topic-suggestions.md): subjects that keep coming up
  // in a room's meetings and no topic covers. Each card is named from the
  // meetings' own words; turning one into a topic needs a name and a
  // definition written by a person.
  import { createEventDispatcher } from "svelte";
  import { ExternalLink } from "@lucide/svelte";

  import { AnnotationError } from "../../viewer/annotations";
  import type { DataProvider } from "../../viewer/dataProvider";
  import { buildViewerHash } from "../../viewer/hashRouting";
  import { definitionRoom, STARTER_EDIT_WARNING, TOPICS_PREVIEW_NOTE, TOPIC_NOTICE, newRequestId, passageDay, sharedTerms, starterNote, termsNotice, topicRefusal, type Topic, type TopicProposal } from "../../viewer/topics";
  import TopicMatchExamples from "./TopicMatchExamples.svelte";
  import PreviewBadge from "../ui/PreviewBadge.svelte";

  export let provider: Pick<DataProvider, "previewTopicMatches" | "loadTopicProposals" | "decideTopicProposal" | "saveTopic">;
  // Active topics, to link a proposal to.
  export let topics: readonly Topic[] = [];

  const dispatch = createEventDispatcher<{ changed: void }>();

  let proposals: TopicProposal[] = [];
  let loaded = false;
  let failed = false;
  // Every room with a proposal, from the last unfiltered load, so the
  // selector offers them all while one is selected.
  let roomOptions: [string, string][] = [];
  let loadSeq = 0;
  // Errors of an action on a card, by proposal id.
  let cardErrors: Record<string, string> = {};
  let room = "";
  let busy = false;
  let notice = "";
  // terms: the reused words the server named when it asked for confirmation.
  // retired: the typed name is a retired topic's, so a separate topic beside
  // it can be asked for.
  let creating: { id: string; label: string; definition: string; confirm: boolean; error: string; terms?: string[]; retired?: boolean } | null = null;
  let linking: { id: string; tagId: string } | null = null;
  // After a link: the linked topic's definition, open for sharpening.
  // conflict: the save was refused because the topic changed meanwhile.
  let sharpening: { proposal: TopicProposal; topic: Topic; definition: string; confirm: boolean; error: string; conflict?: boolean } | null = null;

  // After such a refusal the library is read again; the box then moves onto
  // the topic's current revision and keeps what was typed.
  $: if (sharpening?.conflict) rebase(topics, sharpening.topic);

  function rebase(current: readonly Topic[], stale: Topic) {
    const now = current.find((t) => t.tagId === stale.tagId);
    if (!sharpening || !now || now.revision === stale.revision) return;
    const untouched = sharpening.definition.trim() === stale.definition;
    sharpening = { ...sharpening, topic: now, definition: untouched ? now.definition : sharpening.definition, conflict: false };
  }

  // The words a proposed topic shows: they come from its meetings' transcripts.
  const meetingWords = (proposal: TopicProposal) => [proposal.draftName, ...proposal.hints];
  // The meeting words a sharpened definition adds to the topic's own.
  const addedTerms = (edit: NonNullable<typeof sharpening>) =>
    sharedTerms(edit.definition, meetingWords(edit.proposal)).filter((term) => !sharedTerms(edit.topic.definition, [term]).length);

  async function sharpen() {
    if (!sharpening || !provider.saveTopic || busy) return;
    const { topic, definition, confirm } = sharpening;
    const terms = addedTerms(sharpening);
    if (terms.length > 1 && !confirm) {
      sharpening = { ...sharpening, confirm: true };
      return;
    }
    busy = true;
    try {
      await provider.saveTopic({ tagId: topic.tagId, expectRevision: topic.revision, definition: definition.trim() });
      notice = `“${topic.label}” has its new definition.`;
      sharpening = null;
      dispatch("changed");
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      const conflict = refusal?.code === "revision-conflict";
      if (sharpening) {
        sharpening = { ...sharpening, conflict, error: conflict
          ? "Someone else changed this topic while you were editing. What you typed is kept. Check it, then save again."
          : topicRefusal(refusal, topic.label, "The definition could not be saved. Try again.") };
      }
      if (conflict) dispatch("changed");
    } finally {
      busy = false;
    }
  }

  $: void load(room);
  $: rooms = roomOptions;
  $: open = proposals.filter((p) => p.state === "open");
  $: plain = open.filter((p) => !p.flags.routine && !p.flags.edges);
  $: flagged = open.filter((p) => p.flags.routine || p.flags.edges);
  $: dismissed = proposals.filter((p) => p.state === "dismissed");
  $: linked = proposals.filter((p) => p.state === "linked");

  async function load(selected: string) {
    if (!provider.loadTopicProposals) return;
    const seq = ++loadSeq;
    try {
      const answer = await provider.loadTopicProposals(selected ? `id:${selected}` : undefined);
      if (seq !== loadSeq) return;
      proposals = answer.proposals ?? [];
      failed = false;
      // Every room with a proposal this list shows, linked ones included:
      // they are listed to be restored.
      if (!selected) roomOptions = [...new Map(proposals.map((p) => [p.roomId, p.room || "Unnamed room"])).entries()];
    } catch {
      if (seq !== loadSeq) return;
      failed = true;
      proposals = [];
    } finally {
      if (seq === loadSeq) loaded = true;
    }
  }

  async function act(proposal: TopicProposal, action: Parameters<NonNullable<DataProvider["decideTopicProposal"]>>[1], done: string) {
    if (!provider.decideTopicProposal || busy) return false;
    busy = true;
    notice = "";
    cardErrors = { ...cardErrors, [proposal.id]: "" };
    try {
      await provider.decideTopicProposal(proposal.id, action);
      notice = done;
      dispatch("changed");
      await load(room);
      return true;
    } catch (e) {
      const refusal = e instanceof AnnotationError ? e : null;
      const code = refusal?.code ?? "";
      const editing = action.action === "approve" && creating?.id === proposal.id ? creating : null;
      // Decided by someone else, or gone with a deleted meeting.
      const decided = code.startsWith("proposal-") || refusal?.status === 404;
      if (editing && code === "terms-from-meetings") {
        creating = { ...editing, confirm: true, terms: refusal?.terms };
      } else if (editing) {
        const name = editing.label.trim();
        // The form stays, so that what was typed is not lost.
        creating = { ...editing, retired: code === "topic-retired", error: decided ? "Someone else already decided about this proposed topic. To keep what you typed, copy it and use New topic in the Topics tab."
          : code === "topic-retired" ? `“${name}” was a topic that has been retired. Restore it in the Topics tab, choose another name, or create a separate topic with this name.`
          : topicRefusal(refusal, name, "The topic could not be created. Try again.") };
      } else {
        // On the card that was acted on, whatever else is open.
        const said = decided ? "Someone else already decided about this proposed topic. The list is up to date now."
          : code === "topic-retired" ? "That topic has been retired meanwhile. Choose another topic."
          : topicRefusal(refusal, "", "That did not work. Try again.");
        cardErrors = { ...cardErrors, [proposal.id]: said };
        if (code === "topic-retired") dispatch("changed");
        if (decided) {
          await load(room);
          // Its card may have gone with the reload.
          if (!proposals.some((p) => p.id === proposal.id && p.state === "open")) notice = said;
        }
      }
      return false;
    } finally {
      busy = false;
    }
  }

  // A name and a definition within the limit: what the server accepts.
  const canCreate = (draft: { label: string; definition: string }) =>
    !!draft.label.trim() && !!draft.definition.trim() && definitionRoom(draft.definition).left >= 0;

  // separate: beside the retired topic that has the name, as a new one.
  async function create(proposal: TopicProposal, separate = false) {
    if (!creating) return;
    const ok = await act(proposal, { requestId: newRequestId(), action: "approve", label: creating.label.trim(), definition: creating.definition.trim(), confirmTerms: creating.confirm, ...(separate ? { separate } : {}) }, `“${creating.label.trim()}” is a topic now. Its suggestions will need review like any other.`);
    if (ok) creating = null;
  }

  const focusOnMount = (node: HTMLElement) => {
    node.focus();
  };
</script>

<div class="grid gap-2 px-2.5 py-2 text-sm">
  <div class="flex items-start gap-2">
    <PreviewBadge />
    <p class="text-xs text-base-content/70">{TOPICS_PREVIEW_NOTE}</p>
  </div>
  <p class="text-xs text-base-content/70">
    Subjects that keep coming up in a room's meetings and that no topic covers yet. You only see a proposed topic when you can read every meeting it comes from.
  </p>
  {#if rooms.length > 1 || room}
    <label class="flex items-center gap-2 text-xs">Room
      <select class="select select-xs" bind:value={room} aria-label="Room">
        <option value="">All rooms</option>
        {#each rooms as [id, name] (id)}<option value={id}>{name}</option>{/each}
      </select>
    </label>
  {/if}
  {#if notice}<p class="text-xs" role="status">{notice}</p>{/if}
  {#if sharpening}
    {@const edit = sharpening}
    <div class="grid gap-1.5 rounded-box border border-base-300 p-3" aria-label={`Definition of ${edit.topic.label}`} role="group">
      <p class="text-xs">Sharpen the definition of “{edit.topic.label}” so it covers the proposed topic too?</p>
      <!-- A built-in topic keeps its phrase rules only on Cassini's own wording. -->
      {#if edit.topic.starter}<p class="text-xs text-base-content/70" role="note">{starterNote(edit.topic)}</p>{/if}
      <textarea use:focusOnMount class="textarea textarea-sm w-full" rows="3" aria-label="New definition" value={edit.definition}
        on:input={(e) => sharpening && (sharpening = { ...sharpening, definition: e.currentTarget.value, confirm: false })}></textarea>
      {#if edit.topic.starter && edit.definition.trim() !== edit.topic.definition}
        <p class="alert alert-warning alert-soft py-1.5 text-xs text-base-content" role="note">{STARTER_EDIT_WARNING}</p>
      {/if}
      {#if definitionRoom(edit.definition).left < 0}
        <p class="justify-self-end text-xs tabular-nums text-error" role="status">{definitionRoom(edit.definition).text}</p>
      {/if}
      <TopicMatchExamples {provider} definition={edit.definition} tagId={edit.topic.tagId} />
      {#if edit.confirm}
        <p class="text-xs" role="status">{termsNotice(addedTerms(edit), edit.proposal.room)}</p>
      {/if}
      {#if edit.error}
        <p class="text-xs text-error" role="alert">
          {edit.error}
          {#if edit.topic.definition !== edit.definition.trim()}<span class="block text-base-content/80">Current definition: {edit.topic.definition}</span>{/if}
        </p>
      {/if}
      <div class="flex justify-end gap-2">
        <button type="button" class="btn btn-ghost btn-xs" on:click={() => (sharpening = null)}>Not now</button>
        <button type="button" class="btn btn-neutral btn-xs" disabled={busy || !edit.definition.trim() || edit.definition.trim() === edit.topic.definition || definitionRoom(edit.definition).left < 0} on:click={sharpen}>{edit.confirm ? "Save definition anyway" : "Save definition"}</button>
      </div>
    </div>
  {/if}


  {#if failed}
    <p class="py-4 text-error" role="alert">Proposed topics could not be loaded. <button type="button" class="link" on:click={() => load(room)}>Try again</button></p>
  {:else if !loaded}
    <p class="py-4 text-base-content/60" role="status">Loading proposed topics…</p>
  {:else if open.length === 0}
    <p class="py-4 text-base-content/60">No proposed topics right now. Cassini looks at each room again after new meetings, and once a night.</p>
  {/if}

  {#each [...plain, ...flagged] as proposal (proposal.id)}
    {@const isFlagged = proposal.flags.routine || proposal.flags.edges}
    <details class="rounded-box border border-base-300 p-3" open={!isFlagged} aria-label={`Proposed topic: ${proposal.draftName}`}>
      <summary class="cursor-pointer">
        <span class="font-semibold">{proposal.draftName}</span>
        <span class="badge badge-ghost badge-sm ml-1">Proposed</span>
        <span class="ml-1 text-xs text-base-content/60">{proposal.meetings} {proposal.meetings === 1 ? "meeting" : "meetings"} on {proposal.days} {proposal.days === 1 ? "day" : "days"} · {proposal.room}</span>
        {#if proposal.flags.edges}<span class="ml-1 text-xs text-base-content/60">· mostly greetings and wrap-ups</span>{/if}
        {#if proposal.flags.routine}<span class="ml-1 text-xs text-base-content/60">· in most of the room's meetings</span>{/if}
      </summary>
      <div class="mt-2 grid gap-2">
        {#if proposal.hints.length}
          <p class="text-xs text-base-content/70">Words from meetings in {proposal.room}: {proposal.hints.join(", ")}</p>
        {/if}
        {#if proposal.nearest}<p class="text-xs">Close to the topic “{proposal.nearest.label}”: link it there if it is the same thing.</p>{/if}
        <ul class="grid gap-1">
          {#each proposal.evidence as e (e.meetingId)}
            <li class="text-xs">
              <!-- In another tab: opening the meeting here would close this sheet
                   and with it a name and a definition being typed. -->
              <a class="link font-medium" href={buildViewerHash({ meeting: e.meetingId, timeMs: e.startMs })} target="_blank" rel="noopener">{e.title}<ExternalLink
                  size={11} class="ml-0.5 inline align-baseline" aria-hidden="true" /><span class="sr-only"> (opens in a new tab)</span></a>
              <span class="text-base-content/60">{passageDay(e)}</span>
              {#if e.quote}<q class="text-base-content/75">{e.quote}</q>{/if}
            </li>
          {/each}
        </ul>
        {#if cardErrors[proposal.id]}<p class="text-xs text-error" role="alert">{cardErrors[proposal.id]}</p>{/if}
        {#if creating?.id === proposal.id}
          {@const draft = creating}
          <div class="grid gap-1.5 rounded-box bg-base-200 p-2">
            <p class="text-xs text-base-content/70">Proposed as: <strong>{proposal.draftName}</strong>{#if proposal.hints.length} · words from meetings in {proposal.room}: {proposal.hints.join(", ")}{/if}</p>
            <input class="input input-sm w-full" aria-label="Topic name" aria-describedby={draft.error ? `proposal-error-${proposal.id}` : undefined} maxlength="64" placeholder="Name it in your words" disabled={busy} value={draft.label} on:input={(e) => creating && (creating = { ...creating, label: e.currentTarget.value, confirm: false, error: "", retired: false })} />
            <textarea class="textarea textarea-sm w-full" rows="3" aria-label="Definition" aria-describedby={draft.error ? `proposal-error-${proposal.id}` : undefined} placeholder="What is this topic about?" disabled={busy} value={draft.definition}
              on:input={(e) => creating && (creating = { ...creating, definition: e.currentTarget.value, confirm: false, error: "" })}></textarea>
            {#if definitionRoom(draft.definition).left < 0}
              <p class="justify-self-end text-xs tabular-nums text-error" role="status">{definitionRoom(draft.definition).text}</p>
            {/if}
            <TopicMatchExamples {provider} definition={draft.definition} />
            <p class="text-xs text-base-content/70">{TOPIC_NOTICE}</p>
            {#if draft.confirm}
              <!-- The words the server objected to; it checks the proposal as it is now, which a pass may have renamed. -->
              <p class="text-xs" role="status">{termsNotice(draft.terms?.length ? draft.terms : sharedTerms(`${draft.label} ${draft.definition}`, meetingWords(proposal)), proposal.room)}</p>
            {/if}
            <!-- Tied to the fields, so a reader on either hears why it was refused. -->
            {#if draft.error}<p id={`proposal-error-${proposal.id}`} class="text-xs text-error" role="alert">{draft.error}</p>{/if}
            <div class="flex justify-end gap-2">
              <button type="button" class="btn btn-ghost btn-xs" on:click={() => (creating = null)}>Cancel</button>
              {#if draft.retired}
                <button type="button" class="btn btn-xs" disabled={busy || !canCreate(draft)} on:click={() => create(proposal, true)}>Create a separate topic</button>
              {/if}
              <button type="button" class="btn btn-neutral btn-xs" disabled={busy || !canCreate(draft)}
                on:click={() => create(proposal)}>{draft.confirm ? "Create topic anyway" : "Create topic"}</button>
            </div>
          </div>
        {:else if linking?.id === proposal.id}
          <div class="flex items-center gap-2">
            <select class="select select-xs" aria-label="Topic to link to" value={linking.tagId}
              on:change={(e) => linking && (linking = { ...linking, tagId: e.currentTarget.value })}>
              <option value="">Choose a topic</option>
              {#each topics as topic (topic.tagId)}<option value={topic.tagId}>{topic.label}</option>{/each}
            </select>
            <button type="button" class="btn btn-xs" disabled={busy || !linking.tagId}
              on:click={async () => {
                if (!linking) return;
                const target = topics.find((topic) => topic.tagId === linking?.tagId);
                if (await act(proposal, { requestId: newRequestId(), action: "link", tagId: linking.tagId }, "Linked to that topic.")) {
                  linking = null;
                  if (target && provider.saveTopic) sharpening = { proposal, topic: target, definition: target.definition, confirm: false, error: "" };
                }
              }}>Link</button>
            <button type="button" class="btn btn-ghost btn-xs" on:click={() => (linking = null)}>Cancel</button>
          </div>
        {:else}
          <div class="flex flex-wrap gap-2">
            <button type="button" class="btn btn-xs" on:click={() => (creating = { id: proposal.id, label: "", definition: "", confirm: false, error: "" })}>Create topic</button>
            <button type="button" class="btn btn-ghost btn-xs" disabled={topics.length === 0} on:click={() => (linking = { id: proposal.id, tagId: proposal.nearest?.tagId ?? "" })}>Link to topic</button>
            <button type="button" class="btn btn-ghost btn-xs" disabled={busy} on:click={() => act(proposal, { requestId: newRequestId(), action: "dismiss" }, "Dismissed: it will not be proposed again.")}>Dismiss</button>
          </div>
        {/if}
      </div>
    </details>
  {/each}

  {#if dismissed.length}
    <details class="text-xs">
      <summary class="cursor-pointer text-base-content/70">Dismissed ({dismissed.length})</summary>
      <ul class="mt-1 grid gap-1">
        {#each dismissed as proposal (proposal.id)}
          <li class="flex items-center gap-2">
            <span>{proposal.draftName}</span><span class="text-base-content/60">{proposal.room}</span>
            <button type="button" class="link" disabled={busy} aria-label={`Restore ${proposal.draftName}`} on:click={() => act(proposal, { requestId: newRequestId(), action: "restore" }, "Restored.")}>Restore</button>
          </li>
        {/each}
      </ul>
    </details>
  {/if}

  {#if linked.length}
    <!-- Restore takes back the link: the proposed topic is open again, and the
         topic it was linked to keeps its definition. -->
    <details class="text-xs">
      <summary class="cursor-pointer text-base-content/70">Linked ({linked.length})</summary>
      <ul class="mt-1 grid gap-1">
        {#each linked as proposal (proposal.id)}
          <li class="flex flex-wrap items-center gap-x-2">
            <span>{proposal.draftName}</span><span class="text-base-content/60">{proposal.room}</span>
            {#if proposal.linked}<span class="text-base-content/60">linked to “{proposal.linked.label}”</span>{/if}
            <button type="button" class="link" disabled={busy} aria-label={`Restore ${proposal.draftName}`}
              on:click={() => act(proposal, { requestId: newRequestId(), action: "restore" }, `Restored: “${proposal.draftName}” is a proposed topic again.`)}>Restore</button>
          </li>
        {/each}
      </ul>
    </details>
  {/if}
</div>
