// Weblate writes every key of a language file, with "" for the strings nobody
// has translated yet. mergeTranslations lays a language's JSON over English,
// key by key, so an untranslated string shows in English instead of empty.
//
// Deep on purpose: typesafe-i18n's extendDictionary merges one level only, so a
// section with one translated string would lose every English string beside it.
//
// `base` is untyped because the English source types each string as plain
// `string`, while T (generated) types a string with a {placeholder} as a
// template. T is generated from that same English, so the cast is safe.
//
// `baseLocale` is the language `base` is written in. A string taken from
// `base` keeps that language's plural rules (pinPlurals below).
export function mergeTranslations<T>(base: unknown, json: unknown, baseLocale = "en"): T {
  return merge(base, json, baseLocale) as T;
}

function merge(base: unknown, over: unknown, baseLocale: string): unknown {
  if (typeof base === "string") return typeof over === "string" && over !== "" ? over : pinPlurals(base, baseLocale);
  if (base === null || typeof base !== "object") return base;
  const out: Record<string, unknown> = {};
  const source = (over && typeof over === "object" ? over : {}) as Record<string, unknown>;
  for (const [key, value] of Object.entries(base)) out[key] = merge(value, source[key], baseLocale);
  return out;
}

// typesafe-i18n picks a plural form ({{meeting|meetings}}) by the plural rules
// of the language being shown. An English string standing in for a Croatian
// one has only English forms, and Croatian's "one" covers 21, 31, 51…, so it
// would read "51 past meeting"; French's "one" covers 0 ("0 meeting").
//
// pinPlurals rewrites each plural part of a fallback string into an argument
// with a formatter, {count|plural:en:meeting%7Cmeetings}, which picks the form
// by the rules of the language the string is written in (pinnedPlural in
// formatters.ts). The forms are URI-encoded so that `|`, `:`, `{` and `}` in
// them cannot break typesafe-i18n's parsing. Every plural part of the string
// is rewritten at once, each bound to the argument typesafe-i18n would bind it
// to, so the new argument parts do not change what a later one binds to.
export const PINNED_PLURAL = "plural:";

// The same split typesafe-i18n's parser uses: a {…} or {{…}} part.
const PARTS = /(\{(?:[^{}]+|\{(?:[^{}]+)*\})*\})/g;

export function pinPlurals(text: string, locale: string): string {
  if (!text.includes("{{")) return text;
  const pieces = text.split(PARTS);
  let firstKey = "";
  let lastKey = "";
  const unbound: number[] = [];
  const bound: { index: number; key: string; forms: string }[] = [];
  pieces.forEach((piece, index) => {
    if (index % 2 === 0) return; // literal text between parts
    const content = piece.slice(1, -1);
    if (content.startsWith("{")) {
      // Mirrors typesafe-i18n's parsePluralPart: "key:forms" or just "forms".
      let [key, forms] = content.slice(1, -1).split(":");
      if (forms === undefined) {
        forms = key;
        key = lastKey;
      }
      if (!key.trim()) unbound.push(bound.length);
      bound.push({ index, key: key.trim(), forms });
      return;
    }
    // Mirrors parseArgumentPart: "key?:type|formatter".
    const key = content.split("|")[0].split(":")[0].split("?")[0];
    lastKey = key || lastKey;
    if (!firstKey) firstKey = lastKey;
  });
  for (const at of unbound) bound[at].key = firstKey.trim() || "0";
  for (const { index, key, forms } of bound) {
    pieces[index] = `{${key}|${PINNED_PLURAL}${locale}:${encodeURIComponent(forms)}}`;
  }
  return pieces.join("");
}
