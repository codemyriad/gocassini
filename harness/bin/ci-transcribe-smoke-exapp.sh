#!/usr/bin/env bash
# Model-free image and explicit-install transcription smoke (D-797).
# Checks an empty store, then installs a model outside the image and proves
# transcription with installed-only resolution. CUDA still requires real GPU use.
# Then installs the voice separation model (Nemotron diarization) and proves,
# offline, that it separates two committed showcase voices mixed onto one
# participant's track, as when several people share one laptop.

set -euo pipefail

: "${IMAGE_REF:?IMAGE_REF must be set (e.g. ghcr.io/codemyriad/zirmeto-nc:sha-abc)}"

# Models-only checks need no GPU, model download, or speech fixture.
MODELS_ONLY="${CASSINI_SMOKE_MODELS_ONLY:-0}"

# Voice separation runs wherever transcription does; 0 skips it (e.g. a
# local run without the LFS voices).
DIARIZATION="${CASSINI_SMOKE_DIARIZATION:-1}"
DIARIZER_ID=nemotron-3-diarization-int8

REPO_ROOT=$(git rev-parse --show-toplevel 2>/dev/null || pwd)
FIXTURE_HOST="${REPO_ROOT}/harness/media/parakeet-smoke.mkv"
VOICES_DIR="${REPO_ROOT}/harness/media/processed/showcase-lantern-festival-v1"
if [[ "${MODELS_ONLY}" != "1" ]]; then
  "$(dirname "${BASH_SOURCE[0]}")/ci-ffmpeg-bundle.sh"
  if [[ ! -s "${FIXTURE_HOST}" ]]; then
    echo "[transcribe-smoke] FAIL fixture missing or empty: ${FIXTURE_HOST}" >&2
    echo "[transcribe-smoke] run scripts/fetch-smoke-fixture.sh to regenerate" >&2
    exit 1
  fi
  if [[ "${DIARIZATION}" == "1" ]]; then
    for voice in mira leo; do
      # An Ogg file starts with "OggS"; a Git LFS pointer with "version".
      if [[ "$(head -c 4 "${VOICES_DIR}/${voice}.ogg" 2>/dev/null)" != "OggS" ]]; then
        echo "[transcribe-smoke] FAIL ${VOICES_DIR}/${voice}.ogg is missing or a Git LFS pointer" >&2
        echo "[transcribe-smoke] run: git lfs pull --include=harness/media/processed/showcase-lantern-festival-v1/${voice}.ogg" >&2
        echo "[transcribe-smoke] (or set CASSINI_SMOKE_DIARIZATION=0 to skip voice separation)" >&2
        exit 1
      fi
    done
  fi
fi

CONTAINER_NAME="zirmeto-transcribe-smoke-$$"
MODEL_VOLUME="${CONTAINER_NAME}-models"
LOG_DIR="${LOG_DIR:-/tmp/zirmeto-transcribe-smoke-${$}}"
mkdir -p "${LOG_DIR}"

log() { printf '[transcribe-smoke] %s\n' "$*"; }

# Background nvidia-smi/docker-top sampler (assertion 5); started right
# before the build when GPU_ASSERT=1.
GPU_SAMPLER_PID=""

cleanup() {
  local rc=$?
  log "cleanup (rc=${rc})"
  if [[ -n "${GPU_SAMPLER_PID}" ]]; then
    kill "${GPU_SAMPLER_PID}" 2>/dev/null || true
  fi
  docker logs "${CONTAINER_NAME}" > "${LOG_DIR}/container.log" 2>&1 || true
  if [[ ${rc} -ne 0 ]]; then
    log "container log:"
    sed 's/^/    /' "${LOG_DIR}/container.log" || true
    if [[ -s "${LOG_DIR}/build.log" ]]; then
      log "build log:"
      sed 's/^/    /' "${LOG_DIR}/build.log" || true
    fi
    # Steps that redirect into LOG_DIR fail silently otherwise (doctor,
    # install, the models list).
    for f in "${LOG_DIR}"/*.log "${LOG_DIR}"/*.json; do
      [[ -s "$f" && "$f" != "${LOG_DIR}/build.log" && "$f" != "${LOG_DIR}/container.log" ]] || continue
      log "${f##*/} (last 40 lines):"
      tail -n 40 "$f" | sed 's/^/    /' || true
    done
  fi
  docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
  docker volume rm "${MODEL_VOLUME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT
# A cancelled job sends SIGINT, then SIGTERM. Without these handlers bash
# dies on the signal without running the EXIT trap, and the container and
# its models volume outlive the job (D-1227). `exit` here runs it once.
trap 'exit 130' INT
trap 'exit 143' TERM

# shellcheck source=./lib/stale-sweep.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib/stale-sweep.sh"
harness_sweep_stale zirmeto-transcribe-smoke

# Select an explicit model for the native device supported by this image.
read_env() {
  local var="$1"
  docker inspect --format "{{range .Config.Env}}{{println .}}{{end}}" "${IMAGE_REF}" \
    | awk -F= -v v="${var}" '$1==v {sub(/^[^=]+=/,""); print; exit}'
}

CACHE_ROOT=$(read_env CASSINI_CACHE_ROOT)
MODEL_ID=parakeet-ultra-0.6b-int8-v2
DEVICE=$(read_env CASSINI_STT_DEVICE)

: "${DEVICE:=cpu}"
# The balanced tier's model on each device: int8 on the CPU, fp32 on CUDA.
if [[ "$DEVICE" == cuda ]]; then MODEL_ID=parakeet-ultra-0.6b; fi
MODEL_ID="${CASSINI_SMOKE_MODEL:-$MODEL_ID}"

# CUDA images need GPU exposed via CDI. Set DOCKER_RUN_GPU=1 to opt-in (or
# set CASSINI_STT_DEVICE=cuda in the image ENV — we honor either).
GPU_FLAGS=()
if [[ "${MODELS_ONLY}" != "1" ]] && [[ "${DEVICE}" == "cuda" || "${DOCKER_RUN_GPU:-0}" == "1" ]]; then
  GPU_FLAGS=(--device nvidia.com/gpu=all)
fi

# Assertion 5 (see header): prove the GPU is actually used when the image
# says device=cuda. Needs the host's nvidia-smi to observe compute apps.
GPU_ASSERT=0
if [[ "${DEVICE}" == "cuda" && "${MODELS_ONLY}" != "1" && "${CASSINI_SMOKE_GPU_ASSERT:-1}" == "1" ]]; then
  GPU_ASSERT=1
  if ! command -v nvidia-smi >/dev/null 2>&1; then
    log "FAIL device=cuda but nvidia-smi is not on the host PATH"
    log "     the CUDA smoke must prove real GPU use (D-363); install the driver"
    log "     utilities or set CASSINI_SMOKE_GPU_ASSERT=0 to skip the assertion"
    exit 1
  fi
fi

if [[ -z "${CACHE_ROOT}" ]]; then
  log "FAIL image does not set CASSINI_CACHE_ROOT in ENV"
  exit 1
fi
# Start the container with the entrypoint overridden so we have a quiet host
# to docker-exec into (no operator startup, no frpc dial-out, no listener).
log "starting container ${CONTAINER_NAME} ${GPU_FLAGS[*]:-(cpu)}"
# CASSINI_MODEL_MIRROR passes through when set (the GPU runner's local
# model cache, harness/bin/ci-model-mirror.sh); unset, docker leaves it out
# and installs download from dist.zirmeto.talk as before.
docker run -d --rm \
  --name "${CONTAINER_NAME}" \
  -v "${MODEL_VOLUME}:/var/lib/zirmeto-operator" \
  -e CASSINI_MODEL_MIRROR \
  "${GPU_FLAGS[@]}" \
  --entrypoint /bin/sh \
  "${IMAGE_REF}" \
  -c 'tail -f /dev/null' >/dev/null

# The image must contain no model data; inspect all known weight roots.
docker exec "${CONTAINER_NAME}" sh -c 'test ! -d /opt/zirmeto/cache/models && test ! -f /opt/zirmeto/cache/vad/silero_vad.onnx && test ! -d "$CASSINI_CACHE_ROOT/models"'
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models list --json --cache-root "${CACHE_ROOT}" > "${LOG_DIR}/models.json"
python3 - "${LOG_DIR}/models.json" <<'CHECK'
import json,sys
models=json.load(open(sys.argv[1]))
assert all(not m['installed'] and not m['ready'] for m in models), models
# Three Parakeet speech tiers + Cohere Nano Q4_K_M, and the optional speaker separation model.
assert len([m for m in models if m['kind']=='speech'])==4, models
assert any(m['id']=='cohere-transcribe-2-nano-q4km-v1' and m['kind']=='speech' for m in models), models
assert any(m['id']=='nemotron-3-diarization-int8' and m['kind']=='diarization' for m in models), models
# Every image ships the Zirmeto runtime with Nemotron: a stock library would
# list the diarizer and never run it (Settings: "runtime cannot run it").
assert all(m.get('runtime_supported') is True for m in models if m['kind']=='diarization'), models
CHECK
docker exec -e CASSINI_TRANSCRIPTION=off "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc doctor --target build > "${LOG_DIR}/doctor.log" 2>&1
if [[ "${MODELS_ONLY}" == "1" ]]; then
  log "PASS model-free image starts and lists its shipped catalogue without downloading"
  exit 0
