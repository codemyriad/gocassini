#!/usr/bin/env bash
# Build handy-computer/transcribe.cpp v0.6.0 (fcdf11ce, MIT) + bundled ggml
# as a portable shared library for Cohere Transcribe 2 Nano Q4_K_M (D-1349).
set -euo pipefail

REPO_URL="${TRANSCRIBE_CPP_URL:-https://github.com/handy-computer/transcribe.cpp.git}"
PIN_COMMIT="${TRANSCRIBE_CPP_COMMIT:-fcdf11ce393741db1bf7a84c9d3b6d74c6684866}"
OUT_DIR="${1:?usage: build.sh OUT_DIR [WORK_DIR]}"
WORK_DIR="${2:-$(mktemp -d "${TMPDIR:-/tmp}/transcribe-cpp-build.XXXXXX")}"
CLEAN_WORK="${TRANSCRIBE_KEEP_BUILD:-0}"

if [[ $# -lt 2 ]]; then
  cleanup() {
    if [[ "$CLEAN_WORK" != "1" && -d "$WORK_DIR" ]]; then
      rm -rf "$WORK_DIR"
    fi
  }
  trap cleanup EXIT
fi

mkdir -p "$WORK_DIR" "$OUT_DIR"

if [[ ! -d "$WORK_DIR/src/.git" ]]; then
  git init -q "$WORK_DIR/src"
  git -C "$WORK_DIR/src" remote add origin "$REPO_URL"
fi
# Fetch the complete pinned tree once. A reused workspace can build offline.
if ! git -C "$WORK_DIR/src" cat-file -e "$PIN_COMMIT^{commit}" 2>/dev/null; then
  git -C "$WORK_DIR/src" fetch --depth=1 origin "$PIN_COMMIT"
fi
git -C "$WORK_DIR/src" checkout --detach --force "$PIN_COMMIT"

generator_args=()
if command -v ninja >/dev/null 2>&1; then
  generator_args=(-G Ninja)
fi

jobs="${TRANSCRIBE_BUILD_JOBS:-$(nproc 2>/dev/null || echo 2)}"

inference="$(cd "$(dirname "$0")" && pwd)/inference"
case "$(uname -m)" in
  x86_64|amd64) isa=x86_64 ;;
  aarch64|arm64) isa=arm64 ;;
  *) echo "Unsupported Cohere CPU architecture" >&2; exit 1 ;;
esac
# Track files created by the patches too. The next forced checkout must
# remove the generated timing header when reusing an offline work directory.
for name in transcribe-cpu-pool cpu-encoder-cancel cpu "$isa" ctc; do
  git -C "$WORK_DIR/src" apply --index -p1 < "$inference/patches/$name.patch"
done

# Compare the selected scores and word boundaries with a full projection.
# This uses the patched aligner and synthetic data, without loading a model.
arch="$WORK_DIR/src/src/arch/cohere_v2"
c++ -std=c++17 -O2 -I"$arch" "$inference/tests/ctc.cpp" "$arch/align.cpp" -o "$WORK_DIR/check-ctc"
"$WORK_DIR/check-ctc"

# Stage only the transcribe.cpp C ABI and its CPU dependencies. Never put
# these CPU modules in the CUDA directory or resolve a GPU at CPU startup.
cmake -S "$inference" -B "$WORK_DIR/inference-build" "${generator_args[@]}" \
  -DZI_TRANSCRIBE_SOURCE="$(realpath "$WORK_DIR/src")" \
  -DCMAKE_BUILD_TYPE=Release -DBUILD_TESTING=OFF -DZI_COMPACT_CTC=ON
cmake --build "$WORK_DIR/inference-build" -j"$jobs"
cmake --install "$WORK_DIR/inference-build" --component nc-cpu --prefix "$(realpath "$OUT_DIR")"

# Load exactly the staged files via dlopen, as the Go recorder does. The
# check covers the C ABI, and does not load model weights or require a GPU.
cc -I"$WORK_DIR/src/include" "$inference/tests/nc.c" -ldl -o "$WORK_DIR/check-nc"
"$WORK_DIR/check-nc" "$(realpath "$OUT_DIR")/libtranscribe.so"

printf 'transcribe_cpp=0.6.0\ncommit=%s\narch=%s\nzirmeto_inference=%s\n' \
  "$PIN_COMMIT" "$(uname -m)" "$(cat "$inference/REVISION")" > "$OUT_DIR/transcribe-cpp-buildinfo.txt"
ls -la "$OUT_DIR"
