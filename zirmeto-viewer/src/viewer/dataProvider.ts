import type { RoomNameState } from "./roomNames";
export { RoomNameError } from "./roomNames";
export type { RoomNameState } from "./roomNames";
// DataProvider seam (D-415).
//
// App.svelte used to call the loadArtifact/catalog module functions directly
// and branch inline on `audioPath ?? artifactPath` to pick a loader. That hard-
// wired the viewer to the static-fetch data source. DataProvider is a thin,
// typed seam over the EXISTING loader functions and types so App.svelte depends
// on an interface instead of concrete module functions. This is a pure internal
// refactor: StaticCatalogProvider wraps the same loaders and reproduces the
// exact routing that used to live in App.svelte, so standalone behaviour is
// unchanged.

import {
  loadArtifactFromDirectory,
  loadBundledArtifact,
  loadPortableArtifactFromAudioPath,
  loadPortableMeetingAnnotations,
  loadPortableMeetingSummary,
  switchPortableTranscript,
  PortableMeetingStore,
  type LoadedArtifact,
  type PortableMeetingSummary,
} from "./loadArtifact";
import {
  loadMeetingCatalog,
  loadMeetingsList,
  type MeetingCatalog,
  type MeetingCatalogEntry,
} from "./catalog";
import { readViewerBase, resolveAppBaseUrl } from "./appBase";
import type { InsightRecord } from "./insights";
import type { SpeakerSummaryChoice, SummaryRequestState } from "./meetingSummary";
import type {
  AnnotationRequest,
  AnnotationBatchRequest,
  AnnotationBatchResult,
  AnnotationResult,
  MeetingAnnotations,
  TagJob,
  TagUpdate,
  TagVocabulary,
  VocabularyTag,
} from "./annotations";
import type { SpeakerEditsDoc, SpeakerEditsState } from "./speakerEdits";
import type { MeetingSuggestions, ProposalAction, Topic, TopicBatchResult, TopicProposal, TopicDecision, TopicPassageRange, TopicMatchPreview, TopicLibrary, TopicQueue, TopicQueueQuery, TopicRevision, TopicSave, TopicTagRooms } from "./topics";
import {
  searchMeetingTranscripts,
  type MeetingSearchOptions,
  type MeetingSearchOutcome,
} from "./meetingSearch";
import type { ImportAccessState, ImportAudioDetails, ImportDuplicate, ImportFileRequest, ImportJobRecord, ImportSharee, ImportSharingRequest } from "./imports";

// Re-exported so a provider implemented outside this package (zirmeto-app's,
// which has an operator behind it) can type its methods without reaching past
// the viewing layer's published entry points.
export type { MeetingCatalogEntry, InsightRecord, MeetingSearchOptions, MeetingSearchOutcome };
// The import types, for the same reason: zirmeto-app's provider implements the
// optional import methods below.
export type { ImportAccessState, ImportAudioDetails, ImportDuplicate, ImportFileRequest, ImportJobRecord, ImportSharee, ImportSharingRequest };
// The speaker-edit types and their error, for the same reason: a provider with
// an operator behind it implements the two optional methods below.
export { SpeakerEditsError } from "./speakerEdits";
export type { SpeakerEditsDoc, SpeakerEditsErrorCode, SpeakerEditsState } from "./speakerEdits";

// How a meeting is (re)loaded. `fresh` skips every cache between the viewer and
// the published file: the recording at that path was republished, and the copy
// already read is the old one.
export interface LoadMeetingOptions {
  fresh?: boolean;
}

// AgentConnection is what a person needs to connect an agent: the MCP
// endpoint, and where Nextcloud makes the app password it authenticates with
// (null when the page cannot tell).
export interface AgentConnection {
  endpoint: string;
  appPasswordsUrl: string | null;
}

