import { get } from "svelte/store";
import { afterEach, describe, expect, it } from "vitest";

import { LL, baseLocale, durationFormat, formatLocale, locales, matchLocale, nextcloudLanguage, nextcloudLocale, useFormatLocale, useLocale } from "./index";
import { formatDateRange } from "../viewer/insightName";
import { formatMeetingStartShort } from "../viewer/meetingTime";
import { mergeTranslations } from "./translations";
import { i18nString } from "./i18n-util";
import en_app from "./en/app/index";
import en_viewer from "./en/viewer/index";

afterEach(() => {
  useLocale([baseLocale]);
});

describe("matchLocale", () => {
  it("reads every spelling a language arrives in", () => {
    expect(matchLocale(["fr"])).toBe("fr");
    expect(matchLocale(["de_DE"])).toBe("de-DE"); // Nextcloud's formal German
    expect(matchLocale(["de"])).toBe("de"); // Nextcloud's informal German
    expect(matchLocale(["de-AT"])).toBe("de");
    expect(matchLocale(["nl-BE"])).toBe("nl"); // a browser
    expect(matchLocale(["PT-pt"])).toBe("pt-PT");
  });

  it("gives every Portuguese the European one we have", () => {
    expect(matchLocale(["pt_BR"])).toBe("pt-PT");
    expect(matchLocale(["pt"])).toBe("pt-PT");
  });

  it("takes the first candidate it has, and English when it has none", () => {
    expect(matchLocale([null, "ja", "", "es-MX", "fr"])).toBe("es");
    expect(matchLocale(["ja", "zh-Hans"])).toBe("en");
    expect(matchLocale([])).toBe("en");
  });

  it("knows the eleven languages the app ships", () => {
    expect([...locales].sort()).toEqual(["da", "de", "de-DE", "en", "es", "fr", "hr", "it", "nl", "pl", "pt-PT"]);
  });
});

describe("nextcloudLanguage", () => {
  const page = (oc: unknown, lang: string) =>
    ({ OC: oc, document: { documentElement: { lang } } }) as unknown as Window;

  it("prefers the user's Nextcloud setting, then the page's lang", () => {
    expect(nextcloudLanguage(page({ getLanguage: () => "it" }, "en"))).toBe("it");
    expect(nextcloudLanguage(page(undefined, "da"))).toBe("da");
    expect(nextcloudLanguage(page({ getLanguage: () => { throw new Error("not ready"); } }, ""))).toBeNull();
  });
});

describe("a language without a translation for a string", () => {
  it("shows the English string instead of an empty one", () => {
    const partial = mergeTranslations<typeof en_viewer>(en_viewer, { export: { button: "Exporter", download_audio: "" } });
    expect(partial.export.button).toBe("Exporter");
    expect(partial.export.download_audio).toBe("Download audio");
  });

  it("is what every component gets until Weblate fills it in", () => {
    useLocale(["hr"]);
    expect(get(LL).viewer.export.button().length).toBeGreaterThan(0);
  });
});

describe("dates and times in the reader's locale", () => {
  afterEach(() => {
    useFormatLocale([]);
  });

  const instant = { dateLabel: "2026-03-09 21:11", recordedAtUtc: "2026-03-09T21:11:00Z" }; // 22:11 in Rome (vitest.config.ts)

  it("writes day-month and a 24-hour clock until an entry point chooses (en-GB)", () => {
    expect(formatLocale()).toBe("en-GB");
    expect(formatMeetingStartShort(instant)).toBe("9 Mar 2026, 22:11");
  });

  it("follows the locale it is given, in Nextcloud's spelling too", () => {
    expect(useFormatLocale(["en_US"])).toBe("en-US");
    expect(formatMeetingStartShort(instant)).toMatch(/^Mar 9, 2026, 10:11\s?PM$/);
    useFormatLocale(["pt_PT"]);
    expect(formatMeetingStartShort(instant)).toBe("9/03/2026, 22:11");
  });

  it("skips a tag Intl cannot read and falls back to en-GB", () => {
    expect(useFormatLocale(["en@pirate", "de-DE"])).toBe("de-DE");
    expect(useFormatLocale(["en@pirate"])).toBe("en-GB");
  });

  it("reads the Nextcloud user's locale setting", () => {
    const page = { OC: { getLocale: () => "da_DK" } } as unknown as Window;
    expect(nextcloudLocale(page)).toBe("da_DK");
    expect(nextcloudLocale({} as Window)).toBeNull();
  });

  it("shortens a span the way the locale does, with plain spaces", () => {
    expect(formatDateRange(["2026-09-28", "2026-10-12"])).toBe("28 Sept – 12 Oct 2026");
    useFormatLocale(["en-US"]);
    expect(formatDateRange(["2026-10-01", "2026-10-12"])).toBe("Oct 1 – 12, 2026");
  });
});

