#!/usr/bin/env bash
# test-release-tooling.sh — fast, local tests for the release scripts.
#
# Sources scripts/lib-release-version.sh and exercises the pure version
# functions plus the info.xml read/write mechanic against a throwaway fixture.
# No Docker, no network, no App Store credentials.
#
#   ./scripts/test-release-tooling.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=scripts/lib-release-version.sh
source "$SCRIPT_DIR/lib-release-version.sh"

PASS=0
FAIL=0

# ok <description> — record a passing assertion.
ok() { PASS=$((PASS + 1)); printf '  ok   %s\n' "$1"; }
# bad <description> — record a failing assertion.
bad() { FAIL=$((FAIL + 1)); printf '  FAIL %s\n' "$1" >&2; }

# eq <description> <expected> <actual>
eq() {
  if [[ "$2" == "$3" ]]; then ok "$1"; else bad "$1 (expected '$2', got '$3')"; fi
}

# accepts <fn> <arg> — assert the function succeeds (exit 0), silencing output.
accepts() {
  if "$1" "$2" >/dev/null 2>&1; then ok "$1 accepts $2"; else bad "$1 should accept $2"; fi
}

# rejects <fn> <arg> — assert the function fails (nonzero), silencing output.
rejects() {
  if "$1" "$2" >/dev/null 2>&1; then bad "$1 should reject $2"; else ok "$1 rejects $2"; fi
}

# transition <fn> <target> <from> <expected> — assert fn <target> <from> == expected.
transition() {
  local got
  if got="$("$1" "$2" "$3" 2>/dev/null)"; then
    eq "$1 $2 $3 -> $4" "$4" "$got"
  else
    bad "$1 $2 $3 should succeed"
  fi
}

# transition_fails <fn> <target> <from> — assert fn <target> <from> is rejected.
transition_fails() {
  if "$1" "$2" "$3" >/dev/null 2>&1; then
    bad "$1 $2 $3 should be rejected"
  else
    ok "$1 $2 $3 rejected"
  fi
}

echo "rv_validate — grammar"
accepts rv_validate 0.2.0
accepts rv_validate 0.2.0-alpha.1
accepts rv_validate 1.20.3-beta.2
accepts rv_validate 1.0.0-rc.2
rejects rv_validate 0.2            # not X.Y.Z
rejects rv_validate v0.2.0         # leading v
rejects rv_validate 0.2.0-alpha    # missing prerelease number
rejects rv_validate 0.2.0-gamma.1  # unknown prerelease type
rejects rv_validate 0.2.0-alpha.1+build   # build metadata
rejects rv_validate 0.2.0+meta            # build metadata

echo "rv_bump — minor/major restart at alpha.1, a patch goes straight to stable"
transition rv_bump patch 0.2.0 0.2.1
transition rv_bump patch 0.2.9 0.2.10
transition_fails rv_bump patch 0.3.0-rc.1
transition rv_bump minor 0.2.0 0.3.0-alpha.1
transition rv_bump major 0.2.0 1.0.0-alpha.1
# From a prerelease the suffix is dropped and the base re-targeted.
transition rv_bump minor 0.2.0-alpha.1 0.3.0-alpha.1
transition rv_bump major 1.4.9-rc.2 2.0.0-alpha.1
transition_fails rv_bump sideways 0.2.0

echo "rv_release_branch — main for the next release's alphas, release/X.Y otherwise"
eq "0.3.0-alpha.2 on main" "main" "$(rv_release_branch 0.3.0-alpha.2)"
eq "0.3.0-beta.1 on release/0.3" "release/0.3" "$(rv_release_branch 0.3.0-beta.1)"
eq "0.3.0-rc.1 on release/0.3" "release/0.3" "$(rv_release_branch 0.3.0-rc.1)"
eq "0.3.0 on release/0.3" "release/0.3" "$(rv_release_branch 0.3.0)"
eq "0.2.1 on release/0.2" "release/0.2" "$(rv_release_branch 0.2.1)"
eq "0.2.1-rc.1 on release/0.2" "release/0.2" "$(rv_release_branch 0.2.1-rc.1)"
eq "1.0.0-alpha.1 on main" "main" "$(rv_release_branch 1.0.0-alpha.1)"
eq "1.10.0 on release/1.10" "release/1.10" "$(rv_release_branch 1.10.0)"

eq "release-version.sh branch (used by the release workflows)" "release/0.2" "$("$SCRIPT_DIR/release-version.sh" branch 0.2.1)"

echo "rv_check_app_line — gocassini ships nothing past the 0.5 line"
for v in 0.5.2 0.5.0-rc.1 0.4.1 0.2.0; do
  if rv_check_app_line gocassini "$v" 2>/dev/null; then ok "gocassini $v may be released"; else bad "gocassini $v should be allowed"; fi
done
for v in 0.6.0-alpha.1 0.6.0 0.10.0 1.0.0-alpha.1; do
  if rv_check_app_line gocassini "$v" 2>/dev/null; then bad "gocassini $v should be refused"; else ok "gocassini $v is refused"; fi
done
for v in 0.6.0-alpha.1 1.0.0 0.1.0; do
  if rv_check_app_line zirmeto "$v" 2>/dev/null; then ok "zirmeto $v may be released"; else bad "zirmeto $v should be allowed"; fi
done
out="$(rv_check_app_line gocassini 0.6.0-alpha.1 2>&1 || true)"
if grep -qF "released from release/0.5 only, and main releases zirmeto" <<<"$out"; then ok "the refusal says where gocassini is released from"; else bad "the refusal should name release/0.5 (got: $out)"; fi
if rv_check_app_line gocassini not-a-version 2>/dev/null; then bad "rv_check_app_line should reject a malformed version"; else ok "rv_check_app_line rejects a malformed version"; fi
AI="$(mktemp -d)"
printf '<?xml version="1.0"?>\n<info>\n  <id>zirmeto</id>\n  <name>Zirmeto</name>\n</info>\n' >"$AI/with-id.xml"
printf '<?xml version="1.0"?>\n<info>\n  <name>x</name>\n</info>\n' >"$AI/no-id.xml"
printf '<?xml version="1.0"?>\n<info>\n  <id>gocassini</id>\n</info>\n' >"$AI/gocassini.xml"
eq "rv_read_app_id reads <id>" "zirmeto" "$(rv_read_app_id "$AI/with-id.xml")"
if [[ -n "$(rv_read_app_id "$SCRIPT_DIR/../appinfo/info.xml")" ]]; then ok "rv_read_app_id reads this repo's manifest"; else bad "rv_read_app_id should read appinfo/info.xml"; fi
if rv_read_app_id "$AI/no-id.xml" >/dev/null 2>&1; then bad "rv_read_app_id should fail without <id>"; else ok "rv_read_app_id fails without <id>"; fi
# release-version.sh app-line reads this repo's manifest; what it answers
# depends on the id main carries, so only a version every app may release.
if "$SCRIPT_DIR/release-version.sh" app-line 0.5.0 >/dev/null 2>&1; then ok "release-version.sh app-line passes 0.5.0 for this repo's app"; else bad "release-version.sh app-line should pass 0.5.0"; fi
if "$SCRIPT_DIR/release-version.sh" app-line nope >/dev/null 2>&1; then bad "release-version.sh app-line should reject a malformed version"; else ok "release-version.sh app-line rejects a malformed version"; fi

echo "rv_previous_in_line — the newest lower version in the same X.Y line"
tags=$'0.2.0
0.2.1
0.3.0-alpha.1
0.2.0-beta.8
not-a-version
0.2.3'
eq "previous of 0.2.2" "0.2.1" "$(rv_previous_in_line 0.2.2 <<<"$tags")"
eq "previous of 0.2.1" "0.2.0" "$(rv_previous_in_line 0.2.1 <<<"$tags")"
eq "previous of 0.3.0-beta.1" "0.3.0-alpha.1" "$(rv_previous_in_line 0.3.0-beta.1 <<<"$tags")"
eq "previous of 0.4.0-beta.1 (none)" "" "$(rv_previous_in_line 0.4.0-beta.1 <<<"$tags")"
eq "release-version.sh previous" "0.2.1" "$("$SCRIPT_DIR/release-version.sh" previous 0.2.2 <<<"$tags")"

echo "check-tag-branch.sh — a tag's commit is on its version's branch (gh stubbed)"
GHSTUB="$(mktemp -d)"
cat >"$GHSTUB/gh" <<'STUB'
#!/usr/bin/env bash
# Echo the compare status named by GH_STUB; fail like gh does for "fail-*".
case "$GH_STUB" in
  fail-404) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  fail-500) echo "gh: Server Error (HTTP 500)" >&2; exit 1 ;;
  *) echo "$GH_STUB" ;;