// DataProvider mirrors ONLY what App.svelte actually calls. Every method is
// keyed off a MeetingCatalogEntry (or nothing) so the caller never has to know
// whether a meeting is a packed `.opus` (audioPath) or a loose artifact
// directory (artifactPath) — that routing lives in the implementation.
export interface DataProvider {
  loadRoomName?(roomId: string): Promise<RoomNameState>;
  saveRoomName?(roomId: string, customName: string | null, expectRevision: number): Promise<RoomNameState>;
  // Runtime meeting catalog, or null when there is no catalog at all (a
  // standalone single-artifact export). An empty-but-present catalog is NOT
  // null — it means catalog/list mode with zero meetings.
  loadCatalog(): Promise<MeetingCatalog | null>;
  // Load a meeting's full artifact, routing on audioPath (packed `.opus`) vs
  // artifactPath (loose dev-only directory).
  loadMeetingForEntry(entry: MeetingCatalogEntry, options?: LoadMeetingOptions): Promise<LoadedArtifact>;
  // Lightweight speaker/segment/duration counts for catalog card hydration.
  // Only meaningful for audioPath (portable) entries; null otherwise.
  loadMeetingSummary(entry: MeetingCatalogEntry): Promise<PortableMeetingSummary | null>;
  // Switch the active transcript on an already-loaded portable meeting.
  switchTranscript(entry: MeetingCatalogEntry, transcriptId: string): Promise<LoadedArtifact>;
  // No-catalog standalone fallback: a single bundled artifact next to index.html.
  loadBundledArtifact(): Promise<LoadedArtifact>;

  // OPTIONAL (D-626): assemble the picked meetings into one
  // zirmeto.meetings.context.v1 document — the bytes `zirmeto-nc meetings context`
  // prints for the same ids in the same order.
  //
  // Optional because it is a capability, not a fallback: a deployment either
  // has a producer that can assemble the bundle or it has none, and there is no
  // third answer where the viewer assembles a lookalike from what it happens to
  // have downloaded. Two implementations of one published format is exactly the
  // drift the version string exists to make visible, so the absence of this
  // method is the honest answer for a standalone export — App.svelte reads it
  // as "this build does not offer Prepare" and offers nothing.
  //
  // Meetings arrive in the order the caller picked them, because that is the
  // order the document prints in.
  loadContextBundle?(entries: readonly MeetingCatalogEntry[]): Promise<string>;

  // OPTIONAL (D-721): the insight runs this caller may read — `GET insights`,
  // newest first. Every run, whatever its status: a queued or running insight
  // belongs in the list too, or it materialises out of nowhere a minute later.
  //
  // Optional for the same reason loadContextBundle is, and it is the same
  // fact: an insight exists because an operator ran one. A standalone export
  // has no operator, so it has no insights — and the type filter, the cards and
  // the document all go with the absence of this method rather than rendering
  // an empty shelf that implies a feature this build does not have.
  //
  // The whole list is returned, not a page of it: this reads one caller's own
  // runs, and the list is the size of what one person asked for.
  listInsights?(): Promise<InsightRecord[]>;

  // OPTIONAL (D-721): one insight's document — the `document` field of
  // `GET insights/<id>`, which is markdown.
  //
  // Separate from listInsights because the wire is: listing N insights must not
  // carry N documents. A provider that lists insights but cannot fetch a
  // document is a coherent state — the cards still appear, and the sheet says
  // it cannot show the answer here rather than showing an empty page.
  loadInsightDocument?(id: string): Promise<string>;

  // OPTIONAL (D-746): tags and marks. The operator writes them into the
  // recordings, so a standalone export has none of these and hides tagging.
  // Each rejects with an AnnotationError when the operator refuses.
  loadTagVocabulary?(): Promise<TagVocabulary>;
  loadMeetingAnnotations?(entry: MeetingCatalogEntry): Promise<MeetingAnnotations>;
  applyAnnotationOps?(
    entry: MeetingCatalogEntry,
    request: AnnotationRequest,
  ): Promise<AnnotationResult>;

