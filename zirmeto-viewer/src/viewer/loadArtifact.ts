import {
  validateDisplayTranscriptV1,
  buildTranscriptIndex,
  validateReadableTranscriptV1,
  validateTranscriptWordsV1,
} from "../core/transcript";
import type {
  DisplayTranscriptV1,
  ReadableTranscriptV1,
  TranscriptIndex,
  TranscriptSpeaker,
  TranscriptWordsV1,
} from "../core/types";
import {
  buildDisplayTranscriptFromArtifacts,
  buildReadableTranscriptFromPortable,
  buildTranscriptWordsFromPortable,
  readSplitDevices,
  extractPortableManifestFromArrayBuffer,
  extractTranscriptionDocument,
  getDefaultTranscriptId,
  listAvailableTranscripts,
  loadPortableTranscriptBody,
  pickDisplayForTranscript,
  readPortableAnnotations,
  readPortableSummaryMarkdown,
  type ExtractedPortableManifest,
  type PortableAnnotations,
  type PortableMeetingManifest,
  type PortableTranscriptDescriptor,
  type PortableTranscriptEntry,
} from "./portable";
import { get } from "svelte/store";

import { LL } from "../i18n";
import { readViewerBase, resolveAppBaseUrl } from "./appBase";
import { formatMeetingStartWithDay, parseRecordedAtUtc } from "./meetingTime";
import { portableRecordedAtUtc } from "../../scripts/meeting-start.mjs";
import { withoutSplitDevices } from "../core/speakers";
import { readSummaryStatus, type SummaryStatus } from "./meetingSummary";

export interface LoadedArtifact {
  transcriptionOnly?: boolean;
  transcriptionStatus?: { status: "completed" | "skipped" | "failed"; reason?: string };
  // What the summary step did (processing.meetingSummary, D-814); absent in
  // files from before it was recorded.
  summaryStatus?: SummaryStatus;
  transcript: TranscriptWordsV1;
  displayTranscript: DisplayTranscriptV1 | null;
  readableTranscript: ReadableTranscriptV1 | null;
  summary: string | null;
  index: TranscriptIndex;
  audioSrc: string;
  captionsSrc: string | null;
  chaptersSrc: string | null;
  timingPrecision: ArtifactTimingPrecision;
  metadata: ArtifactMetadata | null;
  /**
   * The producer already clipped this artifact's word ends to the audio it
   * measured (manifest `provenance.wordTimings.endsBoundedByAudio`).
   *
   * The viewer carries a display-time repair for the opposite case, where a
   * word's end was stamped at the next acoustic onset and so ran across the
   * following silence. That repair must not run on an artifact whose ends are
   * already measured: it would clip a genuinely long word — 1.44 s against a
   * 240 ms median, in the fp32 evidence that put this flag here — back to its
   * 1 s budget and undo the production fix. False for every artifact that
   * predates the marker, which is all 197 published meetings.
   */
  wordEndsBoundedByAudio: boolean;
  availableTranscripts: PortableTranscriptDescriptor[];
  currentTranscriptId: string;
  /**
   * The revision of people's speaker edits this recording was published with
   * (`x-speakerEdits.editsRevision` on its default transcript's
   * speech-to-text step), whether they renamed a speaker or separated voices.
   * Absent when it carries none: nobody edited the speakers, or the edits
   * applied changed nothing and the operator published the original
   * speakers. The People panel compares it with what the operator has
   * applied, to say when the copy on screen is the older one.
   */
  speakerEditsRevision?: number;
  /**
   * Which summary this recording has: the SHA-256 of one rewritten for
   * people's speaker edits (`x-speakerEdits.summary.sha256`, beside
   * `editsRevision`), absent for the build's own. The People panel compares
   * it with the one the operator last published, which an apply that leaves
   * the summary alone still names.
   */
  speakerSummarySha256?: string;
  /**
   * The devices whose voices were separated, with the names the file gives
   * them (the roster entries marked `x-separatedInto` in a portable `.opus`).
   * Where no
   * operator says what the participants were (an embed, a static export),
   * the People panel names a split device from here, so a device whose
   * voices are all named still goes by its own name.
   */
  splitDevices?: TranscriptSpeaker[];
}

export type ArtifactTimingPrecisionLevel = "word" | "mixed" | "segment";

export interface ArtifactTimingPrecision {
  level: ArtifactTimingPrecisionLevel;
  label: string;
  detail: string;
}

export interface ArtifactMetadataRow {
  label: string;
  value?: string;
  values?: string[];
  tone?: "normal" | "code";
}

export interface ArtifactMetadataSection {
  title: string;
  rows: ArtifactMetadataRow[];
}

export interface ArtifactRecordingFacts {
  // The file's own record of when the recording started, as a UTC instant:
  // manifest meeting.recordedAtUtc, else a DATE tag that is not the pack stamp
  // (scripts/meeting-start.mjs). Null when it states neither.
  recordedAtUtc: string | null;
  processedAtUtc: string | null;
  model: string | null;
  words: number | null;
  passages: number | null;
  meetingId: string | null;
}

export interface ArtifactMetadata {
  sourceKind: string;
  sections: ArtifactMetadataSection[];
  rawJson: string;
  recording: ArtifactRecordingFacts;
}

export interface PortableMeetingSummary {
  speakerCount: number;
  segmentCount: number;
  digestDurationMs: number;
}