esac
STUB
chmod +x "$GHSTUB/gh"
# ctb <stub> <version> [info.xml] — run the check against the stub, echo its
# output. The manifest defaults to a gocassini one.
ctb() { PATH="$GHSTUB:$PATH" GH_STUB="$1" GITHUB_REPOSITORY=o/r GITHUB_ACTIONS='' INFO_XML="${3:-$AI/gocassini.xml}" "$SCRIPT_DIR/check-tag-branch.sh" "$2" abc123 2>&1; }
if out="$(ctb behind 0.2.1)" && grep -qF "v0.2.1 is on release/0.2" <<<"$out"; then ok "check-tag-branch passes a commit on its branch"; else bad "check-tag-branch should pass 'behind' (got: $out)"; fi
if out="$(ctb identical 0.3.0-alpha.1)" && grep -qF "on main" <<<"$out"; then ok "check-tag-branch passes an alpha at main's head"; else bad "check-tag-branch should pass 'identical' (got: $out)"; fi
if ! out="$(ctb diverged 0.2.1)" && grep -qF "is not on it (compare: diverged)" <<<"$out"; then ok "check-tag-branch refuses a commit off its branch"; else bad "check-tag-branch should refuse 'diverged' (got: $out)"; fi
if ! out="$(ctb fail-404 0.2.1)" && grep -qF "which GitHub doesn't have" <<<"$out"; then ok "check-tag-branch names a missing branch"; else bad "check-tag-branch should name a 404 (got: $out)"; fi
if ! out="$(ctb fail-500 0.2.1)" && grep -qF "could not compare abc123 with release/0.2: gh: Server Error (HTTP 500)" <<<"$out"; then ok "check-tag-branch reports an API failure as one"; else bad "check-tag-branch should report the API error (got: $out)"; fi
if ! out="$(ctb identical 0.6.0-alpha.1)" && grep -qF "gocassini 0.6.0-alpha.1 would start a new Cassini line" <<<"$out"; then ok "check-tag-branch refuses a gocassini tag past the 0.5 line, even on its branch"; else bad "check-tag-branch should refuse gocassini 0.6.0-alpha.1 (got: $out)"; fi
if out="$(ctb identical 0.6.0-alpha.1 "$AI/with-id.xml")" && grep -qF "on main" <<<"$out"; then ok "check-tag-branch passes a zirmeto alpha on main"; else bad "check-tag-branch should pass zirmeto 0.6.0-alpha.1 (got: $out)"; fi
if ! out="$(ctb identical 0.5.2 "$AI/no-id.xml")" && grep -qF "could not extract <id>" <<<"$out"; then ok "check-tag-branch refuses a manifest without <id>"; else bad "check-tag-branch should refuse a manifest without <id> (got: $out)"; fi
rm -rf "$GHSTUB" "$AI"

echo "check-release-migrations.sh — release branches take no operator migrations"
MR="$(mktemp -d)"
MD="cassini-operator/internal/operator/migrations"
git -C "$MR" init -q
git -C "$MR" config user.email t@t; git -C "$MR" config user.name t
mkdir -p "$MR/$MD" "$MR/docs"
echo "SELECT 1;" >"$MR/$MD/0001_first.up.sql"
git -C "$MR" add -A; git -C "$MR" commit -qm "release branch point"
base="$(git -C "$MR" rev-parse HEAD)"
# crm — run the check from inside the fixture against the branch point.
crm() { (cd "$MR" && GITHUB_ACTIONS='' "$SCRIPT_DIR/check-release-migrations.sh" "$base" 2>&1); }
echo "fix" >"$MR/docs/fix.md"; echo "more" >>"$MR/$MD/README.md"
git -C "$MR" add -A; git -C "$MR" commit -qm "a fix and a migrations README edit"
if out="$(crm)"; then ok "check-release-migrations passes a fix that changes no migration"; else bad "check-release-migrations should pass a non-migration fix (got: $out)"; fi
echo "SELECT 2;" >"$MR/$MD/0002_backport.up.sql"
git -C "$MR" add -A; git -C "$MR" commit -qm "a backported migration"
if ! out="$(crm)" && grep -qF "$MD/0002_backport.up.sql" <<<"$out"; then ok "check-release-migrations refuses an added migration and names it"; else bad "check-release-migrations should refuse an added migration (got: $out)"; fi
git -C "$MR" rm -q "$MD/0002_backport.up.sql"; echo "SELECT 3;" >>"$MR/$MD/0001_first.up.sql"
git -C "$MR" add -A; git -C "$MR" commit -qm "an edited migration"
if ! out="$(crm)" && grep -qF "$MD/0001_first.up.sql" <<<"$out"; then ok "check-release-migrations refuses an edited migration"; else bad "check-release-migrations should refuse an edited migration (got: $out)"; fi
if ! out="$(cd "$MR" && GITHUB_ACTIONS='' "$SCRIPT_DIR/check-release-migrations.sh" deadbeefdeadbeefdeadbeefdeadbeefdeadbeef 2>&1)" && grep -qF "is not a commit in this checkout" <<<"$out"; then ok "check-release-migrations refuses a base it can't resolve"; else bad "check-release-migrations should refuse an unknown base (got: $out)"; fi
rm -rf "$MR"

echo "rv_same_line — MAJOR.MINOR"
if rv_same_line 0.2.1 0.2.0-beta.3; then ok "0.2.1 and 0.2.0-beta.3 share a line"; else bad "0.2.1 and 0.2.0-beta.3 should share a line"; fi
if rv_same_line 0.2.1 0.3.0-alpha.1; then bad "0.2.1 and 0.3.0-alpha.1 should not share a line"; else ok "0.2.1 and 0.3.0-alpha.1 are different lines"; fi
if rv_same_line 1.2.0 0.2.0; then bad "1.2.0 and 0.2.0 should not share a line"; else ok "1.2.0 and 0.2.0 are different lines"; fi

echo "rv_promote — ladder"
transition rv_promote alpha  0.3.0-alpha.0 0.3.0-alpha.1
transition rv_promote alpha  0.3.0-alpha.1 0.3.0-alpha.2
transition rv_promote beta   0.3.0-alpha.0 0.3.0-beta.1
transition_fails rv_promote alpha 0.3.0-beta.1   # past the alphas
transition rv_promote beta   0.2.0-alpha.1 0.2.0-beta.1
transition rv_promote rc.1   0.2.0-beta.1  0.2.0-rc.1
transition rv_promote rc.2   0.2.0-rc.1    0.2.0-rc.2
transition rv_promote stable 0.2.0-rc.2    0.2.0
# Stable does not require rc.2 first.
transition rv_promote stable 0.2.0-rc.1    0.2.0
# Base version is never changed by a promotion (implicit in the outputs above).
transition_fails rv_promote beta   0.2.0        # stable has nothing to promote
transition_fails rv_promote rc.1   0.2.0-alpha.1 # must be beta first
transition_fails rv_promote stable 0.2.0-beta.1  # must reach rc first
transition_fails rv_promote rc.2   0.2.0-rc.2    # already at rc.2
transition_fails rv_promote nope   0.2.0-rc.1    # unknown target

echo "rv_compare — semver precedence"
eq "0.1.0 < 0.2.0"                 "-1" "$(rv_compare 0.1.0 0.2.0)"
eq "0.2.0 > 0.1.0"                 "1"  "$(rv_compare 0.2.0 0.1.0)"
eq "0.2.0 == 0.2.0"                "0"  "$(rv_compare 0.2.0 0.2.0)"
eq "0.2.0 > 0.2.0-rc.2 (stable wins)" "1"  "$(rv_compare 0.2.0 0.2.0-rc.2)"
eq "0.2.0-alpha.1 < 0.2.0-beta.1"  "-1" "$(rv_compare 0.2.0-alpha.1 0.2.0-beta.1)"
eq "0.2.0-beta.1 < 0.2.0-rc.1"     "-1" "$(rv_compare 0.2.0-beta.1 0.2.0-rc.1)"
eq "0.2.0-rc.1 < 0.2.0-rc.2"       "-1" "$(rv_compare 0.2.0-rc.1 0.2.0-rc.2)"
eq "1.0.0 > 0.9.9"                 "1"  "$(rv_compare 1.0.0 0.9.9)"
if rv_gt 0.3.0-alpha.1 0.2.0-alpha.1; then ok "rv_gt true for 0.3.0-alpha.1 > 0.2.0-alpha.1"; else bad "rv_gt should be true"; fi
if rv_gt 0.2.0-alpha.1 0.2.0; then bad "rv_gt should be false for prerelease < stable"; else ok "rv_gt false for 0.2.0-alpha.1 > 0.2.0"; fi

echo "rv_read_version / rv_write_version — info.xml IO"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FIXTURE="$TMP/info.xml"
cat >"$FIXTURE" <<'EOF'
<?xml version="1.0"?>
<info>
  <version>0.2.0</version>
  <external-app>
    <docker-install>
      <image-tag>0.2.0</image-tag>
    </docker-install>
  </external-app>
</info>
EOF

eq "rv_read_version reads pinned version" "0.2.0" "$(rv_read_version "$FIXTURE")"
rv_write_version "$FIXTURE" "0.3.0-alpha.1"
eq "rv_write_version updates <version>"   "0.3.0-alpha.1" "$(rv_read_version "$FIXTURE")"
eq "rv_write_version updates <image-tag>" "0.3.0-alpha.1" "$(rv_read_image_tag "$FIXTURE")"

