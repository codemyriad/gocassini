import type { DisplayTranscriptToken } from "../src/core/types";

export function exactMultilingualTokens(
  words: Array<{ id?: string; text?: string; startMs?: number; endMs?: number }>,
  text: string,
): DisplayTranscriptToken[] | null;
export function tokenizeDisplayText(text: string): Pick<DisplayTranscriptToken, "text" | "spaceBefore" | "kind">[];
export function normalizeAlignmentToken(token: string): string;
export function displayTiming(
  tokens: DisplayTranscriptToken[],
  fallbackStartMs: number,
  fallbackEndMs: number,
): { startMs: number; endMs: number; wordCount: number; timedWordCount: number; timingCoverage: number };