  applyAnnotationBatch?(request: AnnotationBatchRequest): Promise<AnnotationBatchResult>;

  // OPTIONAL (D-746): managing a tag across every recording that carries it.
  // A rename, merge or delete runs as a job; loadTagJob polls it.
  updateTag?(tagId: string, update: TagUpdate): Promise<{ tag: VocabularyTag; job: TagJob | null }>;
  mergeTag?(tagId: string, intoTagId: string): Promise<TagJob>;
  deleteTag?(tagId: string): Promise<TagJob>;
  loadTagJob?(): Promise<TagJob | null>;

  // OPTIONAL: the topic library (docs/topic-suggestions.md) — `GET|POST
  // annotations/topics/library…`. Only an operator with topic suggestions
  // switched on serves it; loadTopicLibrary answers {enabled:false}
  // otherwise, and the Topics tab stays hidden. Writes reject with an
  // AnnotationError whose code the editor acts on: label-taken,
  // topic-retired (with the retired topic's tagId), label-exists (with the
  // tagId of the caller's tag that has the name), busy, revision-conflict,
  // rate-limited, library-full, disabled, not-found. topicRefusal
  // (topics.ts) words them.
  previewTopicMatches?(definition: string, tagId?: string, signal?: AbortSignal, page?: number): Promise<TopicMatchPreview>;
  loadTopicLibrary?(): Promise<TopicLibrary>;
  // filesUnchanged: saved, but the job that rewrites the caller's recordings
  // with the new name or look did not start.
  saveTopic?(save: TopicSave): Promise<{ topic: Topic; job?: TagJob | null; filesUnchanged?: boolean }>;
  // One page of a topic's history, oldest first. earlier: there are older
  // revisions, read by asking again with it as `before`.
  loadTopicHistory?(tagId: string, before?: number): Promise<{ revisions: TopicRevision[]; earlier?: number }>;
  redactTopicRevision?(tagId: string, revision: number): Promise<void>;
  loadTopicTagRooms?(tagId: string): Promise<TopicTagRooms>;

  // OPTIONAL: suggestions for one meeting and the decisions on them —
  // `GET|POST annotations/topics/meetings/<id>…`. A static export has none,
  // so the public viewer never shows a suggestion. A confirm answers the
  // meeting's new annotations, as applyAnnotationOps does.
  loadMeetingSuggestions?(entry: MeetingCatalogEntry): Promise<MeetingSuggestions>;
  decideSuggestion?(entry: MeetingCatalogEntry, tagId: string, decision: TopicDecision, requestId: string, passages?: TopicPassageRange[]): Promise<{ annotations?: AnnotationResult; replayed?: boolean }>;

  // OPTIONAL: the review queue across the caller's meetings and a decision
  // of one topic on many of them (at most 100), each as a single decision
  // would be made.
  loadReviewQueue?(query?: TopicQueueQuery): Promise<TopicQueue>;
  // OPTIONAL: recurring-topic proposals, per room, and what people decide
  // about them. Approve answers 409 terms-from-meetings (with the terms) when
  // the typed label and definition reuse two or more distinct draft terms and
  // confirmTerms was not set.
  loadTopicProposals?(room?: string): Promise<{ enabled: boolean; proposals?: TopicProposal[] }>;
  decideTopicProposal?(id: string, action: ProposalAction & { requestId: string }): Promise<{ proposal: { id: string; state: string }; topic?: { tagId: string } }>;
  decideSuggestionBatch?(request: { requestId: string; tagId: string; meetingIds: string[]; decision: "confirm" | "reject" }): Promise<{ results: TopicBatchResult[] }>;

  // OPTIONAL (D-736): what was SAID across the meetings this caller can read —
  // `GET published/search`.
  //
  // Optional for the same reason the two above are: a standalone export has no
  // operator, so there is nothing to ask, and the absence of this method is how
  // the shell knows to keep offering the local title/date filter alone rather
  // than a transcript search that can only ever answer nothing.
  //
  // The outcome is a tagged union rather than a hit array precisely because
  // "the archive is unreachable" and "nothing was said about that" must not
  // arrive here as the same value.
  searchMeetings?(query: string, options?: MeetingSearchOptions): Promise<MeetingSearchOutcome>;