fi

# Audio-only processing must work with an empty model store and bad STT config.
docker exec "${CONTAINER_NAME}" mkdir -p /tmp/smoke-in /tmp/smoke-out
docker cp "${FIXTURE_HOST}" "${CONTAINER_NAME}:/tmp/smoke-in/parakeet-smoke.mkv"
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 -e CASSINI_STT_BACKEND=invalid \
  "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc build /tmp/smoke-in/parakeet-smoke.mkv \
  --out /tmp/audio-only.opus --transcription off > "${LOG_DIR}/audio-only.log" 2>&1
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc inspect /tmp/audio-only.opus > "${LOG_DIR}/audio-only-inspect.log"
grep -q 'zirmeto=ok' "${LOG_DIR}/audio-only-inspect.log"
grep -q 'words=0' "${LOG_DIR}/audio-only-inspect.log"

# Explicit acquisition happens before a meeting. Keep it outside image layers.
log "installing ${MODEL_ID} into the writable model store"
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models install "${MODEL_ID}" --cache-root "${CACHE_ROOT}" --device "${DEVICE}" --progress-json > "${LOG_DIR}/install.log" 2>&1
# A warm install is locally satisfied even when network acquisition is forbidden.
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models install "${MODEL_ID}" --cache-root "${CACHE_ROOT}" --device "${DEVICE}" --no-probe > "${LOG_DIR}/reuse.log" 2>&1
if [[ "${DIARIZATION}" == "1" ]]; then
  # The diarizer runs on the CPU in every image, CUDA ones included: no --device.
  log "installing ${DIARIZER_ID} into the writable model store"
  docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models install "${DIARIZER_ID}" --cache-root "${CACHE_ROOT}" --progress-json > "${LOG_DIR}/diarizer-install.log" 2>&1
fi

# Replacing the container must keep weights on the state volume. Invalidate the
# executable's readiness fingerprint and prove its local recheck and the next
# transcription with networking physically disabled, as on an offline upgrade.
docker rm -f "${CONTAINER_NAME}" >/dev/null
docker run -d --rm --network none \
  --name "${CONTAINER_NAME}" \
  -v "${MODEL_VOLUME}:/var/lib/zirmeto-operator" \
  "${GPU_FLAGS[@]}" --entrypoint /bin/sh "${IMAGE_REF}" \
  -c 'tail -f /dev/null' >/dev/null
docker exec "${CONTAINER_NAME}" touch /usr/local/bin/zirmeto-nc
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models list --json --cache-root "${CACHE_ROOT}" --device "${DEVICE}" > "${LOG_DIR}/replaced-models.json"
python3 - "${LOG_DIR}/replaced-models.json" "$MODEL_ID" <<'CHECK'
import json,sys
model=next(m for m in json.load(open(sys.argv[1])) if m['id']==sys.argv[2])
assert model['installed'] and not model['ready'], model
CHECK
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models install "${MODEL_ID}" --cache-root "${CACHE_ROOT}" --device "${DEVICE}" > "${LOG_DIR}/offline-recheck.log" 2>&1
docker exec "${CONTAINER_NAME}" mkdir -p /tmp/smoke-in /tmp/smoke-out
docker cp "${FIXTURE_HOST}" "${CONTAINER_NAME}:/tmp/smoke-in/parakeet-smoke.mkv"
log "OK   container replacement preserved weights; runtime recheck passed with network disabled"

