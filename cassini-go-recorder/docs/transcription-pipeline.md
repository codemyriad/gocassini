# Transcription Pipeline Architecture

## Purpose

This document describes the post-recording transcription pipeline that turns a finished `.mkv` recording into a meeting artifact bundle. It is the counterpart to [`architecture-overview.md`](architecture-overview.md) — that doc covers live capture and remux; this one picks up where the `.mkv` is written and ends where the bundle is ready for the viewer or the portable `.opus` packer.

## Where it lives

| Layer | Files | Owns |
|---|---|---|
| CLI surface | `cmd/cassini/main.go`, `internal/cassini/cli.go`, `internal/cassini/build.go` | Argument parsing, `cassini build` subcommand, output-path policy |
| Pipeline orchestration | `internal/transcribe/transcribe.go` | The 10-step build flow described below |
| Audio + STT | `internal/transcribe/audio.go`, `models.go`, `stt.go` | ffmpeg probe/mix, model download/cache, sherpa-onnx recognizer |
| Segmentation + format | `internal/transcribe/format.go` | Segment assembly, JSON/VTT emitters, manifest writer |
| LLM integration | `internal/transcribe/llm.go` | OpenAI-compatible HTTP client for summary and optional local title calls |
| Decoder hints | `internal/transcribe/hotwords.go` | Picks the decoder (greedy by default); applies vocabulary only when re-enabled and supported; records why hints were not used otherwise |
| Summary generation (V4) | `internal/transcribe/summary.go` | System prompt assembly and transcript flattening; the prompt bytes come from the workflow registry |
| Template (V0 contract) | `internal/insight/workflows/prompts/summarise-template.v0.md` | The summary's section structure — single source of truth |

## End-to-end flow

`BuildMeetingArtifact` in `transcribe.go` runs the following steps in order. Step 9 is optional and gated on LLM configuration; everything else runs unconditionally.

| # | Step | What happens | Output written |
|---|---|---|---|
| 1 | Probe MKV | `ProbeMKV` reads stream layout and total duration via ffprobe | — |
| 2 | Mix to WebM | `MixDownToWebM` produces a single mono 48 kHz Opus track from all speaker streams | `meeting.webm` |
| 3 | Hash audio | `PCMsha256FromWebM` computes the decoded-PCM SHA-256 for integrity tracking | — |
| 4 | Ensure model + VAD | `EnsureModel` and `EnsureVAD` download/verify STT and VAD models in the cache dir | — |
| 5 | Create recognizer | `NewRecognizer` loads the sherpa-onnx model on the chosen device (`cpu`/`cuda`), with greedy decoding; biased towards configured vocabulary and participant names only when hints are re-enabled and supported (see Decoder hints below) | — |
| 6 | Per-speaker transcribe | For each input stream: extract floats, transcribe, assemble into segments | — |
| 7 | Merge + sort + write words | `MergeAndSortSegments` then `writeTranscriptWithHash(version="transcript.words.v1")` | `transcript.words.v1.json` |
| 7a | Draft title | Select recurring phrases and optionally refine locally | `cassini.json` |
| 8 | Captions | `WriteCaptionsVTT` renders the canonical transcript as WebVTT | `captions.vtt` |
| **9** | **Meeting summary *(optional)*** | **`writeSummaryArtifact` calls `BuildMeetingSummary`, which splices the registry's V0 template into its system prompt, and writes the model's markdown output as a sidecar** | **`summary.md`** |
| 10 | Manifest | `WriteManifest` emits the artifact catalog with provenance for STT, decoder hints, and the summary | `manifest.json` |

Step 9 summarises the canonical transcript, minus words the crosstalk gate marked low-confidence.

## Automatic titles

Immediately after the primary transcript is written, the recorder saves up to two
recurring, non-overlapping word pairs. English and Italian fillers, punctuation
and turn changes break pairs. Ties use first mention. Without a repeated pair,
the title uses the recording date and the operator adds the room when known.
The source file timestamp is a last resort when the recording has no date.
Neither summaries nor model downloads are required. An explicit build title
skips both stages. Packing preserves bundle titles and records ownership in
`meeting.titleSource`. An explicit `--title` sets ownership to `user`.

