#!/usr/bin/env bash
# Verify both source pins and exercise the binary coverage check without CUDA.
set -euo pipefail

cd "$(dirname "$0")"
commit=$(sed -n 's/^commit=//p' build-cuda.sh)
[[ $commit =~ ^[0-9a-f]{40}$ ]]
grep -Fq "TRANSCRIBE_CPP_COMMIT:-$commit" build.sh || {
  echo "The CPU and CUDA transcribe.cpp source pins differ" >&2
  exit 1
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat >"$tmp/cuobjdump" <<'STUB'
#!/usr/bin/env bash
set -eu
case $1 in
  --list-elf) cat "$2.elf" ;;
  --list-ptx) cat "$2.ptx" ;;
  *) exit 2 ;;
esac
STUB
chmod +x "$tmp/cuobjdump"
export PATH="$tmp:$PATH"

lib="$tmp/libggml-cuda.so"
# First translation unit from cuobjdump 12.9 on the stripped production library.
cat >"$lib.elf" <<'END_ELF'
ELF file    1: libggml-cuda.1.sm_75.cubin
ELF file    2: libggml-cuda.2.sm_80.cubin
ELF file    3: libggml-cuda.3.sm_86.cubin
ELF file    4: libggml-cuda.4.sm_89.cubin
ELF file    5: libggml-cuda.5.sm_90.cubin
ELF file    6: libggml-cuda.6.sm_100.cubin
ELF file    7: libggml-cuda.7.sm_120a.cubin
END_ELF
cat >"$lib.ptx" <<'END_PTX'
PTX file    1: libggml-cuda.1.sm_75.ptx
PTX file    2: libggml-cuda.2.sm_80.ptx
PTX file    3: libggml-cuda.3.sm_86.ptx
PTX file    4: libggml-cuda.4.sm_89.ptx
PTX file    5: libggml-cuda.5.sm_90.ptx
END_PTX
./build-cuda.sh --check "$tmp"
for name in 120a.cubin 100.cubin 75.cubin 90.ptx; do
  file="$lib.elf"
  if [[ $name == *.ptx ]]; then file="$lib.ptx"; fi
  cp "$file" "$tmp/full"
  grep -vF "sm_$name" "$tmp/full" >"$file"
  if ./build-cuda.sh --check "$tmp" 2>"$tmp/error"; then
    echo "Missing sm_$name passed the CUDA coverage check" >&2
    exit 1
  fi
  grep -q '^Missing ' "$tmp/error"
  mv "$tmp/full" "$file"
done
echo "Cohere CUDA build checks passed"