# While the build runs, sample (a) the host PIDs of processes inside OUR
# container (docker top) and (b) the host-visible CUDA compute apps
# (nvidia-smi). Assertion 5b later intersects the two: matching on container
# PIDs rather than process names means a concurrently-running zirmeto
# elsewhere on a shared GPU runner (e.g. a stale deploy-preview container)
# cannot fake a pass. The recognizer holds its CUDA context for the whole
# transcription stage, so 0.5s sampling cannot miss it.
GPU_SAMPLE_LOG="${LOG_DIR}/gpu-compute-apps.csv"
CONTAINER_PIDS_LOG="${LOG_DIR}/container-pids.log"
if (( GPU_ASSERT )); then
  log "sampling nvidia-smi compute apps during the build (GPU-use proof)"
  : > "${GPU_SAMPLE_LOG}"
  : > "${CONTAINER_PIDS_LOG}"
  (
    while :; do
      docker top "${CONTAINER_NAME}" 2>/dev/null | awk 'NR > 1 { print $2 }' >> "${CONTAINER_PIDS_LOG}" || true
      nvidia-smi --query-compute-apps=pid,process_name --format=csv,noheader >> "${GPU_SAMPLE_LOG}" 2>/dev/null || true
      sleep 0.5
    done
  ) &
  GPU_SAMPLER_PID=$!
fi

log "running zirmeto-nc build on the fixture (device=${DEVICE})"
set +e
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 -e CASSINI_STT_MODEL="${MODEL_ID}" "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc build \
  /tmp/smoke-in/parakeet-smoke.mkv \
  --out /tmp/smoke-out \
  --device "${DEVICE}" --transcription on \
  > "${LOG_DIR}/build.log" 2>&1
BUILD_RC=$?
set -e

if [[ -n "${GPU_SAMPLER_PID}" ]]; then
  kill "${GPU_SAMPLER_PID}" 2>/dev/null || true
  wait "${GPU_SAMPLER_PID}" 2>/dev/null || true
  GPU_SAMPLER_PID=""
fi
if [[ ${BUILD_RC} -ne 0 ]]; then
  log "FAIL zirmeto-nc build exited ${BUILD_RC}"
  exit 1
fi
log "OK   zirmeto-nc build exited 0"

# Meeting builds must use only the already installed model and VAD.
if grep -qiE 'downloading (model|silero)' "${LOG_DIR}/build.log"; then
  log "FAIL build log contains a 'downloading ...' line — installed models were NOT used"
  grep -iE 'downloading (model|silero)' "${LOG_DIR}/build.log" | sed 's/^/    /'
  exit 1
fi
log "OK   build log contains no 'downloading ...' line (STT model + VAD both installed)"