To refine drafts with an already installed local model, set both
`CASSINI_TITLE_BASE_URL` (for example `http://127.0.0.1:8080/v1`) and
`CASSINI_TITLE_MODEL` to the model served by your local OpenAI-compatible
server. Use a server configured for offline inference with an existing model
tier. The recorder accepts only literal loopback addresses, bypasses proxies,
rejects redirects and never inherits a summary or cloud endpoint. It sends
up to four transcript excerpts and the draft. A failed or malformed response
leaves the draft in place. The default timeout is 30 seconds, configurable
with `CASSINI_TITLE_TIMEOUT_SEC`.

## Output bundle

After a successful build, `outputDir` contains:

```text
<meeting-output>/
  meeting.webm                    (always)
  transcript.words.v1.json        (always)
  captions.vtt                    (always)
  hotwords.txt                    (only when decoder hints are applied)
  summary.md                      (only if step 9 ran)
  manifest.json                   (always)
```

The viewer (`cassini-viewer`) treats `summary.md`, `captions.vtt`, and `chapters.vtt` as **optional** sidecars — see `probeOptionalText` in `cassini-viewer/src/viewer/loadArtifact.ts`. A 404 is tolerated; the UI falls back to a "no summary" state. This is what makes step 9's warn-and-skip semantics safe end-to-end.

The portable `.opus` packer (`internal/cassini/portable_meeting.go`) embeds the audio, the transcripts, and — when the bundle carries one — `summary.md` as a manifest attachment plus summary metadata (`format`, `templateVersion`, `model`), so a published file carries its summary inside.

For files sealed **before** summaries existed, `cassini meetings summarize <meeting.opus>` backfills one without re-running transcription: it reads the transcript back out of the file, makes the same single LLM call `cassini build` would make (configured by the same environment variables), and rewrites the metadata through the stage-verify-rename path with the audio bytes untouched. A file that already carries a summary is skipped unless `--force` replaces it, and a backfilled summary is recognisable by `provenance.meetingSummary.source = "backfill"` in the manifest.

The same command takes a meeting **bundle** (`cassini meetings summarize ./current/<job>.meeting`): it writes `summary.md` and the manifest entries a build with summaries on would have written, so sealing the bundle again carries the summary into the meeting file. The operator uses this, not the `.opus` path, because speaker edits and republishes seal again from the bundle. A bundle whose transcription did not complete is skipped. `--estimate` calls no model and writes nothing: it reports the words each summary would read and roughly how many input tokens that is, so the cost can be shown first; `--json` prints the reports as one JSON array.

Step 9 records its outcome in the manifest as `processing.meetingSummary` beside `processing.transcription`: `completed` (with the model), `skipped` (`disabled`, `not_configured`, `no_transcript`) or `failed` (`llm_failed`; the error itself stays in the build log). A missing summary can therefore be told apart from one that was switched off or failed. When the model was called, `startedAt` and `finishedAt` (UTC, milliseconds) bracket the call, so the summary's time can be told apart from the transcription's inside one build. The bundle `meetings summarize` writes the same two fields, and `speakers apply` reports a rewrite's as `summaryStartedAt` and `summaryFinishedAt`. Files sealed before this was recorded carry no `meetingSummary`, which asserts nothing.

## LLM integration

There is one HTTP client, `ChatCompletion(ctx, cfg, system, user)` in `llm.go`,
shared by automatic summary generation and on-demand insights. In the build
pipeline it is called as follows:

| Caller | Config field | Default model | Env override |
|---|---|---|---|
| `BuildMeetingSummary` (step 9) | `BuildConfig.SummaryLLM` | inherits from `LLM_MODEL`; falls back to `openai/gpt-4o-mini` | `SUMMARY_MODEL` |

The summary call reads the shared auth (`OPENROUTER_API_KEY`) and base URL (`OPENROUTER_BASE_URL`, falling back to `LLM_BASE_URL`), unless given its own endpoint: `SUMMARY_BASE_URL` / `SUMMARY_API_KEY` / `SUMMARY_MODEL` override the shared values. An endpoint override brings its own key — the shared key is never sent to a different host. The operator emits these from its persisted LLM settings.

**The base URL is the switch, not the key.** `IsConfigured()` requires a base URL and an unset kill-switch; the API key is optional, because a self-hosted OpenAI-compatible server (llama.cpp, vLLM, Ollama) usually has none. When the key is empty the `Authorization` header is omitted entirely rather than sent as an empty bearer token, which some self-hosted servers reject. With no base URL, the summary step is skipped silently.