const DEFAULT_TRANSCRIPT_PATH = "./transcript.words.v1.json";
const DEFAULT_DISPLAY_TRANSCRIPT_PATH = "./transcript.display.v1.json";
const DEFAULT_READABLE_TRANSCRIPT_PATH = "./transcript.readable.v1.json";
const DEFAULT_SUMMARY_PATH = "./summary.md";
const DEFAULT_CAPTIONS_PATH = "./captions.vtt";
const DEFAULT_CHAPTERS_PATH = "./chapters.vtt";
// 1 MB - 1. Portable manifests carry an index + per-transcript chunk sets in the
// OpusTags header; a single transcript runs ~220 KB compressed, so 256 KB
// stopped covering common cases and was forcing the full-file fallback. 1 MB
// covers ~4 typical transcripts before the fallback kicks in.
const PORTABLE_METADATA_RANGE_END = 1048575;

// PortableMeetingStore owns the portable manifest + body caches that used to be
// module-level singletons (implicitly global state shared across every meeting
// load). Relocating them onto an instance lets a DataProvider own its own cache
// (see dataProvider.ts) so the state is no longer global. A single module-level
// default instance (defaultPortableStore) keeps the exported free functions —
// and therefore every existing call site and test — behaving identically.
export class PortableMeetingStore {
  // resolved audioUrl → in-flight/resolved extracted manifest.
  private readonly manifestCache = new Map<string, Promise<ExtractedPortableManifest>>();
  // resolved audioUrl → transcriptId → parsed body. Lets the switcher round-trip
  // A → B → A without re-fetching or re-decompressing payloads.
  private readonly bodyCache = new Map<string, Map<string, unknown>>();

  // `fresh` drops what is cached for this file and reads it from the server:
  // the recording at this path was republished (its speakers changed), and
  // both the parsed copy here and the browser's copy are the old one. The
  // read replaces the browser's copy ("reload", not "no-store"), so what reads
  // the file next — the player's range requests included — gets the new bytes.
  async loadManifest(audioUrl: string, options: { fresh?: boolean } = {}): Promise<ExtractedPortableManifest> {
    if (options.fresh) {
      this.manifestCache.delete(audioUrl);
      this.bodyCache.delete(audioUrl);
    }
    let manifestPromise = this.manifestCache.get(audioUrl);
    if (!manifestPromise) {
      manifestPromise = fetchPortableManifest(audioUrl, options.fresh ? { cache: "reload" } : {});
      this.manifestCache.set(audioUrl, manifestPromise);
    }
    try {
      return await manifestPromise;
    } catch (error) {
      this.manifestCache.delete(audioUrl);
      this.bodyCache.delete(audioUrl);
      throw error;
    }
  }

  peekManifest(audioUrl: string): Promise<ExtractedPortableManifest> | undefined {
    return this.manifestCache.get(audioUrl);
  }

  primeBodies(
    audioUrl: string,
    manifest: PortableMeetingManifest,
    currentTranscriptId: string,
  ): void {
    // The initial extract already resolved the default words and display
    // bodies. Seed the cache so a round-trip back to default skips re-decoding.
    const bucket = this.bucketFor(audioUrl);
    if (manifest.transcript && !bucket.has(currentTranscriptId)) {
      bucket.set(currentTranscriptId, manifest.transcript);
    }
    const displayEntry = pickDisplayForTranscript(manifest, currentTranscriptId);
    if (displayEntry && manifest.displayTranscript && !bucket.has(displayEntry.id)) {
      bucket.set(displayEntry.id, manifest.displayTranscript);
    }
  }

  async loadBody(
    audioUrl: string,
    bodyId: string,
    tags: Record<string, string>,
    entry: PortableTranscriptEntry,
  ): Promise<unknown> {
    const bucket = this.bucketFor(audioUrl);
    const cached = bucket.get(bodyId);
    if (cached !== undefined) {
      return cached;
    }
    const body = await loadPortableTranscriptBody(tags, entry.payloadRef);
    bucket.set(bodyId, body);
    return body;
  }

  async availableTranscripts(
    audioUrl: string,
    manifest: PortableMeetingManifest,
    currentId: string,
    tags: Record<string, string>,
  ): Promise<PortableTranscriptDescriptor[]> {
    const descriptors = listAvailableTranscripts(manifest);
    const items = manifest.transcript?.items;
    if (!manifest.x || (Array.isArray(items) && items.length)) return descriptors;

    // Older indices can omit wordCount. Only check siblings if their words
    // could change a style, and require a verified body for a positive count.
    const candidates = manifest.transcripts?.filter(e => e.id !== currentId && e.wordCount !== 0);
    if (!candidates?.length) return descriptors;
    const ordinary = listAvailableTranscripts(manifest, true);
    if (!ordinary.some((t, i) => t.style !== descriptors[i].style)) return descriptors;
    for (const entry of candidates) {
      try {
        const sibling = (await this.loadBody(audioUrl, entry.id, tags, entry)) as PortableMeetingManifest["transcript"];
        if (Array.isArray(sibling?.items) && sibling.items.length) return ordinary;
      } catch {
        // A damaged alternate still reports its own error when selected.
      }
    }
    return descriptors;
  }

  private bucketFor(audioUrl: string): Map<string, unknown> {
    let bucket = this.bodyCache.get(audioUrl);
    if (!bucket) {
      bucket = new Map();
      this.bodyCache.set(audioUrl, bucket);
    }
    return bucket;
  }
}

// Module-level default store: keeps the exported free functions' behaviour
// identical to the previous module-level singletons for callers (and tests)
// that do not pass their own store.
const defaultPortableStore = new PortableMeetingStore();

export async function loadBundledArtifact(): Promise<LoadedArtifact> {
  return loadArtifactFromPaths({
    transcriptPath: resolveAppAssetUrl(DEFAULT_TRANSCRIPT_PATH),
    displayTranscriptPath: resolveAppAssetUrl(DEFAULT_DISPLAY_TRANSCRIPT_PATH),
    readableTranscriptPath: resolveAppAssetUrl(DEFAULT_READABLE_TRANSCRIPT_PATH),
    summaryPath: resolveAppAssetUrl(DEFAULT_SUMMARY_PATH),
    manifestPath: resolveAppAssetUrl("./manifest.json"),
    captionsPath: resolveAppAssetUrl(DEFAULT_CAPTIONS_PATH),
    chaptersPath: resolveAppAssetUrl(DEFAULT_CHAPTERS_PATH),
  });
}

