#!/usr/bin/env bash
# Build the normal transcription pipeline with CUDA ONNX Runtime.
# Requires the same build tools as build-zirmeto-bin.sh; CUDA/cuDNN are needed
# only when running the binary. Output: dist/zirmeto-bin plus sibling .so files.
set -euo pipefail
exec "$(cd "$(dirname "$0")" && pwd)/build-zirmeto-bin.sh" --backend cuda "$@"