  // OPTIONAL (D-749): retry a FAILED run — `POST insights/<id>/retry` — and
  // return the run as it now stands. The operator answers 409 for a run that
  // is not failed, which the implementation reports as its own sentence.
  //
  // Optional for the same reason the two above are: a retry is an operator
  // doing work, and a build with no operator offers no Retry control rather
  // than one that fails. The browse card and the document sheet both render it
  // when this exists, so a failed run is recoverable from wherever it is seen
  // rather than only from the panel that started it.
  retryInsight?(id: string): Promise<InsightRecord>;

  // OPTIONAL (D-791): rename a run — `POST insights/<id>/name` — and return the
  // run as it now stands. An empty name clears it, and the headline falls back
  // to the question. Only the run's creator may, which every run this caller
  // can list already is. Optional for the reason retry is: the name is stored
  // by the operator, so a build with none offers no rename rather than one that
  // fails.
  renameInsight?(id: string, name: string): Promise<InsightRecord>;

  // OPTIONAL (#499): delete a finished run and its document — `POST
  // insights/<id>/delete`. The operator deletes the document from the caller's
  // Files as them, so it lands in their trash bin, and refuses a queued or
  // running run (409). Only the run's creator may. Optional for the reason
  // rename is: a build with no operator offers no Delete rather than one that
  // fails.
  deleteInsight?(id: string): Promise<void>;

  // OPTIONAL (D-792): where an insight's document opens in Nextcloud Files —
  // its folder, scrolled to the file — or "" when it has no document.
  //
  // Optional because only a build inside Nextcloud has a Files app to open. A
  // standalone export does not implement it, and the document sheet offers no
  // "Open in Files" rather than a link to nowhere. Sharing is left to Files'
  // own share sidebar, so Zirmeto needs no share dialog of its own.
  insightFilesUrl?(record: InsightRecord): string;

  // OPTIONAL (D-861): delete a meeting everywhere — `POST
  // annotations/meetings/<id>/delete`. The operator checks the caller can
  // read the meeting (the same rule as marking it), moves the recording into
  // the archive owner's Nextcloud trashbin and removes the meeting from every
  // serving surface; nothing restores it from here.
  //
  // Optional for the reason the tag writes are: only an operator can remove
  // the published recording, so a standalone export offers no Delete control
  // rather than one that fails. Rejects with an AnnotationError — a 404 means
  // the meeting already left the caller's readable set, which after a delete
  // is the terminal answer, and a 409 means the meeting is busy right now and
  // the delete may simply be retried.
  deleteMeeting?(entry: MeetingCatalogEntry): Promise<void>;

  // OPTIONAL: people's edits to a meeting's speakers — `GET|POST
  // annotations/meetings/<id>/speakers`. Saying that several people used one
  // participant's device separates the voices in that device's own audio, and
  // the operator republishes the recording with them (speakerEdits.ts).
  //
  // Optional for the reason the tag writes are: only an operator holds a
  // participant's own audio and can republish a recording. Both must exist for
  // the People panel to offer anything; a provider without them shows the
  // speakers the recording already has, voices included, and nothing to change.
  //
  // saveSpeakerEdits sends the whole desired document with the revision it was
  // made from and answers the new state (`applying`). It rejects with a
  // SpeakerEditsError: revision-conflict, busy, invalid,
  // diarization-unavailable, unavailable (with the reason), rate-limited
  // (with retryAfterMs) or not-found.
  //
  // `summary` says what the save does with the meeting's summary: "keep" (the
  // default) or "rewrite", a model call only an administrator or a moderator
  // of the room may ask for (the state's canRewriteSummary, D-814).
  loadSpeakerEdits?(entry: MeetingCatalogEntry): Promise<SpeakerEditsState>;
  saveSpeakerEdits?(
    entry: MeetingCatalogEntry,
    expectRevision: number,
    doc: SpeakerEditsDoc,
    summary?: SpeakerSummaryChoice,
  ): Promise<SpeakerEditsState>;

