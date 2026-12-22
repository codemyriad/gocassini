# Cassini Go Recorder - Development Guide

## Scope

This service has three recording layers:

1. Session artifact directory: source-of-truth capture of inbound RTP/RTCP with timing metadata (`session.json`, `events.ndjson`, `streams/*.rtplog`, `*.idx`).
2. Deliverable MKV (`.mkv`): single public artifact composed from the session artifact after capture ends.
3. Run report (`.json`): optional legacy machine-readable summary emitted only when `--write-report` is enabled.

Legacy `.csr` archives remain available for simulate mode and compatibility tooling, but they are no longer the normal Talk capture output.

## Pipeline

1. Join Nextcloud room and signaling.
2. Create subscriber peer per remote session.
3. Capture each remote track packet-by-packet.
4. Write packets to per-stream `.rtplog` + `.idx` files and append session/events metadata.
5. Build deterministic artifact-remux work files as needed:
- audio: `.ogg` (Opus)
- video: `.ivf` (VP8)
- remuxed per-session `.mkv`
6. Compose final multi-track MKV with session start offsets and embedded Cassini metadata.
7. Keep intermediates by default for forensics in a unique non-hidden temp directory.
8. Optionally write a legacy JSON report next to the final output (`<final>.json`).

## Current Codec Assumptions

- Artifact remux is implemented for Opus audio and VP8/VP9/H264/AV1 video.
- Unsupported codecs still land in session artifacts for forensic inspection, but may not appear in the final MKV until additional mux paths are added.

## JSON Report

- Default report path is `<final-output>.json`; fallback is `<output>.json` when no final output path is set.
- Default segments path is created via `os.MkdirTemp` next to the final output, with prefix `<final-base>-segments-`.
- Report includes:
- final output state and size
- session artifact state and stream counters
- final compose status and size
- intermediate segments retention/cleanup state
- per-session file paths, exists flags, sizes, and packet counters
- warnings list for partial/failed outputs

## End-to-End Test

Run:

```bash
./e2e_with_publisher.sh
```

This script starts the Go recorder and drives Go player clients through the shared
`../harness/bin/stream-video.sh` script in the shared lab harness.

## Known Gaps

- Resolution adaptation inside a single continuous player session is not yet simulated.
- Explicit packet-loss/jitter shaping is not yet part of the harness.

## Opt-in Cohere recorder benchmark

Run from the repository root on Linux x86-64 with Go 1.25, cgo, Python
3.9+, curl and local Docker. Use a compiler environment compatible with
both images (for example Debian Bookworm). CUDA also needs the NVIDIA
container runtime and host `nvidia-smi`. Set `MODEL` to an existing decoded
Cohere Transcribe 2 Nano Q4_K_M GGUF. The recorder checks its SHA-256.
For a first run, the public catalogue file can be prepared explicitly with
`curl -fsSL https://dist.gocassini.com/models/files/6cd765b832c189f93eedbc28c309ec7e38c057d359ca43e955660237a2848ef7/cohere-transcribe-2.0-nano-Q4_K_M.gguf.zst | zstd -d > model.gguf`.

```bash
MODEL="$PWD/model.gguf"
image=ghcr.io/codemyriad/gocassini
python3 harness/bin/benchmark-cohere.py cpu "$image:latest" "$MODEL" > cpu.json
python3 harness/bin/benchmark-cohere.py cuda "$image:latest-cuda" "$MODEL" > cuda.json
```

Docker can reuse cached tags. Supply image references pinned by digest
for repeat runs. The script downloads and verifies only the public
`samples/fleurs-en.wav` and `samples/jfk.wav` from transcribe.cpp fcdf11ce,
builds the recorder test binary and runs it as the sole process in a
read-only container with networking disabled. CUDA results require both
native CUDA selection and an NVIDIA compute context matching that process.
Use only successful command output. No transcript is included.

`load_ms` covers engine creation including hashing, model and session setup.
Each clip gets a first call (`first_ms`) followed by three timed calls to
`TranscribeRaw` on the same engine, including word retrieval. Only the
first clip pays any one-time initialization deferred until recognition.
Every pass must match its first call’s text, detected language and timed
words exactly. Compare each clip’s `result_sha256` across reports to check
those same fields between devices. The hash is outside the timed interval. With four session
threads, automatic language, Verbatim and word timestamps, `throughput_x`
is total audio milliseconds divided by the sum of clip median milliseconds.
This excludes WAV loading, VAD and formatting. Run the offline regression
with `go -C cassini-go-recorder test ./internal/transcribe -run '^TestCohereBenchmarkReport$'`.