# A manifest whose two fields disagree must be fixed by hand, not bumped over.
DISAGREE="$TMP/disagree.xml"
cat >"$DISAGREE" <<'EOF'
<?xml version="1.0"?>
<info>
  <version>0.2.0</version>
  <external-app><docker-install><image-tag>0.1.0</image-tag></docker-install></external-app>
</info>
EOF
if rv_write_version "$DISAGREE" "0.3.0-alpha.1" >/dev/null 2>&1; then
  bad "rv_write_version should refuse a manifest with mismatched version/image-tag"
else
  ok "rv_write_version refuses mismatched version/image-tag"
fi

echo "fold-changelog.sh — fragment folding"
# Build a throwaway repo so fold-changelog's `git rev-parse --show-toplevel`
# resolves to our fixture rather than the real tree.
REPO="$(mktemp -d)"
git -C "$REPO" init -q
mkdir -p "$REPO/changelog.d"
cat >"$REPO/CHANGELOG.md" <<'EOF'
# Changelog

## [Unreleased]

Fragments live in changelog.d/.

## [0.1.0] - 2026-07-01

- Initial release.
EOF
cat >"$REPO/changelog.d/README.md" <<'EOF'
# Changelog Fragments
Not a fragment; must be ignored by the folder.
EOF
cat >"$REPO/changelog.d/10.first.md" <<'EOF'
### Added
- Added a viewer search box.

### Fixed
- Fixed a crash on empty transcripts.
EOF
cat >"$REPO/changelog.d/20.second.md" <<'EOF'
### Added
- Added CUDA image aliases.

### Security
- Rotated the harness signing key.
EOF

fold() { ( cd "$REPO" && "$SCRIPT_DIR/fold-changelog.sh" "$@" ); }

# --check must validate without touching anything.
before="$(cat "$REPO/CHANGELOG.md")"
if fold --version 0.2.0-alpha.1 --date 2026-07-06 --check >/dev/null 2>&1; then
  ok "fold --check succeeds on valid fragments"
else
  bad "fold --check should succeed on valid fragments"
fi
eq "fold --check leaves CHANGELOG.md untouched" "$before" "$(cat "$REPO/CHANGELOG.md")"
if [[ -f "$REPO/changelog.d/10.first.md" && -f "$REPO/changelog.d/20.second.md" ]]; then
  ok "fold --check leaves fragments in place"
else
  bad "fold --check must not delete fragments"
fi

# --write splices the section and consumes fragments.
fold --version 0.2.0-alpha.1 --date 2026-07-06 --write >/dev/null
NEW="$REPO/CHANGELOG.md"
if grep -qF "## [0.2.0-alpha.1] - 2026-07-06" "$NEW"; then
  ok "fold --write inserts the version section"
else
  bad "fold --write should insert the version section"
fi
# Canonical heading order: Added, then Fixed (from frag 10), then Security
# (from frag 20) — merged across fragments in Keep a Changelog order.
order="$(grep -E '^### ' "$NEW" | head -3 | tr '\n' ',')"
eq "fold --write orders headings canonically" "### Added,### Fixed,### Security," "$order"
if grep -qF -- "- Added a viewer search box." "$NEW" && grep -qF -- "- Added CUDA image aliases." "$NEW"; then
  ok "fold --write merges + preserves bullet text across fragments"
else
  bad "fold --write should preserve bullet text from every fragment"
fi
# New section goes above the prior release, below Unreleased.
if awk '/^## \[Unreleased\]/{u=NR} /^## \[0.2.0-alpha.1\]/{n=NR} /^## \[0.1.0\]/{o=NR} END{exit !(u<n && n<o)}' "$NEW"; then
  ok "fold --write places section after Unreleased, before prior release"
else
  bad "fold --write mis-ordered the new section"
fi
if [[ ! -f "$REPO/changelog.d/10.first.md" && ! -f "$REPO/changelog.d/20.second.md" ]]; then
  ok "fold --write removes consumed fragments"
else
  bad "fold --write should remove consumed fragments"
fi
if [[ -f "$REPO/changelog.d/README.md" ]]; then
  ok "fold --write keeps README.md"
else
  bad "fold --write must not delete README.md"
fi

# Malformed fragments are rejected before any write.
cat >"$REPO/changelog.d/30.bad-heading.md" <<'EOF'
### Improved
- Not a Keep a Changelog heading.
EOF
if fold --version 0.2.1-alpha.1 --check >/dev/null 2>&1; then
  bad "fold should reject an unknown heading"
else
  ok "fold rejects unknown heading"
fi
rm -f "$REPO/changelog.d/30.bad-heading.md"

cat >"$REPO/changelog.d/31.prose.md" <<'EOF'
This line is prose with no heading above it.

### Added
- A real entry.
EOF
if fold --version 0.2.1-alpha.1 --check >/dev/null 2>&1; then
  bad "fold should reject prose outside a heading"
else
  ok "fold rejects prose outside a heading"
fi
rm -f "$REPO/changelog.d/31.prose.md"

rm -rf "$REPO"

echo "prepare-release.sh — end-to-end (local commit + tag)"
PR="$(mktemp -d)"
git -C "$PR" init -q -b main
git -C "$PR" config user.email t@t
git -C "$PR" config user.name t
mkdir -p "$PR/scripts" "$PR/appinfo" "$PR/changelog.d"
cp "$SCRIPT_DIR"/{lib-release-version.sh,release-version.sh,fold-changelog.sh,extract-release-notes.sh,user-release-notes.sh,prepare-release.sh} "$PR/scripts/"
cat >"$PR/appinfo/info.xml" <<'EOF'
<?xml version="1.0"?>
<info>
  <id>gocassini</id>
  <version>0.2.0</version>
  <external-app><docker-install><image-tag>0.2.0</image-tag></docker-install></external-app>
</info>
EOF
cat >"$PR/CHANGELOG.md" <<'EOF'
# Changelog

## [Unreleased]

Fragments live in changelog.d/.

## [0.2.0] - 2026-07-01

- Initial.
EOF
cat >"$PR/changelog.d/README.md" <<'EOF'
# Fragments
EOF
cat >"$PR/changelog.d/50.feature.md" <<'EOF'
### Added
- Added a release-prep command.
EOF
git -C "$PR" add -A
git -C "$PR" commit -q -m init
git -C "$PR" tag v0.2.0

prep() { ( cd "$PR" && "$PR/scripts/prepare-release.sh" "$@" ); }

# Dirty worktree is rejected.
echo "dirt" >>"$PR/appinfo/info.xml"
if prep --bump minor >/dev/null 2>&1; then bad "prepare-release should reject a dirty worktree"; else ok "prepare-release rejects a dirty worktree"; fi
git -C "$PR" checkout -q -- appinfo/info.xml

# Happy path: bump minor 0.2.0 -> 0.3.0-alpha.1.
if prep --bump minor >/dev/null 2>&1; then ok "prepare-release --bump minor succeeds"; else bad "prepare-release --bump minor should succeed"; fi
eq "info.xml bumped to next alpha" "0.3.0-alpha.1" "$(rv_read_version "$PR/appinfo/info.xml")"
if grep -qF "## [0.3.0-alpha.1]" "$PR/CHANGELOG.md"; then ok "CHANGELOG got the new section"; else bad "CHANGELOG should get the new section"; fi
if [[ ! -f "$PR/changelog.d/50.feature.md" ]]; then ok "fragment consumed"; else bad "fragment should be consumed"; fi
eq "commit message" "release: 0.3.0-alpha.1" "$(git -C "$PR" log -1 --pretty=%s)"
if git -C "$PR" rev-parse -q --verify refs/tags/v0.3.0-alpha.1 >/dev/null; then ok "tag v0.3.0-alpha.1 created"; else bad "tag should be created"; fi
if [[ -f "$PR/build/release/gocassini-0.3.0-alpha.1-notes.md" ]] && grep -qF -- "- Added a release-prep command." "$PR/build/release/gocassini-0.3.0-alpha.1-notes.md"; then ok "release notes file written with entries"; else bad "release notes file should be written"; fi
# Nothing pushed: no remote configured, and the working tree is clean again.
if [[ -z "$(git -C "$PR" remote)" ]]; then ok "prepare-release added no remote / did not push"; else bad "prepare-release must not push"; fi
if git -C "$PR" diff --quiet && git -C "$PR" diff --cached --quiet; then ok "worktree clean after prepare-release"; else bad "worktree should be clean after commit"; fi

# Re-running for a non-greater version is rejected (tag collision / ordering).
out="$(prep --version 0.3.0-alpha.1 --allow-empty-changelog 2>&1 || true)"
if grep -qF "tag v0.3.0-alpha.1 already exists" <<<"$out"; then ok "prepare-release rejects an existing tag"; else bad "prepare-release should reject an existing tag (got: $out)"; fi
git -C "$PR" tag v0.3.0-alpha.3
out="$(prep --version 0.3.0-alpha.2 --allow-empty-changelog 2>&1 || true)"
if grep -qF "not greater than v0.3.0-alpha.3, the latest release tag in its line" <<<"$out"; then ok "prepare-release rejects a version below its line's latest tag"; else bad "prepare-release should reject 0.3.0-alpha.2 after v0.3.0-alpha.3 (got: $out)"; fi
git -C "$PR" tag -d v0.3.0-alpha.3 >/dev/null