Summarisation is the only LLM step in the automatic build pipeline. On-demand
insights run separately through `cassini insight run`. Transcript text is never
rewritten by a model: the words a reader sees are the words the decoder
produced.

`CASSINI_SUMMARY_DISABLED=1` turns summaries off while keeping the endpoint configuration in place.

`SUMMARY_MODEL` overrides `LLM_MODEL` for the summary call, so a stronger model can be picked without changing the shared default.

### Failure semantics

- **Summary generation (step 9):** warn-and-skip only — no strict mode. If the LLM fails or returns empty, the pipeline succeeds without a `summary.md`. This matches the V4 acceptance criterion that disabling summary generation does not break the pipeline.

## Configuration surface

The fields in `BuildConfig` (in `transcribe.go`) relevant to summary generation
and decoder hints are shown here (abridged):

```go
type BuildConfig struct {
    Device       string    // "auto" | "cpu" | "cuda"
    ModelID      ModelID   // STT model
    CacheDir     string    // model cache root
    SummaryLLM   LLMConfig // step 9
    Vocabulary   []string  // preferred spellings, applied only by supported decoders
    NumThreads   int
}
```

Relevant environment variables read by `DefaultBuildConfig()` include:

| Env var | Maps to |
|---|---|
| `OPENROUTER_API_KEY` | `SummaryLLM.APIKey`; also implies the OpenRouter base URL when neither base URL is set |
| `OPENROUTER_BASE_URL` (or `LLM_BASE_URL`) | `SummaryLLM.BaseURL` |
| `LLM_MODEL` | `SummaryLLM.Model` until overridden |
| `SUMMARY_BASE_URL` / `SUMMARY_API_KEY` / `SUMMARY_MODEL` / `SUMMARY_TIMEOUT_SEC` / `SUMMARY_MAX_TOKENS` | summary-only endpoint, key, model, timeout, and response-token overrides |
| `CASSINI_LLM_TIMEOUT_SEC` | `SummaryLLM.TimeoutSec` (default 900; raise for CPU-bound local models) |
| `CASSINI_LLM_MAX_TOKENS` | `SummaryLLM.MaxTokens` (default 4096) |
| `CASSINI_SUMMARY_DISABLED` | `SummaryLLM.Disabled` |
| `CASSINI_TRANSCRIPTION_TERMS` | `Vocabulary` (JSON array of preferred spellings) |
| `CASSINI_STT_HINTS_DISABLED` | decoder biasing switch: unset, empty or true keeps hints off and greedy search on (the default); only an explicit false (`0`, `false`, `no`, `off`) turns hints and `modified_beam_search` back on |
| `CASSINI_STT_HINTS_SCORE` | overrides the hotword boost (default 2.0) |
| `CASSINI_CACHE_ROOT` | `CacheDir` (default cache location) |

## How V4 (D-242) fits in

V4 introduces step 9 — meeting summary generation — and nothing else in the pipeline shape. Specifically:

- **No new artifact contract.** `summary.md` is plain markdown. The contract is the V0 template in `internal/insight/workflows/prompts/summarise-template.v0.md`, which the summary step reads from the workflow registry (D-718) rather than embedding a second copy — so the bytes the pipeline sends and the bytes `cassini insight workflows` lists are the same file, and a change to it is caught by the prompt gate in `lint.yml`.
- **No new dependencies.** Reuses `ChatCompletion` from `llm.go`.
- **Summary provenance travels with the artifact.** `manifest.json` lists `summary.md` and records the model that produced it; the portable packer carries both into the sealed `.opus`.
- **No new CLI flags.** Operators set an endpoint (`LLM_BASE_URL`, or `OPENROUTER_API_KEY` which implies the OpenRouter one) and optionally `SUMMARY_MODEL`, and the summary path turns on automatically. With no endpoint, step 9 is skipped silently; `CASSINI_SUMMARY_DISABLED=1` also skips it.
- **Test mocking** uses the `func` package-var pattern (`buildMeetingSummaryFn`), so no live LLM is called in CI.

The acceptance criteria from D-242 map to:

