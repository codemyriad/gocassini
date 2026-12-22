#!/usr/bin/env bash
# Run the quick lint checks from the required `shellcheck + actionlint + script
# tests` job locally, before pushing (D-922):
#
#   - gofmt on every Go module in the repository
#   - shellcheck on every shell script, with the CI's flags
#   - actionlint on every workflow, at the version lint.yml pins
#
# It also checks files you haven't committed yet, but not ignored ones.
#
# The shellcheck and actionlint steps run from your PATH, or from their official Docker
# images when they aren't installed. A check that cannot run fails the script:
# a skipped check must never look like a passing one.
#
# The unit, UI and integration tests are not here: push the branch to your fork
# and the Fork checks workflow runs the unit and UI tests there.
#
# To run it before every push, add this line to .git/hooks/pre-push, above the
# Git LFS lines already there (keep those: this repository uses Git LFS):
#   ./scripts/precheck.sh || exit 1
#
# Usage: scripts/precheck.sh (arguments are ignored)

set -euo pipefail

ROOT="$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)"
cd "$ROOT"

failed=()

# Tracked files plus new ones not yet committed (but not ignored ones): a local
# check should see the script you just wrote, which CI will see once pushed.
files() { git ls-files -z --cached --others --exclude-standard -- "$@"; }

step() { printf '\n== %s\n' "$1"; }

# gofmt: each module, found from its go.mod so a new module is never missed.
step gofmt
if ! command -v gofmt >/dev/null; then
  echo "gofmt not found: install Go (see cassini-operator/go.mod for the version)" >&2
  failed+=(gofmt)
else
  gofmt_ok=true
  while IFS= read -r gomod; do
    module="$(dirname "$gomod")"
    # A file gofmt can't parse is reported on stderr with nothing listed, so
    # the exit status counts too.
    if ! unformatted="$(gofmt -s -l "$module")"; then
      echo "gofmt failed to process $module (see the error above)" >&2
      gofmt_ok=false
    elif [[ -n "$unformatted" ]]; then
      echo "unformatted files in $module (run 'gofmt -s -w .' there):" >&2
      while IFS= read -r file; do echo "  $file"; done <<<"$unformatted" >&2
      gofmt_ok=false
    fi
  done < <(files '*go.mod' | tr '\0' '\n')
  if $gofmt_ok; then echo ok; else failed+=(gofmt); fi
fi

# Shell scripts: same files and flags as lint.yml.
step shellcheck
if command -v shellcheck >/dev/null; then
  shellcheck_cmd=(shellcheck)
elif command -v docker >/dev/null; then
  shellcheck_cmd=(docker run --rm -v "$ROOT:/mnt" -w /mnt koalaman/shellcheck:stable)
else
  shellcheck_cmd=()
  echo "shellcheck not found, and no docker to run it from: install shellcheck" >&2
  failed+=(shellcheck)
fi
if ((${#shellcheck_cmd[@]})); then
  # Batches across every CPU, as in lint.yml: one call checks the scripts one
  # after another. Batches of 20 keep Docker's per-call start-up small.
  # getconf, not nproc: macOS has no nproc.
  cpus="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)"
  if files '*.sh' | sort -z \
      | xargs -0 -n 20 -P "$cpus" "${shellcheck_cmd[@]}" -x --source-path=SCRIPTDIR --severity=style; then
    echo ok
  else
    failed+=(shellcheck)
  fi
fi

# actionlint: the version lint.yml pins, read from it so the two can't drift.
step actionlint
actionlint_version="$(sed -n 's/^ *ACTIONLINT_VERSION: *//p' .github/workflows/lint.yml)"
if [[ -z "$actionlint_version" ]]; then
  echo "could not read ACTIONLINT_VERSION from .github/workflows/lint.yml" >&2
  failed+=(actionlint)
else
  # actionlint runs shellcheck on every `run:` block, and silently skips that
  # when shellcheck is not on PATH (exiting 0). So a local actionlint is used
  # only next to a local shellcheck; otherwise the Docker image, which ships
  # both.
  if command -v actionlint >/dev/null && command -v shellcheck >/dev/null; then
    actionlint_cmd=(actionlint)
    installed="$(actionlint -version | head -n1)"
    if [[ "$installed" != "$actionlint_version" ]]; then
      echo "note: actionlint $installed installed, CI uses $actionlint_version" >&2
    fi
  elif command -v docker >/dev/null; then
    actionlint_cmd=(docker run --rm -v "$ROOT:/repo" -w /repo "rhysd/actionlint:$actionlint_version")
  else
    actionlint_cmd=()
    echo "actionlint needs shellcheck on PATH, or docker to run both: install actionlint $actionlint_version and shellcheck" >&2
    failed+=(actionlint)
  fi
  if ((${#actionlint_cmd[@]})); then
    if "${actionlint_cmd[@]}"; then echo ok; else failed+=(actionlint); fi
  fi
fi

echo
if ((${#failed[@]})); then
  echo "precheck failed: ${failed[*]}" >&2
  exit 1
fi
echo "precheck passed"