# Each version is cut on its own branch (docs/release.md#branches).
out="$(prep --version 0.2.1 --allow-empty-changelog 2>&1 || true)"
if grep -qF "branch it from the line's last release: git switch -c release/0.2 v0.2.0" <<<"$out"; then ok "prepare-release refuses a patch on main and says to branch from the last release"; else bad "prepare-release should refuse a patch on main (got: $out)"; fi
out="$(prep --promote beta --allow-empty-changelog 2>&1 || true)"
if grep -qF "git switch -c release/0.3 main" <<<"$out"; then ok "prepare-release refuses the first beta on main"; else bad "prepare-release should refuse a beta on main (got: $out)"; fi
( cd "$PR" && ./scripts/release-version.sh set 0.4.0-alpha.0 >/dev/null ) && git -C "$PR" commit -qam "main develops 0.4.0"
out="$(prep --version 0.3.0-alpha.2 --allow-empty-changelog 2>&1 || true)"
if grep -qF "not greater than main's version 0.4.0-alpha.0" <<<"$out"; then ok "prepare-release refuses an alpha on main below main's version"; else bad "prepare-release should refuse 0.3.0-alpha.2 below main's 0.4.0-alpha.0 (got: $out)"; fi
git -C "$PR" reset -q --hard HEAD~1

# gocassini ships nothing past the 0.5 line: main's next alpha is refused
# until main has switched to zirmeto (docs/release.md#cassini-and-zirmeto).
( cd "$PR" && ./scripts/release-version.sh set 0.6.0-alpha.0 >/dev/null ) && git -C "$PR" commit -qam "main develops 0.6.0"
out="$(prep --promote alpha --allow-empty-changelog 2>&1 || true)"
if grep -qF "gocassini 0.6.0-alpha.1 would start a new Cassini line" <<<"$out" \
   && ! git -C "$PR" rev-parse -q --verify refs/tags/v0.6.0-alpha.1 >/dev/null; then
  ok "prepare-release refuses a gocassini alpha past the 0.5 line"
else
  bad "prepare-release should refuse gocassini 0.6.0-alpha.1 (got: $out)"
fi
eq "refused gocassini alpha changes nothing" "0.6.0-alpha.0" "$(rv_read_version "$PR/appinfo/info.xml")"
git -C "$PR" reset -q --hard HEAD~1

# A patch on an older line ships after the next minor's alpha: the version is
# checked against its own X.Y line only.
git -C "$PR" switch -q -c release/0.2 v0.2.0
printf '### Fixed\n- Fixed a crash.\n' >"$PR/changelog.d/60.fix.md"
git -C "$PR" add -A; git -C "$PR" commit -qm fix
if prep --bump patch --no-user-notes >/dev/null 2>&1; then ok "prepare-release cuts 0.2.1 on release/0.2 after 0.3.0-alpha.1"; else bad "prepare-release should cut 0.2.1 on release/0.2"; fi
eq "patch goes straight to stable" "0.2.1" "$(rv_read_version "$PR/appinfo/info.xml")"
if git -C "$PR" rev-parse -q --verify refs/tags/v0.2.1 >/dev/null; then ok "tag v0.2.1 created"; else bad "tag v0.2.1 should be created"; fi
out="$(prep --version 0.2.0-rc.1 --allow-empty-changelog 2>&1 || true)"
if grep -qF "not greater than v0.2.1, the latest release tag in its line" <<<"$out"; then ok "prepare-release rejects 0.2.0-rc.1 after v0.2.1 on its line"; else bad "prepare-release should reject 0.2.0-rc.1 after v0.2.1 (got: $out)"; fi
out="$(prep --version 0.3.0-alpha.2 --allow-empty-changelog 2>&1 || true)"
if grep -qF "cut on main, not release/0.2" <<<"$out"; then ok "prepare-release refuses an alpha on a release branch"; else bad "prepare-release should refuse an alpha on release/0.2 (got: $out)"; fi
git -C "$PR" switch -q --detach
out="$(prep --version 0.2.2 --allow-empty-changelog 2>&1 || true)"
if grep -qF "HEAD is detached" <<<"$out"; then ok "prepare-release refuses a detached HEAD"; else bad "prepare-release should refuse a detached HEAD (got: $out)"; fi

# --push pushes the release branch + tag to origin (0.3.0-alpha.1 -> beta.1 on
# a new release/0.3).
BARE="$(mktemp -d)/origin.git"; git init -q --bare "$BARE"
git -C "$PR" remote add origin "$BARE"
git -C "$PR" switch -q main
git -C "$PR" push -q origin main release/0.2 --tags
git -C "$PR" switch -q -c release/0.3 main
( cd "$PR" && ./scripts/prepare-release.sh --promote beta --allow-empty-changelog --push ) >/dev/null 2>&1
if git --git-dir="$BARE" tag --list | grep -qx v0.3.0-beta.1 \
   && git --git-dir="$BARE" rev-parse -q --verify refs/heads/release/0.3 >/dev/null; then
  ok "prepare-release --push pushes the release branch and tag to origin"
else
  bad "prepare-release --push should push the release branch and tag to origin"
fi

# Tags and branch heads cut elsewhere are fetched before the checks.
OTHER="$(mktemp -d)"
git clone -q "$BARE" "$OTHER"
git -C "$OTHER" config user.email t@t; git -C "$OTHER" config user.name t
git -C "$OTHER" tag v0.2.2 origin/release/0.2
git -C "$OTHER" push -q origin v0.2.2
git -C "$PR" switch -q release/0.2
out="$(prep --version 0.2.2 --allow-empty-changelog 2>&1 || true)"
if grep -qF "tag v0.2.2 already exists" <<<"$out"; then ok "prepare-release fetches a tag cut elsewhere"; else bad "prepare-release should fetch origin's tags (got: $out)"; fi
git -C "$OTHER" switch -q release/0.2
git -C "$OTHER" commit -q --allow-empty -m "another fix"
git -C "$OTHER" push -q origin release/0.2
out="$(prep --version 0.2.3 --allow-empty-changelog 2>&1 || true)"
if grep -qF "release/0.2 is behind origin/release/0.2" <<<"$out"; then ok "prepare-release refuses a branch behind origin"; else bad "prepare-release should refuse a branch behind origin (got: $out)"; fi
rm -rf "$BARE" "$OTHER"

# A stable version needs user-facing notes (docs/release-notes.md). 0.3.0 is
# cut on release/0.3; origin is gone, so the checks use local tags.
git -C "$PR" remote remove origin
git -C "$PR" switch -q release/0.3
printf '### Fixed\n- Fixed a thing.\n' >"$PR/changelog.d/61.fix.md"
git -C "$PR" add -A && git -C "$PR" commit -q -m fragment
if prep --version 0.3.0 >/dev/null 2>&1; then
  bad "prepare-release should refuse a stable version without user-facing notes"
else
  ok "prepare-release refuses a stable version without user-facing notes"
fi
eq "refused stable release changes nothing" "0.3.0-beta.1" "$(rv_read_version "$PR/appinfo/info.xml")"
mkdir -p "$PR/cassini-microsite/src/content/changelog"
printf -- '---\ntitle: "Release prep in one command"\ndate: 2026-07-10\nversion: 0.3.0\ndraft: true\n---\n\nOne command prepares a release.\n' \
  >"$PR/cassini-microsite/src/content/changelog/2026-07-10-v0-3-0.md"
git -C "$PR" add -A && git -C "$PR" commit -q -m notes
if prep --version 0.3.0 >/dev/null 2>&1; then ok "prepare-release cuts a stable version once it has notes"; else bad "prepare-release should cut a stable version with notes"; fi
body="$(cat "$PR/build/release/gocassini-0.3.0-notes.md" 2>/dev/null || true)"
if [[ "$(head -1 <<<"$body")" == "One command prepares a release." && "$body" == *"<details>"*"- Fixed a thing."* ]]; then
  ok "release body leads with the notes and folds the developer section"
else
  bad "release body should lead with the notes and fold the developer section"
fi
if ! grep -q '^draft:' "$PR/cassini-microsite/src/content/changelog/2026-07-10-v0-3-0.md" \
   && git -C "$PR" diff --quiet; then
  ok "the release commit takes the notes out of draft"
else
  bad "the release commit should take the notes out of draft"
fi

rm -rf "$PR"

