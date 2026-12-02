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

// Stands where a ⟪…⟫ span or a fixture value was taken out of a text.
const CUT = "\u0000";

// withoutMarked cuts every ⟪…⟫ span out of a text, innermost first, so a
// dictionary string passed into another one goes with it.
function withoutMarked(text: string): string {
  for (let before = ""; before !== text; ) {
    before = text;
    text = text.replace(/⟪[^⟪⟫]*⟫/gu, CUT);
  }
  // A string the component splits around markup it draws in between (a
  // bold name) leaves its opening mark in one text node and its closing mark
  // in another.
  return text.replace(/⟪[^⟫]*$/u, CUT).replace(/^[^⟪]*⟫/u, CUT);
}

// untranslated lists the words in a rendered element that do not come from
// the dictionary, and the same in the labels a screen reader or a tooltip
// shows. Svelte joins neighbouring text and expressions into one text node,
// so a node passes only when no letters are left once the ⟪…⟫ spans and the
// fixture values are cut out: "⟪3 meetings⟫ in total" is reported. `data` is
// what the test's fixtures put on screen (names, titles, quotes); dates the
// reader's locale writes are cut out too.
export function untranslated(root: Element, data: readonly string[] = []): string[] {
  const values = [...data].sort((a, b) => b.length - a.length);
  const allowed = (text: string) => {
    const rest = values.reduce((left, value) => left.split(value).join(CUT), withoutMarked(text));
    return !/\p{L}/u.test(rest.replace(DATE, CUT));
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

// The day and month of a date as format.ts writes it in en-GB: the "14 Oct"
// of "14 Oct 2026, 10:00" (the rest has no letters).
const DATE = /\b\d{1,2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sept?|Oct|Nov|Dec)\b/gu;