| AC | Where it lives |
|---|---|
| Pipeline produces summary in V0 template format | `summary.go` → `summarySystemPrompt` splices the registry's `summarise` prompt (`internal/insight/workflows/prompts/summarise*.v0.md`); tests pin both ends |
| Summary renders correctly in V3 viewer | `summary.md` written next to other artifacts; viewer's optional-sidecar logic (`probeOptionalText` in `cassini-viewer/src/viewer/loadArtifact.ts`) already handles it |
| Disabling summary generation does not break pipeline | `SummaryLLM.IsConfigured()` gate in `writeSummaryArtifact`; warn-and-skip on errors |
| Summary written alongside transcript artifacts | `os.WriteFile(filepath.Join(outputDir, "summary.md"), …)` in `writeSummaryArtifact` |

## Reading order if you are new to the pipeline

1. `cmd/cassini/main.go` and `internal/cassini/build.go` — how the CLI reaches the pipeline
2. `internal/transcribe/transcribe.go` — the orchestrator, top-to-bottom
3. `internal/transcribe/format.go` — the artifact contracts (transcript JSON, captions, manifest)
4. `internal/transcribe/llm.go` — the LLM HTTP layer
5. `internal/transcribe/summary.go` + `internal/insight/workflows/prompts/summarise*.v0.md` — step 9 (V4)
6. `internal/portable/manifest.go` — the portable `.opus` manifest schema, which downstream code packs into a single file

## Decoder hints (the participant and project vocabulary)

The operator-configured vocabulary reaches the recorder as
`CASSINI_TRANSCRIPTION_TERMS`, a JSON array of preferred spellings. When hints
are on it is applied to supported **decoders**, not to finished text.

**Hints are off by default (D-867).** Every tier and device decodes with
`greedy_search` and no hotwords. Beam search, which hotwords require, dropped
whole passages of speech on real meetings (D-865), and the name-recognition
benefit of the hints was never measured, so preserving speech wins over
dictionary biasing. A build that had a vocabulary to apply (configured terms or
participant names) records it in `provenance.speechToText.hints` with
`applied: false`, `decodingMethod: "greedy_search"` and a reason that says hints
are off and how to turn them on. Search spellings (the operator's search
aliases) are unaffected: they expand search queries and never touch decoding.

`CASSINI_STT_HINTS_DISABLED` is the switch. Unset, empty, true or any value
that is not a boolean keeps hints off. Only an explicit false (`0`, `false`,
`no`, `off`) turns them back on, for research; the rest of this section
describes that mode.