echo "sync-release-to-main.sh — a branch release back to main"
SY="$(mktemp -d)"
git -C "$SY" init -q -b main
git -C "$SY" config user.email t@t
git -C "$SY" config user.name t
mkdir -p "$SY/scripts" "$SY/appinfo" "$SY/changelog.d"
cp "$SCRIPT_DIR"/{lib-release-version.sh,fold-changelog.sh,extract-release-notes.sh,prepare-release.sh,sync-release-to-main.sh,user-release-notes.sh} "$SY/scripts/"
printf '<?xml version="1.0"?>\n<info><id>gocassini</id><version>0.2.0</version><external-app><docker-install><image-tag>0.2.0</image-tag></docker-install></external-app></info>\n' > "$SY/appinfo/info.xml"
printf '# Changelog\n\n## [Unreleased]\n\n## [0.2.0] - 2026-10-13\n\n### Added\n- Initial.\n' > "$SY/CHANGELOG.md"
printf '# Fragments\n' > "$SY/changelog.d/README.md"
git -C "$SY" add -A; git -C "$SY" commit -qm init; git -C "$SY" tag v0.2.0
# commit_frag <name> <entry> — commit one fragment on the current branch.
commit_frag() { printf '### Fixed\n- %s\n' "$2" > "$SY/changelog.d/$1"; git -C "$SY" add -A; git -C "$SY" commit -qm "$1"; }
sy_prep() { ( cd "$SY" && ./scripts/prepare-release.sh "$@" ) >/dev/null 2>&1; }
sync_cl() { ( cd "$SY" && ./scripts/sync-release-to-main.sh "$@" ) 2>&1; }

# main: a feature ships in 0.3.0-alpha.1, then a fix lands and is cherry-picked
# onto release/0.2 next to a fix written on the branch only, with 0.2.1's notes
# drafted on main and backported; 0.2.1 is cut there.
commit_frag 70.feature.md "A feature."
sy_prep --bump minor
commit_frag 60.fix.md "A fix from main."
fix="$(git -C "$SY" rev-parse HEAD)"
SYN="cassini-microsite/src/content/changelog"
mkdir -p "$SY/$SYN"
printf -- '---\ntitle: Old notes\ndate: 2026-10-13\nversion: 0.2.0\n---\n\nNotes for 0.2.0.\n' >"$SY/$SYN/2026-10-13-v0-2-0.md"
printf -- '---\ntitle: Draft\ndate: 2026-11-01\nversion: 0.2.1\ndraft: true\n---\n\nNotes for 0.2.1.\n' >"$SY/$SYN/2026-11-01-v0-2-1.md"
git -C "$SY" add -A; git -C "$SY" commit -qm "notes for 0.2.1"
notes_commit="$(git -C "$SY" rev-parse HEAD)"
git -C "$SY" switch -q -c release/0.2 v0.2.0
git -C "$SY" cherry-pick -x "$fix" >/dev/null
git -C "$SY" cherry-pick -x "$notes_commit" >/dev/null
# Edited on the branch before the release: main gets the tagged text.
sed -i 's/^Notes for 0.2.1.$/Notes for 0.2.1, as released./' "$SY/$SYN/2026-11-01-v0-2-1.md"
git -C "$SY" commit -qam "edit the notes"
commit_frag 65.branch-only.md "A fix only on the branch."
hint="$( cd "$SY" && ./scripts/prepare-release.sh --bump patch 2>&1 )"
if grep -qF "sync-release-to-main.sh --version 0.2.1" <<<"$hint"; then ok "a cut on a release branch prints the sync step"; else bad "prepare-release should print the sync step (got: $hint)"; fi
hint="$( cd "$SY" && ./scripts/prepare-release.sh --version 0.2.2 --allow-empty-changelog --no-user-notes --no-tag 2>&1 )"
if grep -qF "sync-release-to-main" <<<"$hint"; then bad "an untagged cut should not print the sync step"; else ok "an untagged cut prints no sync step"; fi
git -C "$SY" reset -q --hard HEAD~1
git -C "$SY" switch -q main

out="$(sync_cl --version 0.2.1)"
cl="$SY/CHANGELOG.md"
if grep -qF "## [0.2.1]" "$cl"; then ok "sync adds the release's section to main"; else bad "sync should add the 0.2.1 section (got: $out)"; fi
order="$(grep -o '^## \[[^]]*\]' "$cl" | tr '\n' ' ')"
eq "sections in version order" "## [Unreleased] ## [0.3.0-alpha.1] ## [0.2.1] ## [0.2.0] " "$order"
if awk '/^## \[0.2.1\]/{s=1;next} /^## \[/{s=0} s' "$cl" | grep -qF -- "- A fix only on the branch."; then ok "section copied as tagged, entries included"; else bad "section should carry the release's entries"; fi
if [[ ! -e "$SY/changelog.d/60.fix.md" ]]; then ok "sync removes the released fragment from main"; else bad "sync should remove 60.fix.md"; fi
if grep -qF "65.branch-only.md is not on this branch" <<<"$out"; then ok "sync names a fragment written only on the release branch"; else bad "sync should note the branch-only fragment (got: $out)"; fi
eq "sync commits once" "chore(release): bring 0.2.1 back to main" "$(git -C "$SY" log -1 --format=%s)"
eq "main already above 0.2.1 keeps its version" "0.3.0-alpha.1" "$(rv_read_version "$SY/appinfo/info.xml")"
if git -C "$SY" diff --quiet HEAD; then ok "worktree clean after sync"; else bad "worktree should be clean after sync"; fi
eq "CHANGELOG.md keeps its mode" "$(stat -c %a "$SY/appinfo/info.xml")" "$(stat -c %a "$cl")"
synced="$SY/$SYN/2026-11-01-v0-2-1.md"
if ! grep -q '^draft:' "$synced" && grep -qx 'Notes for 0.2.1, as released.' "$synced"; then
  ok "sync puts the release notes on main as tagged, out of draft"
else
  bad "sync should replace main's draft notes with the tagged entry"
fi
eq "sync leaves other versions' notes alone" "Notes for 0.2.0." "$(tail -1 "$SY/$SYN/2026-10-13-v0-2-0.md")"

out="$(sync_cl --version 0.2.1 || true)"
if grep -qF "main already has everything from 0.2.1" <<<"$out"; then ok "sync refuses a release already on main"; else bad "sync should refuse a second run (got: $out)"; fi

# The first beta of 0.3 on a new release/0.3, with nothing folded: main's
# version moves above it, to the untagged next minor.
git -C "$SY" switch -q -c release/0.3 main
( cd "$SY" && ./scripts/prepare-release.sh --promote beta --allow-empty-changelog ) >/dev/null 2>&1
git -C "$SY" switch -q main
out="$(sync_cl --version 0.3.0-beta.1)"
eq "main moves to the next minor's alpha.0" "0.4.0-alpha.0" "$(rv_read_version "$SY/appinfo/info.xml")"
if grep -qF "has no 0.3.0-beta.1 section" <<<"$out"; then ok "sync notes a release with no changelog section"; else bad "sync should note the missing section (got: $out)"; fi
if ! grep -qF "## [0.3.0-beta.1]" "$cl"; then ok "no section invented for an empty release"; else bad "sync should not add an empty section"; fi
# A section header with no entries is an extraction failure, not "no
# section": the sync stops before touching main's fragments.
git -C "$SY" switch -q release/0.2
printf '### Fixed\n- Another.\n' > "$SY/changelog.d/66.next.md"
git -C "$SY" add -A; git -C "$SY" commit -qm next
( cd "$SY" && ./scripts/prepare-release.sh --version 0.2.2 --no-user-notes ) >/dev/null 2>&1
git -C "$SY" tag -d v0.2.2 >/dev/null
awk '/^## \[0.2.2\]/{print; skip=1; next} /^## \[/{skip=0} !skip' "$SY/CHANGELOG.md" > "$SY/cl.tmp" && mv "$SY/cl.tmp" "$SY/CHANGELOG.md"
git -C "$SY" commit -q --amend -a --no-edit; git -C "$SY" tag v0.2.2
git -C "$SY" switch -q main
before="$(git -C "$SY" rev-parse HEAD)"
out="$(sync_cl --version 0.2.2 || true)"
if grep -qF "could not extract the 0.2.2 section" <<<"$out" && [[ "$(git -C "$SY" rev-parse HEAD)" == "$before" ]] && git -C "$SY" diff --quiet HEAD; then
  ok "sync stops on a section it can't extract, changing nothing"
else
  bad "sync should stop on an empty 0.2.2 section (got: $out)"
fi
git -C "$SY" reset -q --hard

out="$(sync_cl --version 0.3.0-alpha.1 || true)"
if grep -qF "cut on main" <<<"$out"; then ok "sync refuses a release cut on main"; else bad "sync should refuse a main release (got: $out)"; fi
git -C "$SY" switch -q release/0.2
out="$(sync_cl --version 0.2.1 || true)"
if grep -qF "not release/0.2" <<<"$out"; then ok "sync refuses to run on a release branch"; else bad "sync should refuse release/0.2 (got: $out)"; fi
# 0.2.3 ships without notes while main has a draft for it: the draft stays.
printf '### Fixed\n- Yet another.\n' > "$SY/changelog.d/67.more.md"
git -C "$SY" add -A; git -C "$SY" commit -qm more
( cd "$SY" && ./scripts/prepare-release.sh --version 0.2.3 --no-user-notes ) >/dev/null 2>&1
git -C "$SY" switch -q main
printf -- '---\ntitle: Draft\ndate: 2026-11-20\nversion: 0.2.3\ndraft: true\n---\n\nNotes for 0.2.3.\n' >"$SY/$SYN/2026-11-20-v0-2-3.md"
git -C "$SY" add -A; git -C "$SY" commit -qm "notes for 0.2.3"
out="$(sync_cl --version 0.2.3 2>&1 || true)"
if [[ -f "$SY/$SYN/2026-11-20-v0-2-3.md" ]] && grep -qF "main's (" <<<"$out"; then
  ok "sync keeps main's notes when the release has none"