  // OPTIONAL (D-828): meeting import capabilities —
  // the Import tab renders only when a provider can stage, start and list.
  //
  // Optional for the reason every capability above is: an import is an operator
  // ingesting a file into the Nextcloud archive. A standalone export, the public
  // single-meeting view and a bundled artifact have no operator and no archive,
  // so the tab is absent rather than present and failing.
  //
  // stageImportUpload first registers the upload with the operator — source
  // name, size and the SHARING, which is final from then on — then puts the
  // file into the CALLER'S OWN Files (the operator later pulls it as the
  // caller and removes it after a successful import) and resolves to the
  // staged path startImports is given. Progress is byte-level, for the
  // per-file bar. With audio, the file is a recording the server builds into
  // a meeting with that title and start (#505), also final from then on.
  stageImportUpload?(
    file: File,
    onProgress?: (sentBytes: number, totalBytes: number) => void,
    sharing?: ImportSharingRequest,
    audio?: ImportAudioDetails,
  ): Promise<string>;
  // startImports queues registered uploads whose bytes have landed. A file is
  // named by its staged path only; sharing was decided at registration.
  startImports?(files: ImportFileRequest[]): Promise<ImportJobRecord[]>;
  listImports?(): Promise<ImportJobRecord[]>;
  // findImportDuplicates says which of these content ids the archive already
  // holds, before their files are uploaded (#475). The import re-checks, so
  // a provider without it only costs the upload.
  findImportDuplicates?(contentIds: string[]): Promise<ImportDuplicate[]>;
  // askImportAccess asks the owner of the meeting holding this recording,
  // which the person cannot open, to share it with them (#475). Without it
  // the Import sheet offers no way to ask.
  askImportAccess?(contentId: string): Promise<ImportAccessState>;
  // The largest file this server imports, as the last listImports said; until
  // then, undefined (the panel assumes the most any server takes).
  importMaxFileBytes?(): number | undefined;
  // Where an agent outside Zirmeto connects to read meetings as this person
  // (D-813), for the "Connect an agent" panel. Optional like every capability
  // here: only an operator behind Nextcloud serves the MCP endpoint, so a
  // standalone export, the public view and a bundled artifact offer no way in
  // rather than instructions that cannot work.
  agentConnection?(): AgentConnection;
  cancelImport?(id: string): Promise<void>;
  retryImport?(id: string): Promise<void>;
  removeImport?(id: string): Promise<void>;
  clearImportStaging?(): Promise<void>;
  // Who a meeting can be shared with: Nextcloud's own sharee search, narrowed
  // to the principal kinds recording shares accept (users, groups, Teams).
  searchImportSharees?(query: string): Promise<ImportSharee[]>;
  // A meeting's summary as its readers can ask for it (D-814,
  // meetingSummary.ts): what writing or replacing it would cost, and asking.
  // requestSummary rejects with a SummaryRequestError. Optional: only an
  // operator can write a summary into a published meeting.
  loadSummaryRequestState?(entry: MeetingCatalogEntry): Promise<SummaryRequestState>;
  requestSummary?(entry: MeetingCatalogEntry, replace: boolean): Promise<SummaryRequestState>;
}

// resolvePublishedUrl locates a file in the operator's published archive.
//
// It mirrors catalog.ts's own resolveCatalogUrl, which is the rule that already
// decides where `published/catalog.json` is fetched from: in the embedded build
// the archive is served by the operator under the captured AppAPI proxy base,
// and everywhere else it is resolved against the SPA's own base. Exported so a
// provider outside this package resolves it identically rather than
// re-deriving a second answer.
export function resolvePublishedUrl(path: string): string {
  const viewerBase = readViewerBase();
  if (viewerBase) {
    return new URL(`published/${path}`, viewerBase).toString();
  }
  return new URL(`published/${path}`, resolveAppBaseUrl()).toString();
}

