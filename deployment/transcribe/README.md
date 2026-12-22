# Cohere runtimes for Zirmeto NC

The recorder loads the public transcribe.cpp 0.6.0 C API from
`libtranscribe.so`. The ExApp and operator build that library with the
Zirmeto CPU kernels. Linux x86-64 uses runtime-selected ggml modules with a
baseline x64 fallback. Linux Arm64 uses one shared library with runtime
detection of dot product and integer matrix multiply instructions.

The CUDA image installs the CPU and CUDA bundles in separate directories.
The operator’s device selection still determines which bundle loads. The
CPU package requires no GPU driver.

## Build and verify the CPU bundle

Run on Linux x86-64 or Arm64 with a C and C++ toolchain, Git, CMake and
patch. Ninja is optional.

```sh
out=$(mktemp -d)
./deployment/transcribe/build.sh "$out"
cat "$out/transcribe-cpp-buildinfo.txt"
```

The build verifies the installed library’s symbols, ABI sizes and backend
initialization with the same dynamic loading pattern as the recorder.
Pass a second directory to reuse a local source checkout. The recorder CI
job also runs the Italian speech and word timing tests against this bundle.

## Verify the CUDA bundle

On a new server, the first recording can spend longer compiling code for
the GPU than transcribing the audio. The x86-64 CUDA base image includes
native kernels for Turing, Ampere, Ada, Hopper and Blackwell. It also
keeps the upstream portable GPU code (PTX). The driver can compile that
code on a compatible GPU without matching native kernels.

The image builds the five shared libraries together. Each finds its
siblings in the same directory, independently of the CPU bundle. The
base image includes no speech model or compiler. CI reuses that image
until its inputs change. To verify the GPU targets in a staged bundle
on a machine with CUDA 12.9.1's `cuobjdump`, run

```sh
./deployment/transcribe/build-cuda.sh --check /path/to/cohere/cuda
```

The base image build also runs `deployment/sherpa/check-cuda-runtime.sh
/opt/cassini/lib --cohere`. This resolves the library dependencies without
a GPU. The recorder smoke test later transcribes speech on a real GPU.

## Refreshing the source

`inference/REVISION` pins the Zirmeto inference sources. The snapshot is
the CPU build subset of [the shared source tree](https://github.com/codemyriad/zirmeto-inference/tree/5cc6baa6ace69a51b50952cb6114e3f7846bd097).
It allows container builds using only this checkout and public transcribe.cpp.
To refresh from a reviewed upstream revision, start with an empty staging directory.

```bash
revision=$(git -C "$INFERENCE" rev-parse HEAD)
stage=$(mktemp -d)
git -C "$INFERENCE" archive "$revision" CMakeLists.txt cmake cpu inference.c inference.h \
  tests/nc.c patches/{transcribe-cpu-pool,cpu-encoder-cancel,cpu,arm64,x86_64}.patch |
  tar xf - -C "$stage"
echo "$revision" > "$stage/REVISION"
diff -ru deployment/transcribe/inference "$stage"
```

Review the changes, replace the snapshot and verify both image builds.
When changing transcribe.cpp, update the recorder ABI checks, the source
commit in both build scripts and the source archive checksum in
`build-cuda.sh`. The CUDA toolkit component checksums come from
[NVIDIA’s 12.9.1 manifest](https://developer.download.nvidia.com/compute/cuda/redist/redistrib_12.9.1.json).