else
  bad "sync should keep main's draft when the tag has no notes (got: $out)"
fi
rm -rf "$SY"

echo "user-release-notes.sh — curated notes"
UN="$(mktemp -d)"
git -C "$UN" init -q
mkdir -p "$UN/changelog.d" "$UN/cassini-microsite/src/content/changelog"
printf '%s\n' '# Changelog' '' '## [Unreleased]' '' \
  '## [0.3.0] - 2026-07-20' '' '### Added' '- Dev entry for 0.3.0.' '' \
  '## [0.2.1] - 2026-07-10' '' '### Fixed' '- Dev entry for 0.2.1.' '' \
  '## [0.2.0] - 2026-07-01' '' '### Added' '- Dev entry for 0.2.0.' >"$UN/CHANGELOG.md"
echo "# Fragments" >"$UN/changelog.d/README.md"
printf '### Added\n- Pending entry.\n' >"$UN/changelog.d/70.pending.md"
NOTES="$UN/cassini-microsite/src/content/changelog"
printf -- '---\ntitle: Zero two\ndate: 2026-07-01\nversion: 0.2.0\n---\n\nNotes for 0.2.0.\n' >"$NOTES/2026-07-01-v0-2-0.md"
printf -- '---\ntitle: "First feature"\ndate: 2026-07-10\nversion: "0.2.1"\n---\nFirst body.\n' >"$NOTES/2026-07-10-1-first.md"
printf -- '---\ntitle: Second feature\ndate: 2026-07-10\nversion: 0.2.1\n---\nSecond body.\n' >"$NOTES/2026-07-10-2-second.md"
printf -- '---\ntitle: Not yet\ndate: 2026-07-20\nversion: 0.3.0\ndraft: true\n---\nDraft body.\n' >"$NOTES/2026-07-20-v0-3-0.md"
un() { ( cd "$UN" && "$SCRIPT_DIR/user-release-notes.sh" "$@" ); }

eq "--version prints one entry's body without frontmatter" "Notes for 0.2.0." "$(un --version 0.2.0)"
eq "--version puts several entries under their titles" \
  "### First feature|First body.|### Second feature|Second body." \
  "$(un --version 0.2.1 | grep -v '^$' | paste -sd'|')"
eq "--version counts a draft" "Draft body." "$(un --version 0.3.0)"
if un --version 0.4.0 >/dev/null 2>&1; then bad "--version should fail without notes"; else ok "--version fails without notes"; fi
rm "$NOTES/2026-07-20-v0-3-0.md"
sources="$(un --sources)"
if [[ "$sources" == *"Dev entry for 0.3.0."* && "$sources" == *"Pending entry."* && "$sources" != *"Dev entry for 0.2.1."* ]]; then
  ok "--sources covers what shipped since the last notes, and pending fragments"
else
  bad "--sources should cover only what shipped since the last notes, plus pending fragments"
fi
rendered="$(un --changelog)"
if [[ "$rendered" == *"## [0.2.1] - 2026-07-10"*"### First feature"* \
   && "$rendered" == *"## [0.3.0] - 2026-07-20"*"Dev entry for 0.3.0."* \
   && "$rendered" != *"Dev entry for 0.2.1."* ]]; then
  ok "--changelog uses notes where a version has them, the developer section otherwise"
else
  bad "--changelog should use notes where a version has them, the developer section otherwise"
fi
eq "--release-body without notes is the developer section" "### Added|- Dev entry for 0.3.0." \
  "$(un --release-body 0.3.0 | paste -sd'|')"
rm -rf "$UN"

echo "build/validate-appstore-tarball.sh — packaging"
# Build against the real repo's source files, writing only into a temp dir.
SRCV="$(rv_read_version "$(git rev-parse --show-toplevel)/appinfo/info.xml")"
BD="$(mktemp -d)"
TARBALL="$BD/gocassini.tar.gz"
if "$SCRIPT_DIR/build-appstore-tarball.sh" --version "$SRCV" --staging "$BD/appstore" --output "$TARBALL" >/dev/null 2>&1; then
  ok "build produces a tarball"
else
  bad "build should produce a tarball"
fi

# Package contains exactly the allowlisted files (directories filtered out).
files="$(tar -tzf "$TARBALL" | grep -v '/$' | LC_ALL=C sort | tr '\n' ',')"
expected="gocassini/CHANGELOG.md,gocassini/LICENSE,gocassini/appinfo/app.php,gocassini/appinfo/info.xml,gocassini/img/app.svg,"
eq "package contains only expected files" "$expected" "$files"
packaged_changelog="$(tar -xzOf "$TARBALL" gocassini/CHANGELOG.md)"
if [[ "$packaged_changelog" == *"What changed in each Cassini release."* ]]; then
  ok "package CHANGELOG.md is the user-facing rendering"
else
  bad "package CHANGELOG.md should be the user-facing rendering"
fi
# The listing is captured ONCE and grepped from a variable rather than piped.
# `tar -tzf … | grep -q …` is a trap under `set -o pipefail`: grep -q exits at
# the first match, tar is killed by SIGPIPE (141), and pipefail makes that the
# pipeline's status. For a "must NOT be present" check like these two, the
# resulting non-zero lands in the `else` branch — so a genuinely bad archive
# would be reported as ok, and the assertion would silently stop testing.
tarball_files="$(tar -tzf "$TARBALL")"
if grep -q 'gocassini/README.md' <<<"$tarball_files"; then bad "README.md must not be packaged"; else ok "README.md excluded from package"; fi

# Every entry sits under the gocassini/ root.
if grep -qvE '^gocassini(/|$)' <<<"$tarball_files"; then bad "archive has entries outside gocassini/"; else ok "archive root is gocassini/"; fi

# Validator passes on the freshly built (unsigned) tarball.
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$TARBALL" >/dev/null 2>&1; then
  ok "validate passes on a good unsigned tarball"
else
  bad "validate should pass on a good unsigned tarball"
fi

# Version mismatch is rejected.
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version 9.9.9 --tarball "$TARBALL" >/dev/null 2>&1; then
  bad "validate should reject a version mismatch"
else
  ok "validate rejects a version mismatch"
fi

# Signed mode fails without signature.json, passes once it is present.
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$TARBALL" --signed >/dev/null 2>&1; then
  bad "validate --signed should fail without signature.json"
else
  ok "validate --signed rejects an unsigned tarball"
fi
printf '{}' >"$BD/appstore/gocassini/appinfo/signature.json"
"$SCRIPT_DIR/build-appstore-tarball.sh" --version "$SRCV" --staging "$BD/appstore" --output "$TARBALL" --archive-only >/dev/null 2>&1
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$TARBALL" --signed >/dev/null 2>&1; then
  ok "validate --signed passes with signature.json present"
else
  bad "validate --signed should pass once signature.json is present"
fi

# Forbidden signing material is caught.
cp -r "$BD/appstore/gocassini" "$BD/leak"
printf 'PRIVATE' >"$BD/leak/appinfo/app.key"
tar -czf "$BD/leak.tar.gz" -C "$BD" leak 2>/dev/null
# Re-root as gocassini/ so only the key (not the root) is what fails validation.
rm -rf "$BD/leakroot"; mkdir -p "$BD/leakroot"; cp -r "$BD/leak" "$BD/leakroot/gocassini"
tar -czf "$BD/leak.tar.gz" -C "$BD/leakroot" gocassini
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$BD/leak.tar.gz" >/dev/null 2>&1; then
  bad "validate should reject an archive containing a .key file"
else
  ok "validate rejects forbidden signing material (.key)"
fi

# Wrong archive root is caught.
mkdir -p "$BD/wrong/notgocassini"; printf 'x' >"$BD/wrong/notgocassini/f"
tar -czf "$BD/wrong.tar.gz" -C "$BD/wrong" notgocassini
if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$BD/wrong.tar.gz" >/dev/null 2>&1; then
  bad "validate should reject a wrong archive root"
else
  ok "validate rejects a non-gocassini archive root"
fi

# Store-schema validation (pre-info.xslt -> info.xsd). Needs xsltproc + xmllint;
# skip cleanly where they are absent (CI installs them so this always runs there).
if command -v xsltproc >/dev/null 2>&1 && command -v xmllint >/dev/null 2>&1; then
  # The good tarball (built from the real manifest) must pass the store schema.
  if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$TARBALL" >/dev/null 2>&1; then
    ok "real info.xml passes store-schema validation (pre-info.xslt -> info.xsd)"
  else
    bad "real info.xml should pass store-schema validation"
  fi
  # An invalid <category> (a constrained enum) must be caught — and only the
  # store check catches it, since our other checks ignore <category>.
  mkdir -p "$BD/badcat"; cp -r "$BD/appstore/gocassini" "$BD/badcat/gocassini"
  sed -i 's#<category>[^<]*</category>#<category>not-a-real-category</category>#' \
    "$BD/badcat/gocassini/appinfo/info.xml"
  tar -czf "$BD/badcat.tar.gz" -C "$BD/badcat" gocassini
  if "$SCRIPT_DIR/validate-appstore-tarball.sh" --version "$SRCV" --tarball "$BD/badcat.tar.gz" >/dev/null 2>&1; then
    bad "validate should reject a store-schema-invalid <category>"
  else
    ok "validate rejects a store-schema-invalid manifest (bad <category>)"
  fi