export async function loadArtifactFromDirectory(basePath: string): Promise<LoadedArtifact> {
  return loadArtifactFromPaths({
    transcriptPath: `${basePath}/transcript.words.v1.json`,
    displayTranscriptPath: `${basePath}/transcript.display.v1.json`,
    readableTranscriptPath: `${basePath}/transcript.readable.v1.json`,
    summaryPath: `${basePath}/summary.md`,
    manifestPath: `${basePath}/manifest.json`,
    captionsPath: `${basePath}/captions.vtt`,
    chaptersPath: `${basePath}/chapters.vtt`,
  });
}

export async function loadPortableArtifactFromAudioPath(
  audioPath: string,
  store: PortableMeetingStore = defaultPortableStore,
  options: { fresh?: boolean } = {},
): Promise<LoadedArtifact> {
  const resolvedAudioPath = resolveDocumentAssetUrl(audioPath);
  const { manifest, tags } = await store.loadManifest(resolvedAudioPath, options);
  const currentTranscriptId = getDefaultTranscriptId(manifest);
  store.primeBodies(resolvedAudioPath, manifest, currentTranscriptId);
  const availableTranscripts = await store.availableTranscripts(resolvedAudioPath, manifest, currentTranscriptId, tags);
  return buildPortableLoadedArtifact({
    manifest,
    tags,
    audioSrc: manifest.transcriptionOnly ? "" : resolvedAudioPath,
    availableTranscripts,
    currentTranscriptId,
  });
}

export async function loadPortableMeetingSummary(
  audioPath: string,
  store: PortableMeetingStore = defaultPortableStore,
): Promise<PortableMeetingSummary> {
  const resolvedAudioPath = resolveDocumentAssetUrl(audioPath);
  const { manifest } = await store.loadManifest(resolvedAudioPath);
  const transcript = buildTranscriptWordsFromPortable(manifest);
  return {
    speakerCount: transcript.speakers.length,
    segmentCount: transcript.segments.length,
    digestDurationMs: transcript.media.durationMs,
  };
}

/**
 * The tags and marks a portable meeting carries, or null when it carries none
 * this build can show. Reads through the same store as everything else, so a
 * meeting that is already open costs no second fetch.
 */
export async function loadPortableMeetingAnnotations(
  audioPath: string,
  store: PortableMeetingStore = defaultPortableStore,
): Promise<PortableAnnotations | null> {
  const resolvedAudioPath = resolveDocumentAssetUrl(audioPath);
  const { manifest } = await store.loadManifest(resolvedAudioPath);
  return readPortableAnnotations(manifest);
}

/**
 * Switches the active transcript on an already-loaded portable meeting. Resolves
 * the alternate body (and its paired display) from the cached OpusTags, then
 * re-runs the build pipeline. Caches parsed bodies per (audioUrl, transcriptId).
 * Throws if the transcript id is not present in the manifest.
 */
export async function switchPortableTranscript(
  audioPath: string,
  transcriptId: string,
  store: PortableMeetingStore = defaultPortableStore,
): Promise<LoadedArtifact> {
  const resolvedAudioPath = resolveDocumentAssetUrl(audioPath);
  const cached = store.peekManifest(resolvedAudioPath);
  if (!cached) {
    throw new Error(
      "switchPortableTranscript called before the portable meeting was loaded; load the meeting first.",
    );
  }
  const { manifest, tags } = await cached;
  const transcripts = Array.isArray(manifest.transcripts) ? manifest.transcripts : [];
  const entry = transcripts.find((candidate) => candidate.id === transcriptId);
  if (!entry) {
    throw new Error(`portable meeting has no transcript with id "${transcriptId}"`);
  }
  const transcriptBody = (await store.loadBody(
    resolvedAudioPath,
    transcriptId,
    tags,
    entry,
  )) as PortableMeetingManifest["transcript"];
  const displayEntry = pickDisplayForTranscript(manifest, transcriptId);
  let displayBody: PortableMeetingManifest["displayTranscript"] | undefined;
  if (displayEntry) {
    displayBody = (await store.loadBody(
      resolvedAudioPath,
      displayEntry.id,
      tags,
      displayEntry,
    )) as PortableMeetingManifest["displayTranscript"];
  }
  const swappedManifest: PortableMeetingManifest = {
    ...manifest,
    transcript: transcriptBody,
    readableTranscript: undefined,
    displayTranscript: displayBody,
  };
  const availableTranscripts = await store.availableTranscripts(resolvedAudioPath, swappedManifest, transcriptId, tags);
  return buildPortableLoadedArtifact({
    manifest: swappedManifest,
    tags,
    audioSrc: manifest.transcriptionOnly ? "" : resolvedAudioPath,
    availableTranscripts,
    currentTranscriptId: transcriptId,
  });
}

