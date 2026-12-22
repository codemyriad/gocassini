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
printf 'ELF file    1: libggml-cuda.1.sm_%s.cubin\n' 75 80 86 89 90 100 120a >"$lib.elf"
printf 'PTX file    1: libggml-cuda.1.sm_%s.ptx\n' 75 80 86 89 90 >"$lib.ptx"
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
