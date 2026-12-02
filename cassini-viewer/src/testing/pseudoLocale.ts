// A pseudo-translation for tests: every dictionary string wrapped in ⟪ ⟫,
// installed in one locale's place. Text on screen without the marks did not
// come from the dictionary, so it would stay English in every language
// (docs/translations.md). Placeholders and plural forms are kept as they are.
import { get } from "svelte/store";

import { locale, useLocale } from "../i18n";
import { setLocale } from "../i18n/i18n-svelte";
import type { Locales, Translations } from "../i18n/i18n-types";
import { loadedLocales } from "../i18n/i18n-util";

export const PSEUDO_OPEN = "⟪";

function wrap(node: unknown): unknown {
  if (typeof node === "string") return `${PSEUDO_OPEN}${node}⟫`;
  if (node === null || typeof node !== "object") return node;
  return Object.fromEntries(Object.entries(node).map(([key, value]) => [key, wrap(value)]));
}

// usePseudoLocale shows the pseudo-translation until the function it returns
// is called, which puts back the locale and its dictionary.
export function usePseudoLocale(stand: Locales = "hr"): () => void {
  const before = get(locale);
  const kept = loadedLocales[stand];
  loadedLocales[stand] = wrap(loadedLocales.en) as Translations;
  setLocale(stand);
  return () => {
    loadedLocales[stand] = kept;
    setLocale(stand);
    useLocale([before]);
  };
}

// untranslated lists the words in a rendered element that do not come from
// the dictionary: text with letters and no ⟪, and the same in the labels a
// screen reader or a tooltip shows. `data` is what the test's fixtures put on
// screen (names, titles, quotes), and dates the reader's locale writes are
// allowed as they are.
export function untranslated(root: Element, data: readonly string[] = []): string[] {
  const allowed = (text: string) => {
    const rest = [...data].sort((a, b) => b.length - a.length).reduce((left, value) => left.split(value).join(""), text);
    return !/\p{L}/u.test(rest) || rest.includes(PSEUDO_OPEN) || DATE.test(rest.trim());
  };
  const found: string[] = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const text = node.textContent ?? "";
    if (node.parentElement?.closest("style, script")) continue;
    if (!allowed(text)) found.push(text.trim());
  }
  for (const element of [root, ...root.querySelectorAll("*")]) {
    for (const name of ["aria-label", "title", "placeholder"]) {
      const value = element.getAttribute(name);
      if (value && !allowed(value)) found.push(`${name}="${value}"`);
    }
  }
  return found;
}

// A date and time as format.ts writes them in en-GB: "14 Oct 2026, 10:00".
const DATE = /^(\d{1,2} [A-Z][a-z]{2,3}( \d{4})?)?(,? ?\d{1,2}:\d{2})?$/;
