# Zirmeto System Architecture

Top-level overview of the Zirmeto system. For component internals, follow the deep-dive links into each component's `docs/` folder.

## What Zirmeto is

Zirmeto records a Nextcloud Talk meeting and turns it into a portable, self-describing artifact that can be reviewed in a browser or shipped as a single file. The installed product is a Nextcloud app backed by the operator. The same media pipeline is available through the CLI:

```bash
./bin/zirmeto-nc doctor    # validate the environment
./bin/zirmeto-nc record    # join a Talk room and capture media
./bin/zirmeto-nc build     # turn a recording into a meeting artifact bundle
./bin/zirmeto-nc publish   # render artifacts into a static site
./bin/zirmeto-nc serve     # serve a published site over HTTP
./bin/zirmeto-nc inspect   # look inside any primary Zirmeto artifact
./bin/zirmeto-nc meetings  # read published recordings back out of Nextcloud as a user
./bin/zirmeto-nc insight   # list or run workflows over meeting context
```

The CLI is implemented in `zirmeto-go-recorder/cmd/zirmeto-nc` and dispatches into the in-tree subsystems described below. From the user's perspective the inputs are a Talk URL or an existing recording; the outputs are a portable `.opus` file and/or a published static site.

## End-to-end flow

```text
Talk room -> record -> .run -> build -> .meeting -> seal -> .opus -> publish
                                                                    |
                                            Nextcloud Files or static library
                                                                    |
                                                             app / viewer
```

The operator persists record, build, seal and publish as separate stages.
Portable CLI commands combine the build and packing steps. A static export
includes its viewer shell only with `--rebuild-viewer`; otherwise the hosting
service must supply that shell.

For portable `.opus` outputs, rerunning the command resumes from completed
artifacts in its workspace. Directory-bundle outputs require an empty or absent
`--out` directory.

## Components

| Component | Language | Role | Deep-dive |
|---|---|---|---|
| [`zirmeto-go-recorder/`](../zirmeto-go-recorder/) | Go | Live capture (Nextcloud Talk → multitrack `.mkv`), offline remux, post-recording transcription/summary pipeline, the `zirmeto` CLI | [`zirmeto-go-recorder/docs/architecture-overview.md`](../zirmeto-go-recorder/docs/architecture-overview.md) |
| [`zirmeto-operator/`](../zirmeto-operator/) | Go | Job scheduling, AppAPI integration, publication, annotations and insights APIs | [Operator stack](operator-stack.md) |
| [`zirmeto-app/`](../zirmeto-app/) | Svelte / TypeScript | Unified Nextcloud app: meeting browser, insights and administrative Operator section | [App README](../zirmeto-app/README.md) |
| [`zirmeto-annotations/`](../zirmeto-annotations/) | Go | Shared portable annotation types, validation and mutations | [Annotation contract](portable-meeting-format.md#annotations-tags-and-marks) |
| [`zirmeto-publisher/`](../zirmeto-publisher/) | Shell | Static-site exporter: turns processed meeting bundles into a hosted library | [`zirmeto-publisher/README.md`](../zirmeto-publisher/README.md) |
| [`zirmeto-viewer/`](../zirmeto-viewer/) | Svelte | Shared meeting browser and reader: playback, transcripts, search, summaries and annotations | [`zirmeto-viewer/docs/architecture-overview.md`](../zirmeto-viewer/docs/architecture-overview.md) |
| [`harness/`](../harness/) | Mixed | Local development stack: synthetic meetings, fixture generation, smoke tests | [`harness/README.md`](../harness/README.md) |

Live capture, MKV/remux processing and transcription live in the recorder module. The operator orchestrates that pipeline and serves the app. The removed Python transcriber is documented only in the [historical architecture note](history/python-transcriber.md).

## Key data contracts

These are the artifact contracts that components share. Treat them as the stable boundary; component internals can change as long as they keep producing/consuming these.

| Contract | Owner | Spec |
|---|---|---|
| Multitrack meeting MKV (Zirmeto MKV-v1) | recorder | [zirmeto-go-recorder/docs/mkv-format.md](../zirmeto-go-recorder/docs/mkv-format.md) |
| `.rtplog` packet log + session artifact | recorder | [zirmeto-go-recorder/docs/formats.md](../zirmeto-go-recorder/docs/formats.md) |
| Meeting artifact bundle (`meeting.webm`, `transcript.words.v1.json`, `captions.vtt`, optional `summary.md`, `manifest.json`) | recorder (`internal/transcribe`) | [zirmeto-go-recorder/docs/transcription-pipeline.md](../zirmeto-go-recorder/docs/transcription-pipeline.md) |
| V0 summary template (Markdown sections the summary generator must fill) | recorder (`internal/insight/workflows/prompts/summarise-template.v0.md`) | the file itself |
| Portable `.opus` meeting file | recorder (`internal/portable`) | [docs/portable-meeting-format.md](portable-meeting-format.md) |
| Viewer-loaded transcript JSON (`transcript.words.v1`) | recorder (produced) / viewer (validated) | [zirmeto-viewer/schema/](../zirmeto-viewer/schema/) |

## Cross-cutting reference

Material that spans components and isn't owned by any single one:

- [Audio glossary](audio-glossary.md) — concepts that recur across recording, remux, transcription, and viewer (containers, codecs, RTP, timestamps, VAD/STT, captions, integrity).
- [Portable meeting format](portable-meeting-format.md) — the `.opus`-as-meeting-container contract.

## Reading order for new contributors

1. **System level (this doc)** — what each component does and how they hand off.
2. **Recorder deep-dive** — [zirmeto-go-recorder/docs/architecture-overview.md](../zirmeto-go-recorder/docs/architecture-overview.md). The recorder is where most of the complexity lives.
3. **Format contracts** — read [mkv-format.md](../zirmeto-go-recorder/docs/mkv-format.md) and [transcription-pipeline.md](../zirmeto-go-recorder/docs/transcription-pipeline.md) before reading any internal code; the artifacts are how components agree on reality.
4. **Viewer** — [zirmeto-viewer/docs/architecture-overview.md](../zirmeto-viewer/docs/architecture-overview.md). Smallest component, easiest entry point if you want to ship a UI change.
5. **Audio glossary** — [docs/audio-glossary.md](audio-glossary.md). Skim when you hit a term you're not sure about.

## What this doc deliberately does not cover

- Component internals — see each component's `docs/architecture-overview.md`.
- Live recording packet truth, drift correction, or remux planning — see [zirmeto-go-recorder/docs/](../zirmeto-go-recorder/docs/) (`formats.md`, `muxing.md`, `timelines.md`).
