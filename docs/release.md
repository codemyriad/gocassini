# Releasing Zirmeto

A release ships two things, kept in lockstep by `appinfo/info.xml` `<version>`:
the Docker image (`ghcr.io/codemyriad/zirmeto-nc:<version>` + `:<version>-cuda`)
and the App Store package (`zirmeto.tar.gz`). The git tag `v<version>` and the
manifest's `<image-tag>` must equal `<version>` — CI enforces it.

## Branches

Zirmeto keeps one branch per minor version and ships from it, as Nextcloud does
with its `stableXX` branches.

- **`main` is the next release** — a minor, or a major if it breaks something
  (see [Patches and majors](#patches-and-majors)). Features land only here.
  Keep it releasable, but only its `-alpha` releases are tagged on main.
- **`release/X.Y` is the X.Y line.** It is branched from main at X.Y's first
  `-beta` (or `-rc`), and every later X.Y tag, `X.Y.0` and each `X.Y.Z` patch,
  is cut from it. `release/0.2` is the exception: 0.2.0 shipped before this
  convention, so the branch starts at the `v0.2.0` tag.
- **Fixes land on main first, then get cherry-picked.** Merge the fix to main,
  then bring it over with `git cherry-pick -x` in a PR to `release/X.Y`. Label
  the main PR `backport release/X.Y`, and once it merges run
  `./scripts/backport.sh <number>` (add `--to release/X.Y` to skip the label):
  it cherry-picks the PR onto a branch from `release/X.Y`, pushes it and opens
  the backport PR, whose checks start as on any PR. On a conflict it stops in a
  worktree beside your checkout; resolve there, `git cherry-pick --continue`,
  and run the same command again. Each release branch needs its own label, so
  create `backport release/X.Y` when you branch. It runs on your machine, as
  `prepare-release.sh` does, because CI holds no token that could start a PR's
  checks. A fix goes straight to the release
  branch only when it doesn't apply to main, and its PR says why. The Release workflow refuses a
  tag whose commit isn't on the branch its version is cut on.
- **Release branches take fixes only:** bug fixes, security fixes, docs, and
  the release commit itself. No features and no refactors. A change that needs
  a feature waits for the next minor.
- **Release branches take no operator migrations.** A migration's number
  means one migration everywhere, and `release/X.Y` has no free number for one
  from a later main: keeping main's number leaves a gap the operator refuses to
  load, and taking the next free one strands the patch's installations, which
  then can't upgrade to the next minor. A fix that needs a schema change ships
  in the next minor; if it can't wait, cut that minor sooner. Lint fails on a
  change to a release branch that adds, edits or removes a file under
  `zirmeto-operator/internal/operator/migrations/`, including a backport PR.
- **Only the latest `release/X.Y` gets fixes.** An older branch gets security
  fixes for as long as it is the newest Zirmeto release for a Nextcloud major
  Zirmeto still supports, or until the next minor's `.0` ships, whichever is
  later. The App Store serves each server the highest release compatible with
  its Nextcloud version, so dropping a Nextcloud major leaves its servers on
  the previous line. Other branches are frozen.

```text
main          ──●── v0.2.0 ──●──●──●──●──●──   (features: next release)
                       │          fix│     fix│
                       │             ▼ -x     ▼ -x
release/0.2            └─────────────●── v0.2.1 ──●── v0.2.2
```

### Patches and majors

Neither needs a branch of its own.

- **A patch (`X.Y.Z`, Z > 0)** is cut on `release/X.Y`: the branch's previous
  tag plus the fixes cherry-picked since. Patches skip alpha and beta: those
  stages mean features still landing or under test, and a patch has none. Each
  fix already passed CI on main and again in its cherry-pick PR, so go straight
  to stable with `--version X.Y.Z`. What CI doesn't prove is that a fix behaves
  the same on the branch's older code; for a risky one (the recording
  pipeline, anything CI can't exercise), cut `X.Y.Z-rc.1`, run it on
  staging, then promote it.
- **A security fix** lands on main and is cherry-picked to every branch still
  supported, each getting its own patch tag.
- **A major (`X.0.0`)** is a minor that breaks something, and gets the same
  `release/X.0` branch. Main isn't numbered in advance: whether its next
  release is a minor or a major is decided when the branch is created, from
  what is on main. Anything under *Removed*, or a breaking *Changed* entry,
  makes it a major.
- **Breaking, for Zirmeto:** dropping a supported Nextcloud major
  (`ci/nextcloud-compatibility.json`); a data or layout migration with no way
  back; removing or changing an operator route, CLI command or settings key;
  a new required install step, such as an AppAPI or Talk prerequisite.
- **While on 0.x**, semver lets any minor break things. Name breaking changes
  in the changelog anyway, so the habit is in place by 1.0.

### Main's version

`appinfo/info.xml` `<version>` is the version Nextcloud registers for a build,
and it only accepts an update to a higher one. Releases cut on a release branch
bump it there, not on main, so main always carries **the version it is
developing**, above everything shipped: the next minor's `X.Y.0-alpha.0`. That
version is never tagged or published; `alpha.0` sits below any real alpha, so it
never collides with one.

The sync to main after each branch release (see [Cut a release](#cut-a-release))
moves main's version when it isn't already above the release:

| Just shipped | Main before | Main after |
|---|---|---|
| `0.2.1` on `release/0.2` | `0.2.0` | `0.3.0-alpha.0` |
| `0.2.2` on `release/0.2` | `0.3.0-alpha.0` | unchanged |
| `0.3.0-beta.1`, the first cut on `release/0.3` | `0.3.0-alpha.2` | `0.4.0-alpha.0` |
| `0.3.1` on `release/0.3` | `0.4.0-alpha.1` | unchanged |

So a main build (`:latest`, `sha-…`) always reports a version above
production's and reads as a development build. The first alpha of that version
is cut from it with `--promote alpha` (`0.3.0-alpha.0 → 0.3.0-alpha.1`), or
`--bump major` if main turned out to be breaking.

Main's `<image-tag>` follows `<version>`, so main's manifest names an image that
is never published. Installing from main means building that image yourself:
the harness's `--build` mode does this (and its default `reuse-local` reuses
that build); its `pull` mode works only on a release tag's checkout.

### Cassini and Zirmeto

The Nextcloud app is being renamed from Cassini to Zirmeto, under a new App
Store id. For a few months both are in the store:

- **Cassini (`gocassini`) is released from `release/0.5` only**, and gets
  fixes only. It ships nothing past the 0.5 line.
- **Main releases Zirmeto (`zirmeto`)** once its manifest carries that id.

The release tooling refuses a `gocassini` version above 0.5, wherever it is
cut: `prepare-release.sh`, the tag check in `publish-exapp-image.yml` and
`release.yml` (`check-tag-branch.sh`), and `release.yml` on a dispatch too.
Until main switches to `zirmeto`, main has no release to cut: `--promote
alpha` on main's `0.6.0-alpha.0` stops there. `./scripts/release-version.sh
app-line <version>` answers whether the manifest's app may release a version.

## Cut a release

One guided command, run on the version's `release/X.Y` branch (see
[Branches](#branches)):

```bash
./scripts/prepare-release.sh --push
```

It previews the pending changes, asks for your choice, confirms, then bumps the
version, folds the changelog, commits, tags `v<version>`, and pushes. It first
fetches origin's tags, and refuses to cut on the wrong branch or on one that is
behind origin:

```text
$ ./scripts/prepare-release.sh --push
Current version: 0.2.0

Pending changes (changelog.d/):
  ### Fixed
  - Recordings that drop mid-call are retried.

  patch  → 0.2.1            backward-compatible fixes only       on release/0.2
  minor  → 0.3.0-alpha.1    new features, no breaking changes    on main
  major  → 1.0.0-alpha.1    breaking changes                     on main

Choose a bump [patch/minor/major] (or a version, q to quit): patch
Preparing release: 0.2.0 -> 0.2.1
Cut v0.2.1 and push it? [y/N] y
```

A stable version needs its [release notes](release-notes.md) first: merged to
main as a draft and backported to `release/X.Y`.

Then approve the `release` deployment in **Actions** (one click) — that signs the
package, creates the GitHub release, and publishes to the App Store.

The repo has GitHub's immutable releases on: once a release is published, its
files and tag are locked, and the tag name can never be reused. The workflow
therefore attaches the files to a draft and publishes it last; a failure before
that leaves a draft you can re-run. A published release missing its files
cannot be repaired: cut the next patch.

**After a release cut on `release/X.Y`, bring it back to main.** The cut folded
the branch's fragments, deleted them and bumped `info.xml`, all on the release
branch. The fixes were cherry-picked from main, so main still holds the same
fragments: left alone, they would be released again in the next minor's notes,
and main would report a version below what shipped. On a branch from main:

```bash
git switch -c chore/sync-0.2.1-to-main origin/main
./scripts/sync-release-to-main.sh --version 0.2.1
git push -u origin chore/sync-0.2.1-to-main   # then open a PR to main
```

It adds the tagged `## [0.2.1]` section to `CHANGELOG.md` in version order,
deletes the fragments that release consumed, replaces main's draft of the
release notes with the published entry, and moves main's version above the
release when needed (see [Main's version](#mains-version)). The site deploys
from main, so the notes appear on nextcloud.zirmeto.talk when this PR merges.
`prepare-release.sh` prints these commands after a cut on a release branch. Once
a stable release publishes, also roll `canary_image` in
`ci/nextcloud-compatibility.json` to the new `<version>@sha256:...` CPU index
digest recorded in `release-evidence.json`.

**Non-interactive** (scripting) — pass the choice; drop `--push` to stay local:

```bash
./scripts/prepare-release.sh --bump patch --push        # 0.2.0        → 0.2.1          (release/0.2)
./scripts/prepare-release.sh --bump minor --push        # 0.2.0        → 0.3.0-alpha.1  (main)
./scripts/prepare-release.sh --promote rc.1 --push      # 0.3.0-beta.1 → 0.3.0-rc.1     (release/0.3)
./scripts/prepare-release.sh --version 0.3.0 --push     # straight to stable
./scripts/release-preview.sh                            # just show what's pending
```

## What happens after the tag

The tag push triggers two workflows automatically:

1. `publish-exapp-image.yml` — builds and pushes the `:<version>` images. A
   release never moves `:latest` (or `:latest-cuda`, `:cuda`): those track
   main's newest build, which staging and the canary pull.
2. `release.yml` — waits for the exact tagged image workflow and its complete
   compatibility evidence. It checks the commit, manifest, policy, required
   baselines and image digests, validates an unsigned package, then offers the
   existing **one approval**. After approval it rechecks image/tag identities,
   signs the package, attaches compatibility evidence and publishes to the store.
   A failed, skipped, cancelled, expired or mismatched result blocks publication.
   Image availability alone does not authorize a release.

So a release is **one command + one approval**. Declining the approval aborts it;
the images still build. You can also re-run `release.yml` from **Actions** on an
existing tag (`publish_appstore=false` = signed GitHub release only, no store).

## The version ladder

```text
X.Y.Z-alpha.1 → X.Y.Z-beta.1 → X.Y.Z-rc.1 → X.Y.Z-rc.2 → X.Y.Z
```

A minor or major bump starts the ladder at `-alpha.1`; advance with
`--promote alpha|beta|rc.1|rc.2|stable` (`alpha` cuts the next alpha:
`alpha.1 → alpha.2`, or `alpha.0 → alpha.1` when main carries the untagged next
version). You can skip stages: `--version 0.3.0` goes
straight to stable, and `rc.1 → stable` is fine (one RC instead of two).
Before the first `--promote beta`, create `release/X.Y` from main and switch to
it. Patches skip the ladder: `--bump patch` goes straight to `X.Y.Z` (see
[Patches and majors](#patches-and-majors)).
Suffixed versions upload as App Store pre-releases automatically.

Zirmeto supports the maintained Nextcloud majors recorded in
[`ci/nextcloud-compatibility.json`](../ci/nextcloud-compatibility.json).
The [generated support table](nextcloud-support-table.md) identifies the exact
minimum and representative tested patches. CI rejects a manifest or generated
table that differs from the inventory. Changes to support happen in a normal PR.
See [compatibility testing](nextcloud-compatibility.md) for qualification and replay.

For a release rehearsal, dispatch `Release` for the intended tag with
`dry_run=true`. It validates evidence and the unsigned package and stops before
signing or publication. Old tags without the evidence format are refused; there
is no automatic legacy bypass. Release assets include `release-evidence.json`,
a readable report, and `release-package.json` binding the final package checksum
to its tested manifest.

## Changelog

Changes are captured per-PR as fragments in
[`changelog.d/`](../changelog.d/README.md), not by editing `CHANGELOG.md`.
`prepare-release.sh` folds them in at release time; a malformed fragment fails
the fold before anything is committed. A release cut on a release branch folds
the branch's copies; `sync-release-to-main.sh` then removes them from main
(see [Cut a release](#cut-a-release)).

That is the developer record. People who run Zirmeto read the **release
notes**, which are curated once per release from the developer record by
following [Writing the release notes](release-notes.md). Release notes are
entries of the public changelog on the site. The GitHub release puts them
first, with every change folded underneath. The App Store package's
`CHANGELOG.md` carries them in place of the developer sections.

**Before a stable release**, draft them from
`./scripts/user-release-notes.sh --sources` on the release branch, merge them
to main as a draft, and backport them.
`prepare-release.sh` refuses a stable version without them; `--no-user-notes`
overrides that. They are optional for prereleases.

## The `release` environment (one-time setup)

**Settings → Environments → `release`**, with **required reviewers** (the
approval gate) and these **environment** secrets:

| Secret | What |
|---|---|
| `ZIRMETO_APP_PRIVATE_KEY` | App Store code-signing private key (PEM) for the `zirmeto` app id. |
| `ZIRMETO_APP_PUBLIC_CRT` | Matching certificate from the App Store (PEM). |
| `APPSTORE_TOKEN` | App Store API token for the `zirmeto` app. |

`APP_PRIVATE_KEY` and `APP_PUBLIC_CRT` hold the `gocassini` key and certificate, used only by the Cassini release line.

`ZIRMETO_APP_PRIVATE_KEY` must match `ZIRMETO_APP_PUBLIC_CRT`, and the cert must be the one
registered for the `zirmeto` app id — otherwise the store rejects the upload.
Never commit these (see [CONTRIBUTING](../CONTRIBUTING.md#secrets)).

> **First real publish:** signing is verified end-to-end, but the live store POST
> isn't yet — do the first one on a throwaway pre-release tag and confirm the
> store returns 200/201.

## Rollback

- **Not pushed yet:** `git tag -d v<version> && git reset --hard HEAD~1`.
- **Pushed a bad tag:** `git push origin :refs/tags/v<version>`, fix, re-tag.
- **App Store:** a published release can't be overwritten — cut the next version.

**Never delete a GHCR image tag while a live App Store release pins it.**
`info.xml` pins `<image-tag>` to `<version>`, so deleting the image breaks
installs for every server the store still serves that release to.

## References

- [Nextcloud release process](https://docs.nextcloud.com/server/latest/developer_manual/app_publishing_maintenance/release_process.html)
  · [code signing](https://docs.nextcloud.com/server/latest/developer_manual/app_publishing_maintenance/code_signing.html)
  · [App Store API](https://nextcloudappstore.readthedocs.io/en/latest/api/restapi.html)
