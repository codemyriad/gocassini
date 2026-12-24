#!/usr/bin/env bash
# Topic suggestions model smoke: the image's own zirmeto binary and ONNX
# Runtime load the real embedding model and embed a meeting.
#
# Covers:
#   - the image's ONNX Runtime has the C API the embedder binds to
#     (models list: runtime_supported);
#   - `zirmeto-nc topics embed` answers exit 3, model-unavailable, before the
#     model is installed;
#   - `zirmeto-nc models install embeddinggemma-2-text-int8` downloads the model
#     and passes its probe: four sentences embedded in this image must match
#     the vectors pinned in the binary (cosine 0.9995 or more);
#   - with model downloads forbidden, `zirmeto-nc topics embed` reads a synthetic
#     meeting and writes the passages file the operator reads: English,
#     768 unit-norm values per passage, the starter cue bits;
#   - `zirmeto-nc topics embed-texts` embeds topic definitions, and each passage
#     is nearer to the definition it is about than to an unrelated one.
#
# Does NOT cover: the operator's worker, queue, scorer and settings (their
# unit tests run against a stand-in CLI), the viewer, or suggestion quality
# beyond the one comparison above. The entrypoint is overridden: nothing here
# starts the operator.
#
# Cost: one download of about 290 MB and under a minute of CPU.

set -euo pipefail

: "${IMAGE_REF:?IMAGE_REF must be set (e.g. ghcr.io/codemyriad/zirmeto-nc:sha-abc)}"

MODEL_ID=embeddinggemma-2-text-int8
REPO_ROOT=$(git rev-parse --show-toplevel 2>/dev/null || pwd)
# The synthetic meeting the recorder's contract test embeds with a stand-in
# model: an opening that names an agenda, a commitment, and a short goodbye.
WORDS_HOST="${REPO_ROOT}/zirmeto-go-recorder/internal/zirmeto/testdata/topics/contract.words.json"
CHECK_SCRIPT="$(dirname "${BASH_SOURCE[0]}")/verify-topics-smoke.py"

CONTAINER_NAME="zirmeto-topics-smoke-$$"
MODEL_VOLUME="${CONTAINER_NAME}-models"
LOG_DIR="${LOG_DIR:-/tmp/zirmeto-topics-smoke-${$}}"
mkdir -p "${LOG_DIR}"

log() { printf '[topics-smoke] %s\n' "$*"; }

if [[ ! -s "${WORDS_HOST}" ]]; then
  log "FAIL fixture missing or empty: ${WORDS_HOST}"
  exit 1
fi

cleanup() {
  local rc=$?
  log "cleanup (rc=${rc})"
  docker logs "${CONTAINER_NAME}" > "${LOG_DIR}/container.log" 2>&1 || true
  if [[ ${rc} -ne 0 ]]; then
    # Every step redirects into LOG_DIR, so a failure is silent otherwise.
    for f in "${LOG_DIR}"/*.log "${LOG_DIR}"/*.json; do
      [[ -s "$f" ]] || continue
      log "${f##*/} (last 40 lines):"
      tail -n 40 "$f" | cut -c1-2000 | sed 's/^/    /' || true
    done
  fi
  docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
  docker volume rm "${MODEL_VOLUME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

read_env() {
  local var="$1"
  docker inspect --format "{{range .Config.Env}}{{println .}}{{end}}" "${IMAGE_REF}" \
    | awk -F= -v v="${var}" '$1==v {sub(/^[^=]+=/,""); print; exit}'
}

CACHE_ROOT=$(read_env CASSINI_CACHE_ROOT)
if [[ -z "${CACHE_ROOT}" ]]; then
  log "FAIL image does not set CASSINI_CACHE_ROOT in ENV"
  exit 1
fi

# The embedder runs on the CPU in every image. A CUDA image still gets the
# GPU, as in production: its ONNX Runtime is the GPU build.
GPU_FLAGS=()
if [[ "$(read_env CASSINI_STT_DEVICE)" == "cuda" || "${DOCKER_RUN_GPU:-0}" == "1" ]]; then
  GPU_FLAGS=(--device nvidia.com/gpu=all)
fi

