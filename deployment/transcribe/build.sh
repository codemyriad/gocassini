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
  git clone --filter=blob:none --no-checkout "$REPO_URL" "$WORK_DIR/src"
fi
git -C "$WORK_DIR/src" fetch --depth=1 origin "$PIN_COMMIT" 2>/dev/null || true
git -C "$WORK_DIR/src" checkout --force "$PIN_COMMIT"

generator_args=()
if command -v ninja >/dev/null 2>&1; then
  generator_args=(-G Ninja)
fi

jobs="${TRANSCRIBE_BUILD_JOBS:-$(nproc 2>/dev/null || echo 2)}"

# On x86-64, build runtime-dispatched CPU backend modules (GGML_CPU_ALL_VARIANTS
# + TRANSCRIBE_GGML_BACKEND_DL) so older CPUs/VMs load libggml-cpu-x64.so
# without SIGILL while AVX2/FMA hosts load their native tier at runtime.
# On ARM64, Debian Bookworm's GCC 12 lacks -march=armv9.2-a (needed by
# GGML_CPU_ALL_VARIANTS), while GGML_NATIVE=OFF already builds portable armv8-a.
arch="$(uname -m)"
cpu_variant_args=()
if [[ "$arch" == "x86_64" || "$arch" == "amd64" ]]; then
  cpu_variant_args=(
    -DTRANSCRIBE_GGML_BACKEND_DL=ON
    -DGGML_CPU_ALL_VARIANTS=ON
    -DTRANSCRIBE_X86_CONSERVATIVE=ON
  )
fi

# shellcheck disable=SC2016
cmake -S "$WORK_DIR/src" -B "$WORK_DIR/build" "${generator_args[@]}" \
  -DCMAKE_BUILD_TYPE=Release \
  -DCMAKE_BUILD_WITH_INSTALL_RPATH=ON \
  -DCMAKE_INSTALL_RPATH='$ORIGIN' \
  -DTRANSCRIBE_BUILD_SHARED=ON \
  "${cpu_variant_args[@]}" \
  -DGGML_NATIVE=OFF \
  -DTRANSCRIBE_USE_OPENMP=OFF \
  -DTRANSCRIBE_BUILD_TESTS=OFF \
  -DTRANSCRIBE_BUILD_EXAMPLES=OFF \
  -DTRANSCRIBE_BUILD_TOOLS=OFF

cmake --build "$WORK_DIR/build" -j"$jobs"

find "$WORK_DIR/build" -maxdepth 4 \( -type f -o -type l \) \( -name 'libtranscribe.so*' -o -name 'libggml*.so*' \) -exec cp -a {} "$OUT_DIR/" \;

if [[ ! -e "$OUT_DIR/libtranscribe.so" ]]; then
  echo "ERROR: libtranscribe.so was not produced in $OUT_DIR" >&2
  exit 1
fi

printf 'transcribe_cpp=0.6.0\ncommit=%s\narch=%s\n' "$PIN_COMMIT" "$(uname -m)" > "$OUT_DIR/transcribe-cpp-buildinfo.txt"
ls -la "$OUT_DIR"