// StaticCatalogProvider is the standalone/portable export's implementation: it
// serves meetings from the static-fetch loaders (catalog.json + published
// `.opus`/loose directories). It owns its own PortableMeetingStore so the
// portable manifest/body caches are scoped to this provider instead of being
// implicitly module-global.
//
// It deliberately does NOT implement loadContextBundle. There is no operator
// behind a static export — nothing that can produce the bundle — and the
// alternative, assembling one in the browser from the `.opus` files it can
// already read, would be a second implementation of a published format that
// looks right and drifts. Saying "I cannot" is the honest answer, and the
// Prepare affordance simply does not appear.
//
// It implements neither insight method for the same reason, and it is the
// stronger case: an insight is a stored run, and a static export has nowhere
// for one to have been stored. A build with no insights and a build whose
// insights failed to load are different states (D-721), and the way this one
// says which it is, is by not offering the capability at all — so the type
// filter is absent rather than reading "Insights 0".
//
// It reads the tag methods it can and offers none of the ones it cannot. A
// recording carries its own tags and marks, so loadMeetingAnnotations answers
// from the file — but only an operator writes marks, and only an operator holds
// the vocabulary that gives a tag its colour and icon. Offering the read and
// withholding the writes is what makes the surface honestly read-only: the
// marks draw, and every control that would change them is absent rather than
// present and inert (D-775).
export class StaticCatalogProvider implements DataProvider {
  private readonly portableStore = new PortableMeetingStore();

  loadCatalog(): Promise<MeetingCatalog | null> {
    return loadMeetingCatalog();
  }

  // Offered unconditionally: the module itself answers `unsupported` when there
  // is no operator base to resolve, which is the same answer this method would
  // have to give and keeps the decision in one place.
  searchMeetings(query: string, options?: MeetingSearchOptions): Promise<MeetingSearchOutcome> {
    return searchMeetingTranscripts(query, options);
  }

  async loadMeetingForEntry(entry: MeetingCatalogEntry, options: LoadMeetingOptions = {}): Promise<LoadedArtifact> {
    // Primary published path: a `.opus` portable meeting loads via its
    // audioPath. Directory loading (artifactPath) is a dev-only affordance used
    // only when an entry has no audioPath — so audioPath is checked first even
    // if both happen to be present.
    const filePath = entry.meetingPath ?? entry.audioPath;
    if (filePath) {
      return loadPortableArtifactFromAudioPath(filePath, this.portableStore, options);
    }
    if (entry.artifactPath) {
      return loadArtifactFromDirectory(entry.artifactPath);
    }
    throw new Error(`Meeting ${entry.id} is missing artifactPath and audioPath`);
  }

  loadMeetingSummary(entry: MeetingCatalogEntry): Promise<PortableMeetingSummary | null> {
    const filePath = entry.meetingPath ?? entry.audioPath;
    if (!filePath) {
      return Promise.resolve(null);
    }
    return loadPortableMeetingSummary(filePath, this.portableStore);
  }

