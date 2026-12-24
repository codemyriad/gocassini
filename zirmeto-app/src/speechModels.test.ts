import { afterEach, describe, expect, it } from "vitest";
import { render } from "svelte/server";
import { useLocale } from "cassini-viewer/i18n";

import SpeechModelCellSource from "./SpeechModelCell.svelte?raw";
import VoiceSeparationModel from "./VoiceSeparationModel.svelte";
import TopicSuggestionsSettings from "./TopicSuggestionsSettings.svelte";
import type { SpeechModel, SpeechModelInventory, SpeechModelJob } from "./operator/types";
import { jobStepText, modelJob, TOPIC_SUGGESTIONS_MODEL_ID, topicSuggestionsModel, transcriptionModelId, VOICE_SEPARATION_MODEL_ID, voiceSeparationModel } from "./speechModels";

const diarizer: SpeechModel = {
  id: VOICE_SEPARATION_MODEL_ID, kind: "diarization", name: "Nemotron 3 Diarization — int8", description: "Speaker diarization",
  revision: "c".repeat(64), download_bytes: 64915668, installed_bytes: 103967426, installed: false, ready: false, device: "cpu", runtime_supported: true,
};
const speech: SpeechModel = {
  id: "parakeet-tdt-ctc-110m-en-int8", kind: "speech", name: "Parakeet", description: "Fast", revision: "a".repeat(64),
  download_bytes: 1, installed_bytes: 2, installed: true, ready: true, device: "cpu",
};
function inventory(models: SpeechModel[], jobs: SpeechModelJob[] = []): SpeechModelInventory {
  return { models, jobs, downloads_allowed: true, device: "cpu" };
}
function job(state: string, device = "cpu"): SpeechModelJob {
  return { id: "j1", model: diarizer.id, revision: diarizer.revision, device, state, updated_at: "now", progress: { phase: state, completed_bytes: 5, total_bytes: 10, reused_bytes: 0 } };
}
function card({ model, job, downloadsAllowed = false }: { model: SpeechModel; job?: SpeechModelJob; downloadsAllowed?: boolean }) {
  const inv = { ...inventory([speech, model], job ? [job] : []), downloads_allowed: downloadsAllowed };
  return render(VoiceSeparationModel, { props: { inventory: inv } }).body;
}

describe("voice separation in the speech models", () => {
  it("renders nothing without a separation model", () => {
    expect(render(VoiceSeparationModel, { props: { inventory: inventory([speech]) } }).body).not.toContain("Voice separation");
  });

  it("is found by its kind, and never as the transcription model", () => {
    expect(voiceSeparationModel(inventory([speech, diarizer]))).toEqual(diarizer);
    // An operator that does not label kinds lists no separation model.
    expect(voiceSeparationModel(inventory([speech, { ...diarizer, kind: undefined }]))).toBeUndefined();
    for (const device of ["cpu", "cuda"]) {
      for (const quality of ["fast", "balanced", "best"]) {
        expect(transcriptionModelId(quality, device)).toMatch(/^parakeet-/);
      }
    }
  });

  it("runs Parakeet Ultra on every tier but the CPU fast one", () => {
    for (const quality of ["fast", "balanced", "best"]) {
      expect(transcriptionModelId(quality, "cuda")).toBe("parakeet-ultra-0.6b");
    }
    expect(transcriptionModelId("best", "cpu")).toBe("parakeet-ultra-0.6b");
    expect(transcriptionModelId("balanced", "cpu")).toBe("parakeet-ultra-0.6b-int8-v2");
    expect(transcriptionModelId("fast", "cpu")).toBe("parakeet-tdt-ctc-110m-en-int8");
  });

  it("follows its own CPU job whatever device transcribes", () => {
    const inv = inventory([diarizer], [job("downloading", "cuda"), { ...job("downloading"), id: "j2" }]);
    expect(modelJob(inv, diarizer, "cpu")?.id).toBe("j2");
    // It has its own Settings card; the transcript step no longer lists it.
    expect(SpeechModelCellSource).not.toContain("VoiceSeparationModel");
  });

  it("offers the download with its size, and nothing that selects it for transcription", () => {
    const html = card({ model: diarizer, downloadsAllowed: true });
    expect(html).toContain("Voice separation");
    // Only topic suggestions is a preview.
    expect(html).not.toContain("Preview");
    expect(html).toContain("61.9 MiB");
    expect(html).toContain(">Download<");
    expect(html).toContain("Not installed");
    expect(html).not.toContain("Use this model");
    expect(html).not.toContain("Enable transcription");
  });

  it("says when it is ready, being installed, or cannot run here", () => {
    const ready = card({ model: { ...diarizer, installed: true, ready: true } });
    expect(ready).toContain("Ready");
    expect(ready).toContain("from its participant list");
    expect(ready).not.toContain("<button");

    expect(card({ model: diarizer, job: job("downloading"), downloadsAllowed: true })).toContain("Voice separation download progress");
    expect(card({ model: diarizer, job: { ...job("failed"), error: "disk full" }, downloadsAllowed: true })).toContain(">Retry<");

    const unsupported = card({ model: { ...diarizer, installed: true, runtime_supported: false }, downloadsAllowed: true });
    expect(unsupported).toContain("Not available in this server's Cassini build");
    expect(unsupported).not.toContain("<button");

    // Air-gapped: no download button until the files are imported.
    expect(card({ model: diarizer, downloadsAllowed: false })).not.toContain("<button");
  });
});

