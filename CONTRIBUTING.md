# Contributing

Zirmeto is developed as a Nextcloud AppAPI ExApp. If your change affects the
ExApp's declared surface — routes, environment variables, or other
`appinfo/info.xml` metadata — update the manifest to match the code in the same
change. Release packaging, version/image-tag bumps, and App Store publishing are
maintainer tasks handled at release time (see [Releases](#releases)).

## Development

- Use `./bin/zirmeto-nc` as the repo entry point.
- Use `docs/exapp-install.md` for production ExApp behavior.
- Use the harness under `harness/` and `sandbox/` only for local validation.

## Translations

The app's words are translated on [Weblate](https://weblate.codemyriad.io/projects/cassini/).
To add or change a string in code, see [docs/translations.md](docs/translations.md).
To help translate, see [Help translate Zirmeto](https://nextcloud.zirmeto.talk/docs/guides/translate).

## Secrets

Do not commit private keys, certificates, CSRs, tokens, `.env` files, app-store
credentials, real meeting recordings, or deployment-specific configuration.

The checked-in harness credentials are deterministic local test values. Treat
them as public and unsuitable for any real deployment.

## Issues

Report bugs and suggest features in GitHub issues, using the templates. Don't
open an issue for a security vulnerability: see [SECURITY.md](SECURITY.md).

## Pull Requests

- **Agree on the approach first.** Before you build a new feature or change how
  something behaves, open an issue (or comment on one) and wait until we agree
  on the approach. Limits, admin settings and privacy are easier to settle
  before the code is written. Small bug fixes can go straight to a pull request.
- **Open a draft while you iterate.** Mark the pull request ready for review
  when it is complete and the checks pass.
- Keep changes scoped to one behavioral or release-readiness concern. Put
  unrelated fixes, clean-ups and formatting changes in their own pull requests.
- **Say if an AI tool helped.** We'd like to know which tool and how you used
  it, in the pull request description or a `Co-Authored-By` line. It isn't
  required, and it doesn't change the review: a good pull request is welcome
  however it was written. You are still responsible for every line, so read and
  test what a tool produced before you submit it.
- Include tests or a clear verification note when changing runtime behavior.
- Add a `changelog.d/` fragment for user-facing changes, install/release
  behavior, app-store metadata, security posture, or operator documentation.
  Do not edit `CHANGELOG.md` directly except during release preparation.
- Never just tighten a settings limit (term counts, lengths, alias bounds,
  retention rules, LLM provider limits). Zirmeto rejects the whole settings file
  when one saved value breaks a limit, so a lower limit turns transcription off
  on every install that saved more. A PR that tightens a limit must make the
  loader trim or drop the offending value, with a log line, instead.

## Checks before you open a pull request

Our CI runs on a pull request from a fork only after a maintainer approves it,
so a simple failure can wait a day to show up. You can see it sooner:

- **Turn on Actions in your fork.** Open your fork's Actions tab and enable
  workflows (GitHub turns them off on new forks). Each push of a branch then
  runs the **Fork checks** workflow on your fork: the lint job and the unit and
  UI tests. It needs no secrets, and runs on your fork's free Actions minutes.
  Open the pull request once it is green. The integration tests run on the pull
  request itself.
- **Run `./scripts/precheck.sh` locally.** It runs gofmt, shellcheck and
  actionlint the way the required lint job does, in a few seconds. It uses
  shellcheck and actionlint from your `PATH`, or from Docker when they are not
  installed. To run it before every push, add `./scripts/precheck.sh || exit 1`
  to `.git/hooks/pre-push`, above the Git LFS lines already there.

The pull request template has a short checklist covering all of the above.

## PR conflict warnings

The PR conflict impact workflow compares each open PR against the other open PRs
targeting its base branch. It comments only when merging the candidate would make
a currently mergeable PR conflict. Pre-existing conflicts are omitted. The bot
updates one comment in place and deletes it when the warning clears.

The simulation assumes **merge commits**. Squash and rebase merges can produce
different results, especially with stacked PRs. Warnings are advisory and cover
Git merge conflicts, not build or test compatibility. PR updates, branch pushes,
and an hourly refresh keep the comments current.

## Releases

Maintainers cut releases with `scripts/prepare-release.sh` and the **Release**
workflow. See [`docs/release.md`](docs/release.md) for the version ladder, the
local release-prep flow, and the App Store publish path.

Open pull requests against `main`, including fixes. Each minor version has a
`release/X.Y` branch that releases are cut from; a fix that should reach a
released version is cherry-picked there after it merges to main (label the PR
`backport release/X.Y`, then run `./scripts/backport.sh <number>`). See
[Branches](docs/release.md#branches).