  // The file's own tags, in the shape the operator's route returns, so the
  // marks session cannot tell where they came from.
  //
  // A loose artifact directory (artifactPath) has no manifest to carry them, and
  // an unannotated recording has none to carry: both read as "none", which is a
  // different state from "this build cannot show tags" — that one is said by
  // this method not existing at all.
  async loadMeetingAnnotations(entry: MeetingCatalogEntry): Promise<MeetingAnnotations> {
    const none: MeetingAnnotations = {
      meetingId: entry.id,
      revision: 0,
      annotations: null,
      resolved: null,
    };
    const filePath = entry.meetingPath ?? entry.audioPath;
    if (!filePath) {
      return none;
    }
    const portable = await loadPortableMeetingAnnotations(filePath, this.portableStore);
    if (!portable) {
      return none;
    }
    return {
      meetingId: entry.id,
      revision: portable.revision,
      annotations: {
        format: portable.format,
        revision: portable.revision,
        audioOpusSha256: portable.audioOpusSha256,
        tagNamespace: portable.tagNamespace,
        tags: portable.tags.map((tag) => ({ ...tag })),
        items: portable.items.map((item) => ({ ...item, target: { ...item.target } })),
      },
      resolved: portable.resolved,
    };
  }

  switchTranscript(entry: MeetingCatalogEntry, transcriptId: string): Promise<LoadedArtifact> {
    const filePath = entry.meetingPath ?? entry.audioPath;
    if (!filePath) {
      return Promise.reject(
        new Error(`Meeting ${entry.id} has no audioPath; cannot switch transcript`),
      );
    }
    return switchPortableTranscript(filePath, transcriptId, this.portableStore);
  }

  loadBundledArtifact(): Promise<LoadedArtifact> {
    return loadBundledArtifact();
  }
}

// OperatorListProvider reads the meeting list from the operator's
// `published/meetings-list` endpoint (D-701) instead of from catalog.json.
//
// Only the LIST comes from there. Everything else — artifacts, summaries,
// transcript switching — is an asset fetch that has not changed, so it is
// delegated to a wrapped StaticCatalogProvider rather than reimplemented. That
// also keeps a single PortableMeetingStore behind both, so the portable
// manifest cache is not split in half.
//
// Why the viewer wants the endpoint at all, given it fetches the whole list
// either way and filters client-side: catalog.json cannot distinguish a
// substrate failure from an empty archive. It answers 200 with an empty catalog
// when the per-caller scan fails or the recordings mount is missing, and
// App.svelte then replaces the list with nothing — the archive silently blanks
// during a Nextcloud hiccup, and recovers only on the next poll that happens to
// succeed. The endpoint reports those as an error status, which throws, and the
// refresh path already knows how to keep the last known-good list and surface
// the reason.
//
// Server-side narrowing (from/to/room) is deliberately NOT used yet. The list
// view filters and groups client-side over the full set, and moving that to the
// server is a separate decision about a much larger archive than any deployment
// currently has.
export class OperatorListProvider implements DataProvider {
  private readonly assets = new StaticCatalogProvider();
  // Latched once the endpoint answers 404, so a deployment that does not serve
  // it does not pay a failed request on every refresh poll. The cost is that an
  // operator upgraded while this tab stays open keeps using catalog.json until
  // a reload — strictly no worse than the behaviour before this class existed.
  private endpointAbsent = false;

  async loadCatalog(): Promise<MeetingCatalog | null> {
    if (!this.endpointAbsent) {
      const result = await loadMeetingsList();
      if (result.status === "ok") {
        return result.catalog;
      }
      this.endpointAbsent = true;
    }
    // catalog.json remains the fallback for an operator older than the
    // endpoint, and for one publishing to the local sink, which does not serve
    // it. A failure HERE still throws, exactly as it did before.
    return this.assets.loadCatalog();
  }

  loadMeetingForEntry(entry: MeetingCatalogEntry, options?: LoadMeetingOptions): Promise<LoadedArtifact> {
    return this.assets.loadMeetingForEntry(entry, options);
  }

  loadMeetingSummary(entry: MeetingCatalogEntry): Promise<PortableMeetingSummary | null> {
    return this.assets.loadMeetingSummary(entry);
  }

  switchTranscript(entry: MeetingCatalogEntry, transcriptId: string): Promise<LoadedArtifact> {
    return this.assets.switchTranscript(entry, transcriptId);
  }

  loadBundledArtifact(): Promise<LoadedArtifact> {
    return this.assets.loadBundledArtifact();
  }
}
