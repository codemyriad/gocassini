import { get } from "svelte/store";

import { LL, locale } from "../i18n";
import { formatClockTime, judgedDisplaySegments, normalizeSpeakerLabel, UNKNOWN_SPEAKER_LABEL } from "../core/transcript";
import { tokensPreserveText } from "../core/wordInteraction";
import { buildTranscriptRows, repairTurnFinalWordInflation, sortBlocksInReadingOrder } from "../core/overlap";
import { buildDisplayTranscriptFromArtifacts } from "./portable";
import type { JudgedDisplaySegment } from "../core/transcript";
import type { LoadedArtifact } from "./loadArtifact";
import type { MeetingCatalogEntry } from "./catalog";
import { formatMeetingStartForExport } from "./meetingTime";

/** The same display projection used by the meeting reader, including its selected transcript. */
export function displaySegmentsForArtifact(artifact: Pick<LoadedArtifact, "index" | "readableTranscript" | "displayTranscript" | "wordEndsBoundedByAudio">): JudgedDisplaySegment[] {
  const { index, readableTranscript: readable, displayTranscript: display } = artifact;
  let segments: JudgedDisplaySegment[];
  if (display) {
    segments = judgedDisplaySegments(index, display);
  } else if (!readable) {
    segments = index.segments.map((segment) => ({
      id: segment.id,
      speaker: segment.speaker,
      speakerLabel: normalizeSpeakerLabel(segment.speakerLabel),
      startMs: segment.startMs,
      endMs: segment.endMs,
      text: segment.text,
      tokens: [],
      words: segment.words,
      sourceSegmentIds: [segment.id],
    }));
  } else {
    const projected = buildDisplayTranscriptFromArtifacts(index.transcript, readable);
    const canonicalById = new Map(index.segments.map((segment) => [segment.id, segment]));
    segments = readable.segments.map((segment, segmentIndex) => {
      const sourceSegments = segment.sourceSegmentIds
        .map((segmentId) => canonicalById.get(segmentId))
        .filter((value): value is NonNullable<typeof value> => Boolean(value));
      const speakerLabel = segment.speaker
        ? normalizeSpeakerLabel(index.speakersById.get(segment.speaker)?.label ?? segment.speaker)
        : normalizeSpeakerLabel(sourceSegments[0]?.speakerLabel ?? UNKNOWN_SPEAKER_LABEL);
      return {
        id: segment.id,
        speaker: segment.speaker,
        speakerLabel,
        startMs: segment.startMs,
        endMs: segment.endMs,
        text: segment.text,
        tokens: tokensPreserveText(segment.text, projected.blocks[segmentIndex]?.tokens ?? [])
          ? projected.blocks[segmentIndex]!.tokens
          : [],
        words: sourceSegments.flatMap((sourceSegment) => sourceSegment.words),
        sourceSegmentIds: [...segment.sourceSegmentIds],
      };
    });
  }
  return sortBlocksInReadingOrder(repairTurnFinalWordInflation(segments, {
    endsBoundedByAudio: artifact.wordEndsBoundedByAudio,
  }));
}

/**
 * A speaker's name as a reader sees it. The transcript code marks a passage
 * with no speaker with UNKNOWN_SPEAKER_LABEL, in English, and compares against
 * it; it is put in the reader's language only where it is shown.
 */
export function shownSpeakerLabel(label: string): string {
  return label === UNKNOWN_SPEAKER_LABEL ? get(LL).viewer.meeting.transcript.unknown_speaker() : label;
}

/** Names as one list in the reader's language: "Ben and Cara", "Ana, Ben and Cara". */
export function formatNameList(labels: readonly string[]): string {
  const names = labels.map(shownSpeakerLabel);
  try {
    return new Intl.ListFormat(get(locale), { style: "long", type: "conjunction" }).format(names);
  } catch {
    return names.join(", ");
  }
}