describe("counts", () => {
  afterEach(() => {
    useFormatLocale([]);
  });

  it("lets English pick its two forms from the number, written in the reader's locale", () => {
    const words = get(LL).viewer.meeting.facts.words;
    expect(words({ count: 1 })).toBe("1 word");
    expect(words({ count: 0 })).toBe("0 words");
    expect(words({ count: 12405 })).toBe("12,405 words");
    useFormatLocale(["de-DE"]);
    expect(words({ count: 12405 })).toBe("12.405 words");
  });

  it("writes a length of time in a sentence with the sentence's own units, and the locale's digits", () => {
    const t = () => get(LL).app.settings.topic_suggestions;
    useFormatLocale(["de-DE"]);
    expect(t().cost_seconds({ seconds: 25 })).toBe("Checking a 30-minute meeting uses about 25 seconds of this server's CPU time.");
    expect(t().cost_minutes({ minutes: 1 })).toBe("Checking a 30-minute meeting uses about 1 minute of this server's CPU time.");
    expect(t().queued_hours({ count: 1, hours: 1234 })).toBe("Queued 1 past meeting. The meetings waiting now take about 1.234 hours of this server's CPU time.");
    // The short units stay the locale's, as in a list row.
    expect(durationFormat({ seconds: 25 })).toBe(new Intl.NumberFormat("de-DE", { style: "unit", unit: "second", unitDisplay: "short" }).format(25));
  });

  it("picks the English plural form by English rules, whatever the language", () => {
    // Croatian's "one" covers 21, 31, 51…; French's covers 0. An English
    // string has only English forms, so it counts as English does.
    const hr = mergeTranslations<typeof en_app>(en_app, {});
    const queued = (count: number, minutes: number) =>
      i18nString("hr")(hr.settings.topic_suggestions.queued_minutes, { count, minutes });
    expect(queued(51, 21)).toBe(
      "Queued 51 past meetings. The meetings waiting now take about 21 minutes of this server's CPU time.",
    );
    expect(queued(1, 1)).toBe("Queued 1 past meeting. The meetings waiting now take about 1 minute of this server's CPU time.");
    const fr = mergeTranslations<typeof en_viewer>(en_viewer, {});
    expect(i18nString("fr")(fr.meeting.facts.words, { count: 0 })).toBe("0 words");
    expect(i18nString("fr")(fr.meeting.facts.words, { count: 1 })).toBe("1 word");
  });

  it("keeps a translated plural on its own language's rules", () => {
    const croatian = mergeTranslations<typeof en_viewer>(en_viewer, {
      meeting: { facts: { words: "{count:number|num} {{|riječ||riječi|riječi|riječi}}" } },
    });
    const say = (count: number) => i18nString("hr")(croatian.meeting.facts.words, { count });
    expect(say(1)).toBe("1 riječ");
    expect(say(51)).toBe("51 riječ");
    expect(say(22)).toBe("22 riječi");
  });

  it("keeps every shape of English plural when it falls back", () => {
    const say = (text: string, args: Record<string, unknown>) =>
      i18nString("hr")(mergeTranslations<{ s: string }>({ s: text }, { s: "" }).s, args);
    // Bound to the argument before it, to a named one, to one not shown.
    expect(say("{count} {{file|files}}, {n} {{n:day|days}}", { count: 21, n: 51 })).toBe("21 files, 51 days");
    expect(say("{{count:meeting|meetings}} left", { count: 21 })).toBe("meetings left");
    // ?? stands for the number; a zero form wins at 0; a lone form is the plural.
    expect(say("{minutes} in {{minutes:a minute|?? minutes}}", { minutes: 21 })).toBe("21 in 21 minutes");
    expect(say("{minutes} in {{minutes:a minute|?? minutes}}", { minutes: 1 })).toBe("1 in a minute");
    expect(say("{n} {{none|one|?? many}}", { n: 0 })).toBe("0 none");
    expect(say("{n} {{none|one|?? many}}", { n: 21 })).toBe("21 21 many");
    expect(say("{n} item{{s}}", { n: 1 })).toBe("1 item");
    expect(say("{n} item{{s}}", { n: 21 })).toBe("21 items");
    // A plural with no argument before it binds to the first one after it.
    expect(say("{{was|were}} {count} done", { count: 21 })).toBe("were 21 done");
  });

  it("ties each plural to its own number", () => {
    const split = get(LL).viewer.meeting.people.split;
    expect(split({ voices: 1, devices: 1 })).toBe("1 voice on 1 device");
    expect(split({ voices: 3, devices: 1 })).toBe("3 voices on 1 device");
    expect(split({ voices: 4, devices: 2 })).toBe("4 voices on 2 devices");
  });

  it("gives a Polish translator the few and many forms English does not have", () => {
    // What a translator would write for `viewer.meeting.facts.words`: zero (left
    // empty, so 0 follows Polish's own rule), one, two (unused), few, many, other.
    const polish = mergeTranslations<typeof en_viewer>(en_viewer, {
      meeting: { facts: { words: "{count:number|num} {{|słowo||słowa|słów|słowa}}" } },
    });
    const say = (count: number) => i18nString("pl")(polish.meeting.facts.words, { count });
    expect(say(1)).toBe("1 słowo");
    expect(say(3)).toBe("3 słowa");
    expect(say(22)).toBe("22 słowa");
    expect(say(5)).toBe("5 słów");
    expect(say(12)).toBe("12 słów");
    expect(say(0)).toBe("0 słów");
    // The form comes from the number, the digits from the reader's locale.
    expect(say(1234)).toBe("1,234 słowa");
  });
});