describe("model job steps", () => {
  it("says what happens after the download instead of sitting at 100%", () => {
    expect(jobStepText(job("downloading"))).toBe("Downloading · 50%");
    expect(jobStepText(job("installed"))).toBe("Downloaded · checks once no meeting is being processed");
    expect(jobStepText(job("checking"))).toBe("Checking it runs on this server");
    // The bar belongs to the download only.
    expect(card({ model: diarizer, job: job("installed"), downloadsAllowed: true })).not.toContain("download progress");
  });
});


const embedder: SpeechModel = {
  id: TOPIC_SUGGESTIONS_MODEL_ID, kind: "embedding", name: "EmbeddingGemma 2 (text) — int8", description: "Multilingual text embeddings",
  revision: "e".repeat(64), download_bytes: 288733465, installed_bytes: 318909106, installed: false, ready: false, device: "cpu", runtime_supported: true,
};
function topicCard(model: SpeechModel, jobs: SpeechModelJob[] = [], downloadsAllowed = true) {
  const inv = { ...inventory([speech, diarizer, model], jobs), downloads_allowed: downloadsAllowed };
  return render(TopicSuggestionsSettings, { props: { inventory: inv } }).body;
}

describe("the topic suggestions model card", () => {
  it("renders nothing without the embedding model", () => {
    expect(render(TopicSuggestionsSettings, { props: { inventory: inventory([speech, diarizer]) } }).body).not.toContain("Topic suggestions");
  });

  it("is found by its kind, never as voice separation or the transcription model", () => {
    const inv = inventory([speech, diarizer, embedder]);
    expect(topicSuggestionsModel(inv)).toEqual(embedder);
    expect(voiceSeparationModel(inv)).toEqual(diarizer);
    expect(topicSuggestionsModel(inventory([speech, { ...embedder, kind: undefined }]))).toBeUndefined();
    expect(SpeechModelCellSource).not.toContain("TopicSuggestionsSettings");
  });

  it("offers the download with its size and says it does not switch suggestions on", () => {
    const html = topicCard(embedder);
    expect(html).toContain("Topic suggestions");
    expect(html).toContain("275.4 MiB");
    expect(html).toContain(">Download<");
    expect(html).toContain("Not installed");
    expect(html).toContain("does not switch suggestions on");
    expect(html).not.toContain("Voice separation");
  });

  it("follows its own CPU job: progress, check, ready, unsupported", () => {
    const own = { ...job("downloading"), model: embedder.id, revision: embedder.revision };
    // A voice separation download is not this card's.
    expect(topicCard(embedder, [job("downloading")])).not.toContain("download progress");
    expect(topicCard(embedder, [own])).toContain("Topic suggestions download progress");
    expect(topicCard(embedder, [{ ...own, state: "checking" }])).toContain("Checking it runs on this server");
    const ready = topicCard({ ...embedder, installed: true, ready: true });
    expect(ready).toContain("Ready");
    expect(ready).not.toContain("<button");
    const unsupported = topicCard({ ...embedder, installed: true, runtime_supported: false });
    expect(unsupported).toContain("Not available in this server's Cassini build");
    expect(unsupported).not.toContain("<button");
    expect(topicCard(embedder, [], false)).not.toContain("<button");
  });
});

describe("the two optional model cards", () => {
  afterEach(() => void useLocale(["en"]));

  // The model row of each card, without the words around it.
  const row = (html: string) => html.slice(html.indexOf('class="model-row'), html.indexOf("</div>", html.indexOf("model-action")));

  it("say a model's state and buttons in the reader's language, both alike", () => {
    useLocale(["it"]);
    const own = { ...job("downloading"), model: embedder.id, revision: embedder.revision };
    const cases: [SpeechModel, SpeechModelJob[], string[]][] = [
      [{ ...embedder }, [], ["Non installato", ">Scarica<"]],
      [{ ...embedder, installed: true }, [], ["Installato: serve un controllo di esecuzione", ">Controlla<"]],
      [{ ...embedder, installed: true, ready: true }, [], ["Pronto"]],
      [{ ...embedder, runtime_supported: false }, [], ["Non disponibile nella build di Cassini di questo server"]],
      [{ ...embedder }, [{ ...own, state: "cancelled" }], ["Download annullato. Riprova per riprenderlo.", ">Riprova<"]],
      [{ ...embedder }, [own], [">Annulla<"]],
    ];
    for (const [model, jobs, words] of cases) {
      const topics = row(topicCard(model, jobs));
      const voices = row(card({ model: { ...diarizer, installed: model.installed, ready: model.ready, runtime_supported: model.runtime_supported }, job: jobs[0] && { ...jobs[0], model: diarizer.id, revision: diarizer.revision }, downloadsAllowed: true }));
      for (const word of words) {
        expect(topics).toContain(word);
        expect(voices).toContain(word);
      }
    }
    expect(topicCard(embedder)).toContain("(facoltativo)");
    expect(card({ model: diarizer })).toContain("Separazione delle voci");
  });

  it("show a failed download the same way", () => {
    const failed = { ...job("failed"), error: "disk full" };
    for (const html of [card({ model: diarizer, job: failed, downloadsAllowed: true }), topicCard(embedder, [{ ...failed, model: embedder.id, revision: embedder.revision }])]) {
      expect(html).toMatch(/<p class="model-error[^"]*" role="status">disk full<\/p>/);
    }
  });
});
