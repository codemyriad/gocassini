# Cohere CPU runtime for Zirmeto NC

The recorder loads the public transcribe.cpp 0.6.0 C API from
`libtranscribe.so`. The ExApp and operator build that library with the
Zirmeto CPU kernels. Linux x86-64 uses runtime-selected ggml modules with a
baseline x64 fallback. Linux Arm64 uses one shared library with runtime
detection of dot product and integer matrix multiply instructions.

The CUDA image installs the CPU and CUDA bundles in separate directories.
The operator’s device selection still determines which bundle loads. The
CPU package requires no GPU driver.

## Build and verify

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

## Refreshing the source

`inference/REVISION` pins the Zirmeto inference sources. The snapshot is
the CPU build subset of [the shared source tree](https://github.com/codemyriad/zirmeto-gnome/tree/c3b3766add6943f9b39be25f28aeb8297550596f/third_party/zirmeto-inference).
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
The bundled transcribe.cpp source revision stays pinned separately in
`build.sh`. Update the recorder ABI checks before changing it.