/** Markdown follows the reader's turn order and its inline interjections. */
export function transcriptMarkdown(entry: Pick<MeetingCatalogEntry, "title" | "dateLabel" | "recordedAtUtc"> | null, segments: JudgedDisplaySegment[]): string {
  // The speaker lines (`**name** [m:ss]`) keep their shape in every language;
  // only the words a person reads are translated.
  const t = get(LL).viewer.meeting.export;
  // An instant start is written in the reader's clock with its zone named,
  // since the copy is read elsewhere; a label-only start keeps its raw digits.
  const when = entry?.recordedAtUtc ? formatMeetingStartForExport(entry) : entry?.dateLabel;
  const heading = [entry?.title || t.title_fallback(), when].filter(Boolean).join(" — ");
  const rows = buildTranscriptRows(segments);
  const body = rows.map((row) => {
    const over = row.over.length ? ` ${t.over({ names: formatNameList(row.over) })}` : "";
    const prose = row.members.map((member) => member.kind === "speech"
      ? member.block.text
      : `(${shownSpeakerLabel(member.speakerLabel)}: ${member.blocks.map((block) => block.text).join(" ")})`
    ).join(" ");
    return `**${escapeMarkdown(shownSpeakerLabel(row.speakerLabel))}** [${formatClockTime(row.startMs)}]${escapeMarkdown(over)}\n\n${escapeMarkdown(prose)}`;
  }).join("\n\n");
  return `# ${escapeMarkdown(heading.replace(/\s*\n\s*/g, " "))}\n\n${body || t.empty()}\n`;
}

function escapeMarkdown(text: string): string {
  return text.replace(/([\\`*_{}\[\]<>#|~])/g, "\\$1");
}

type StemEntry = Pick<MeetingCatalogEntry, "title" | "id"> & Partial<Pick<MeetingCatalogEntry, "dateLabel" | "recordedAtUtc">>;

// A Cassini meeting id: a ULID.
const CASSINI_MEETING_ID = /^[0-9A-HJKMNP-TV-Z]{26}$/i;

/**
 * The name, without extension, a meeting's downloads are saved under.
 *
 * A Cassini meeting is named as its file in Nextcloud is (#475):
 * `YYYY-MM-DD Title (SHORTID)`, after its day, its title and the end of its
 * id; see readableMeetingName in the operator. Any other meeting (an example
 * or a file opened on the format site) keeps title and id joined by dashes.
 */
export function safeMeetingStem(entry: StemEntry): string {
  if (CASSINI_MEETING_ID.test(entry.id)) {
    const day = [entry.dateLabel, entry.recordedAtUtc]
      .map((value) => value?.trim().match(/^\d{4}-\d{2}-\d{2}/)?.[0])
      .find(Boolean);
    const title = fileNameTitle(entry.title) || "Meeting";
    return `${day ? `${day} ` : ""}${title} (${entry.id.slice(-6)})`;
  }
  const title = Array.from(entry.title.normalize("NFC").replace(/[^\p{L}\p{N}]+/gu, "-"))
    .slice(0, 80).join("").replace(/^-|-$/g, "") || "meeting";
  const id = entry.id.replace(/[^a-zA-Z0-9_-]/g, "-");
  if (id.toLowerCase() === title.toLowerCase()) return title;
  if (id.toLowerCase().startsWith(`${title.toLowerCase()}-`)) {
    return id;
  }
  return `${title}-${id}`;
}

/** The file name of a meeting's transcript or summary download. */
export function meetingExportName(entry: StemEntry, kind: "transcript" | "summary"): string {
  const stem = safeMeetingStem(entry);
  return CASSINI_MEETING_ID.test(entry.id) ? `${stem} ${kind}.md` : `${stem}-${kind}.md`;
}

const TITLE_MAX = 80;
const TITLE_MAX_BYTES = 160;

/**
 * A title made safe for a file name, as the operator's fileNameTitle makes
 * it: no path separators, characters Windows refuses or control characters,
 * nothing outside the Basic Multilingual Plane (emoji), single spaces, at
 * most 80 characters and 160 UTF-8 bytes, and no trailing dot or space.
 */
function fileNameTitle(title: string): string {
  let out = "";
  let space = false;
  for (const ch of title) {
    const code = ch.codePointAt(0)!;
    const blank = code > 0xffff || /[\p{Cc}\s]/u.test(ch) || '/\\:*?"<>|'.includes(ch) || ch === "\ufffd";
    if (blank) {
      if (!space && out.length > 0) out += " ";
      space = true;
      continue;
    }
    space = false;
    out += ch;
  }
  out = out.trim();
  let chars = Array.from(out);
  if (chars.length > TITLE_MAX) chars = chars.slice(0, TITLE_MAX);
  const encoder = new TextEncoder();
  while (encoder.encode(chars.join("")).length > TITLE_MAX_BYTES) chars.pop();
  return chars.join("").replace(/[. ]+$/, "");
}