function buildPortableLoadedArtifact({
  manifest,
  tags,
  audioSrc,
  availableTranscripts,
  currentTranscriptId,
}: {
  manifest: PortableMeetingManifest;
  tags: Record<string, string>;
  audioSrc: string;
  availableTranscripts: PortableTranscriptDescriptor[];
  currentTranscriptId: string;
}): LoadedArtifact {
  const transcript = validateTranscriptWordsV1(
    buildTranscriptWordsFromPortable(manifest, audioSrc) as unknown,
  );
  const rawReadableTranscript = buildReadableTranscriptFromPortable(manifest, transcript);
  const displayTranscript = validateDisplayTranscriptV1(
    (manifest.displayTranscript ??
      buildDisplayTranscriptFromArtifacts(transcript, rawReadableTranscript)) as unknown,
  );
  const readableTranscript = validateReadableTranscriptV1(
    rawReadableTranscript as unknown,
  );
  return {
    transcript,
    displayTranscript,
    readableTranscript,
    summary: readPortableSummaryMarkdown(manifest),
    transcriptionOnly: manifest.transcriptionOnly === true,
    index: buildTranscriptIndex(transcript),
    audioSrc,
    captionsSrc: null,
    chaptersSrc: null,
    timingPrecision: classifyArtifactTimingPrecision(transcript, displayTranscript),
    metadata: buildArtifactMetadata(
      "portable-opus",
      buildPortableMetadataRaw(
        manifest,
        transcript,
        displayTranscript,
        readableTranscript,
        currentTranscriptId,
      ),
      // When the meeting happened by the format's rule: meeting.recordedAtUtc,
      // else a DATE tag that is not the pack stamp (meeting-start.mjs).
      portableRecordedAtUtc(manifest, tags) || null,
    ),
    transcriptionStatus: readTranscriptionStatus(manifest.processing),
    summaryStatus: readSummaryStatus(manifest.processing),
    wordEndsBoundedByAudio: readWordEndsBoundedByAudio(manifest.provenance),
    availableTranscripts,
    currentTranscriptId,
    speakerEditsRevision: readSpeakerEditsRevision(manifest),
    speakerSummarySha256: readSpeakerSummarySha256(manifest),
    splitDevices: readSplitDevices(manifest.speakers),
  };
}

async function loadArtifactFromPaths(paths: {
  transcriptPath: string;
  displayTranscriptPath?: string;
  readableTranscriptPath?: string;
  summaryPath?: string;
  captionsPath?: string;
  chaptersPath?: string;
  manifestPath?: string;
  audioPath?: string;
}): Promise<LoadedArtifact> {
  const response = await fetch(paths.transcriptPath);
  if (!response.ok) {
    throw new Error(
      `Could not load ${paths.transcriptPath}. Serve the viewer from a meeting artifact directory or bundle transcript.words.v1.json next to index.html.`,
    );
  }

  const transcript = validateTranscriptWordsV1((await response.json()) as unknown);
  const transcriptUrl = new URL(paths.transcriptPath, window.location.href);
  const displayTranscript = paths.displayTranscriptPath
    ? await probeOptionalJson(paths.displayTranscriptPath, validateDisplayTranscriptV1)
    : null;
  const readableTranscript = paths.readableTranscriptPath
    ? await probeOptionalJson(paths.readableTranscriptPath, validateReadableTranscriptV1)
    : null;
  const summary = paths.summaryPath ? await probeOptionalText(paths.summaryPath) : null;
  const manifest = paths.manifestPath ? await probeOptionalJson(paths.manifestPath, asLooseObject) : null;
  const writing = asMaybeObject(asMaybeObject(manifest?.recordingDetails)?.writingDown);
  const style = writing?.transcriptStyle;
  return {
    transcript,
    displayTranscript,
    readableTranscript,
    summary,
    index: buildTranscriptIndex(transcript),
    audioSrc: paths.audioPath
      ? resolveDocumentAssetUrl(paths.audioPath)
      : resolveAssetUrl(transcript.media.src, transcriptUrl),
    captionsSrc: paths.captionsPath
      ? await probeOptionalAsset(resolveDocumentAssetUrl(paths.captionsPath))
      : null,
    chaptersSrc: paths.chaptersPath
      ? await probeOptionalAsset(resolveDocumentAssetUrl(paths.chaptersPath))
      : null,
    timingPrecision: classifyArtifactTimingPrecision(transcript, displayTranscript),
    metadata: buildArtifactMetadata(
      paths.audioPath ? "manual-artifact" : "artifact-directory",
      buildDirectoryMetadataRaw(manifest, transcript, displayTranscript, readableTranscript),
    ),
    transcriptionStatus: readTranscriptionStatus(manifest?.processing),
    summaryStatus: readSummaryStatus(manifest?.processing),
    wordEndsBoundedByAudio: readWordEndsBoundedByAudio(manifest?.provenance),
    availableTranscripts: style === "clean" || style === "verbatim"
      ? [{ ...SYNTHETIC_SINGLE_TRANSCRIPT[0], style }]
      : SYNTHETIC_SINGLE_TRANSCRIPT,
    currentTranscriptId: "default",
  };
}

const SYNTHETIC_SINGLE_TRANSCRIPT: PortableTranscriptDescriptor[] = [
  { id: "default", label: "Transcript", description: "", isDefault: true },
];

export function classifyArtifactTimingPrecision(
  transcript: TranscriptWordsV1,
  displayTranscript: DisplayTranscriptV1 | null,
): ArtifactTimingPrecision {
  // Shown under "Timing" in the meeting's details, in the reader's language.
  const t = get(LL).viewer.meeting.timing;
  if (displayTranscript) {
    const wordTokens = displayTranscript.blocks.flatMap((block) => block.tokens)
      .filter((token) => token.kind === "word");
    const timedWordTokens = wordTokens.filter(
      (token) => Number.isInteger(token.startMs) && Number.isInteger(token.endMs),
    );
    if (wordTokens.length === 0 || timedWordTokens.length === 0) {
      return {
        level: "segment",
        label: t.passage(),
        detail: t.passage_detail_display(),
      };
    }
    if (timedWordTokens.length === wordTokens.length) {
      return {
        level: "word",
        label: t.word(),
        detail: t.word_detail_display(),
      };
    }
    return {
      level: "mixed",
      label: t.mixed(),
      detail: t.mixed_detail_display(),
    };
  }

  const textWordCount = transcript.segments.reduce((count, segment) => count + countWords(segment.text), 0);
  const timedWordCount = transcript.segments.reduce((count, segment) => count + segment.words.length, 0);
  if (textWordCount === 0 || timedWordCount === 0) {
    return {
      level: "segment",
      label: t.passage(),
      detail: t.passage_detail(),
    };
  }
  if (timedWordCount >= textWordCount) {
    return {
      level: "word",
      label: t.word(),
      detail: t.word_detail(),
    };
  }
  return {
    level: "mixed",
    label: t.mixed(),
    detail: t.mixed_detail(),
  };
}

