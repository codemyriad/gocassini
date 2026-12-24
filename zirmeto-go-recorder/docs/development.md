# Zirmeto Go Recorder - Development Guide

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
6. Compose final multi-track MKV with session start offsets and embedded Zirmeto metadata.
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

Before choosing a recorder image, compare both startup and repeated
recognition on the intended server. A GPU can finish a long recording
faster while making a short one wait longer. The probe reports the thread count,
the processor the engine actually selected and the image ID.

**Choose the matching CPU setting.** Nextcloud's operator reserves CPU
capacity for Talk and runs one speaker stream at a time. Its child receives
a thread budget, logged as `thread_budget`. On x86-64 each Nano CPU recognizer
uses at most four of those threads. More can spend longer waiting for each
other between words than they save on computation. On an eight-thread server
with the default two reserved, the operator allows six and Nano uses four.
With only two available it uses two. ARM64, other recognizers and CUDA keep
their existing settings.

- Use `--operator-budget 6` to replay the operator's six-thread ceiling in
  the CPU probe. Supply the actual budget for the installation being tested.
  The probe runs without the operator and cannot infer a custom reserve.
- With no option the probe reports the **standalone recorder** default.
  In standalone multi-stream builds, streams share the entire budget before
  the per-recognizer limit applies.
- Use `--threads 6` for a controlled comparison with exactly six threads.
  This matches a standalone `CASSINI_STT_NUM_THREADS=6` override. The
  Nextcloud operator discards inherited overrides and sets its own ceiling.

Run from a clean checkout on Linux x86-64 with Go 1.25, cgo, Python
3.9+, curl and local Docker. Use a compiler environment compatible with
both images (for example Debian Bookworm). CUDA also needs the NVIDIA
container runtime and host `nvidia-smi`. Set `MODEL` to an existing decoded
Cohere Transcribe 2 Nano Q4_K_M GGUF. The recorder checks its SHA-256.
For a first run, the public catalogue file can be prepared explicitly with
`curl -fsSL https://dist.zirmeto.talk/models/files/6cd765b832c189f93eedbc28c309ec7e38c057d359ca43e955660237a2848ef7/cohere-transcribe-2.0-nano-Q4_K_M.gguf.zst | zstd -d > model.gguf`.

```bash
MODEL="$PWD/model.gguf"
image=ghcr.io/codemyriad/zirmeto-nc
python3 harness/bin/benchmark-cohere.py cpu "$image:latest" "$MODEL" > cpu.json
python3 harness/bin/benchmark-cohere.py cuda "$image:latest-cuda" "$MODEL" > cuda.json
```

Docker can reuse cached tags. Pin the images by digest for repeat runs.
The script verifies the two public clips from transcribe.cpp fcdf11ce
(`fleurs-en.wav` and `jfk.wav`). Use `--fixtures DIR` to supply cached
copies and skip the download. The script builds the recorder test binary
and runs it in a read-only container with networking disabled. No meeting
audio or transcript text is included in the JSON report.

CPU produces a one-element array. CUDA produces two entries from separate
containers using the same image. Both share a temporary writable driver
cache that starts empty and is removed afterwards. The second entry's
`cuda_cache_populated_before` shows whether the first process left files
there. The driver decides whether to reuse them. Host file caches and
other workloads can also affect startup.

CUDA requires both a native CUDA selection and an NVIDIA compute process
matching the container. On nested Linux hosts with direct GPU access,
`--nvidia-driver-dir DIR` selects GPU 0 through the NVIDIA device nodes
and mounts the matching host libraries read-only. The report records the
access method, GPU, driver and compute capability. Use a local Docker
daemon so the host information and process IDs refer to the same machine.

- `load_ms` covers engine creation including hashing, model and session setup.
- `first_ms` times the first call for each clip including word retrieval.
  Only the first clip pays initialization deferred until recognition.
- `throughput_x` divides total audio duration by the sum of the two clip
  medians over three further passes per clip. At 10×, a minute takes six
  seconds. Recognition uses automatic language, Verbatim and word timings.
  This excludes WAV loading, speech detection, speaker labels and formatting.
- The probe requires the pinned words and language for both public clips.
  Every pass must match the initial text, language and word times exactly.
  Across devices compare `word_sha256` for content and `result_sha256` for
  content with timings. The pairs in `boundaries_ms` locate any shifts.
  Validation and hashing happen outside the timed interval.

Run the offline checks with `python3 harness/bin/test-benchmark-cohere.py`
and `go -C zirmeto-go-recorder test ./internal/transcribe -run '^TestCohereBenchmarkReport$'`.
