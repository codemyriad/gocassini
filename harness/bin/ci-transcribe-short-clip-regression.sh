#!/usr/bin/env bash
# Targeted regression test for the Parakeet TDT short-clip transcription
# bug, first seen with Parakeet v3 and kept for the models that replaced it
# (Parakeet Ultra, then Fluid Speech Pro on the CPU). Clean speech clips of
# ~6–9s without trailing silence return zero tokens — the decoder treats the abrupt end as mid-utterance and emits
# nothing. cassini-go-recorder/internal/transcribe pads short chunks with
# synthetic silence to give the decoder an utterance boundary; this
# script asserts that the fix is still in place.
#
# The script slices a known TTS source file (kokoro-generated speech) at
# 5/6/7/8/9/10/15 seconds, runs `cassini build` against each slice
# inside the supplied IMAGE_REF, and asserts a minimum word count per
# slice. The thresholds match measured behaviour with the fix
# (cassini-go-recorder/internal/transcribe/stt.go transcribeSegment
# pad-tail logic):
#
#   length   words (v3, no fix)   v3 with fix   Ultra int8 v1 (CPU)   asserts ≥
#   5s       1                    11            11                    1
#   6s       0                    14            13                    1
#   7s       0                    17            17                    0   (informational only)
#   8s       0                    20            20                    5
#   9s       0                    23            23                    5
#   10s+     15                   24            24                    5
#
# The Ultra int8 v1 column (`parakeet-ultra-0.6b-int8`) was measured 2026-10-14
# with a native `cassini build` on sherpa-onnx-go-linux v1.13.7-cassini.8
# (greedy decoding, as the int8 bundle ships without bpe.vocab), and again
# 2026-10-28 on sherpa-onnx-go-linux/v2 v2.0.1-cassini.1 (upstream NeMo
# log-guard frontend): the same counts on every row, 24 words at 15s. The
# script now runs `fluid-speech-pro-0.6b-int8` (D-1092) against the
# `asserts ≥` floor.
#
# Without the fix the 6s/8s/9s rows would print "0" and the script
# would exit non-zero. The 7s row is informational because the model
# behaviour at that length is inconsistent across sherpa-onnx builds.
#
# Invocation:
#   IMAGE_REF=cassini-exapp:e2e-v3-cpu-gpu ./harness/bin/ci-transcribe-short-clip-regression.sh

set -euo pipefail

: "${IMAGE_REF:?IMAGE_REF must be set, e.g. cassini-exapp:e2e-v3-cpu-gpu}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SOURCE_OGG="${SOURCE_OGG:-$REPO_ROOT/harness/media/processed/showcase-lantern-festival-v1/mira.ogg}"
CONTAINER_NAME="cassini-short-clip-$$"

if [[ ! -s "$SOURCE_OGG" ]]; then
  echo "FAIL: SOURCE_OGG missing or empty: $SOURCE_OGG" >&2
  echo "  Run: harness/bin/prepare-synthetic-meeting.sh --scenario harness/scenarios/showcase-lantern-festival.v1.json --output-dir $(dirname "$SOURCE_OGG")" >&2
  exit 1
fi

# The fixture is vendored via git-lfs; a checkout without LFS content leaves
# a ~132-byte text pointer that passes the -s check above but is not audio.
if head -c 100 "$SOURCE_OGG" | grep -q 'git-lfs'; then
  echo "FAIL: SOURCE_OGG is still a git-lfs pointer, not audio: $SOURCE_OGG" >&2
  echo "  Run: git lfs pull --include=\"harness/media/processed/showcase-lantern-festival-v1/mira.ogg\"" >&2
  exit 1
fi