# ---- Assertion 5 (CUDA only): the GPU was ACTUALLY used ----
if (( GPU_ASSERT )); then
  # 5a. Negative proof. sherpa-onnx (csrc/session.cc, 1.13.7 and 2.0.1) logs
  #     "Please compile with -DSHERPA_ONNX_ENABLE_GPU=ON. Available
  #     providers: %s. Fallback to cpu!" to stderr — and carries on, exit 0 —
  #     when the bundled onnxruntime has no CUDA provider. It logs NOTHING on
  #     the success path, so the positive proof below is empirical instead.
  if grep -qiE 'fallback to cpu' "${LOG_DIR}/build.log"; then
    log "FAIL device=cuda but sherpa-onnx fell back to CPU:"
    grep -iE 'fallback to cpu' "${LOG_DIR}/build.log" | sed 's/^/    /'
    log "     the image's onnxruntime has no usable CUDA provider — check the"
    log "     sherpa-cuda-fetcher lib swap in deployment/Dockerfile.exapp.cuda"
    exit 1
  fi
  log "OK   build log has no sherpa-onnx CPU-fallback line"

  # ggml can discover a GPU even when the caller requests CPU inference.
  # Check the Cohere loader's selected backend as well as the process sample.
  if [[ "${MODEL_ID}" == cohere-transcribe-2-nano-q4km-v1 ]]; then
    grep -Eq 'cohere_v2: using cuda backend: CUDA[0-9]+' "${LOG_DIR}/build.log" || {
      log "FAIL Cohere did not select the CUDA backend"
      exit 1
    }
  fi

  # 5b. Positive proof: at least one host PID observed inside our container
  #     (docker top) also showed up as an nvidia-smi compute app — i.e. the
  #     build held a CUDA context. Catches every silent-fallback variant,
  #     including ones that don't log (wrong --device wiring, EP registered
  #     but unused, future sherpa-onnx log changes).
  GPU_HITS=$(awk -F', *' '
    NR == FNR { if ($1 != "") pids[$1] = 1; next }
    ($1 != "" && $1 in pids) { print }
  ' "${CONTAINER_PIDS_LOG}" "${GPU_SAMPLE_LOG}" | sort -u)
  if [[ -z "${GPU_HITS}" ]]; then
    log "FAIL device=cuda but no process from this container appeared in"
    log "     'nvidia-smi --query-compute-apps' while the build ran —"
    log "     transcription silently ran on the CPU (D-363)"
    log "     compute apps observed on the host during the build:"
    sort -u "${GPU_SAMPLE_LOG}" | sed 's/^/    /'
    log "     (empty = nothing touched the GPU at all)"
    exit 1
  fi
  log "OK   GPU was used by this container during the build (pid, process):"
  printf '%s\n' "${GPU_HITS}" | sed 's/^/    /'
fi

# ---- Assertion 2 (cont): meeting bundle has content ----
OUT_FILES=$(docker exec "${CONTAINER_NAME}" find /tmp/smoke-out -type f -size +0)
if [[ -z "${OUT_FILES}" ]]; then
  log "FAIL build output directory is empty"
  exit 1
fi
log "OK   build produced output files:"
printf '%s\n' "${OUT_FILES}" | sed 's/^/    /'

# Assert quality before cleanup, directly from this invocation's container and
# exact IMAGE_REF. No cross-job transcript cache or second model execution.
TRANSCRIPT_HOST="${LOG_DIR}/transcript.words.v1.json"
docker cp "${CONTAINER_NAME}:/tmp/smoke-out/transcript.words.v1.json" "$TRANSCRIPT_HOST"
python3 "$REPO_ROOT/harness/bin/verify-smoke-transcript.py" \
  "$TRANSCRIPT_HOST" --minimum "${MIN_LEVENSHTEIN:-0.50}"
log "transcribe smoke and transcript quality passed"

if [[ "${DIARIZATION}" != "1" ]]; then
  log "voice separation skipped (CASSINI_SMOKE_DIARIZATION=${DIARIZATION})"
  exit 0
fi

# ---- Voice separation, offline, with the model installed above ----
# The first 45 s of two showcase voices (Mira at 0.9 s and 33.8 s, Leo at
# 5.0 s and 39.9 s), mixed onto one participant's track as a shared laptop
# records them, built with the image's own FFmpeg.
log "separating two voices on one participant's track with ${DIARIZER_ID} (network disabled)"
docker exec "${CONTAINER_NAME}" mkdir -p /tmp/diarize
docker cp "${VOICES_DIR}/mira.ogg" "${CONTAINER_NAME}:/tmp/diarize/mira.ogg"
docker cp "${VOICES_DIR}/leo.ogg" "${CONTAINER_NAME}:/tmp/diarize/leo.ogg"
docker exec "${CONTAINER_NAME}" ffmpeg -nostdin -v error -y \
  -i /tmp/diarize/mira.ogg -i /tmp/diarize/leo.ogg \
  -filter_complex "[0:a][1:a]amix=inputs=2:duration=longest:normalize=0,atrim=0:45" \
  -ac 1 -ar 48000 -c:a libopus \
  -metadata:s:a:0 participant_id=room-laptop -metadata:s:a:0 "participant_name=Room laptop" \
  /tmp/diarize/shared-laptop.mkv
# A participant's speaker id is spk_<slug>_<first 12 bytes of sha256(id)>.
SHARED_SPEAKER="spk_room_laptop_$(printf %s room-laptop | sha256sum | cut -c1-24)"
set +e
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 -e CASSINI_DIARIZATION_THREADS=2 "${CONTAINER_NAME}" \
  /usr/local/bin/zirmeto-nc speakers diarize /tmp/diarize/shared-laptop.mkv \
  --speaker "${SHARED_SPEAKER}" --out /tmp/diarize/turns.json > "${LOG_DIR}/diarize.log" 2>&1
DIARIZE_RC=$?
set -e
if [[ ${DIARIZE_RC} -ne 0 ]]; then
  log "FAIL zirmeto-nc speakers diarize exited ${DIARIZE_RC}:"
  sed 's/^/    /' "${LOG_DIR}/diarize.log"
  exit 1
fi
docker cp "${CONTAINER_NAME}:/tmp/diarize/turns.json" "${LOG_DIR}/turns.json"
python3 - "${LOG_DIR}/turns.json" <<'CHECK'
import json,sys
turns=json.load(open(sys.argv[1]))
voices={t['speaker'] for t in turns['turns']}
assert len(voices)>=2, f"found {len(voices)} voices, want at least 2: {turns['turns']}"
assert turns['params']['threads']==2 and turns['params']['provider']=='cpu', turns['params']
assert 'INT8' in turns['model']['name'] and 'nemotron-diarization' in turns['model']['runtime'], turns['model']
print(f"[transcribe-smoke] OK   {len(turns['turns'])} turns, {len(voices)} voices in {turns['elapsedMs']} ms")
CHECK
log "voice separation passed"
