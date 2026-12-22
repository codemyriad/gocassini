#!/usr/bin/env bash
# Build the transcribe.cpp 0.6.0 CUDA bundle for the reusable x86-64 base.
# GPU hardware and host drivers are only needed by the later smoke test.
set -euo pipefail

commit=fcdf11ce393741db1bf7a84c9d3b6d74c6684866
architectures='75;80;86;89;90;100-real;120-real'

build_info() {
  printf 'commit=%s\ncuda_architectures=%s\n' "$commit" "$architectures"
  sha256sum libtranscribe.so libggml.so libggml-base.so libggml-cpu.so libggml-cuda.so
}

check_bundle() {
  local lib=$1/libggml-cuda.so arch
  local cubins ptx
  cubins=$(cuobjdump --list-elf "$lib")
  ptx=$(cuobjdump --list-ptx "$lib")
  # ggml can specialize a real target to its architecture-specific variant (120a).
  for arch in 75 80 86 89 90 100 120; do
    grep -Eq "[.]sm_${arch}[a]?[.]cubin$" <<<"$cubins" || { echo "Missing native code for sm_$arch" >&2; return 1; }
  done
  for arch in 75 80 86 89 90; do
    grep -Fq ".sm_$arch.ptx" <<<"$ptx" || { echo "Missing PTX for sm_$arch" >&2; return 1; }
  done
}

if [[ $# == 2 && $1 == --check ]]; then
  check_bundle "$2"
  exit 0
fi
[[ $# == 1 && $1 == /* ]] || { echo 'usage: build-cuda.sh [--check] /output/dir' >&2; exit 2; }
out=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir cuda src
extract() {
  local digest=$1 url=$2 dest=$3
  curl -fsSL --retry 5 --retry-all-errors --connect-timeout 30 --speed-limit 1024 --speed-time 60 "$url" -o pkg
  echo "$digest  pkg" | sha256sum --check
  tar --no-same-owner --strip-components=1 -xf pkg -C "$dest"
  rm pkg
}

# Checksums from NVIDIA's CUDA 12.9.1 redist/redistrib_12.9.1.json.
# Only the compiler, headers and link dependencies enter the builder.
while read -r sha file; do
  extract "$sha" "https://developer.download.nvidia.com/compute/cuda/redist/$file" cuda
done <<'PACKAGES'
ee0de40e8c18068bfcc53e73510e7e7a1a80555205347940df67fa525d24452f  cuda_cuobjdump/linux-x86_64/cuda_cuobjdump-linux-x86_64-12.9.82-archive.tar.xz
8b1a5095669e94f2f9afd7715533314d418179e9452be61e2fde4c82a3e542aa  cuda_cccl/linux-x86_64/cuda_cccl-linux-x86_64-12.9.27-archive.tar.xz
1f6ad42d4f530b24bfa35894ccf6b7209d2354f59101fd62ec4a6192a184ce99  cuda_cudart/linux-x86_64/cuda_cudart-linux-x86_64-12.9.79-archive.tar.xz
7a1a5b652e5ef85c82b721d10672fc9a2dbaab44e9bd3c65a69517bf53998c35  cuda_nvcc/linux-x86_64/cuda_nvcc-linux-x86_64-12.9.86-archive.tar.xz
819bc39192955e6ba2067de39b85f30e157de462945e54b12bfdeda429d793fb  cuda_nvtx/linux-x86_64/cuda_nvtx-linux-x86_64-12.9.79-archive.tar.xz
546addc4a9d82b8f23aa9ba9274b6bc0429a63008a31c759884ac24880796057  libcublas/linux-x86_64/libcublas-linux-x86_64-12.9.1.4-archive.tar.xz
1ad0866dbfff6a9e2661f5348e4ca4c2a4e40882b90014ab127f2734856ecccb  cuda_nvml_dev/linux-x86_64/cuda_nvml_dev-linux-x86_64-12.9.79-archive.tar.xz
PACKAGES
ln -s lib cuda/lib64
export PATH="$work/cuda/bin:$PATH" CUDACXX="$work/cuda/bin/nvcc"
export LD_LIBRARY_PATH="$work/cuda/lib"

# Match the upstream source and wheel settings. Keep the existing five GPU
# targets and PTX, then add native Blackwell code to avoid first-use JIT.
extract 2549f11a50447b95db742844b0c1f7c9eb4a9fa9408aa23ff800e34aa7a1a8a2 \
  "https://codeload.github.com/handy-computer/transcribe.cpp/tar.gz/$commit" src
cmake -S src -B build -G Ninja -DCMAKE_BUILD_TYPE=Release -DSKBUILD=ON \
  -DGGML_NATIVE=OFF -DGGML_OPENMP=OFF \
  -DTRANSCRIBE_GGML_BACKEND_DL=ON -DTRANSCRIBE_CUDA=ON -DTRANSCRIBE_X86_CONSERVATIVE=ON \
  "-DCMAKE_CUDA_ARCHITECTURES=$architectures" -DCUDAToolkit_ROOT="$work/cuda"
cmake --build build --parallel 2
cmake --install build --component wheel --prefix "$work/stage" --strip
check_bundle stage/_native
mkdir -p "$out/licenses"
cp stage/_native/{libtranscribe,libggml,libggml-base,libggml-cpu,libggml-cuda}.so "$out/"
cp src/bindings/python-native-cu12/LICENSE* "$out/licenses/"
(cd "$out" && build_info >transcribe-cpp-buildinfo.txt)