function countWords(text: string): number {
  return text.trim().split(/\s+/).filter(Boolean).length;
}

function resolveAssetUrl(assetPath: string, transcriptUrl: URL): string {
  return new URL(assetPath, transcriptUrl).toString();
}

function resolveAppAssetUrl(assetPath: string): string {
  const viewerBase = readViewerBase();
  if (viewerBase) {
    return new URL(assetPath, viewerBase).toString();
  }
  return new URL(assetPath, resolveAppBaseUrl()).toString();
}

function resolveDocumentAssetUrl(assetPath: string): string {
  const viewerBase = readViewerBase();
  if (viewerBase) {
    return new URL(assetPath, viewerBase).toString();
  }
  return new URL(assetPath, window.location.href).toString();
}

async function fetchPortableManifest(audioUrl: string, init: RequestInit = {}): Promise<ExtractedPortableManifest> {
  if (new URL(audioUrl).pathname.toLowerCase().endsWith(".json")) {
    // no-store already bypasses the HTTP cache, so it also covers a fresh load.
    const response = await fetch(audioUrl, {...init, cache: "no-store"});
    if (!response.ok) throw new Error(get(LL).viewer.meeting.load.could_not_load({ url: audioUrl }));
    return extractTranscriptionDocument(await response.json());
  }

  const partialResponse = await fetch(audioUrl, {
    ...init,
    headers: {
      Range: `bytes=0-${PORTABLE_METADATA_RANGE_END}`,
    },
  });
  if (!partialResponse.ok) {
    throw new Error(get(LL).viewer.meeting.load.could_not_load({ url: audioUrl }));
  }

  const partialBuffer = await partialResponse.arrayBuffer();
  try {
    return await extractPortableManifestFromArrayBuffer(partialBuffer);
  } catch (error) {
    if (partialResponse.status !== 206 && !partialResponse.headers.get("content-range")) {
      throw error;
    }
  }

  const fullResponse = await fetch(audioUrl, init);
  if (!fullResponse.ok) {
    throw new Error(get(LL).viewer.meeting.load.could_not_load({ url: audioUrl }));
  }
  return extractPortableManifestFromArrayBuffer(await fullResponse.arrayBuffer());
}

async function probeOptionalAsset(path: string): Promise<string | null> {
  if (window.location.protocol === "file:") {
    return null;
  }
  try {
    const response = await fetch(path, { method: "HEAD" });
    return response.ok ? path : null;
  } catch {
    return null;
  }
}

async function probeOptionalJson<T>(
  assetPath: string,
  validate: (input: unknown) => T,
): Promise<T | null> {
  if (window.location.protocol === "file:") {
    return null;
  }
  const path = resolveDocumentAssetUrl(assetPath);
  try {
    const response = await fetch(path);
    if (!response.ok) {
      return null;
    }
    return validate((await response.json()) as unknown);
  } catch {
    return null;
  }
}

async function probeOptionalText(assetPath: string): Promise<string | null> {
  if (window.location.protocol === "file:") {
    return null;
  }
  const path = resolveDocumentAssetUrl(assetPath);
  try {
    const response = await fetch(path);
    if (!response.ok) {
      return null;
    }
    return await response.text();
  } catch {
    return null;
  }
}

/**
 * Does the manifest vouch that word ends were bounded by the measured audio?
 *
 * The marker is `provenance.wordTimings.endsBoundedByAudio` and only the
 * literal boolean `true` counts. Anything else — absent provenance, an absent
 * `wordTimings`, a string "true", a truthy number — leaves it false, because
 * the false answer is the safe one: it keeps the display-time repair running,
 * which is the behaviour every artifact had before the marker existed.
 */
export function readWordEndsBoundedByAudio(provenance: unknown): boolean {
  const wordTimings = asMaybeObject(asMaybeObject(provenance)?.wordTimings);
  return wordTimings?.endsBoundedByAudio === true;
}

/**
 * The speaker-edits revision a published recording carries, or undefined.
 *
 * Read from the DEFAULT transcript's step whatever transcript is shown: the
 * separated voices are the default one, and the record says which edits the
 * file was published with, not which transcript the reader picked.
 */
export function readSpeakerEditsRevision(manifest: PortableMeetingManifest): number | undefined {
  const speechToText = asMaybeObject(asMaybeObject(manifest.provenance)?.speechToText);
  const step = asMaybeObject(speechToText?.[getDefaultTranscriptId(manifest)]);
  // Recordings published before the record moved to x-speakerEdits carry the
  // revision inside x-speakerDiarization; without it they read as never
  // updated, and the panel would offer a Reload that can't change anything.
  const revision =
    asMaybeObject(step?.["x-speakerEdits"])?.editsRevision ??
    asMaybeObject(step?.["x-speakerDiarization"])?.editsRevision;
  return typeof revision === "number" && Number.isInteger(revision) && revision > 0 ? revision : undefined;
}

/**
 * The SHA-256 of the summary speaker edits rewrote, which a published
 * recording records beside their revision, or undefined for the build's own.
 */