Parakeet Ultra (FP32 and INT8, Moondream's post-training of Parakeet v3) runs
on sherpa-onnx 2.0.1's NeMo frontend with upstream's log guard (provenance
`nativeFrontend: "nemo-log-guard"`), which replaced Cassini's reference
frontend of the 1.13.7 runtimes. With hints re-enabled, FP32 uses modified beam
search and vocabulary hints on participant tracks. The INT8 bundle is
published without `bpe.vocab` and decodes greedily either way: it cannot encode
hints, and unbiased beam search lost more speech than greedy in recorded tests
(as it did for v3 INT8), at more CPU and about twice the peak memory. Its
detected speech spans retain 30 ms of surrounding recorded audio, remain whole
within VAD resource limits, and receive no synthetic decoder tail. Normal
CPU/CUDA builds and the developer CLI include the required patched native
runtime.

With hints re-enabled, hint-capable participant transducers use
`modified_beam_search`, whether or not a vocabulary is set. Hotwords are only
read under beam search, and a decoder that changed under the operator depending
on whether a text box happened to be empty would be worse than one that is
simply stable. When a vocabulary is set and the model can take it,
`hotwords.go` writes a hotwords file into the build directory and the
recognizer builds a context graph from the terms. A term is more likely to be
emitted when its acoustic evidence is ambiguous. Operator terms use the
configured score (2 by default, `CASSINI_STT_HINTS_SCORE`). Participant names
added automatically from the recording metadata are capped at 0.5: stronger
scores made short names overwhelm weak evidence and repeat, while 0.5 kept them
as a nudge in full-meeting comparisons. Each participant track omits its
speaker's own name and retains the other participant names; the mixed fallback
has no single speaker. Parakeet Ultra’s merged-audio recovery fallback uses
unbiased greedy decoding because beam search lost speech in its separate
non-VAD tests. Only an accepted fallback replaces the final hint provenance
with an explicit unapplied reason; an attempted but rejected fallback leaves
participant hints reported as applied. Other model families retain their
existing fallback policy. An accepted fallback with no requested hints does not
invent a hint-provenance record.

The CTC tier keeps greedy search. sherpa-onnx has no hotword support for CTC, so
the wider beam would cost decode time and buy nothing.

Applying re-enabled hints requires both of these model properties:

1. the model must use a supported beam-search transducer decoder. Parakeet
   Ultra FP32 supports hints; the `nemo_ctc` tier uses greedy decoding and cannot be biased.
2. the model bundle must ship `bpe.vocab`, and `modeling_unit` must be `bpe`.
   These two are the dangerous pair: with an empty `bpe_vocab` sherpa fails to
   construct the recognizer (loud), but with `modeling_unit` left unset the
   terms are tokenised as whole words, fail to encode, and the biasing is
   silently a no-op while everything looks healthy. Upstream publishes some
   Parakeet archives without `bpe.vocab`; regenerate those bundles with
   upstream `scripts/nemo/generate_bpe_vocab.py` rather than deriving a
   flat-score substitute at runtime.

When hints are re-enabled, terms exist and either requirement does not hold, the build records
`provenance.speechToText.hints` with
`applied: false` and a reason, and decodes unbiased. A vocabulary that could not
be applied is always visible in the manifest rather than silently ignored.


### Sparse track PCM anchors

Packet timing and decoded PCM timing can differ: Opus pre-skip consumes samples
across packets, including sparse packets separated by mute gaps. Before rebasing
a late track with `asetpts=PTS-STARTPTS`, Cassini probes its first decoded frame
and restores that frame's timestamp with a separate streaming silence prefix.
Using the first packet instead can shift subsequent speech minutes earlier.
The separate prefix retains compatibility with FFmpeg 4.4, whose resampler can
crash when asked to synthesize a very large initial gap in one compensation.
The probe stops and reaps FFprobe after one decoded timestamp, keeps stderr
bounded, and accepts empty tracks. Original packet timestamps and RTP wall-clock
anchors remain unchanged. PCM consumers (transcription, mix, attribution and
challenge audio) share this corrected decoded-frame anchor.

Every decode preserves the recorder's absolute meeting PTS with `-copyts`.
Container `format.start_time` is not the meeting origin: subtracting it on early
tracks while restoring absolute PTS on late tracks shifts speakers relative to
one another. The shared origin also preserves the existing RTP/wall-clock
anchors; no container-start adjustment is applied to those anchors.

## Optional offline title refinement

On Linux, put a trusted llama.cpp `llama-cli` build 12847 or later with
Qwen3.5 support on PATH. The normal recorder binary supports the following
commands without extra build tags.

```sh
cassini models install-title --help
cassini models install-title
cassini meetings refine-title ./Meeting.meeting
```

Only the second command downloads weights. It checks for 2 GiB available RAM
(including cgroup limits) and space for 519,806,807 compressed bytes,
532,517,120 decoded bytes and 256 MiB reserve. It verifies both SHA-256 pins
from the title-only catalog before replacing the GGUF. A matching file under
`$CASSINI_CACHE_ROOT/models/qwen3.5-0.8b-q4_k_m/` is reused. Use the same
recorder cache root for transcription and titles so they share the runtime lock.

Run refinement on a ready bundle before packing or publishing. It checks the
installed file again and runs one CPU-only text turn with thinking disabled.
No summary, endpoint or Nextcloud credentials are needed. The prompt uses up
to 600 Unicode characters from each end of long transcripts. It lives in a
private temporary file removed on return. The command prints the selected
title and updates `cassini.json`. It leaves original and user titles alone.
Missing resources, interruptions, stale inputs or an ungrounded answer leave
the prior title intact. Existing sealed files are unchanged.

Operator-built Talk bundles created before the changes in [#597](https://github.com/codemyriad/gocassini/pull/597)
can have the room name as a title without a `titleSource`. Refinement treats
those titles as protected because it cannot distinguish them from user edits.

Set `CASSINI_DISALLOW_MODEL_DOWNLOAD=1` to allow only an already installed,
verified title model. Otherwise, rerun `install-title` after an interrupted
download to resume when the server provides a strong ETag.

Use the llama-cli binary directly or a wrapper that stays in its process
group. Cancellation kills that group and bounds the wait for open pipes.
A wrapper that starts a separate session (for example with `setsid`) can
leave inference running after the shared lock is released.