else
  echo "  skip: xsltproc/xmllint not installed — store-schema tests run in CI"
fi

echo "build-appstore-tarball.sh — --sign-app with an injectable OCC"
# Stub occ: parse --path and drop a signature.json, so signing is exercised
# without a real Nextcloud. Proves the script wires OCC + key/cert + path and
# verifies the result.
STUB="$BD/occ-stub.sh"
cat >"$STUB" <<'STUBEOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "${1:-}" == "integrity:sign-app" ]] || { echo "stub: unexpected occ subcommand: ${1:-}" >&2; exit 3; }
path=""; for a in "$@"; do case "$a" in --path=*) path="${a#--path=}";; esac; done
[[ -n "$path" && -d "$path/appinfo" ]] || { echo "stub: bad --path '$path'" >&2; exit 3; }
printf '{"hashes":{},"signature":"stub","certificate":"stub"}' > "$path/appinfo/signature.json"
STUBEOF
chmod +x "$STUB"

if OCC="$STUB" APP_PRIVATE_KEY="KEY" APP_PUBLIC_CRT="CRT" \
   "$SCRIPT_DIR/build-appstore-tarball.sh" --version "$SRCV" \
     --staging "$BD/signed" --output "$BD/signed.tar.gz" --sign-app >/dev/null 2>&1; then
  ok "--sign-app runs OCC and produces a signed tarball"
else
  bad "--sign-app should run OCC and produce a signed tarball"
fi
# Same pipefail/SIGPIPE trap as above, and this is the one it actually bit:
# signature.json is entry 7 of 9 in the listing, so grep -qxF matched and exited
# while tar still had two entries to write. tar died with 141, pipefail made the
# pipeline non-zero, and the test failed with the file correctly in the archive —
# intermittently, on ~1 run in 40, across unrelated branches.
signed_files="$(tar -tzf "$BD/signed.tar.gz" 2>/dev/null || true)"
if grep -qxF gocassini/appinfo/signature.json <<<"$signed_files"; then
  ok "signed tarball contains appinfo/signature.json"
else
  bad "signed tarball should contain appinfo/signature.json"
fi
# --sign-app must fail loudly when OCC is absent — never silently ship unsigned.
if APP_PRIVATE_KEY="KEY" APP_PUBLIC_CRT="CRT" \
   "$SCRIPT_DIR/build-appstore-tarball.sh" --version "$SRCV" \
     --staging "$BD/nosign" --output "$BD/nosign.tar.gz" --sign-app >/dev/null 2>&1; then
  bad "--sign-app without OCC should fail"
else
  ok "--sign-app without OCC fails loudly"
fi
# --sign-app + --archive-only is contradictory and rejected.
if "$SCRIPT_DIR/build-appstore-tarball.sh" --version "$SRCV" --sign-app --archive-only >/dev/null 2>&1; then
  bad "--sign-app --archive-only should be rejected"
else
  ok "--sign-app --archive-only rejected"
fi

rm -rf "$BD"

echo "fold-changelog.sh --preview / release-preview.sh — decide the next move"
PV="$(mktemp -d)"
git -C "$PV" init -q -b main
git -C "$PV" config user.email t@t
git -C "$PV" config user.name t
mkdir -p "$PV/scripts" "$PV/appinfo" "$PV/changelog.d"
cp "$SCRIPT_DIR"/{lib-release-version.sh,fold-changelog.sh,extract-release-notes.sh,user-release-notes.sh,release-preview.sh} "$PV/scripts/"
printf '# Changelog\n\n## [Unreleased]\n' > "$PV/CHANGELOG.md"
printf '# Fragments\n' > "$PV/changelog.d/README.md"
prev() { ( cd "$PV" && "$PV/scripts/release-preview.sh" ); }
foldprev() { ( cd "$PV" && "$PV/scripts/fold-changelog.sh" --preview ); }

# --preview with no fragments says so and does not error.
printf '<?xml version="1.0"?>\n<info><id>gocassini</id><version>0.2.0</version><external-app><docker-install><image-tag>0.2.0</image-tag></docker-install></external-app></info>\n' > "$PV/appinfo/info.xml"
git -C "$PV" add -A; git -C "$PV" commit -qm init
if foldprev | grep -qF "no pending changelog"; then ok "fold --preview reports an empty changelog.d"; else bad "fold --preview should report empty"; fi

# --preview groups pending fragments with no version needed.
printf '### Added\n- Thing one.\n\n### Fixed\n- Thing two.\n' > "$PV/changelog.d/10.mix.md"
out="$(foldprev)"
if grep -qF "### Added" <<<"$out" && grep -qF -- "- Thing one." <<<"$out" && grep -qF "### Fixed" <<<"$out"; then
  ok "fold --preview groups pending fragments (no version)"
else
  bad "fold --preview should group pending fragments"
fi

# release-preview on a STABLE version shows patch/minor/major candidates.
sp="$(prev)"
if grep -qE "patch +→ 0\.2\.1 .*on release/0\.2" <<<"$sp" && grep -qE "0\.3\.0-alpha\.1 .*on main" <<<"$sp" && grep -qF "1.0.0-alpha.1" <<<"$sp"; then
  ok "release-preview shows patch/minor/major candidates and their branches on a stable version"
else
  bad "release-preview should show bump candidates on a stable version"
fi
if grep -qF -- "- Thing one." <<<"$sp"; then ok "release-preview shows the pending changes"; else bad "release-preview should show pending changes"; fi

# release-preview on a PRERELEASE shows the promote move + explicit-jump hint.
printf '<?xml version="1.0"?>\n<info><version>0.3.0-beta.1</version><external-app><docker-install><image-tag>0.3.0-beta.1</image-tag></docker-install></external-app></info>\n' > "$PV/appinfo/info.xml"
git -C "$PV" commit -qam bump
pp="$(prev)"
if grep -qF "promote rc.1" <<<"$pp" && grep -qF "0.3.0-rc.1" <<<"$pp" && grep -qF -- "--version 0.3.0" <<<"$pp"; then
  ok "release-preview shows promote + explicit-jump options on a prerelease"
else
  bad "release-preview should show promote/jump options on a prerelease"
fi
if grep -qE "bump minor +→ 0\.4\.0-alpha\.1" <<<"$pp"; then
  ok "release-preview on main past alpha offers the next minor's alpha"
else
  bad "release-preview on main past alpha should offer bump minor"
fi
rm -rf "$PV"

echo "prepare-release.sh — guided (interactive) mode"
GD="$(mktemp -d)"
git -C "$GD" init -q -b main
git -C "$GD" config user.email t@t
git -C "$GD" config user.name t
mkdir -p "$GD/scripts" "$GD/appinfo" "$GD/changelog.d"
cp "$SCRIPT_DIR"/{lib-release-version.sh,release-version.sh,fold-changelog.sh,extract-release-notes.sh,user-release-notes.sh,prepare-release.sh,release-preview.sh} "$GD/scripts/"
printf '<?xml version="1.0"?>\n<info><id>gocassini</id><version>0.2.0</version><external-app><docker-install><image-tag>0.2.0</image-tag></docker-install></external-app></info>\n' > "$GD/appinfo/info.xml"
printf '# Changelog\n\n## [Unreleased]\n' > "$GD/CHANGELOG.md"
printf '# Fragments\n' > "$GD/changelog.d/README.md"
printf '### Added\n- guided feature.\n' > "$GD/changelog.d/10.f.md"
git -C "$GD" add -A; git -C "$GD" commit -qm init
# guided <answers...> — pipe answers into interactive prepare-release.
guided() { ( cd "$GD" && printf '%s\n' "$@" | "$GD/scripts/prepare-release.sh" >/dev/null 2>&1 ); }

guided q
if [[ "$(rv_read_version "$GD/appinfo/info.xml")" == "0.2.0" && -z "$(git -C "$GD" tag --list)" ]]; then
  ok "guided: 'q' aborts, nothing changed"
else
  bad "guided 'q' should change nothing"
fi

guided minor n
if [[ "$(rv_read_version "$GD/appinfo/info.xml")" == "0.2.0" ]]; then
  ok "guided: declining the confirm changes nothing"
else
  bad "guided decline should change nothing"
fi

guided minor y
if [[ "$(rv_read_version "$GD/appinfo/info.xml")" == "0.3.0-alpha.1" ]] \
   && git -C "$GD" rev-parse -q --verify refs/tags/v0.3.0-alpha.1 >/dev/null; then
  ok "guided: choosing minor + confirm cuts v0.3.0-alpha.1"
else
  bad "guided minor + confirm should cut the release"
fi