export function readSpeakerSummarySha256(manifest: PortableMeetingManifest): string | undefined {
  const speechToText = asMaybeObject(asMaybeObject(manifest.provenance)?.speechToText);
  const step = asMaybeObject(speechToText?.[getDefaultTranscriptId(manifest)]);
  const sha256 = asMaybeObject(asMaybeObject(step?.["x-speakerEdits"])?.summary)?.sha256;
  return typeof sha256 === "string" && sha256 !== "" ? sha256 : undefined;
}

function asLooseObject(input: unknown): Record<string, unknown> {
  if (!input || typeof input !== "object" || Array.isArray(input)) {
    throw new Error("manifest must be an object");
  }
  return input as Record<string, unknown>;
}

function buildPortableMetadataRaw(
  portable: PortableMeetingManifest,
  transcript: TranscriptWordsV1,
  displayTranscript: DisplayTranscriptV1 | null,
  readableTranscript: ReadableTranscriptV1 | null,
  currentTranscriptId: string,
): Record<string, unknown> {
  const provenance = asMaybeObject(portable.provenance);
  const displayId = pickDisplayForTranscript(portable, currentTranscriptId)?.id;
  const splitDeviceIds = new Set(readSplitDevices(portable.speakers).map((device) => device.id));
  return {
    meeting: portable.meeting ?? {},
    audio: portable.audio ?? {},
    integrity: (portable as Record<string, unknown>).integrity ?? {},
    stats: {
      // People, whichever transcript is shown: on the original one a device
      // separated into voices is a speaker too, but its voices are who spoke.
      speakers: withoutSplitDevices(transcript.speakers).length,
      passages: displayTranscript?.blocks.length ?? transcript.segments.length,
      words: transcript.segments.reduce((count, segment) => count + segment.words.length, 0),
      sourceTranscriptVersion: displayTranscript?.sourceTranscriptVersion ?? "transcript.words.v1",
      sourceReadableTranscriptVersion:
        displayTranscript?.sourceReadableTranscriptVersion ??
        readableTranscript?.version ??
        undefined,
    },
    provenance: provenance
      ? {
          ...provenance,
          speechToText: processingStepForId(provenance.speechToText, currentTranscriptId),
          readableCleanup: undefined,
          displayTranscript: processingStepForId(provenance.displayTranscript, displayId),
        }
      : {},
    // The roster less any device separated into voices: those voices are
    // listed in its place.
    speakers: Array.isArray(portable.speakers)
      ? portable.speakers.filter((speaker) => !splitDeviceIds.has(asMaybeObject(speaker)?.id as string))
      : [],
  };
}

function processingStepForId(value: unknown, id: string | undefined): unknown {
  const record = asMaybeObject(value);
  if (!record || !id) {
    return undefined;
  }
  return asMaybeObject(record[id]) ?? undefined;
}

function buildDirectoryMetadataRaw(
  manifest: Record<string, unknown> | null,
  transcript: TranscriptWordsV1,
  displayTranscript: DisplayTranscriptV1 | null,
  readableTranscript: ReadableTranscriptV1 | null,
): Record<string, unknown> {
  const base = manifest ? structuredClone(manifest) : {};
  return {
    ...base,
    audio: {
      durationMs: transcript.media.durationMs,
      sha256: transcript.media.sha256,
      src: transcript.media.src,
    },
    stats: {
      speakers: transcript.speakers.length,
      passages: displayTranscript?.blocks.length ?? transcript.segments.length,
      words: transcript.segments.reduce((count, segment) => count + segment.words.length, 0),
      sourceTranscriptVersion: displayTranscript?.sourceTranscriptVersion ?? transcript.version,
      sourceReadableTranscriptVersion:
        displayTranscript?.sourceReadableTranscriptVersion ??
        readableTranscript?.version ??
        undefined,
    },
    speakers: transcript.speakers,
  };
}

// `recordedAtUtc` is the start the caller already resolved from the file (a
// portable meeting reads it with its tags); left out, it is read from
// raw.meeting.recordedAtUtc.
function buildArtifactMetadata(
  sourceKind: string,
  raw: Record<string, unknown>,
  recordedAtUtc?: string | null,
): ArtifactMetadata | null {
  const normalized = {
    sourceKind,
    ...raw,
  };
  const start =
    parseRecordedAtUtc(
      recordedAtUtc === undefined ? asMaybeObject(raw.meeting)?.recordedAtUtc : recordedAtUtc,
    ) ?? null;
  const sections = buildMetadataSections(normalized, start);
  if (sections.length === 0) {
    return null;
  }
  return {
    sourceKind,
    sections,
    rawJson: JSON.stringify(normalized, null, 2),
    recording: buildRecordingFacts(normalized, start),
  };
}

function buildRecordingFacts(raw: Record<string, unknown>, recordedAtUtc: string | null): ArtifactRecordingFacts {
  const meeting = asMaybeObject(raw.meeting);
  const stats = asMaybeObject(raw.stats);
  const speechToText = asMaybeObject(asMaybeObject(raw.provenance)?.speechToText);
  return {
    recordedAtUtc,
    processedAtUtc:
      asNonEmptyString(meeting?.processedAtUtc) ??
      asNonEmptyString(meeting?.processedAtUTC) ??
      asNonEmptyString(raw.generatedAt),
    model: asNonEmptyString(speechToText?.model),
    words: asFiniteNumber(stats?.words),
    passages: asFiniteNumber(stats?.passages),
    meetingId: asNonEmptyString(meeting?.id),
  };
}