log "starting container ${CONTAINER_NAME} ${GPU_FLAGS[*]:-(cpu)}"
docker run -d --rm \
  --name "${CONTAINER_NAME}" \
  -v "${MODEL_VOLUME}:/var/lib/zirmeto-operator" \
  "${GPU_FLAGS[@]}" \
  --entrypoint /bin/sh \
  "${IMAGE_REF}" \
  -c 'tail -f /dev/null' >/dev/null
docker exec "${CONTAINER_NAME}" mkdir -p /tmp/topics
docker cp "${WORDS_HOST}" "${CONTAINER_NAME}:/tmp/topics/words.json"

docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models list --json --cache-root "${CACHE_ROOT}" > "${LOG_DIR}/models-before.json"
python3 "${CHECK_SCRIPT}" listed "${LOG_DIR}/models-before.json" "${MODEL_ID}"
log "OK   ${MODEL_ID} is in the catalogue and this image's ONNX Runtime can run it"

# The operator tells "no model yet" from a failure by this exit code.
set +e
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc topics embed \
  --words /tmp/topics/words.json --out /tmp/topics/early.jsonl --cache-root "${CACHE_ROOT}" \
  > "${LOG_DIR}/embed-before-install.log" 2>&1
EARLY_RC=$?
set -e
if [[ ${EARLY_RC} -ne 3 ]] || ! grep -q 'model-unavailable' "${LOG_DIR}/embed-before-install.log"; then
  log "FAIL topics embed without the model exited ${EARLY_RC}; want 3 and model-unavailable"
  exit 1
fi
log "OK   topics embed without the model exits 3 (model-unavailable)"

# Installing runs the probe: the model's vectors in this image against the
# vectors pinned in the binary.
log "installing ${MODEL_ID} into the writable model store"
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models install "${MODEL_ID}" \
  --cache-root "${CACHE_ROOT}" --progress-json > "${LOG_DIR}/install.log" 2>&1
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc models list --json --cache-root "${CACHE_ROOT}" > "${LOG_DIR}/models-after.json"
python3 "${CHECK_SCRIPT}" ready "${LOG_DIR}/models-after.json" "${MODEL_ID}"
log "OK   ${MODEL_ID} installed and its probe passed in this image"

log "embedding a synthetic meeting, two topic definitions and a control (downloads forbidden)"
# Stdout holds the events checked below; ONNX Runtime may warn on stderr.
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc topics embed \
  --words /tmp/topics/words.json --out /tmp/topics/passages.jsonl --cache-root "${CACHE_ROOT}" \
  > "${LOG_DIR}/embed.log" 2> "${LOG_DIR}/embed-stderr.log"
# The agenda and action items starters' definitions, and a control.
docker exec -i "${CONTAINER_NAME}" sh -c 'cat > /tmp/topics/texts.jsonl' <<'TEXTS'
{"id":"agenda","text":"Starting the meeting: saying what it is for, listing what will be covered, or agreeing who or what goes first."}
{"id":"action-items","text":"Someone commits to a concrete follow-up, or assigns it to a person who will carry it out after the meeting."}
{"id":"gardening","text":"Growing vegetables, planting flowers, watering gardens, composting, soil fertility and pruning trees."}
TEXTS
docker exec -e CASSINI_DISALLOW_MODEL_DOWNLOAD=1 "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc topics embed-texts \
  --in /tmp/topics/texts.jsonl --out /tmp/topics/vectors.jsonl --cache-root "${CACHE_ROOT}" \
  > "${LOG_DIR}/embed-texts.log" 2> "${LOG_DIR}/embed-texts-stderr.log"
docker exec "${CONTAINER_NAME}" /usr/local/bin/zirmeto-nc topics versions --cache-root "${CACHE_ROOT}" > "${LOG_DIR}/versions.json"
docker cp "${CONTAINER_NAME}:/tmp/topics/passages.jsonl" "${LOG_DIR}/passages.jsonl"
docker cp "${CONTAINER_NAME}:/tmp/topics/vectors.jsonl" "${LOG_DIR}/vectors.jsonl"
python3 "${CHECK_SCRIPT}" embedded "${LOG_DIR}/passages.jsonl" "${LOG_DIR}/vectors.jsonl" "${LOG_DIR}/versions.json" "${LOG_DIR}/embed.log"
log "topic suggestions model smoke passed"