# Main at the untagged next version (what the sync to main sets): 'alpha' cuts
# its first alpha.
( cd "$GD" && ./scripts/release-version.sh set 0.4.0-alpha.0 >/dev/null )
printf '### Added\n- next feature.\n' > "$GD/changelog.d/20.f.md"
git -C "$GD" add -A; git -C "$GD" commit -qm "main develops 0.4.0"
guided alpha y
if [[ "$(rv_read_version "$GD/appinfo/info.xml")" == "0.4.0-alpha.1" ]] \
   && git -C "$GD" rev-parse -q --verify refs/tags/v0.4.0-alpha.1 >/dev/null; then
  ok "guided: 'alpha' from 0.4.0-alpha.0 cuts v0.4.0-alpha.1"
else
  bad "guided 'alpha' from 0.4.0-alpha.0 should cut v0.4.0-alpha.1"
fi
rm -rf "$GD"

echo "backport.sh — a merged PR onto its release branch (gh stubbed)"
BP="$(mktemp -d)"
git init -q --bare "$BP/origin.git"
git -C "$BP" init -q -b main repo
BPR="$BP/repo"
git -C "$BPR" config user.email t@t
git -C "$BPR" config user.name t
git -C "$BPR" remote add origin "$BP/origin.git"
mkdir -p "$BPR/scripts" "$BPR/changelog.d"
cp "$SCRIPT_DIR/backport.sh" "$BPR/scripts/"
printf 'line one\n' > "$BPR/app.txt"
git -C "$BPR" add -A; git -C "$BPR" commit -qm init
git -C "$BPR" branch release/0.2
# A squash-merged fix, with its fragment.
printf 'line one\nfixed\n' > "$BPR/app.txt"
printf '### Fixed\n- A fix.\n' > "$BPR/changelog.d/71.fix.md"
git -C "$BPR" add -A; git -C "$BPR" commit -qm "Fix the thing (#71)"
squash="$(git -C "$BPR" rev-parse HEAD)"
# A PR merged with a merge commit.
git -C "$BPR" switch -q -c topic
printf 'other\n' > "$BPR/other.txt"; git -C "$BPR" add -A; git -C "$BPR" commit -qm "add other"
git -C "$BPR" switch -q main
git -C "$BPR" merge -q --no-ff -m "Merge pull request #72 from topic" topic
merged="$(git -C "$BPR" rev-parse HEAD)"
# A commit that only looks like part of a rebase merge.
printf 'rebased\n' > "$BPR/rebased.txt"; git -C "$BPR" add -A; git -C "$BPR" commit -qm "a rebased commit"
rebased="$(git -C "$BPR" rev-parse HEAD)"
# A fix that conflicts with the release branch.
printf 'line one\nmain version\n' > "$BPR/conflict.txt"; git -C "$BPR" add -A; git -C "$BPR" commit -qm "Conflicting fix (#74)"
conflicting="$(git -C "$BPR" rev-parse HEAD)"
git -C "$BPR" switch -q release/0.2
printf 'line one\nbranch version\n' > "$BPR/conflict.txt"; git -C "$BPR" add -A; git -C "$BPR" commit -qm "branch-only change"
git -C "$BPR" switch -q main
git -C "$BPR" push -q origin main release/0.2

BPSTUB="$BP/bin"; mkdir -p "$BPSTUB"
cat >"$BPSTUB/gh" <<'STUB'
#!/usr/bin/env bash
# gh pr view <n> --json …: print $BP_JSON_<n>. gh pr create: log the call.
case "$1 $2" in
  "pr view") var="BP_JSON_$3"; [[ -n "${!var:-}" ]] || { echo "no PR $3" >&2; exit 1; }; printf '%s\n' "${!var}" ;;
  "pr create") printf '%s\n' "$*" >>"$BP_LOG"; echo "https://example.test/pull/$((RANDOM % 900 + 100))" ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
STUB
chmod +x "$BPSTUB/gh"
export BP_LOG="$BP/gh.log"; : >"$BP_LOG"
# bp_json <title> <state> <merge-oid> [label…] — a gh pr view --json answer.
bp_json() {
  local title="$1" state="$2" oid="$3"; shift 3
  python3 -I -c 'import json,sys; print(json.dumps({"number":1,"title":sys.argv[1],"state":sys.argv[2],"url":"u","mergeCommit":{"oid":sys.argv[3]} if sys.argv[3] else None,"labels":[{"name":n} for n in sys.argv[4:]]}))' "$title" "$state" "$oid" "$@"
}
BP_JSON_71="$(bp_json "Fix the thing" MERGED "$squash" "backport release/0.2" "bug")"; export BP_JSON_71
BP_JSON_72="$(bp_json "Merged topic" MERGED "$merged")"; export BP_JSON_72
BP_JSON_73="$(bp_json "Rebased" MERGED "$rebased" "backport release/0.2")"; export BP_JSON_73
BP_JSON_74="$(bp_json "Conflicting fix" MERGED "$conflicting" "backport release/0.2")"; export BP_JSON_74
BP_JSON_75="$(bp_json "Open" OPEN "" "backport release/0.2")"; export BP_JSON_75
bp() { ( cd "$BPR" && PATH="$BPSTUB:$PATH" ./scripts/backport.sh "$@" ) 2>&1; }

if out="$(bp 71)" && grep -qF "https://example.test/pull/" <<<"$out"; then ok "backport opens a PR for a labelled squash merge"; else bad "backport should open a PR for #71 (got: $out)"; fi
picked="$(git -C "$BP/origin.git" log -1 --format=%B backport/71-release-0.2 2>/dev/null || true)"
if grep -qF "(cherry picked from commit $squash)" <<<"$picked"; then ok "the branch carries the cherry-pick, with -x"; else bad "backport/71-release-0.2 should carry the -x cherry-pick (got: $picked)"; fi
if git -C "$BP/origin.git" cat-file -e backport/71-release-0.2:changelog.d/71.fix.md 2>/dev/null; then ok "the fix's fragment travels with it"; else bad "the fragment should be on the backport branch"; fi
if grep -qF -- "--base release/0.2 --head backport/71-release-0.2 --title [release/0.2] Fix the thing" "$BP_LOG"; then ok "the PR targets the release branch, titled for it"; else bad "gh pr create got the wrong arguments: $(cat "$BP_LOG")"; fi
if [[ ! -d "$BPR-backport-71-0.2" ]]; then ok "the worktree is removed after the PR opens"; else bad "the worktree should be removed"; fi
if ! out="$(bp 71)" && grep -qF "already has backport/71-release-0.2" <<<"$out"; then ok "a second backport of the same PR is refused"; else bad "a repeat backport should be refused (got: $out)"; fi

if out="$(bp 72 --to release/0.2)" && git -C "$BP/origin.git" cat-file -e backport/72-release-0.2:other.txt 2>/dev/null; then ok "a merge commit is picked against main, with --to"; else bad "#72 should backport with --to (got: $out)"; fi
if ! out="$(bp 72)" && grep -qF "has no 'backport release/X.Y' label" <<<"$out"; then ok "no label and no --to is refused"; else bad "#72 without a target should be refused (got: $out)"; fi
if ! out="$(bp 73)" && grep -qF "looks rebase-merged" <<<"$out"; then ok "a rebase merge is refused"; else bad "#73 should be refused as rebase-merged (got: $out)"; fi
if ! out="$(bp 75)" && grep -qF "#75 is not merged" <<<"$out"; then ok "an open PR is refused"; else bad "#75 should be refused as unmerged (got: $out)"; fi
if ! out="$(bp abc)" && grep -qF "'abc' is not a pull request number" <<<"$out"; then ok "a non-number is refused"; else bad "abc should be refused (got: $out)"; fi
if ! out="$(bp 71 --to main)" && grep -qF "must look like release/X.Y" <<<"$out"; then ok "a target that isn't a release branch is refused"; else bad "--to main should be refused (got: $out)"; fi

if ! out="$(bp 74)" && grep -qF "doesn't apply cleanly to release/0.2" <<<"$out" && [[ -d "$BPR-backport-74-0.2" ]]; then ok "a conflict stops and leaves the worktree"; else bad "#74 should stop on its conflict (got: $out)"; fi
if ! out="$(bp 74)" && grep -qF "isn't finished" <<<"$out"; then ok "a rerun before the conflict is resolved is refused"; else bad "a rerun mid-conflict should be refused (got: $out)"; fi
printf 'line one\nbranch version\nmain version\n' > "$BPR-backport-74-0.2/conflict.txt"
git -C "$BPR-backport-74-0.2" add conflict.txt
GIT_EDITOR=true git -C "$BPR-backport-74-0.2" cherry-pick --continue >/dev/null 2>&1
if out="$(bp 74)" && git -C "$BP/origin.git" cat-file -e backport/74-release-0.2:conflict.txt 2>/dev/null && [[ ! -d "$BPR-backport-74-0.2" ]]; then ok "after resolving, the same command pushes and opens the PR"; else bad "#74 should push once resolved (got: $out)"; fi
rm -rf "$BP" "$BPR-backport-"*

echo
echo "passed: $PASS  failed: $FAIL"
[[ "$FAIL" -eq 0 ]]