function buildMetadataSections(raw: Record<string, unknown>, recordedAtUtc: string | null): ArtifactMetadataSection[] {
  const sections: ArtifactMetadataSection[] = [];
  const meetingRows = buildMeetingMetadataRows(raw, recordedAtUtc);
  if (meetingRows.length > 0) {
    sections.push({ title: "Meeting", rows: meetingRows });
  }
  const processingRows = buildProcessingMetadataRows(raw);
  if (processingRows.length > 0) {
    sections.push({ title: "Processing", rows: processingRows });
  }
  const technicalRows = buildTechnicalMetadataRows(raw);
  if (technicalRows.length > 0) {
    sections.push({ title: "Technical", rows: technicalRows });
  }
  if (sections.length === 0) {
    const fallbackRows = flattenObjectRows(raw);
    if (fallbackRows.length > 0) {
      sections.push({ title: "Artifact", rows: fallbackRows });
    }
  }
  return sections;
}

function buildMeetingMetadataRows(raw: Record<string, unknown>, recordedAtUtc: string | null): ArtifactMetadataRow[] {
  const rows: ArtifactMetadataRow[] = [];
  const meeting = asMaybeObject(raw.meeting);
  const source = asMaybeObject(raw.source);
  const stats = asMaybeObject(raw.stats);
  const recordedAtLocal =
    asNonEmptyString(meeting?.recordedAtLocal) ??
    asNonEmptyString(source?.recordedAtLocal);
  const createdAtUtc =
    asNonEmptyString(meeting?.createdAtUtc) ??
    asNonEmptyString(meeting?.createdAtUTC);
  const durationMs =
    asFiniteNumber(meeting?.durationMs) ??
    asFiniteNumber(asMaybeObject(raw.audio)?.durationMs) ??
    asFiniteNumber(source?.durationMs);
  const speakerNames = normalizeSpeakerNames(raw.speakers);
  const passages = asFiniteNumber(stats?.passages);

  // recordedAtUtc is the start; recordedAtLocal is a label kept for files
  // that carry nothing better, and is never converted.
  if (recordedAtUtc) {
    rows.push({
      label: "Recorded",
      value: formatMeetingStartWithDay({ recordedAtUtc }),
    });
  } else if (recordedAtLocal) {
    rows.push({
      label: "Recorded",
      value: formatMeetingStartWithDay({ dateLabel: recordedAtLocal }),
    });
  } else if (createdAtUtc) {
    rows.push({
      label: "Created",
      value: formatInstantTimestamp(createdAtUtc),
    });
  }
  if (durationMs !== null) {
    rows.push({
      label: "Duration",
      value: formatDurationMs(durationMs),
    });
  }
  if (speakerNames.length > 0) {
    rows.push({
      label: speakerNames.length === 1 ? "Speaker" : "Speakers",
      values: speakerNames,
    });
  } else if (asFiniteNumber(stats?.speakers) !== null) {
    rows.push({
      label: "Speakers",
      value: `${asFiniteNumber(stats?.speakers)} total`,
    });
  }
  if (passages !== null) {
    rows.push({
      label: "Passages",
      value: `${passages}`,
    });
  }
  return rows;
}

function buildProcessingMetadataRows(raw: Record<string, unknown>): ArtifactMetadataRow[] {
  const rows: ArtifactMetadataRow[] = [];
  const meeting = asMaybeObject(raw.meeting);
  const processedAtUtc =
    asNonEmptyString(meeting?.processedAtUtc) ??
    asNonEmptyString(meeting?.processedAtUTC) ??
    asNonEmptyString(raw.generatedAt);
  const provenance = asMaybeObject(raw.provenance);
  const stats = asMaybeObject(raw.stats);

  if (processedAtUtc) {
    rows.push({
      label: "Processed",
      value: formatInstantTimestamp(processedAtUtc),
    });
  }

  const stt = describeProcessingStep(asMaybeObject(provenance?.speechToText));
  if (stt) {
    rows.push({ label: "Speech to text", value: stt });
  }
  const displayTranscript = describeProcessingStep(asMaybeObject(provenance?.displayTranscript));
  if (displayTranscript) {
    rows.push({ label: "Display alignment", value: displayTranscript });
  }
  // Surfaced because it changes what the reader is looking at: with the marker
  // the word ends on screen are measured, without it the viewer is clipping
  // decoder-inflated ends back to a budget before judging simultaneity.
  if (readWordEndsBoundedByAudio(provenance)) {
    rows.push({ label: "Word timings", value: "Ends bounded by measured audio" });
  }

  const sourceTranscriptVersion = asNonEmptyString(stats?.sourceTranscriptVersion);
  if (sourceTranscriptVersion) {
    rows.push({ label: "Source transcript", value: sourceTranscriptVersion });
  }
  const sourceReadableTranscriptVersion = asNonEmptyString(stats?.sourceReadableTranscriptVersion);
  if (sourceReadableTranscriptVersion) {
    rows.push({ label: "Readable transcript", value: sourceReadableTranscriptVersion });
  }
  return rows;
}

function buildTechnicalMetadataRows(raw: Record<string, unknown>): ArtifactMetadataRow[] {
  const rows: ArtifactMetadataRow[] = [];
  const meeting = asMaybeObject(raw.meeting);
  const audio = asMaybeObject(raw.audio);
  const source = asMaybeObject(raw.source);
  const stats = asMaybeObject(raw.stats);

  const sourceFile = asNonEmptyString(source?.basename);
  if (sourceFile) {
    rows.push({ label: "Source file", value: sourceFile, tone: "code" });
  }
  const meetingId = asNonEmptyString(meeting?.id);
  if (meetingId) {
    rows.push({ label: "Meeting ID", value: meetingId, tone: "code" });
  }
  const audioSummary = formatAudioSummary(audio);
  if (audioSummary) {
    rows.push({ label: "Audio", value: audioSummary });
  }
  const wordCount = asFiniteNumber(stats?.words);
  if (wordCount !== null) {
    rows.push({ label: "Words", value: `${wordCount}` });
  }
  return rows;
}

