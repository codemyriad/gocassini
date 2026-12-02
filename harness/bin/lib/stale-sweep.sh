# shellcheck shell=bash  # sourced by the harness scripts; it has no shebang of its own
# Stale-run sweep for the single-container GPU scripts (D-1227).
#
# The scripts name their container and volumes <prefix>-<pid>[-...]. A run
# that dies before its EXIT trap finishes (SIGKILL, a runner restart) leaves
# them behind, and since the next run gets a new PID nothing ever reaps them.
# One such container ran for 5 days on the self-hosted GPU runner, pinning a
# 6 GB image and a 2.5 GB models volume until the disk could no longer hold
# a model install. `docker container prune` in the post-job step cannot catch
# it: the container is still running.
#
# harness_sweep_stale <prefix> removes every container and volume whose name
# starts with "<prefix>-", BEFORE the run creates its own. That is safe on
# CI for the same reason as talk-roundtrip.sh's sweep: a runner process runs
# one job at a time, so every match is debris from a dead run. Running two
# copies of the same script at once on a workstation breaks that assumption;
# set CASSINI_E2E_SKIP_SWEEP=1 there.

harness_sweep_stale() {
  local prefix="$1" pattern stale volumes
  if [[ "${CASSINI_E2E_SKIP_SWEEP:-0}" == "1" ]]; then
    return 0
  fi
  pattern="^${prefix}-"

  stale=$(docker ps -a --format '{{.Names}}' 2>/dev/null | grep -E "$pattern" || true)
  if [[ -n "$stale" ]]; then
    echo "[stale-sweep] removing containers left by earlier runs: $(tr '\n' ' ' <<<"$stale")" >&2
    xargs -r docker rm -f <<<"$stale" >/dev/null \
      || echo "[stale-sweep] WARN could not remove every stale container" >&2
  fi

  # Volumes after containers: a volume still mounted by a container is in use.
  volumes=$(docker volume ls -q 2>/dev/null | grep -E "$pattern" || true)
  if [[ -n "$volumes" ]]; then
    echo "[stale-sweep] removing volumes left by earlier runs: $(tr '\n' ' ' <<<"$volumes")" >&2
    xargs -r docker volume rm >/dev/null <<<"$volumes" \
      || echo "[stale-sweep] WARN could not remove every stale volume" >&2
  fi
}
