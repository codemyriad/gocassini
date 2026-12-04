import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { afterAll, describe, expect, it } from "vitest";

import { fileLanguages, i18nBundle, languageDictionary } from "./i18n-bundle-plugin.mjs";

const dir = mkdtempSync(join(tmpdir(), "i18n-bundle-"));
const write = (path: string, value: unknown) => {
  mkdirSync(dirname(join(dir, path)), { recursive: true });
  writeFileSync(join(dir, path), JSON.stringify(value));
};
write("en/index.ts", "");
write("de/index.json", { common: { action: { save: "Speichern", cancel: "Abbrechen" } } });
write("de/viewer/index.json", { embed: { badge: "Mit Cassini", other: "Du" } });
write("de/app/index.json", { operator: { title: "Betreiber" } });
write("it/index.json", {});
write("it/viewer/index.json", { embed: { badge: "Con Cassini" }, topics: { panel: { new_topic: "Nuovo argomento" } } });
write("de-DE/index.json", { common: { action: { save: "", cancel: "Abbrechen (Sie)" } } });
write("de-DE/viewer/index.json", { embed: { badge: "", other: "Sie" } });
write("fr/index.json", { common: { action: { save: "" } } });
write("fr/viewer/index.json", { embed: { badge: "" } });
afterAll(() => rmSync(dir, { recursive: true, force: true }));

type Hooks = {
  load: (id: string) => string | null;
  transform: (code: string, id: string) => { code: string } | null;
  generateBundle: (this: { emitFile: (file: unknown) => void }) => void;
};

describe("languageFiles", () => {
  it("lists every language but the English source", () => {
    expect(fileLanguages(dir)).toEqual(["de", "de-DE", "fr", "it"]);
  });

  it("merges common and viewer, drops empty strings and leaves app out", () => {
    expect(languageDictionary("de", dir)).toEqual({
      common: { action: { save: "Speichern", cancel: "Abbrechen" } },
      viewer: { embed: { badge: "Mit Cassini", other: "Du" } },
    });
    expect(languageDictionary("fr", dir)).toEqual({});
  });

  it("lays a regional variant over its base language", () => {
    expect(languageDictionary("de-DE", dir)).toEqual({
      common: { action: { save: "Speichern", cancel: "Abbrechen (Sie)" } },
      viewer: { embed: { badge: "Mit Cassini", other: "Sie" } },
    });
  });

  it("replaces every non-English module with the English one", () => {
    const plugin = i18nBundle({ withoutApp: true, languageFiles: true, dir }) as unknown as Hooks;
    expect(plugin.load("/r/src/i18n/de-DE/viewer/index.ts")).toBe(
      'export { default } from "/r/src/i18n/en/viewer/index.ts";',
    );
    expect(plugin.load("/r/src/i18n/fr/index.ts")).toBe('export { default } from "/r/src/i18n/en/index.ts";');
    expect(plugin.load("/r/src/i18n/fr/app/index.ts")).toBe("export default {};");
    expect(plugin.load("/r/src/i18n/en/viewer/index.ts")).toBeNull();
  });

  it("emits one file per language", () => {
    const plugin = i18nBundle({ languageFiles: true, dir }) as unknown as Hooks;
    const files: { fileName: string; source: string }[] = [];
    plugin.generateBundle.call({ emitFile: (file) => files.push(file as { fileName: string; source: string }) });
    expect(files.map((f) => f.fileName)).toEqual(["i18n/de.json", "i18n/de-DE.json", "i18n/fr.json", "i18n/it.json"]);
    expect(JSON.parse(files[1].source).viewer.embed.other).toBe("Sie");
  });

  it("leaves the topic strings out when asked, and only then", () => {
    expect(languageDictionary("it", dir, { withoutTopics: true })).toEqual({ viewer: { embed: { badge: "Con Cassini" } } });
    expect(languageDictionary("it", dir).viewer.topics.panel.new_topic).toBe("Nuovo argomento");

    const plugin = i18nBundle({ withoutTopics: true, languageFiles: true, dir }) as unknown as Hooks;
    expect(plugin.load("/r/src/i18n/en/viewer/topics.ts")).toBe("export default {};");
    expect(plugin.load("/r/src/i18n/en/viewer/meeting.ts")).toBeNull();
    const json = JSON.stringify({ embed: { badge: "Con Cassini" }, topics: { panel: { new_topic: "Nuovo" } } });
    expect(JSON.parse(plugin.transform(json, "/r/src/i18n/it/viewer/index.json")!.code)).toEqual({ embed: { badge: "Con Cassini" } });
    const files: { fileName: string; source: string }[] = [];
    plugin.generateBundle.call({ emitFile: (file) => files.push(file as { fileName: string; source: string }) });
    expect(JSON.parse(files.find((f) => f.fileName === "i18n/it.json")!.source).viewer).toEqual({ embed: { badge: "Con Cassini" } });

    const full = i18nBundle({ languageFiles: true, dir }) as unknown as Hooks;
    expect(full.load("/r/src/i18n/en/viewer/topics.ts")).toBeNull();
    expect(JSON.parse(full.transform(json, "/r/src/i18n/it/viewer/index.json")!.code).topics.panel.new_topic).toBe("Nuovo");
  });

  it("leaves the other builds bundling every language", () => {
    const plugin = i18nBundle({ dir }) as unknown as Hooks;
    expect(plugin.load("/r/src/i18n/de/viewer/index.ts")).toBeNull();
    const files: unknown[] = [];
    plugin.generateBundle.call({ emitFile: (file) => files.push(file) });
    expect(files).toEqual([]);
  });
});