function flattenObjectRows(
  value: Record<string, unknown>,
  prefix = "",
): ArtifactMetadataRow[] {
  const rows: ArtifactMetadataRow[] = [];
  for (const [key, fieldValue] of Object.entries(value)) {
    if (fieldValue === undefined || fieldValue === null) {
      continue;
    }
    const label = prefix ? `${prefix}.${key}` : key;
    const nestedObject = asMaybeObject(fieldValue);
    if (nestedObject) {
      rows.push(...flattenObjectRows(nestedObject, label));
      continue;
    }
    rows.push({
      label,
      value: formatMetadataValue(fieldValue),
    });
  }
  return rows;
}

function formatMetadataValue(value: unknown): string {
  if (Array.isArray(value)) {
    return JSON.stringify(value);
  }
  if (typeof value === "boolean") {
    return value ? "true" : "false";
  }
  if (typeof value === "number") {
    return String(value);
  }
  if (typeof value === "string") {
    return value;
  }
  if (value && typeof value === "object") {
    return JSON.stringify(value);
  }
  return String(value);
}

function asMaybeObject(value: unknown): Record<string, unknown> | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    return null;
  }
  return value as Record<string, unknown>;
}

function asFiniteNumber(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function asNonEmptyString(value: unknown): string | null {
  return typeof value === "string" && value.trim() !== "" ? value.trim() : null;
}

function normalizeSpeakerNames(value: unknown): string[] {
  if (!Array.isArray(value)) {
    return [];
  }
  return value
    .map((speaker) => asMaybeObject(speaker))
    .map((speaker) => {
      const label = asNonEmptyString(speaker?.label);
      const id = asNonEmptyString(speaker?.id);
      return humanizeSpeakerLabel(label ?? id ?? "");
    })
    .filter(Boolean);
}

function humanizeSpeakerLabel(value: string): string {
  return value
    .trim()
    .replace(/[_-]+/g, " ")
    .replace(/\s+/g, " ")
    .replace(/\b\w/g, (match) => match.toUpperCase());
}

function formatDurationMs(durationMs: number): string {
  const totalSeconds = Math.max(0, Math.round(durationMs / 1000));
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) {
    return `${hours}:${String(minutes).padStart(2, "0")}:${String(seconds).padStart(2, "0")}`;
  }
  return `${minutes}:${String(seconds).padStart(2, "0")}`;
}

// The metadata rows render times with the same rule as every other surface
// (meetingTime.ts): an instant in the reader's own clock, a zone-less label as
// its own digits.
function formatInstantTimestamp(value: string): string {
  const ms = Date.parse(value);
  if (!Number.isFinite(ms)) {
    return value;
  }
  return formatMeetingStartWithDay({ recordedAtUtc: new Date(ms).toISOString() });
}

function describeProcessingStep(step: Record<string, unknown> | null): string {
  if (!step) {
    return "";
  }
  const parts = [
    asNonEmptyString(step.backend),
    asNonEmptyString(step.engine),
    asNonEmptyString(step.model),
    asNonEmptyString(step.device),
    asNonEmptyString(step.version),
  ].filter(Boolean);
  return parts.join(" · ");
}

function formatAudioSummary(audio: Record<string, unknown> | null): string {
  if (!audio) {
    return "";
  }
  const parts: string[] = [];
  const codec = asNonEmptyString(audio.codec);
  if (codec) {
    parts.push(codec.toUpperCase());
  }
  const sampleRate = asFiniteNumber(audio.sampleRate);
  if (sampleRate !== null) {
    parts.push(`${Math.round(sampleRate / 1000)} kHz`);
  }
  const channels = asFiniteNumber(audio.channels);
  const t = get(LL).viewer.meeting.facts;
  if (channels === 1) {
    parts.push(t.audio_mono());
  } else if (channels === 2) {
    parts.push(t.audio_stereo());
  } else if (channels !== null) {
    parts.push(t.audio_channels({ count: channels }));
  }
  return parts.join(" · ");
}

function toTitleCase(value: string): string {
  return value
    .replace(/[_-]+/g, " ")
    .replace(/([a-z])([A-Z])/g, "$1 $2")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/\b\w/g, (match) => match.toUpperCase());
}

export async function readTranscriptFile(file: File): Promise<LoadedArtifact> {
  const raw = JSON.parse(await file.text()) as unknown;
  const transcript = validateTranscriptWordsV1(raw);
  return {
    transcript,
    displayTranscript: null,
    readableTranscript: null,
    summary: null,
    index: buildTranscriptIndex(transcript),
    audioSrc: transcript.media.src,
    captionsSrc: null,
    chaptersSrc: null,
    timingPrecision: classifyArtifactTimingPrecision(transcript, null),
    metadata: buildArtifactMetadata("transcript-file", {
      audio: transcript.media,
      stats: {
        speakers: transcript.speakers.length,
        passages: transcript.segments.length,
        words: transcript.segments.reduce((count, segment) => count + segment.words.length, 0),
        sourceTranscriptVersion: transcript.version,
      },
      speakers: transcript.speakers,
    }),
    // A bare words file carries no manifest, so nothing vouches for its ends.
    wordEndsBoundedByAudio: false,
    availableTranscripts: SYNTHETIC_SINGLE_TRANSCRIPT,
    currentTranscriptId: "default",
  };
}

export function readTranscriptionStatus(value: unknown): LoadedArtifact["transcriptionStatus"] {
  if (!value || typeof value !== "object") return undefined;
  const item = (value as Record<string, unknown>).transcription;
  if (!item || typeof item !== "object") return undefined;
  const {status, reason} = item as Record<string,unknown>;
  if (status !== "completed" && status !== "skipped" && status !== "failed") return undefined;
  return {status, reason: typeof reason === "string" ? reason : undefined};
}