cleanup() {
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT
# A cancelled job sends SIGINT, then SIGTERM; without handlers bash skips the
# EXIT trap and the container outlives the job (D-1227).
trap 'exit 130' INT
trap 'exit 143' TERM

# shellcheck source=./lib/stale-sweep.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib/stale-sweep.sh"
harness_sweep_stale cassini-short-clip

log() { printf '[short-clip] %s\n' "$*"; }

read_env() {
  local var="$1"
  docker inspect --format "{{range .Config.Env}}{{println .}}{{end}}" "$IMAGE_REF" \
    | awk -F= -v v="$var" '$1==v {sub(/^[^=]+=/,""); print; exit}'
}

DEVICE=$(read_env CASSINI_STT_DEVICE)
: "${DEVICE:=cpu}"
if [[ "${REQUIRE_CUDA:-0}" == "1" && "$DEVICE" != "cuda" ]]; then
  log "FAIL CUDA is required, but image CASSINI_STT_DEVICE is '$DEVICE'"
  exit 1
fi
GPU_FLAGS=()
if [[ "$DEVICE" == "cuda" || "${DOCKER_RUN_GPU:-0}" == "1" ]]; then
  GPU_FLAGS=(--device nvidia.com/gpu=all)
fi

log "starting container $CONTAINER_NAME from $IMAGE_REF (device=$DEVICE)"
# CASSINI_MODEL_MIRROR passes through when set (see ci-model-mirror.sh).
docker run -d --rm \
  --name "$CONTAINER_NAME" \
  -e CASSINI_MODEL_MIRROR \
  "${GPU_FLAGS[@]}" \
  --entrypoint /bin/sh \
  "$IMAGE_REF" -c 'tail -f /dev/null' >/dev/null

# Use the exact image under test for slicing as well as transcription. This
# keeps the CUDA guard independent of host ffmpeg packages on the sudoless
# self-hosted runner.
if ! docker exec "$CONTAINER_NAME" sh -c 'command -v ffmpeg' >/dev/null 2>&1; then
  log "FAIL image does not contain ffmpeg for fixture slicing"
  exit 1
fi
docker cp "$SOURCE_OGG" "$CONTAINER_NAME:/tmp/source.ogg" >/dev/null

# The balanced tier's model on each device: int8 on the CPU, fp32 on CUDA.
model=fluid-speech-pro-0.6b-int8
if [[ "$DEVICE" == cuda ]]; then model=parakeet-ultra-0.6b; fi
docker exec "$CONTAINER_NAME" cassini models install "$model" --device "$DEVICE"

# Cases: length_seconds:min_words. Words is the lower bound at which the
# test passes; -1 means informational (do not gate).
declare -a CASES=(
  "5:1"
  "6:1"
  "7:-1"
  "8:5"
  "9:5"
  "10:5"
  "15:5"
)

pass=0
fail=0
for case in "${CASES[@]}"; do
  dur="${case%%:*}"
  min_words="${case##*:}"

  docker exec "$CONTAINER_NAME" rm -rf /tmp/out /tmp/clip.ogg /tmp/clip.mkv
  docker exec "$CONTAINER_NAME" ffmpeg -hide_banner -nostdin -y \
    -ss 0 -t "$dur" -i /tmp/source.ogg -c copy /tmp/clip.ogg \
    >/dev/null 2>&1
  docker exec "$CONTAINER_NAME" ffmpeg -hide_banner -nostdin -y \
    -i /tmp/clip.ogg -c copy /tmp/clip.mkv >/dev/null 2>&1

  set +e
  build_out=$(docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 -e CASSINI_STT_MODEL="$model" \
    "$CONTAINER_NAME" cassini build /tmp/clip.mkv \
    --out /tmp/out --device "$DEVICE" --transcription on 2>&1)
  build_rc=$?
  set -e
  if (( build_rc != 0 )); then
    log "FAIL ${dur}s build exited ${build_rc}"
    printf '%s\n' "$build_out" >&2
    exit 1
  fi
  if grep -qiE 'fallback to cpu|falling back to cpu' <<<"$build_out"; then
    log "FAIL ${dur}s decode fell back to CPU"
    printf '%s\n' "$build_out" >&2
    exit 1
  fi
  if [[ "${REQUIRE_CUDA:-0}" == "1" ]] && ! grep -qE 'STT policy: (backend=[^ ]+ )?device=cuda ' <<<"$build_out"; then
    log "FAIL ${dur}s build did not report the required CUDA STT policy"
    printf '%s\n' "$build_out" >&2
    exit 1
  fi
  words=$(printf '%s' "$build_out" | sed -n 's/.*Speaker 1: \([0-9][0-9]*\) words.*/\1/p' | head -1)
  words="${words:-0}"

  if [[ "$min_words" == "-1" ]]; then
    log "INFO ${dur}s -> ${words} words (informational, not gated)"
  elif (( words >= min_words )); then
    log "PASS ${dur}s -> ${words} words (>= ${min_words})"
    pass=$((pass + 1))
  else
    log "FAIL ${dur}s -> ${words} words (< ${min_words})"
    fail=$((fail + 1))
  fi
done

log "result: ${pass} pass / ${fail} fail (informational rows excluded)"
if (( fail > 0 )); then
  log "short-clip transcription regression detected — check the"
  log "  decoderTailPadMinSeconds / pad length in"
  log "  cassini-go-recorder/internal/transcribe/stt.go:transcribeSegment"
  exit 1
fi
