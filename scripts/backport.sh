#!/usr/bin/env bash
# backport.sh — cherry-pick a merged pull request onto a release branch and
# open the backport PR.
#
# docs/release.md#branches: fixes merge to main first and are cherry-picked
# (`-x`) onto release/X.Y. Label the PR `backport release/X.Y`, and once it has
# merged:
#
#   ./scripts/backport.sh 580                    # every `backport release/X.Y` label
#   ./scripts/backport.sh 580 --to release/0.5   # an explicit target
#
# For each target it makes a worktree beside this checkout, on a new branch
# `backport/<pr>-release-X.Y` from origin's release/X.Y, cherry-picks what the
# PR put on main, pushes the branch and opens the PR. The fix's changelog
# fragment travels with it. Run from a maintainer's machine, the push starts
# the PR's checks like any other: CI holds no token that could, the same choice
# as for release tags (docs/release.md).
#
# What it picks: a squash merge's commit, or a merge commit against its first
# parent. A rebase merge (several commits put on main one by one) can't be told
# apart from a squash by the merge commit alone, so it is refused: cherry-pick
# those commits by hand.
#
# On a conflict it stops and leaves the worktree. Resolve there, run
# `git cherry-pick --continue`, then run the same command again: it pushes what
# the worktree holds and opens the PR.
#
# Requires git, gh (signed in) and python3.

set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage:
  ./scripts/backport.sh <pr-number> [--to release/X.Y]...

Without --to, the targets are the PR's `backport release/X.Y` labels.
EOF
}

die() { echo "error: $*" >&2; exit 1; }

# pr_field <json> <field> — print one field of `gh pr view --json` output:
# number, title, state, url, merge (the merge commit's oid), or targets (the
# release branches its `backport release/X.Y` labels name, one per line).
pr_field() {
  python3 -I -c '
import json, re, sys
pr = json.loads(sys.argv[1]); field = sys.argv[2]
if field == "merge":
    print((pr.get("mergeCommit") or {}).get("oid") or "")
elif field == "targets":
    for label in pr.get("labels") or []:
        m = re.fullmatch(r"backport (release/[0-9]+\.[0-9]+)", label.get("name", ""))
        if m:
            print(m.group(1))
else:
    print(pr.get(field) or "")
' "$1" "$2"
}

main() {
  local pr="" targets=()
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --to) targets+=("${2:?--to needs a release branch}"); shift 2 ;;
      -h|--help) usage; return 0 ;;
      -*) echo "error: unknown option '$1'" >&2; usage; return 1 ;;
      *) [[ -z "$pr" ]] || { echo "error: one pull request at a time" >&2; usage; return 1; }
         pr="$1"; shift ;;
    esac
  done
  [[ -n "$pr" ]] || { usage; return 1; }
  [[ "$pr" =~ ^[0-9]+$ ]] || die "'$pr' is not a pull request number"
  local t
  for t in "${targets[@]}"; do
    [[ "$t" =~ ^release/[0-9]+\.[0-9]+$ ]] || die "--to must look like release/X.Y, got '$t'"
  done
  command -v gh >/dev/null || die "gh is not installed"
  command -v python3 >/dev/null || die "python3 is not installed"

  local remote="${BACKPORT_REMOTE:-origin}" root json
  root="$(git rev-parse --show-toplevel)"
  json="$(gh pr view "$pr" --json number,title,state,url,mergeCommit,labels)" \
    || die "could not read #$pr from GitHub"

  [[ "$(pr_field "$json" state)" == "MERGED" ]] \
    || die "#$pr is not merged: only merged fixes are backported (docs/release.md#branches)"
  local merge title
  merge="$(pr_field "$json" merge)"
  title="$(pr_field "$json" title)"
  [[ -n "$merge" ]] || die "GitHub gives no merge commit for #$pr"
  if [[ ${#targets[@]} -eq 0 ]]; then
    mapfile -t targets < <(pr_field "$json" targets)
    [[ ${#targets[@]} -gt 0 ]] \
      || die "#$pr has no 'backport release/X.Y' label: add one or pass --to release/X.Y"
  fi

  git -C "$root" fetch -q "$remote" || die "could not fetch $remote"
  git -C "$root" cat-file -e "$merge^{commit}" 2>/dev/null \
    || die "#$pr's merge commit ${merge:0:12} is not in $remote; fetch it and retry"

  # A merge commit is picked against main's side; a single-parent commit only
  # when it is a squash, which GitHub titles "<PR title> (#N)".
  local parents pick=(-x)
  parents="$(git -C "$root" rev-list --parents -n 1 "$merge" | wc -w)"
  if [[ "$parents" -gt 2 ]]; then
    pick+=(-m 1)
  elif [[ "$(git -C "$root" log -1 --format=%s "$merge")" != *"(#$pr)" ]]; then
    die "#$pr looks rebase-merged (${merge:0:12} isn't its squash commit): cherry-pick its commits by hand"
  fi

  local opened=()
  for t in "${targets[@]}"; do
    local branch="backport/$pr-${t//\//-}"
    local dir
    dir="$(dirname "$root")/$(basename "$root")-backport-$pr-${t#release/}"

    if [[ -d "$dir" ]]; then
      # A second run after a conflict: push what the worktree holds.
      [[ "$(git -C "$dir" symbolic-ref --quiet --short HEAD 2>/dev/null)" == "$branch" ]] \
        || die "$dir exists but isn't on $branch; remove it or finish it by hand"
      [[ ! -e "$(git -C "$dir" rev-parse --git-path CHERRY_PICK_HEAD)" ]] \
        || die "the cherry-pick in $dir isn't finished: resolve, run 'git cherry-pick --continue', then run this again"
      git -C "$dir" log -1 --format=%B | grep -qF "(cherry picked from commit $merge)" \
        || die "$dir doesn't hold #$pr's cherry-pick yet; finish it there, then run this again"
    else
      git -C "$root" rev-parse -q --verify "refs/remotes/$remote/$t" >/dev/null \
        || die "$remote has no $t"
      if git -C "$root" ls-remote --exit-code --heads "$remote" "$branch" >/dev/null 2>&1; then
        die "$remote already has $branch: #$pr was backported to $t before"
      fi
      git -C "$root" worktree add -q -b "$branch" "$dir" "$remote/$t"
      if ! git -C "$dir" cherry-pick "${pick[@]}" "$merge" >/dev/null 2>&1; then
        cat >&2 <<EOF
error: #$pr doesn't apply cleanly to $t. The cherry-pick is waiting in:
  $dir
Resolve the conflicts there, run 'git cherry-pick --continue', then run
  ./scripts/backport.sh $pr --to $t
again to push it and open the PR.
EOF
        exit 1
      fi
    fi

    git -C "$dir" push -q -u "$remote" "$branch"
    local url
    url="$(gh pr create --base "$t" --head "$branch" --title "[$t] $title" --body "Backport of #$pr to \`$t\`, cherry-picked with \`git cherry-pick -x\` (docs/release.md#branches).")" \
      || die "pushed $branch, but could not open its PR: open it by hand against $t"
    git -C "$root" worktree remove "$dir"
    opened+=("$url")
  done

  local u
  for u in "${opened[@]}"; do echo "$u"; done
}

main "$@"
