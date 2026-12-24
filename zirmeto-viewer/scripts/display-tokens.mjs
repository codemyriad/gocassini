// The portable viewer and static exporter must produce the same seek targets.
// In scripts without word separators, retokenizing even unchanged prose loses
// the boundaries supplied by the recording. Only trust a complete match.
export function exactMultilingualTokens(words, text) {
  if (!/(?=\P{ASCII})[\p{L}\p{M}\p{N}]/u.test(text)) return null;
  const tokens = [];
  let cursor = 0;
  for (const word of words) {
    const spaceBefore = text[cursor] === " ";
    if (spaceBefore) cursor++;
    if (!word.text || !text.startsWith(word.text, cursor)) return null;
    cursor += word.text.length;

    // Keep internal punctuation within the one interval we actually have.
    const match = /^([^\p{L}\p{N}]*)([\p{L}\p{N}](?:.*[\p{L}\p{M}\p{N}])?)(.*)$/su.exec(word.text);
    if (!match) {
      tokens.push({ text: word.text, spaceBefore, kind: "punctuation", sourceWordIds: [] });
      continue;
    }
    const [, before, body, after] = match;
    if (before) tokens.push({ text: before, spaceBefore, kind: "punctuation", sourceWordIds: [] });
    const timed = word.id && word.startMs >= 0 && word.endMs >= word.startMs;
    tokens.push({ text: body, spaceBefore: spaceBefore && !before, kind: "word", sourceWordIds: timed ? [word.id] : [] });
    if (after) tokens.push({ text: after, spaceBefore: false, kind: "punctuation", sourceWordIds: [] });
  }
  return cursor === text.length ? tokens : null;
}

export function tokenizeDisplayText(text) {
  const pattern = /[\p{L}\p{N}][\p{L}\p{M}\p{N}]*(?:[.'’/_-][\p{L}\p{N}][\p{L}\p{M}\p{N}]*)*|[^\w\s]/gu;
  const tokens = [];
  let cursor = 0;
  for (const match of text.matchAll(pattern)) {
    tokens.push({
      text: match[0],
      spaceBefore: /\s/u.test(text.slice(cursor, match.index)),
      kind: /^[\p{L}\p{N}]/u.test(match[0]) ? "word" : "punctuation",
    });
    cursor = match.index + match[0].length;
  }
  return tokens;
}

export function normalizeAlignmentToken(token) {
  return token.normalize("NFC").replaceAll("’", "'").toLowerCase()
    .replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{M}\p{N}]+$/gu, "");
}

// Overlapping words can end before an earlier word does.
export function displayTiming(tokens, fallbackStartMs, fallbackEndMs) {
  let wordCount = 0;
  let timedWordCount = 0;
  let startMs = Infinity;
  let endMs = -Infinity;
  for (const token of tokens) {
    if (token.kind !== "word") continue;
    wordCount++;
    if (!Number.isInteger(token.startMs) || !Number.isInteger(token.endMs)) continue;
    timedWordCount++;
    startMs = Math.min(startMs, token.startMs);
    endMs = Math.max(endMs, token.endMs);
  }
  return {
    startMs: timedWordCount ? startMs : fallbackStartMs,
    endMs: timedWordCount ? endMs : Math.max(fallbackStartMs, fallbackEndMs),
    wordCount,
    timedWordCount,
    timingCoverage: wordCount === 0 ? 1 : timedWordCount / wordCount,
  };
}
