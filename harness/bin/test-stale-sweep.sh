#!/usr/bin/env bash
#
# Control for lib/stale-sweep.sh (D-1227).
#
# The GPU scripts call harness_sweep_stale <prefix> before creating their own
# container and volumes. It must remove only names that start with
# "<prefix>-": a prefix match on something else (another scenario, a
# production container on a workstation) would be destructive, and a miss
# lets a leaked run hold disk until a model install fails.
#
# Hermetic: a stub docker on PATH replays canned names and records every
# removal, so no Docker daemon is needed. Run:
#   ./harness/bin/test-stale-sweep.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMP_ROOT"' EXIT

STUB_DIR="$TMP_ROOT/stub"
mkdir -p "$STUB_DIR"
cat > "$STUB_DIR/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1 ${2:-}" in
  "ps -a")     cat "$STUB_STATE/containers" ;;
  "volume ls") cat "$STUB_STATE/volumes" ;;
  "rm -f")     shift 2; printf 'container %s\n' "$@" >>"$STUB_STATE/removed" ;;
  "volume rm") shift 2; printf 'volume %s\n' "$@" >>"$STUB_STATE/removed" ;;
  *) echo "stub docker: unexpected call: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$STUB_DIR/docker"

export STUB_STATE="$TMP_ROOT/state"
mkdir -p "$STUB_STATE"

# shellcheck source=./lib/stale-sweep.sh
source "$SCRIPT_DIR/lib/stale-sweep.sh"

fail() { echo "FAIL: $*" >&2; exit 1; }

run_sweep() {
  : >"$STUB_STATE/removed"
  PATH="$STUB_DIR:$PATH" harness_sweep_stale "$@" 2>"$STUB_STATE/stderr"
}

# --- case 1: removes this prefix's leftovers, and nothing else ---------------
printf '%s\n' \
  cassini-transcribe-smoke-722914 \
  cassini-transcribe-smokehouse-1 \
  cassini-short-clip-4242 \
  nc_app_gocassini \
  >"$STUB_STATE/containers"
printf '%s\n' \
  cassini-transcribe-smoke-722914-models \
  cassini-transcribe-smoke-3082935-models \
  my-cassini-transcribe-smoke-1-models \
  4156604d35807e5519fcab0828454f5826648db4af2f837c486666b8f26a026d \
  >"$STUB_STATE/volumes"

run_sweep cassini-transcribe-smoke
expected="container cassini-transcribe-smoke-722914
volume cassini-transcribe-smoke-722914-models
volume cassini-transcribe-smoke-3082935-models"
[[ "$(cat "$STUB_STATE/removed")" == "$expected" ]] \
  || fail "case 1 removed the wrong set:
$(cat "$STUB_STATE/removed")"
grep -q 'removing containers left by earlier runs' "$STUB_STATE/stderr" \
  || fail "case 1 did not log what it removed"

# --- case 2: nothing to sweep is a quiet no-op -------------------------------
printf 'nc_app_gocassini\n' >"$STUB_STATE/containers"
: >"$STUB_STATE/volumes"
run_sweep cassini-short-clip
[[ ! -s "$STUB_STATE/removed" ]] || fail "case 2 removed something with no matches"
[[ ! -s "$STUB_STATE/stderr" ]] || fail "case 2 logged with nothing to sweep"

# --- case 3: CASSINI_E2E_SKIP_SWEEP=1 touches nothing ------------------------
printf 'cassini-short-clip-1\n' >"$STUB_STATE/containers"
CASSINI_E2E_SKIP_SWEEP=1 run_sweep cassini-short-clip
[[ ! -s "$STUB_STATE/removed" ]] || fail "case 3 swept despite CASSINI_E2E_SKIP_SWEEP=1"

echo "PASS: stale sweep removes only <prefix>- containers and volumes (3 cases)"
