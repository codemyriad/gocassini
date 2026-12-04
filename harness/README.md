# Local Talk Test Harness (`harness/`)

This README separates harness setup/configuration from scenario usage.

If you are using Cassini from this repo checkout, start from the repository root
and prefer the product-facing commands:

```bash
./bin/cassini dev ...
```

The scripts in `harness/bin/` are still the underlying lab implementation and
are documented when a flow intentionally calls them directly.

## Quick jump

1. [Choose a harness variant](#1-choose-a-harness-variant)
2. [Configuration model: modes, flags, and environment](#2-configuration-model-modes-flags-and-environment)
3. [Stack lifecycle quickstart](#3-stack-lifecycle-quickstart)
4. [Guide: E2E tests](#4-guide-e2e-tests)
5. [Guide: local installed-ExApp dev mode, Linux only](#5-guide-local-installed-exapp-dev-mode-linux-only)
6. [Guide: remote HTTPS dev setup](#6-guide-remote-https-dev-setup)
7. [Guide: direct operator / HPB-internal debugging](#7-guide-direct-operator--hpb-internal-debugging)
8. [Guide: Talk recording-backend lifecycle proof](#8-guide-talk-recording-backend-lifecycle-proof)
9. [Media and scenario guides](#9-media-and-scenario-guides)
10. [Repository structure and operational reference](#10-repository-structure-and-operational-reference)
11. [Teardown reference](#11-teardown-reference)

Production data: [pull Nextcloud recordings](#95-seeding-published-recordings),
[capture the operator volume](#96-seeding-the-installed-operator-volume), and
[seed both together](#97-seeding-both-production-data-sources).

## Purpose

`harness/` is the reproducible E2E lab for Nextcloud Talk/Spreed testing:

- start/stop a local Talk stack with Docker Compose
- bootstrap Nextcloud, Talk, signaling, TURN, and optional AppAPI/HaRP support
- create rooms quickly
- run player scenarios and recorder roundtrips
- prepare deterministic media inputs for sync validation
- generate meeting-like spoken fixtures for transcription and player validation

All generated media/runtime artifacts stay outside git-tracked source content.
Unless a section says otherwise, commands below are run from the repository root.

Preferred product-facing entry points:

- `./bin/cassini dev stack ...`
- `./bin/cassini dev room create`
- `./bin/cassini dev fixture prepare-showcase`
- `./bin/cassini dev player ...`
- `./bin/cassini dev smoke`

---

## 1. Choose a harness variant

The stack is configured by combining independent dimensions:

- **public/browser mode**: how browsers and bots reach Nextcloud/signaling
- **service topology**: which Docker Compose services start
- **Cassini mode**: whether Cassini is installed as an AppAPI ExApp
- **recording backend**: how Talk's recording backend is wired
- **ExApp image mode**: how an installed ExApp image is provided
- **lifecycle mode**: how existing containers/volumes are handled

Use `stack plan` before expensive bring-up:

```bash
./bin/cassini dev stack plan --services full
```

Common combinations:

| Goal | Public mode | Services | Cassini | Recording backend | Command shape |
|---|---:|---:|---:|---:|---|
| Historical/default local lab | `local-http` | `legacy-default` | `none` | `legacy` | `./bin/cassini dev stack up` |
| Cheap Nextcloud/Talk API checks | `local-http` | `core` | `none` | `none` | `./bin/cassini dev stack up --services core --recording-backend none` |
| AppAPI/HaRP route or install testing, no media | `local-http` | `appapi` | `installed-exapp` or manual | `none` | `./bin/cassini dev stack up --services appapi --cassini installed-exapp --recording-backend none --build` |
| Local WebRTC recorder/player E2E | `local-http` | `full` | `none` | `legacy` | `./bin/cassini dev stack up --services full` |
| Direct standalone operator debugging | `local-http` | `full` | `none` | `direct-operator` | `./bin/cassini dev stack up --services full --recording-backend direct-operator` |
| Linux local installed-ExApp recording dev | `local-http` | `full` | `installed-exapp` | `installed-exapp` | `./bin/cassini dev stack up --services full --cassini installed-exapp --recording-backend installed-exapp --build` |
| Docker Desktop for Mac installed-ExApp dev | `lan-http` | `full` | `installed-exapp` | `installed-exapp` | See [Docker Desktop for Mac](#52-docker-desktop-for-mac) for the required LAN signaling flags. |
| Remote browser / macOS browser through HTTPS proxy | `remote-https` | `full-remote` | optional | matching backend | `./bin/cassini dev stack up --public-mode remote-https --services full-remote ...` |

> **macOS note:** the full local stack works with Docker Desktop 4.34 or newer
> when **Enable host networking** is on and Talk signaling uses the Mac's LAN IP.
> The default Linux bridge-gateway signaling address is not browser-reachable on
> macOS. Follow the [Docker Desktop for Mac guide](#52-docker-desktop-for-mac),
> or use the [remote HTTPS guide](#6-guide-remote-https-dev-setup) when Docker
> Desktop host networking is unavailable.

---

## 2. Configuration model: modes, flags, and environment

### 2.1 Config hierarchy and explicit overrides

For `cassini dev stack`, the hierarchy is:

```text
explicit CLI flag > matching environment variable > default
```

Important details:

- Empty environment values are treated as unset.
- `--build` is shorthand for `--exapp-image-mode build` and overrides the image
  mode from the environment.
- Flags apply only to the `stack` command invocation where they are passed. If a
  later command such as `dev room create` must produce remote/public URLs, export
  the corresponding environment variables too.
- Remote inputs (`public-url`, `public-host`, `media-host`,
  `signaling-public-url`) are explicit. If they are set while public mode remains
  `local-http`, validation fails instead of silently changing modes.
- Passing an explicit non-remote `--public-mode local-http` or `--public-mode
  lan-http` masks ambient remote environment variables for that invocation. This
  keeps local E2E runs deterministic from shells that also contain remote dev
  exports.

Use `plan` to inspect the resolved values before `up`:

```bash
./bin/cassini dev stack plan \
  --public-mode local-http \
  --services full \
  --cassini none \
  --recording-backend legacy
```

### 2.2 Public/browser modes

| Mode | What it does | Typical use |
|---|---|---|
| `local-http` | Default. Nextcloud is exposed as `http://127.0.0.1:28080`; local signaling is exposed on `http://127.0.0.1:28082`. Remote public inputs are rejected unless an explicit non-remote flag masks ambient env. | Local Linux-host E2E, CI, recorder/player harness flows. |
| `lan-http` | Advanced HTTP mode for a trusted LAN/VM address. If `--public-url` is set, it must be `http://...`. It does not render the full remote HTTPS helper path. | Controlled VM/LAN debugging where HTTPS secure-origin browser requirements are not relevant. |
| `remote-https` | Requires an HTTPS public Nextcloud URL/host and a non-loopback media host. Renders remote-safe signaling, Janus, and TURN config. With `--services full-remote`, also starts the Docker-network HTTPS helper used by server-side Talk signaling notifications. | Browser on another machine, especially Mac browser -> Linux harness through Tailscale/HTTPS proxying. |

Remote mode derived values:

- `--public-host` is derived from `--public-url` if omitted.
- `--public-url` is derived as `https://<public-host>` if remote mode has only a
  host.
- `--signaling-public-url` defaults to `https://<public-host>:8443` in remote
  mode.
- `--media-host` must be a non-loopback host/IP. For Tailscale, use the Linux
  host's Tailscale IPv4 address.

### 2.3 Service topology modes

| `--services` value | Compose services | What it is for |
|---|---|---|
| `legacy-default` | Historical behavior. Uses `SPREED_PROFILE` when set; otherwise starts the full media profile. | Backwards compatibility for old scripts and manual lab use. Prefer explicit modes for new flows. |
| `core` | `db`, `nextcloud` | Fast Nextcloud/Talk API checks; no AppAPI/HaRP services and no WebRTC media services. |
| `appapi` | `db`, `nextcloud`, `appapi-harp`, `reverse-proxy` | AppAPI/HaRP install, proxy route, control-panel/viewer checks without Janus/signaling/TURN media. |
| `full` | `db`, `nextcloud`, `appapi-harp`, `reverse-proxy`, `nats`, `janus`, `signaling`, `coturn` | Full local Talk media path for recorder/player E2E and direct operator debugging. |
| `full-remote` | `full` plus `signaling-public-proxy` | Full media path plus remote HTTPS helper for browser access from another machine. Requires `--public-mode remote-https`. |

Validation rules worth remembering:

- `full-remote` requires `remote-https`.
- `direct-operator` and `installed-exapp` recording backends require `full`,
  `full-remote`, or `legacy-default` services because they need media services.
- `--cassini installed-exapp` requires `appapi`, `full`, `full-remote`, or
  `legacy-default`; it is rejected with `core`.

### 2.4 Cassini install modes

| `--cassini` value | Environment | What it does |
|---|---|---|
| `none` | `CASSINI_HARNESS_CASSINI_MODE=none` | Default. The harness configures Nextcloud/Talk but does not install Cassini as an ExApp. Use this for recorder/player E2E and standalone-operator debugging. |
| `installed-exapp` | `CASSINI_HARNESS_CASSINI_MODE=installed-exapp` | Installs/enables AppAPI, configures a HaRP deploy daemon, prepares the Cassini ExApp image, registers `gocassini`, verifies `/api/v1/welcome`, `/operator/status`, and `/viewer/`. |

Installed ExApp setup is opt-in. It also enables the patch/image phases below.

### 2.5 Recording backend modes

| `--recording-backend` value | Environment | What it does |
|---|---|---|
| `legacy` | `CASSINI_HARNESS_RECORDING_BACKEND=legacy` | Default historical mode. In media topologies, Talk recording is pointed at a host/gateway `:4000` recording backend unless `CASSINI_TALK_RECORDING_URL` overrides it. |
| `direct-operator` | `CASSINI_HARNESS_RECORDING_BACKEND=direct-operator` | Explicit standalone-operator mode. Uses the same gateway URL resolution as `legacy`, but makes the intent clear for direct operator debugging. |
| `installed-exapp` | `CASSINI_HARNESS_RECORDING_BACKEND=installed-exapp` | Points Talk recording at the AppAPI proxy route `http://reverse-proxy/index.php/apps/app_api/proxy/gocassini`. Requires `--cassini installed-exapp` and media services. |
| `none` | `CASSINI_HARNESS_RECORDING_BACKEND=none` | Deletes Talk `recording_servers` config and sets Talk call recording to `no`. Use for core/AppAPI-only tests. |

### 2.6 ExApp image modes

| Flag value | Environment | What it does |
|---|---|---|
| `--exapp-image-mode build` or `--build` | `CASSINI_HARNESS_EXAPP_IMAGE_MODE=build` | Builds `deployment/Dockerfile.exapp` as `cassini-exapp:e2e-v3-cpu-gpu`, then tags it as the production image reference from `appinfo/info.xml`. |
| `--exapp-image-mode reuse-local` | `CASSINI_HARNESS_EXAPP_IMAGE_MODE=reuse-local` | Default. Reuses an existing local `cassini-exapp:e2e-v3-cpu-gpu` image and tags it as the production reference. Fails if the local image is missing. |
| `--exapp-image-mode pull` | `CASSINI_HARNESS_EXAPP_IMAGE_MODE=pull` | Leaves the `ghcr.io` image unmapped so AppAPI can pull the image declared by `appinfo/info.xml`. Only works on a release tag's checkout: main's manifest names its development version, which is never published ([Main's version](../docs/release.md#mains-version)), so on main build the image instead. |

### 2.7 Lifecycle modes

`stack up` is non-destructive by default.

| Command/flag | Environment | What it does |
|---|---|---|
| `stack up` | `CASSINI_HARNESS_EXISTING=fail` (default) | Fails if harness containers, volumes, or networks already exist, and prints the safe next command. |
| `stack up --resume` | `CASSINI_HARNESS_EXISTING=resume` | Starts a matching stopped container set, or recreates the resolved containers around data volumes retained by bare `stack down`. Existing stopped containers must match the resolved services. |
| `stack up --reset` | `CASSINI_HARNESS_EXISTING=reset` | Removes and recreates resources for the resolved stack. For installed ExApp mode, AppAPI-spawned ExApp resources are removed first so the network can be deleted. |
| `stack down` | command flag only | Removes compose containers and ExApp containers, keeps data volumes. |
| `stack down --suspend` | command flag only | Stops compose containers but keeps them for `up --resume`. Cannot combine with `--volumes` or `--full`. |
| `stack down --volumes` | command flag only | Removes containers and volumes for the current Compose project. |
| `stack down --full` | command flag only | Removes all harness-owned Compose and installed-ExApp resources, including volumes, across known harness projects. |

`dev stack stop` has been removed; use `dev stack down` or `dev stack down
--suspend`.

### 2.8 Flag / environment reference

| CLI flag | Environment variable | Default | Notes |
|---|---|---:|---|
| `--public-mode local-http|lan-http|remote-https` | `CASSINI_HARNESS_PUBLIC_MODE` | `local-http` | Browser/public access mode. |
| `--public-url URL` | `CASSINI_HARNESS_PUBLIC_URL` | unset | Browser-facing Nextcloud base URL. Required in `lan-http`; required in `remote-https` unless `--public-host` can derive it. |
| `--public-host HOST` | `CASSINI_HARNESS_PUBLIC_HOST` | derived/unset | Bare host, no scheme/path. Derived from `--public-url` when possible. |
| `--media-host HOST_OR_IP` | `CASSINI_HARNESS_MEDIA_HOST` | unset/derived | Advertised to WebRTC media services. Required and non-loopback for `lan-http` media and `remote-https`. |
| `--signaling-public-url URL` | `CASSINI_HARNESS_SIGNALING_PUBLIC_URL` | `https://<public-host>:8443` in remote mode | Browser-facing standalone signaling URL. Required, HTTP, and non-loopback for `lan-http` media; HTTPS in `remote-https`. |
| `--talk-backend-url URL` | `CASSINI_TALK_BACKEND_URL` | derived/unset | Nextcloud URL used by Cassini for Talk callbacks. Required for `lan-http` installed-ExApp recording. |
| `--services VALUE` | `CASSINI_HARNESS_SERVICE_MODE` | `legacy-default` | Preferred service topology flag. |
| `--service-mode VALUE` | `CASSINI_HARNESS_SERVICE_MODE` | `legacy-default` | Alias for `--services`; cannot disagree with `--services`. |
| `--cassini none|installed-exapp` | `CASSINI_HARNESS_CASSINI_MODE` | `none` | Whether stack bring-up installs Cassini as an AppAPI ExApp. |
| `--recording-backend legacy|direct-operator|installed-exapp|none` | `CASSINI_HARNESS_RECORDING_BACKEND` | `legacy` | How Talk's recording backend is configured during bootstrap. |
| `--exapp-image-mode build|reuse-local|pull` | `CASSINI_HARNESS_EXAPP_IMAGE_MODE` | `reuse-local` | Only meaningful with `--cassini installed-exapp`. |
| `--build` | n/a; sets image mode | n/a | Shorthand for image mode `build`; requires `--cassini installed-exapp`. |
| `--storage-mode acl-enabled` | `CASSINI_HARNESS_STORAGE_MODE` | unset | Accepted for existing harness commands. Installed ExApps always use private Files shares. |
| `--debug-skip-storage-scaffold` | `CASSINI_HARNESS_SKIP_STORAGE_SCAFFOLD=1` | off | Build no recordings storage at all. Debug only. See §2.8.1. |
| `stack up --resume` | `CASSINI_HARNESS_EXISTING=resume` | `fail` | Up-only lifecycle behavior. |
| `stack up --reset` | `CASSINI_HARNESS_EXISTING=reset` | `fail` | Up-only lifecycle behavior. |
| `stack up --seed-published DIR` | `CASSINI_HARNESS_SEED_PUBLISHED_DIR` | unset | Import a static meeting pack and give `admin` read access to each recording. Requires an installed ExApp. |
| `stack up --seed-operator DIR` | `CASSINI_HARNESS_SEED_OPERATOR_DIR` | unset | Restore an AppAPI operator volume into a fresh ExApp volume. |
| `stack down --suspend` | n/a | false | Down-only; stop containers but keep them. |
| `stack down --volumes` | n/a | false | Down-only; remove project volumes too. |
| `stack down --full` | n/a | false | Down-only; remove all known harness resources. |

#### 2.8.1 Recording storage

The harness creates a private `CassiniRecordings/meetings` directory owned by
the `cassini` account. The installed ExApp shares each new recording with the
Talk room's Nextcloud participants. `--debug-skip-storage-scaffold` omits the
service account so the app's account setup in Operator › Publish pipeline can
be exercised.

### 2.9 Supporting environment variables without stack flags

| Variable | Default | Purpose |
|---|---:|---|
| `PROJECT_NAME` | `spreedtest` | Docker Compose project name. CI/e2e scripts often set a run-scoped value. |
| `NEXTCLOUD_HOST_PORT` | `28080` | Host port mapped to Nextcloud port 80. Some e2e scripts randomize this to avoid stale-run collisions. |
| `NEXTCLOUD_IMAGE` | `nextcloud:34.0.0` | Local reference default. CI selects digest-pinned baselines from `ci/nextcloud-compatibility.json`; see [compatibility testing](../docs/nextcloud-compatibility.md). |
| `CASSINI_HARNESS_HOST` | `127.0.0.1` or VM route source IP | Host/IP added to Nextcloud trusted domains and used by some play helpers. |
| `SPREED_PROFILE` | derived | Legacy compose profile escape hatch. Explicit `--services` values set it for you. |
| `NEXTCLOUD_URL` | `http://127.0.0.1:${NEXTCLOUD_HOST_PORT}` | Operator/API URL used by harness scripts. |
| `NEXTCLOUD_PUBLIC_URL` | public URL or `NEXTCLOUD_URL` | URL used when `create-room.sh` prints the final call URL. Export remote public values for multi-command remote sessions. |
| `ADMIN_USER` / `ADMIN_PASSWORD` | `admin` / `admin` | Dev-only Nextcloud admin credentials. |
| `BOT_USER` / `BOT_PASSWORD` | `botuser` / generated default | Dev-only player bot credentials. |
| `SIGNALING_SHARED_SECRET` | committed dev value | Shared secret between Talk and standalone signaling. Dev only. |
| `SIGNALING_INTERNAL_SECRET` | committed dev value | Standalone signaling `internalsecret`; must match `CASSINI_TALK_SIGNALING_INTERNAL_SECRET`. Dev only. |
| `TURN_SERVER` / `TURN_SHARED_SECRET` | `127.0.0.1:13479` / committed dev value | TURN configuration. Remote mode derives `TURN_SERVER` from `CASSINI_HARNESS_MEDIA_HOST`. |
| `CASSINI_TALK_RECORDING_URL` | derived | Overrides the URL written into Talk `recording_servers`. |
| `CASSINI_TALK_RECORDING_SECRET` | committed dev value | Talk recording backend HMAC secret. Dev only. |
| `CASSINI_TALK_SIGNALING_INTERNAL_SECRET` | `SIGNALING_INTERNAL_SECRET` | Secret passed to Cassini for HPB-internal signaling auth. |

The committed secrets and passwords are for the dev harness only. Never reuse
them for real Nextcloud, Talk, signaling, TURN, or Cassini deployments.

### 2.10 Plan validation warnings

`dev stack` distinguishes invalid configuration from valid-but-surprising
configuration:

```text
resolve flags + environment
          |
          v
   hard validation
      |        |
 invalid      valid
      |        |
 exit 2        v
 no plan   collect warnings
               |
               +-- plan: validation: ok / warnings list
               `-- up/down: stderr preflight, then run normally
```

Hard validation still rejects contradictory or unsupported modes before a plan
is printed. Warnings do not change the exit code. They call out:

- explicit values that the resolved topology overrides or ignores, such as
  `SPREED_PROFILE`, ExApp image mode, patch mode, and recording backend;
- an installed ExApp bypassed by a legacy/direct recording backend;
- remote media values that cannot serve the selected topology, including
  RFC1918 media IPs that browsers outside the private network cannot reach;
- destructive lifecycle intent from `up --reset`, `down --volumes`, and
  `down --full`.

The default plan has no warnings. Warnings about optional modes fire only when
the corresponding flag or environment variable expresses user intent.

---

## 3. Stack lifecycle quickstart

### 3.1 Inspect, start, create a room, play media

The installed-ExApp path uses Python to read `appinfo/info.xml` before Docker
starts. Use Python 3.12 for the harness rather than an unversioned, moving
`python3`. With direnv, pin the interpreter in the checkout's gitignored
`.envrc`:

```bash
# Install once on macOS when needed: brew install python@3.12
layout_python python3.12
```

After adding or changing the pin, run `direnv allow` (or `direnv reload` for an
already allowed file), then verify that the interpreter and its native Expat
module work:

```bash
python3 --version
python3 -c 'import pyexpat, xml.etree.ElementTree as ET; print(pyexpat.EXPAT_VERSION)'
```

The version should be Python 3.12 and the import must exit successfully. A
virtualenv does not repair native standard-library modules from its underlying
interpreter, so recreate `.direnv/python-3.12` after replacing that interpreter
if the import fails.

```bash
./bin/cassini dev stack plan --services full
./bin/cassini dev stack up --services full
CALL_URL="$(./bin/cassini dev room create --name "Local smoke room" | tail -n1)"
./bin/cassini dev player video --call-url "$CALL_URL" --duration 20
```

One-command smoke test:

```bash
./bin/cassini dev smoke
```

### 3.2 Stack commands

```bash
./bin/cassini dev stack plan     # print resolved config only
./bin/cassini dev stack up       # start/bootstrap the resolved config
./bin/cassini dev stack status   # compose ps + Nextcloud status + last call URL
./bin/cassini dev stack down     # remove containers, keep volumes
./bin/cassini dev stack down --suspend  # stop containers, keep for up --resume
./bin/cassini dev stack down --volumes  # remove current project containers + volumes
./bin/cassini dev stack down --full     # remove all harness-owned resources
```

`stack up` is non-destructive by default. If resources already exist, it fails
with suggested next commands. Use:

```bash
./bin/cassini dev stack up --resume   # stopped containers or retained volumes
./bin/cassini dev stack up --reset    # recreate resolved stack
./bin/cassini dev stack down --full   # complete harness cleanup
```

### 3.3 Direct script equivalents

The `cassini dev` commands call scripts in `harness/bin/`:

- `harness/bin/up.sh`
- `harness/bin/down.sh`
- `harness/bin/status.sh`
- `harness/bin/bootstrap.sh`
- `harness/bin/create-room.sh`
- `harness/bin/smoke.sh`

Prefer the `./bin/cassini dev ...` surface for product-facing docs and for any
flow where stack flags/env resolution matters.

---

## 4. Guide: E2E tests

The E2E scripts that need a local stack now choose explicit stack topology and
sanitize ambient remote environment variables before they source the common
harness code. That means local CI-like tests remain deterministic even from a
shell that also contains `CASSINI_HARNESS_PUBLIC_URL` or other remote exports.

### 4.1 Stack-backed E2E variants

| Script/command | Stack topology | What it validates |
|---|---|---|
| `./bin/cassini dev smoke` | `local-http` + `full` + `cassini none` + `recording legacy` | Quick end-to-end local smoke. Keeps the normal non-destructive guard. |
| `./bin/cassini dev ci-e2e` or `./harness/bin/ci-e2e.sh` | `local-http` + `full` + `cassini none` + `recording legacy` | Baseline full Nextcloud + recorder + player run used by CI. Uses `--reset` and tears down with `--volumes`. |
| `./harness/bin/ci-e2e-mute.sh` | same as baseline | Mute-aware three-player flow; validates multi-player capture via session artifacts and player mute logs. |
| `./harness/bin/ci-e2e-rejoin.sh` | same as baseline | Leave/rejoin flow with two player phases; validates player phases and recorder subscription evidence. |
| `IMAGE_REF=... LOG_DIR=... ./harness/bin/ci-nextcloud-compatibility.sh nc35` | Locked `full` stack + installed ExApp | Real Nextcloud + AppAPI installation, Talk recording, direct Files shares, restart, and browser playback. Use a dedicated Docker host with no retained Cassini fixture; see [the compatibility guide](../docs/nextcloud-compatibility.md). |
| `IMAGE_REF=... ./harness/bin/check-route-refresh.sh` | `local-http` + `core` + `cassini none` + `recording none` | Whether `app_api:app:update` applies a **changed** `<routes>` block to an app that is already installed. Registers with one real route withheld, proves the proxy refuses it, then reads AppAPI's own route rows in Postgres after each update form. |
| `IMAGE_REF=... ./harness/bin/ci-e2e-talk-record-roundtrip.sh` | `local-http` + `full` + `cassini none` + `recording legacy`, then custom operator container | Full Talk record-button roundtrip: Talk recording-backend HMAC -> operator -> recorder -> transcribe -> publish -> transcript check. |
| `IMAGE_REF=... ./harness/bin/ci-e2e-summary-template.sh` | same as the roundtrip, plus the opt-in `fake-llm` compose profile | The roundtrip's phases 1-7 (shared through `harness/bin/lib/talk-roundtrip.sh`) with a custom template saved through `PUT operator/settings/workflows/<id>` and the summary step pointed at it on a fake OpenAI-compatible endpoint (`harness/fake-llm/fake_llm.py`). Asserts the published manifest names that template (id, version, sha256), the endpoint received its prompt, and the published `summary.md` is the endpoint's reply. CI: `E2E summary step runs the configured template (CUDA / GPU)`. `harness/bin/test-fake-llm.sh` tests the fake offline. |
| `./harness/bin/d263-nextcloud-lifecycle.sh` | run after a stack is up | Native Talk recording-backend lifecycle against local Nextcloud/Talk with a fake media worker. Not a full media acceptance test. |

`check-route-refresh.sh` is a measurement rather than a regression test: it
answers one question about AppAPI's behaviour and writes a transcript of every
reading to `$LOG_DIR/verdict.txt`. The answer it produced, with its evidence, is
written up in [`docs/exapp-update-constraints.md`](../docs/exapp-update-constraints.md)
§5a — routes DO refresh on an in-place update, but only when the manifest carries
a new `<version>`. Re-run it when AppAPI's own version moves or when you doubt the
write-up, not on every branch: it wants a Nextcloud stack (on host port `28090`, so
it does not collide with a running one) and a built ExApp image, and it tears its
own stack down on exit.

Baseline local CI run:

```bash
./bin/cassini dev ci-e2e
```

Harness-specific variants:

```bash
./harness/bin/ci-e2e-mute.sh
./harness/bin/ci-e2e-rejoin.sh
./harness/bin/ci-e2e-audio-only-rejoin.sh
./harness/bin/ci-e2e-signaling-resume.sh
```

Both CI entrypoints use bounded retry when creating the temporary Talk room to
handle transient OCS/API bootstrap races in freshly-started local stacks.
`bootstrap.sh` also auto-resolves a container-reachable signaling URL for local
Docker runs (gateway address instead of host-loopback). The recorder publisher
E2E also verifies that `gocassini-remux` can rebuild an artifact-based MKV from
`session.json`.

### 4.2 Artifact-centric scenario assertions

Scenario assertions avoid brittle assumptions about final remux layout:

- `ci-e2e.sh` keeps its explicit video-opt-in control with at least one measured
  A/V pair, then runs a separate default audio-only capture with two distinct
  speaker tones, mute rotations, a microphone added to a video-only publisher,
  and a camera added to an audio-only publisher. Janus admin counters must show
  zero video on every observed subscription and positive audio wherever audio
  is offered; an initial subscription with no audio is a waiting state. Source
  indexes/logs and the MKV must contain no video. The real portable build runs
  with transcription off and no models, and decoded early/late tone landmarks
  must stay within 200ms of the publisher schedule after one shared origin
  shift. Source/published sound placement must agree within 40ms.
- `ci-e2e-audio-only-rejoin.sh` requires accepted audio from the returning
  participant after the phase boundary, with positive RTP checked by the session
  artifact verifier. Both source metadata and final MKV must contain audio and
  zero video. A continuous Janus monitor requires observed audio before and after
  rejoin and rejects video packets or forwarding on every observed subscription.
  Its `*-janus.json` evidence is uploaded by CI. The original rejoin leg opts
  into video explicitly.

  ```text
  Monitor starts -> Publisher phase 1 -> Leave -> Publisher phase 2 -> Stop
       |                                                             |
       +------------ observe audio; reject video throughout ----------+
  ```

  Fast regression controls run with `./harness/bin/test-post-boundary-stream.sh`
  and `python3 ./harness/bin/test-audio-only-rejoin.py`. They reject phase-two-only
  video in output, source tracks, packet streams, and SFU observations; a local
  fake Janus API also exercises the actual monitor across disappearing/rejoining
  subscriptions. These controls need no Docker stack.
- `ci-e2e-signaling-resume.sh` routes the local harness through a TCP proxy,
  interrupts the second recorder's WebSocket once, and requires successful
  signaling-session resume plus the same media/timing gates. The proxy uses a pinned Python container and publishes
  port 28482 by default; `SIGNALING_PROXY_PORT` and `SIGNALING_PROXY_HOST` select
  another free port or Docker-reachable host address. Its evidence records
  event times, never authentication or resume payloads.
- The recorder PR matrix derives the reference and oldest supported baseline
  from `ci/nextcloud-compatibility.json`. CI uploads Janus, timing and resume
  evidence JSON under the `capture-evidence-*` artifacts.

- `ci-e2e-mute.sh` requires at least one final video/audio track, then validates
  multi-player capture via session artifact stream counts and publisher mute
  logs.
- `ci-e2e-rejoin.sh` validates both player phases plus recorder evidence of
  remote session subscription attempts and successful stream capture.
- `ci-e2e-rejoin.sh` does not fail solely on missing final video in a flaky run;
  recorder/subscription evidence and session artifacts are the primary signal.

Default local endpoints for stack-backed tests:

- Nextcloud API: `http://127.0.0.1:28080`
- Signaling server: `http://127.0.0.1:28082`

### 4.3 ExApp image/container checks that do not use the stack bring-up path

These scripts validate the ExApp image or transcription behavior without using
`cassini dev stack up` as their main setup surface:

```bash
IMAGE_REF=ghcr.io/codemyriad/gocassini:<tag> ./harness/bin/ci-smoke-exapp.sh
IMAGE_REF=ghcr.io/codemyriad/gocassini:<tag> ./harness/bin/ci-e2e-exapp.sh
IMAGE_REF=ghcr.io/codemyriad/gocassini:<tag> ./harness/bin/ci-transcribe-smoke-exapp.sh
IMAGE_REF=ghcr.io/codemyriad/gocassini:<tag> ./harness/bin/ci-topics-smoke-exapp.sh
IMAGE_REF=ghcr.io/codemyriad/gocassini:<tag> ./harness/bin/ci-transcribe-short-clip-regression.sh
```

`ci-transcribe-smoke-exapp.sh` checks bundled models and transcript quality in
one run, including actual GPU use for CUDA images. It replaces the separate
transcript-verification runner. It also installs the voice separation model
and, with the network disabled, runs `cassini speakers diarize` on two showcase
voices (`mira.ogg`, `leo.ogg`) mixed onto one participant's track, expecting two
voices. Those two files are in Git LFS: run
`git lfs pull --include="harness/media/processed/showcase-lantern-festival-v1/mira.ogg,harness/media/processed/showcase-lantern-festival-v1/leo.ogg"`
first, or set `CASSINI_SMOKE_DIARIZATION=0` to skip that part.

`ci-topics-smoke-exapp.sh` installs the topic suggestions model
(`embeddinggemma-2-text-int8`, about 290 MB) in the image, so its probe runs on
the image's own ONNX Runtime, then embeds a synthetic meeting, two topic definitions and an unrelated
control text, and checks the files `cassini topics` writes.

Use the stack-backed install/roundtrip tests above when you need Nextcloud,
AppAPI, Talk recording-backend, or WebRTC media coverage.

---

## 5. Guide: local installed-ExApp dev mode

This is the production-shaped local development path: Nextcloud installs Cassini
as a real AppAPI ExApp through HaRP, Talk points its recording backend at the
AppAPI proxy, and the ExApp records through HPB-internal signaling auth.

Supported hosts are Linux with Docker Engine + Compose v2, and macOS with Docker
Desktop 4.34 or newer plus host networking enabled. Installed-ExApp status
verification also requires `jq`; stack startup checks for it before creating
resources. The macOS command differs because one signaling address must be
reachable from both the Nextcloud container and the browser.

### 5.1 Start the full installed-ExApp stack

```bash
./bin/cassini dev stack plan \
  --services full \
  --cassini installed-exapp \
  --recording-backend installed-exapp \
  --build

./bin/cassini dev stack up \
  --services full \
  --cassini installed-exapp \
  --recording-backend installed-exapp \
  --build
```

What happens:

1. The ExApp image is built and tagged using the `<image-tag>` from
   `appinfo/info.xml`.
2. Compose starts Nextcloud, Postgres, reverse proxy, AppAPI HaRP, NATS, Janus,
   standalone signaling, and Coturn.
3. Nextcloud is bootstrapped with Talk, a private `cassini` recording owner,
   trusted domains, signaling, TURN, and Talk recording settings.
4. AppAPI is installed/enabled.
5. The HaRP deploy daemon is registered.
6. Cassini is registered as `gocassini` and route checks are performed.

Cassini records into the private Files directory owned by `cassini` and shares
each meeting with its Talk participants. Nextcloud shares control listing and
playback. See [recording permissions](../docs/exapp-nextcloud-recordings-permissions.md).

If you already have a suitable local ExApp image, omit `--build` and use the
default `reuse-local` mode. If you want AppAPI to pull the manifest image, use
`--exapp-image-mode pull` from a release tag's checkout; main's manifest image
is never published, so on main use `--build`.

### 5.2 Docker Desktop for Mac runbook

The macOS path follows the harness configuration contract:

- The harness does **not** discover or guess the Mac LAN address.
- Supply browser, media, signaling, and ExApp callback addresses explicitly.
- Run `stack plan` first; incomplete or loopback-only LAN media configuration is
  rejected before Docker resources are changed.
- `stack up` verifies the configured signaling URL from the host after the media
  services start and fails instead of leaving Talk stuck on “Connecting”.

The browser keeps the potentially trustworthy loopback origin, while signaling
and media use the explicitly configured Mac LAN address:

```text
Browser ── http://127.0.0.1:28080 ──> Nextcloud container
   │
   └────── http://<MAC_LAN_IP>:28082 ──> Docker Desktop host network
                                                │
Nextcloud container ─────────────────────────────┤
                                                v
                                      signaling -> Janus/TURN

Cassini ExApp ── http://reverse-proxy ──> Nextcloud/Talk callbacks
```

#### Step 1: prepare Docker Desktop and the checkout

1. Install Docker Desktop 4.34 or newer.
2. Open Docker Desktop → **Settings** → **Resources** → **Network**.
3. Enable **Enable host networking**, then apply and restart Docker Desktop.
4. Install Go (`brew install go`); `bin/cassini` builds the CLI on every run.
5. Keep the checkout outside `~/Documents`, or grant Docker access to that
   directory. macOS TCC can otherwise reject Compose bind mounts with
   `operation not permitted`.
6. Allow incoming connections for Docker Desktop if the macOS firewall prompts.

Confirm the command-line prerequisites:

```bash
docker version
docker compose version
go version
```

#### Step 2: choose the configuration

Determine and inspect the LAN address yourself. This shell snippet is a
convenience for the operator; the harness receives only the resulting explicit
value:

```bash
LAN_IF="$(route -n get default | awk '/interface:/ { print $2; exit }')"
LAN_IP="$(ipconfig getifaddr "$LAN_IF")"
test -n "$LAN_IP" || { echo "Could not determine the Mac LAN IP" >&2; exit 1; }
printf 'Using interface %s with LAN IP %s\n' "$LAN_IF" "$LAN_IP"
```

For the full installed-ExApp stack, these inputs are required:

| Purpose | CLI flag | Environment variable | macOS value |
|---|---|---|---|
| Public mode | `--public-mode` | `CASSINI_HARNESS_PUBLIC_MODE` | `lan-http` |
| Browser-facing Nextcloud | `--public-url` | `CASSINI_HARNESS_PUBLIC_URL` | `http://127.0.0.1:28080` |
| WebRTC media address | `--media-host` | `CASSINI_HARNESS_MEDIA_HOST` | the non-loopback `$LAN_IP` |
| Browser-facing signaling | `--signaling-public-url` | `CASSINI_HARNESS_SIGNALING_PUBLIC_URL` | `http://${LAN_IP}:28082` |
| ExApp → Talk callback | `--talk-backend-url` | `CASSINI_TALK_BACKEND_URL` | `http://reverse-proxy` |
| Services | `--services` | `CASSINI_HARNESS_SERVICE_MODE` | `full` |
| Cassini installation | `--cassini` | `CASSINI_HARNESS_CASSINI_MODE` | `installed-exapp` |
| Talk recording backend | `--recording-backend` | `CASSINI_HARNESS_RECORDING_BACKEND` | `installed-exapp` |
| Image handling | `--build` | `CASSINI_HARNESS_EXAPP_IMAGE_MODE` | `build` |

`CASSINI_HARNESS_HOST` is not required for this topology. Leaving it unset keeps
room/player helpers pointed at loopback Nextcloud.

#### Step 3: validate the plan

```bash
./bin/cassini dev stack plan \
  --public-mode lan-http \
  --public-url http://127.0.0.1:28080 \
  --media-host "$LAN_IP" \
  --signaling-public-url "http://${LAN_IP}:28082" \
  --talk-backend-url http://reverse-proxy \
  --services full \
  --cassini installed-exapp \
  --recording-backend installed-exapp \
  --build
```

The plan must end in `validation: ok` and show the selected media host,
signaling URL, and Talk backend URL. Missing values and loopback media or
signaling addresses are hard validation errors.

#### Step 4: start the stack

The same configuration can be passed directly to `stack up`:

```bash
./bin/cassini dev stack up \
  --public-mode lan-http \
  --public-url http://127.0.0.1:28080 \
  --media-host "$LAN_IP" \
  --signaling-public-url "http://${LAN_IP}:28082" \
  --talk-backend-url http://reverse-proxy \
  --services full \
  --cassini installed-exapp \
  --recording-backend installed-exapp \
  --build
```

Startup is non-destructive by default. If matching resources already exist, the
command fails and tells you to choose `--resume` for a previously suspended
stack or for data volumes retained by bare `stack down`. In the retained-volume
case, Compose creates fresh containers from the resolved config and mounts the
existing volumes. Use `--reset` only when removing that data is intended.

Equivalent environment-only configuration is:

```bash
export CASSINI_HARNESS_PUBLIC_MODE=lan-http
export CASSINI_HARNESS_PUBLIC_URL=http://127.0.0.1:28080
export CASSINI_HARNESS_MEDIA_HOST="$LAN_IP"
export CASSINI_HARNESS_SIGNALING_PUBLIC_URL="http://${LAN_IP}:28082"
export CASSINI_TALK_BACKEND_URL=http://reverse-proxy
export CASSINI_HARNESS_SERVICE_MODE=full
export CASSINI_HARNESS_CASSINI_MODE=installed-exapp
export CASSINI_HARNESS_RECORDING_BACKEND=installed-exapp
export CASSINI_HARNESS_EXAPP_IMAGE_MODE=build

./bin/cassini dev stack plan
./bin/cassini dev stack up
```

Explicit CLI flags override these environment variables. Empty environment
values count as unset.

#### Step 5: verify the running stack

`stack up` performs the host signaling reachability check automatically. For an
additional operator check:

```bash
curl -fsS "http://${LAN_IP}:28082/api/v1/welcome"
./bin/cassini dev stack status
open http://127.0.0.1:28080/
```

Log in as `admin` / `admin`, open Talk, and start a call. A healthy single-user
call shows **Call in progress** and **Waiting for others to join**. Nextcloud
remains on loopback HTTP so Chrome can request microphone/camera access without
`--unsafely-treat-insecure-host-as-secure`.

Two independent configuration mistakes otherwise produce the same Talk symptom:

| Signaling address | Nextcloud container | macOS browser |
|---|:---:|:---:|
| `127.0.0.1:28082` | no | yes |
| Docker bridge gateway (for example `172.18.0.1:28082`) | yes | no |
| Mac LAN IP (for example `192.168.1.67:28082`) | yes | yes |

#### Step 6: stop or remove the stack

```bash
# Remove containers while retaining volumes for fresh containers on resume.
./bin/cassini dev stack down
./bin/cassini dev stack up --resume

# Or stop and retain the existing Compose containers for resume.
./bin/cassini dev stack down --suspend
./bin/cassini dev stack up --resume

# Remove all harness-owned containers and volumes, including the ExApp.
./bin/cassini dev stack down --full
```

#### Troubleshooting

| Symptom | Action |
|---|---|
| Plan rejects LAN configuration | Supply every required value from the configuration table; do not substitute loopback for media or signaling. |
| Host signaling preflight fails | Confirm Docker Desktop host networking is enabled, the LAN IP has not changed, the firewall permits Docker, and `curl http://$LAN_IP:28082/api/v1/welcome` works. |
| Bind mount reports `operation not permitted` | Move the checkout outside `~/Documents` or grant Docker Desktop access to the directory. |
| ExApp build times out fetching base-image metadata | Pre-pull the four build images below, then rerun the same command. |
| Python reports `No module named expat`, a missing `_XML_*` symbol, or fails while parsing `appinfo/info.xml` | The selected interpreter's native `pyexpat` extension is incompatible with its runtime Expat library. Pin the harness to Python 3.12, reload direnv, and run the import check below before retrying. |
| Existing resources error | Use `stack status`; choose `--resume`, intentional `--reset`, or `stack down --full` rather than letting the harness guess. |

The Expat failure happens in `harness/bin/lib-exapp-manifest.sh` while
`stack up` reads the ExApp image tag from `appinfo/info.xml`; it occurs before
Compose starts. The final `No module named expat` message does not necessarily
mean the module is absent: `pyexpat` can be present but unable to load because
its compiled symbols do not match the runtime library. Do not work around that
ABI mismatch with `DYLD_LIBRARY_PATH` or an ad-hoc Expat installation. Select a
working Python 3.12 interpreter and rebuild the direnv environment instead:

```bash
# In .envrc:
layout_python python3.12

# In the shell:
direnv allow
rm -rf .direnv/python-3.12  # only needed if the existing environment is stale

direnv reload
python3 -c 'import pyexpat, xml.etree.ElementTree as ET; print(pyexpat.EXPAT_VERSION)'
./bin/cassini dev stack plan
```

Then retry `stack up`. If the first attempt reached Docker despite a different
failure, inspect `stack status` and follow the lifecycle guidance rather than
adding `--reset` automatically.

```bash
docker pull debian:bookworm-slim
docker pull golang:1.25-bookworm
docker pull node:22-bookworm
docker pull node:22-bookworm-slim
```

### 5.3 AppAPI-only local dev

For admin/viewer proxy route work that does not need Janus/signaling/TURN:

```bash
./bin/cassini dev stack up \
  --services appapi \
  --cassini installed-exapp \
  --recording-backend none \
  --build
```

### 5.4 Open and validate

Default users:

- admin: `admin` / `admin`
- standard viewer user created by ExApp install: `alice` / `Tn8mY3qVrJ2x!E2e`

Default URLs:

- Nextcloud: `http://127.0.0.1:28080/`
- Cassini AppAPI proxy: `http://127.0.0.1:28080/index.php/apps/app_api/proxy/gocassini`
- Cassini UI: open the "Cassini" entry in the Nextcloud top bar (admins get the operator surface inside it)

Create a room and play media:

```bash
CALL_URL="$(./bin/cassini dev room create --name "Installed ExApp local dev" | tail -n1)"
./bin/cassini dev player showcase --call-url "$CALL_URL"
```

Private installed-ExApp validation helper for a CUDA-ready stack (requires host
`ffmpeg` and `ffprobe` to inspect the published portable artifact):

```bash
git lfs pull \
  --include="harness/media/processed/showcase-lantern-festival-v1/mira.ivf,harness/media/processed/showcase-lantern-festival-v1/mira.ogg"

./harness/bin/validate-installed-exapp-private-talk.sh \
  --run-count 1 \
  --media-prefix "$PWD/harness/media/processed/showcase-lantern-festival-v1/mira" \
  --duration 30
```

The helper consumes an already-running installed stack. It scaffolds private
Talk users/conversations, drives playback into the admin call, waits for the
new ExApp job, and requires a matching viewer artifact with positive segments
and decoded words. Its default two-run mode additionally verifies that prior
catalog entries remain available. On a GPU-less host, add
`--expect-build-blocked`: the portable-image contract requires a ready Talk run
bundle with non-empty audio, immediate `build/blocked`, no retry timestamp, an
actionable request for the matching `-cuda` image, an untouched build log, and
no published meeting. That path probes container media metadata only; it does
not decode speech.

CI and exact-image local validation use the stack-owning faithful vertical:

```bash
IMAGE_REF=cassini-exapp:local-faithful
FFMPEG_VERSION="$(deployment/ffmpeg/resolve-latest.sh)"
docker build \
  --build-arg "FFMPEG_VERSION=$FFMPEG_VERSION" \
  -f deployment/Dockerfile.exapp \
  -t "$IMAGE_REF" .
CASSINI_EXPECT_GPU_UNAVAILABLE=1 IMAGE_REF="$IMAGE_REF" \
  ./harness/bin/ci-e2e-installed-exapp-talk.sh
```

That script accepts exactly one prebuilt image, tags it for `reuse-local`, lets
AppAPI/HaRP create `nc_app_gocassini`, verifies the installed image ID and
manifest-gated Talk configuration, performs one recording, and treats D-493
teardown/leak checks as part of the pass. Both device modes require the
completed viewer artifact, positive segments, and decoded words; they differ in
which device must have produced them. `CASSINI_EXPECT_GPU_UNAVAILABLE=1` (shown
above) asserts the operator reported `device: cpu` and still transcribed —
the CPU vertical from D-702 — so a runner that quietly has a GPU cannot pass as
that mode. Omit it on a CUDA-ready host to require the GPU device instead.
Neither mode retries a failed recording.

#### D-403 manifest allow-list sensitivity control (negative run)

The same orchestrator runs its own negative control. AppAPI injects only the env
keys the manifest *declares*, so deleting the
`CASSINI_TALK_SIGNALING_INTERNAL_SECRET` `<variable>` from `appinfo/info.xml`
makes the installed operator report the signaling secret unconfigured and fails
the install at route verification — the exact D-403 regression the faithful gate
exists to catch. `make-negative-manifest.py` generates that stripped manifest on
demand (it never ships checked in, so it cannot drift as `<version>` bumps), and
`D453_EXPECT_CONFIG_FAILURE=1` tells the orchestrator to assert the boundary
instead of recording. Because that hook (like `D453_FAIL_AT`) weakens what a
green run proves, the orchestrator refuses it unless `D453_ALLOW_TEST_HOOKS=1`
is also set — a stray value in a CI job env fails loudly instead of silently
turning the required gate into a non-recording pass:

```bash
git lfs pull \
  --include="harness/media/processed/showcase-lantern-festival-v1/mira.ivf,harness/media/processed/showcase-lantern-festival-v1/mira.ogg"

# 1. Generate a manifest identical to appinfo/info.xml minus the signaling secret.
python3 harness/bin/make-negative-manifest.py \
  appinfo/info.xml /tmp/info-no-signaling.xml

# 2. Run the control. It exits 0 when the boundary held (secret unconfigured,
#    no recording), non-zero if the secret leaked in or the install died for an
#    unrelated reason.
IMAGE_REF=cassini-exapp:local-faithful \
CASSINI_EXPECT_GPU_UNAVAILABLE=1 \
D453_EXPECT_CONFIG_FAILURE=1 \
D453_ALLOW_TEST_HOOKS=1 \
D453_MANIFEST_PATH=/tmp/info-no-signaling.xml \
LOG_DIR=/tmp/d403-control \
  ./harness/bin/ci-e2e-installed-exapp-talk.sh

# 3. Read the machine-checkable verdict from the retained evidence.
jq '.result, .control' /tmp/d403-control/summary.json
# result           => "sensitivity-control-passed"
# control.signaling_internal_secret_configured => false   (the Done-when)
# control.recording_performed                  => false   (a fact about the run)
# control.branch                               => "stack-verification"
```

On stack-up failure the ExApp container is still installed and serving through
the AppAPI proxy, so the control probes `/operator/status` directly and asserts
the parsed value: `signaling_internal_secret_configured == false` *and*
`secret_configured == true`. The second half is differential — it proves the
*only* difference is the missing declaration, not a wholesale env-injection
failure. The offline generator contract test runs on every PR with no Docker:

```bash
./harness/bin/test-negative-manifest.sh
```

In CI this control is a `workflow_dispatch`-only job in
`publish-exapp-image.yml`, **"D-403 manifest allow-list sensitivity control
(CPU)"** — distinct from the required per-PR "Faithful installed ExApp Talk
artifact (CPU)" gate. Trigger it from the Actions tab ("Run workflow"). The
cheap always-on tiers are `test-negative-manifest.sh` (ci.yml contracts) and the
required-fields marker lint in the image workflow's `prepare` job that fails per-PR if either
Talk secret `<variable>` disappears from `appinfo/info.xml`.

---

## 6. Guide: remote HTTPS dev setup

Use this when the harness runs on a Linux Docker host but the browser is on
another machine, for example a Mac. The browser reaches Nextcloud and signaling
through trusted HTTPS proxying (Tailscale Serve is the common path), while media
services advertise the Linux host's reachable Tailnet/LAN IP.

### 6.1 Prerequisites

On the Linux harness host:

- Docker Engine + Docker Compose v2
- `tailscale` logged in, if using Tailscale Serve
- `jq` for the snippets below
- firewall/Tailnet policy that allows the browser to reach WebRTC media ports on
  the Linux host (`13479` for TURN plus the Janus/Coturn ranges rendered in the
  config, currently Janus RTP `20000-20100` and Coturn relay `49160-49200`)

### 6.2 Export remote environment for multi-command workflows

Flags are enough for a single `stack up`, but later commands such as `room
create` need the same public URL to print browser-safe call URLs. Export the
remote values once:

```bash
TS_FQDN="$(tailscale status --self --json | jq -r '.Self.DNSName | sub("\\.$"; "")')"
TS_IP="$(tailscale ip -4)"

export CASSINI_HARNESS_PUBLIC_MODE=remote-https
export CASSINI_HARNESS_PUBLIC_URL="https://${TS_FQDN}"
export CASSINI_HARNESS_PUBLIC_HOST="${TS_FQDN}"
export CASSINI_HARNESS_MEDIA_HOST="${TS_IP}"
export CASSINI_HARNESS_SIGNALING_PUBLIC_URL="https://${TS_FQDN}:8443"
```

### 6.3 Start HTTPS proxying

With Tailscale Serve:

```bash
sudo tailscale serve --bg --https=443 http://127.0.0.1:28080
sudo tailscale serve --bg --https=8443 http://127.0.0.1:28082
```

The browser uses:

- Nextcloud: `https://$TS_FQDN/`
- Talk signaling: `https://$TS_FQDN:8443`

### 6.4 Start the remote-safe full stack

Base remote browser harness:

```bash
./bin/cassini dev stack plan --services full-remote
./bin/cassini dev stack up --services full-remote --reset
```

Remote installed-ExApp harness:

```bash
./bin/cassini dev stack up \
  --services full-remote \
  --cassini installed-exapp \
  --recording-backend installed-exapp \
  --build \
  --reset
```

Equivalent flag-only shape, useful in scripts that do not export environment:

```bash
./bin/cassini dev stack up \
  --public-mode remote-https \
  --public-url "https://${TS_FQDN}" \
  --public-host "${TS_FQDN}" \
  --media-host "${TS_IP}" \
  --signaling-public-url "https://${TS_FQDN}:8443" \
  --services full-remote \
  --reset
```

Remote mode renders:

- signaling backend allowlist entries for local, host, and public Nextcloud URLs
- Janus `nat_1_1_mapping` using `CASSINI_HARNESS_MEDIA_HOST`
- Coturn `external-ip` / `relay-ip` using `CASSINI_HARNESS_MEDIA_HOST`
- a Docker-network HTTPS helper (`signaling-public-proxy`) for Nextcloud's
  server-side HPB notification checks on hosts where containers cannot hairpin
  to host ports

The browser still connects to the real host signaling service through the HTTPS
proxy (`https://$TS_FQDN:8443`).

### 6.5 Create a room and use it from the remote browser

Because the remote public environment is exported, `create-room` prints the
HTTPS URL:

```bash
CALL_URL="$(./bin/cassini dev room create --name "Remote HTTPS smoke" | tail -n1)"
echo "$CALL_URL"
```

Open the URL in the remote browser, or stream a synthetic participant:

```bash
./bin/cassini dev player showcase --call-url "$CALL_URL"
```

### 6.6 Remote troubleshooting

- Run `./bin/cassini dev stack plan --services full-remote` and confirm
  `public.mode` is `remote-https`, `public.url` is HTTPS, and `media_host` is not
  loopback.
- If remote env vars are set but you want a local run, pass explicit
  `--public-mode local-http`; the CLI masks ambient remote values for that one
  invocation.
- If room creation fails server-side even though browser proxying works, inspect
  the `signaling-public-proxy` service; it exists to satisfy Nextcloud/Talk's
  server-side HPB notification probes inside the Docker network.
- If users join but no media flows, check the host firewall/Tailscale ACLs for
  the TURN and Janus media ports listed above.

---

## 7. Guide: direct operator / HPB-internal debugging

For direct recorder/operator debugging without installing Cassini as an ExApp:

```bash
./bin/cassini dev stack up \
  --services full \
  --cassini none \
  --recording-backend direct-operator
```

Talk recording will be configured to reach a standalone recording backend on the
host/gateway (port `4000` by default, unless `CASSINI_TALK_RECORDING_URL` is set).

### D-283 internal HPB proof

The harness carries a standalone signaling `internalsecret` in:

- `harness/config/signaling.conf`
- `harness/bin/lib/stack-env.sh` as `SIGNALING_INTERNAL_SECRET`

If you change signaling config or the secret, restart the `signaling` service
before running the proof path.

Minimal proof flow from the repo root:

```bash
source harness/bin/common.sh
harness_stack_env_resolve

./bin/cassini dev stack up --services full --recording-backend legacy --reset
CALL_URL="$(./bin/cassini dev room create --name "D-283 internal proof" | tail -n1)"
./bin/cassini dev player video --call-url "$CALL_URL" --duration 20 &
PLAYER_PID=$!

CASSINI_TALK_RECORDING_SECRET="$CASSINI_TALK_RECORDING_SECRET" \
CASSINI_TALK_SIGNALING_INTERNAL_SECRET="$SIGNALING_INTERNAL_SECRET" \
./bin/cassini record --call "$CALL_URL" --duration 15 --out /tmp/d283-internal.run

wait "$PLAYER_PID"
```

Notes:

- `cassini record` defaults to `hpb-internal` mode for Talk recordings.
- Use `--talk-auth-mode guest-participant` only when intentionally testing the
  legacy fallback path.
- If the run ends with `no remuxable streams`, treat that as a media-routing /
  runtime acceptance issue, not necessarily an auth/bootstrap failure.

Focused debug checklist for internal-mode failures:

1. confirm `CASSINI_TALK_RECORDING_SECRET` is set
2. confirm `CASSINI_TALK_SIGNALING_INTERNAL_SECRET` matches signaling
   `internalsecret`
3. confirm Talk signaling settings advertise a reachable standalone signaling URL
   for both Nextcloud and the recorder
4. if `hello` fails with `invalid_client_type`, the signaling server did not pick
   up `internalsecret`
5. if `hello` fails with `invalid_token` / `auth_failed`, the internal secret
   does not match
6. if join succeeds but no streams arrive, inspect the room `join` / participants
   events, subscriber creation, and `requestoffer` seam

---

## 8. Guide: Talk recording-backend lifecycle proof

Use `harness/bin/d263-nextcloud-lifecycle.sh` to test the native Talk
recording-backend lifecycle against a real local Nextcloud/Talk stack without
requiring real browser media capture.

The script:

- starts a temporary `cassini-operator` on port `14000`
- configures Talk's recording backend to call that operator
- creates and activates a Talk room
- starts recording through Nextcloud's Talk recording API
- uses a fake `cassini` executable only for the media worker
- stops recording through Nextcloud's Talk recording API
- waits for the operator job to reach `done/succeeded`

Run it after a harness stack is up:

```bash
./bin/cassini dev stack up --services full --recording-backend direct-operator
./harness/bin/d263-nextcloud-lifecycle.sh
```

Useful overrides:

```bash
OPERATOR_PORT=14001 ./harness/bin/d263-nextcloud-lifecycle.sh
KEEP_RUNTIME=1 ./harness/bin/d263-nextcloud-lifecycle.sh
CASSINI_OPERATOR_BIN=/abs/path/to/cassini-operator ./harness/bin/d263-nextcloud-lifecycle.sh
```

This is not the full media acceptance test. It validates the Nextcloud/Talk
start/stop/backend lifecycle and operator pipeline handoff. Browser media,
HPB/WebRTC packet capture, remux, and Cassini viewer playback belong to the
manual full-media path or the full E2E roundtrip scripts.

---

## 9. Media and scenario guides

### 9.1 Showcase meeting

The preferred demo and cleanup-evaluation sample is the showcase meeting:

```bash
./bin/cassini dev fixture prepare-showcase
CALL_URL="$(./bin/cassini dev room create --name "Lantern Festival Demo" | tail -n1)"
./bin/cassini dev player showcase --call-url "$CALL_URL"
```

That showcase scenario is synthetic, but it is written more like a real meeting
and is the better sample for judging transcript cleanup quality.

Who is audible: by default the player (the Go rotator behind every
`stream-video.sh` based flow) lets one participant send audio at a time and
hands that turn to the next participant every 5 seconds (`ROTATE_SECONDS`).
The others stay in the call but send no audio packets. That exercises mute
handling, but it cuts a scripted meeting into five-second windows, so most of
each speaker's lines never reach the recording. To play the meeting as written,
with every participant audible together, pass `--all-audible` or set
`ROTATOR_ALL_AUDIBLE=1`:

```bash
./bin/cassini dev player showcase --call-url "$CALL_URL" --all-audible
ROTATOR_ALL_AUDIBLE=1 ./harness/bin/stream-video.sh --call-url "$CALL_URL" --users 3
```

Expect people talking over each other when the showcase plays this way. Its
start times were written against guessed line lengths, and the synthesized
voices (Kokoro, a local text-to-speech engine) speak more slowly: the fixture
holds 234 s of speech in a 182 s meeting, and 33 of its 36 speaker changes
start before the previous line has ended, by up to 4.5 s. Each participant's
own track is clean, so per-speaker transcription is unaffected.

Guest bots also tell every in-call session their name with the same
`nickChanged` signaling message Talk's web client sends, so the recorder can
label a guest who joins at the moment the recording starts. Nextcloud's own
announcement of that name is sent before the guest's signaling session exists,
and the signaling server drops it.

Roundtrip it end to end with the synthetic meeting roundtrip script by pointing
at a real Talk room:

```bash
./harness/bin/roundtrip-synthetic-meeting.sh \
  --scenario ./harness/scenarios/showcase-lantern-festival.v1.json \
  --output-dir ./harness/media/processed/showcase-lantern-festival-v1 \
  --call-url "https://cloud.example.com/call/<ROOM_TOKEN>"
```

### 9.2 Harness synthetic fixture

The original synthetic fixture remains useful for harness coverage. It gives us:

- spoken language instead of synthetic sine audio
- stable participant names and join delays
- overlaps, abbreviations, dates, filenames, and code terms
- a repeatable reference transcript for transcriber tuning

Recommended local setup:

```bash
uv run --python 3.12 --with-requirements harness/requirements-tts.txt python --version
```

The wrappers default to `uv run --python 3.12`, so they can provision a
compatible interpreter on demand. The realistic backend uses `kokoro-onnx`
under the hood and caches its model files on first run under
`$XDG_CACHE_HOME/gocassini/kokoro-onnx` or `~/.cache/gocassini/kokoro-onnx`.

Override the Python version if needed:

```bash
UV_PYTHON=3.12 ./harness/bin/prepare-synthetic-meeting.sh
```

Force a specific preinstalled interpreter:

```bash
PYTHON_BIN=/path/to/python3.12 ./harness/bin/prepare-synthetic-meeting.sh
```

Generate the default fixture only:

```bash
./harness/bin/prepare-synthetic-meeting.sh
```

This writes a scenario-driven generated media set under
`harness/media/processed/synthetic-pied-piper-v1/`, including:

- one media prefix per participant (`.mp4`, `.ivf`, `.ogg`)
- `manifest.json`
- `reference.txt`

The tracked inputs for this flow live in `harness/scenarios/` plus the generator
scripts; the rendered media stays gitignored.

The current default scenario is intentionally still harness-oriented. It is good
for repeatable timing, joins, and transcript plumbing, but it is not the best
demo or cleanup-evaluation sample.

Play it into a room:

```bash
CALL_URL="$(./bin/cassini dev room create --name "Synthetic Pied Piper Review" | tail -n1)"
./harness/bin/stream-synthetic-meeting.sh --call-url "$CALL_URL"
```

The current default scenario is a six-person Pied Piper review. The player uses
the scenario join delays both for room entry and media timeline alignment, so
late-join playback lands on the intended absolute meeting time instead of being
delayed twice.

Run the full cloud/local roundtrip in one command:

```bash
./harness/bin/roundtrip-synthetic-meeting.sh \
  --call-url "https://cloud.example.com/call/<ROOM_TOKEN>"
```

That flow will:

- generate or reuse the synthetic meeting media
- publish it into the real Talk room
- record the meeting into one MKV with the actual Go recorder
- run `cassini-publisher/bin/process-meeting.sh --bundle-viewer`
- leave you with `meeting.webm`, `transcript.words.v1.json`, `captions.vtt`,
  `manifest.json`, and a static viewer bundle rooted at `index.html` with
  `catalog.json` plus `meetings/<meeting-id>/...` artifact files

If you want to test the plumbing without installing the TTS model yet:

```bash
./harness/bin/prepare-synthetic-meeting.sh --backend mock --force
```

That mock path uses only the lightweight core requirements, so it stays fast
even when the full Kokoro stack is not installed yet.

### 9.3 Three-stream sync test (Go)

The three-stream test uses full-length songs with alignment by start-delay
padding, not trimming:

- `Giulia 2:09 == Vibrazioni 2:16`
- `Giulia 0:42 == Frankie 0:44`

`prepare-youtube-set.sh` pipeline:

1. download sources with `uvx yt-dlp` (skips download if file already exists)
2. render aligned full-length MP4 files
3. transcode aligned files to WebRTC-friendly VP8/Opus files (`.ivf` + `.ogg`)

Then `stream-three-songs.sh` starts three players with staggered joins and
rotates audio audibility every five seconds by muting at sender packet emission
time, so muted tracks stop sending RTP audio packets.

Default display names:

- `Le Vibrazioni - Giulia`
- `Elio e le Storie Tese - Spalman`
- `Frankie Hi-NRG MC - Chiedi Chiedi`

Start a local room and stream:

```bash
./bin/cassini dev stack up --services full
CALL_URL="$(./bin/cassini dev room create --name "3-song room" | tail -n1)"
./bin/cassini dev player three-songs --call-url "$CALL_URL"
```

Join delay override:

```bash
./harness/bin/stream-three-songs.sh \
  --call-url "$CALL_URL" \
  --join-delay-giulia 4 \
  --join-delay-vibrazioni 6 \
  --join-delay-frankie 11
```

Audio-ready override, useful when aligned media includes initial silence padding:

```bash
./harness/bin/stream-three-songs.sh \
  --call-url "$CALL_URL" \
  --audio-ready-after-giulia 7 \
  --audio-ready-after-vibrazioni 0 \
  --audio-ready-after-frankie 5
```

Custom labels:

```bash
./harness/bin/stream-three-songs.sh \
  --call-url "$CALL_URL" \
  --name-spalman "Elio e le Storie Tese - Spalman"
```

Prep only:

```bash
./harness/bin/prepare-youtube-set.sh
./harness/bin/prepare-youtube-set.sh --force
```

Cloud room test:

```bash
./harness/bin/stream-three-songs.sh \
  --call-url "https://cloud.example.com/call/<ROOM_TOKEN>" \
  --skip-prepare
```

Continuous retry loop for on/off manual validation windows:

```bash
./harness/bin/stream-three-songs-until.sh \
  --call-url "https://cloud.example.com/call/<ROOM_TOKEN>" \
  --until "08:00" \
  --skip-prepare
```

You can also pass an absolute stop time:

```bash
./harness/bin/stream-three-songs-until.sh \
  --call-url "https://cloud.example.com/call/<ROOM_TOKEN>" \
  --until "2026-03-03 08:00" \
  --skip-prepare
```

Recorder + capture in one command:

```bash
CALL_URL="$(./bin/cassini dev room create --name "3-song-recorded" | tail -n1)"
./harness/bin/record-three-songs.sh \
  --call-url "$CALL_URL" \
  --duration 180 \
  --skip-prepare \
  --output /tmp/three-songs.mkv
```

This generates:

- raw recorder output MKV (`/tmp/three-songs.mkv`)
- legacy JSON sidecar report (`/tmp/three-songs.mkv.json`), which the sync and
  session-artifact checks consume
- session artifact directory under `/tmp/sessions/<meeting_id>/`
- sync validation output (`verify-sync-from-report.sh`, auto-run unless
  `--skip-sync-check`; a missing report or fewer than 2 composed sessions fails
  the run instead of silently skipping)
- recorder/player logs (`/tmp/three-songs.mkv.recorder.log`,
  `/tmp/three-songs.mkv.publisher.log`)

The MKV is the primary meeting artifact and carries Cassini metadata inside the
container itself. When driving the recorder directly, add `--write-report` if
you want the legacy external JSON sidecar for debug/export workflows. If you
explicitly need a separate compatibility archive path, pass
`--archive-output /tmp/three-songs.csr`.

Run sync validation manually:

```bash
# requires the legacy sidecar; run recorder with --write-report first
./harness/bin/verify-sync-from-report.sh \
  --recording /tmp/three-songs.mkv \
  --report /tmp/three-songs.mkv.json \
  --tolerance 0.35
```

### 9.4 Basic media preparation

Small local sample media assets are generated by:

```bash
./harness/bin/prepare-media.sh
```

The basic player flow uses those sample assets:

```bash
CALL_URL="$(./bin/cassini dev room create --name "Basic video room" | tail -n1)"
./bin/cassini dev player video --call-url "$CALL_URL" --duration 20
```

---

### 9.5 Seeding published recordings

The production data comes from two places: published recordings in Nextcloud
Files and processing history/artifacts in the operator volume. Use the CLI pull
below for Files; capture the operator volume separately in section 9.6. Copying
only the operator volume does not retrieve recordings stored in Nextcloud Files.

Run local commands from the repo root with the [development prerequisites](../docs/quick-start.md)
installed (`./bin/cassini` builds the Go CLI). Seeding requires Docker Compose,
Python 3, and local `ffprobe`; `--annotations current` also requires `ffmpeg`.
Use a Nextcloud app password for an account that can read the required recordings
(see [authentication](../docs/agent-meeting-access.md)). The pull only exports
that account's readable meetings, not every user's Files or the Nextcloud database.

In a local **Bash** shell, set the production connection and preview the transfer:

```bash
umask 077
mkdir -p harness/runtime/seed/prod
export CASSINI_NC_URL="https://cloud.example.com"
export CASSINI_NC_USER="your-production-user"
read -r -s -p 'Nextcloud app password: ' CASSINI_NC_APP_PASSWORD
printf '\n'
export CASSINI_NC_APP_PASSWORD
./bin/cassini dev meetings pull --out harness/runtime/seed/prod --dry-run
./bin/cassini dev meetings pull --out harness/runtime/seed/prod --annotations current
unset CASSINI_NC_APP_PASSWORD CASSINI_NC_URL CASSINI_NC_USER
```

Replace the example URL and username. Use `--room`, `--from`, `--to`, or
`--limit` on both pull commands to narrow the selection. For delivered-file
annotations only (or a server without the annotations API), omit
`--annotations current`. Re-run a failed pull with the same connection, output,
filters, and annotation policy before seeding.

Keep the resulting layout intact:

```text
harness/runtime/seed/prod/
  catalog.json
  seed-manifest.json
  meetings/
    <id>.opus
```

`harness/runtime/` is gitignored; both this pack and the operator snapshot below
contain confidential production data and should stay out of commits and shared
artifacts. Use separate directories for different captures.

New pulls write a `cassini.seed.pack.v2` manifest with SHA-256
hashes, remote ETags, selection/completeness information, and the annotation
policy. Resume skips a recording only when its strong ETag and local hash match;
servers without ETags are downloaded again. A failed/partial v2 pull must be
resumed before seeding. Existing v1 and catalog-only packs remain supported.

By default, `--annotations embedded` exports the marks already in the delivered
recording. Use `--annotations current` to read the authenticated annotations API
and embed its accepted document into the local recording, including edits still
waiting to synchronize on the server. This requires local FFmpeg/ffprobe and a
server with the annotation API. It preserves IDs, revisions, and attribution;
it does not copy edit history or write to the source server. The export is a
per-meeting snapshot, not a transaction across the entire source archive.

To import it into a local installed ExApp stack:

```bash
./bin/cassini dev stack up --cassini installed-exapp \
  --seed-published harness/runtime/seed/prod
```

Before building images or changing containers, the harness validates the
manifest, `catalog.json`, and every referenced portable `.opus` with local
`ffprobe`. It then copies the
recordings into the private `cassini/CassiniRecordings/meetings` directory, scans
them into Nextcloud Files, and creates a read-only share for `admin` on each
file. No other recipient is inferred from the source pack. Production account
names in the original meeting are not assumed to exist locally.

```text
pack files -> Nextcloud Files -> destination file IDs + admin read shares
                                      |
catalog metadata --------------------> meetings.sqlite3
                                       + room_names (durable local names)
recording transcripts ---------------> search.sqlite3 (rebuild)
recording annotations --------------> annotations.sqlite3 (import)
```

Reusing the same pack skips files with identical bytes and existing `admin`
shares. A filename collision with different bytes stops the import. The
operator imports catalog metadata using destination file IDs, preserving room
names and other catalog-only fields. Search and annotation backfills must finish
without read/index errors; recordings with no transcript are reported explicitly
as outside search coverage. Startup verifies the complete admin listing
against the catalog, including metadata. Keep the pack out of version control.

Room names use an additional lookup in `meetings.sqlite3`. Published-pack imports
ignore source-local `roomDisplayName` projections and register missing mappings
from original `roomId`/`roomName`; existing destination names win. The room ID is
preserved without deriving it again from this installation's pepper.

Operator-volume seeding preserves that lookup and runs
`cassini-operator clear-meeting-metadata` offline to discard only source-bound
Nextcloud file IDs. It requires an image containing that command. Never remove
the whole meetings database to rebuild the index: it now contains user edits.
Stop the operator before copying/restoring SQLite files and retain a coherent
database/WAL backup. Reverting to an older image also requires its pre-upgrade
database backup because the old opener deletes unknown database versions.

### 9.6 Seeding the installed operator volume

Capture the **entire persistent-volume root** from the Docker host running the
production ExApp (which may differ from the Nextcloud host). The standard mount
is `/nc_app_gocassini_data`; confirm it before copying:

```bash
# On the production Docker host; adjust the container name if necessary.
docker inspect nc_app_gocassini --format '{{range .Mounts}}{{println .Destination .Source}}{{end}}'
```

The required local shape is `nc_app_gocassini_data/operator/jobs/` plus a nonempty
`nc_app_gocassini_data/operator/jobs.sqlite3`. Keep all per-attempt directories
under `jobs/`, including raw media, intermediate outputs, and logs. Also retain
other volume contents: annotation databases, any SQLite `-wal`/`-shm` sidecars,
settings, models, and any legacy `site/` directory. Do not copy
only the SQLite DB, only the job folders, or substitute a Nextcloud data-directory
backup. For overridden storage paths, consult [persistent storage](../docs/exapp-install.md#persistent-storage)
and assemble the expected layout from the actual durable paths.

For a consistent manual capture, arrange a maintenance window with no active
recordings or processing and wait for annotation synchronization to finish.
The following **production-host Bash** example stops Cassini during the copy;
Nextcloud itself stays running. It uses a new directory for each capture and
restarts the container even if the copy fails:

```bash
set -euo pipefail
umask 077
snapshot_dir="$(mktemp -d "$HOME/cassini-operator-snapshot.XXXXXX")"
mkdir "$snapshot_dir/nc_app_gocassini_data"
trap 'docker start nc_app_gocassini >/dev/null' EXIT
docker stop nc_app_gocassini >/dev/null
docker cp nc_app_gocassini:/nc_app_gocassini_data/. \
  "$snapshot_dir/nc_app_gocassini_data/"
docker start nc_app_gocassini >/dev/null
trap - EXIT
printf 'Snapshot directory: %s\n' "$snapshot_dir"
```

Use an account with Docker access. Copy the printed snapshot to the development
machine, replacing the example SSH host and absolute remote path below. Run this
from the **local repo root**, using a fresh destination:

```bash
umask 077
mkdir -p harness/runtime/seed/operator-prod
scp -r operator@production-docker-host:/absolute/snapshot/path/nc_app_gocassini_data \
  harness/runtime/seed/operator-prod/
```

The seed argument is the extracted volume root, **not** its `operator/` child or
its parent snapshot directory:

```text
harness/runtime/seed/operator-prod/nc_app_gocassini_data/
  operator/
    jobs.sqlite3
    jobs/
    annotations.sqlite3    # if present
    ...                    # remaining volume contents and SQLite sidecars
  site/                    # if present
```

`--seed-operator` copies an AppAPI persistent-volume root containing
`operator/jobs/` and `operator/jobs.sqlite3` into a fresh installed ExApp volume. The harness checks the
source before startup and bind-mounts it read-only for the copy. It refuses
`--resume`, since a seed belongs to a fresh volume.

```bash
./bin/cassini dev stack up --cassini installed-exapp \
  --seed-operator /absolute/path/to/nc_app_gocassini_data
```

Keep enough free Docker storage for the copied volume and new recordings.

Capture the source volume while its operator is stopped, or use a consistent
snapshot/SQLite backup process. Include SQLite WAL files when present; copying
only the main database can omit committed data. Preflight checks integrity and
annotation schema compatibility on temporary copies, leaving the seed untouched.
These checks cannot establish that an arbitrary live filesystem copy was atomic.

When both seed flags are supplied, the meeting pack supplies recordings,
metadata, and annotations; the operator snapshot supplies processing history.
Source search and meeting-metadata indexes are discarded in the destination.
The destination annotation store is also rebuilt from the pack in this combined
mode. Preflight rejects a source snapshot with pending annotation edits: first
export those using `--annotations current` and capture a synchronized snapshot.
An operator-only restore retains its durable annotation database. Source
Nextcloud file IDs and shares are never portable, and importing an operator
volume alone does not populate Nextcloud Files.

### 9.7 Seeding both production data sources

After pulling Files and capturing a synchronized operator snapshot, validate
both locally without starting containers:

```bash
python3 harness/bin/validate-seeds.py \
  --published harness/runtime/seed/prod \
  --operator harness/runtime/seed/operator-prod/nc_app_gocassini_data
```

Then start a fresh installed ExApp with both seeds:

```bash
./bin/cassini dev stack up --cassini installed-exapp --build \
  --seed-published harness/runtime/seed/prod \
  --seed-operator harness/runtime/seed/operator-prod/nc_app_gocassini_data
./bin/cassini dev stack status
```

`--build` builds the local ExApp image; omit it if the expected local image
already exists. Do not use `--resume` for an operator restore. If replacing an
existing local lab, first use the [teardown reference](#11-teardown-reference)
to remove its volumes; that discards the lab's current data. Keep the source
seed directories for subsequent fresh runs.

Startup restores the operator volume first, then imports the published pack and
rebuilds destination indexes. Check that preflight and the published-seed admin
listing verification succeed. Open `http://127.0.0.1:28080/` (or your configured
harness URL), log in as `admin` / `admin` with default credentials, and check the
Cassini recordings and Operator job history. Imported recordings have local
read-only shares for `admin`; original production shares and users are not
recreated. Use locally recorded meetings for permission tests.

If validation reports an incomplete pack, repeat the pull. If it reports pending
annotation edits in the operator snapshot, export with `--annotations current`,
let production synchronization finish, and capture a new operator snapshot.
Do not delete source database rows or the manifest to bypass these checks.

## 10. Repository structure and operational reference

### 10.1 Structure

- `compose.yml`: local stack (Nextcloud + Postgres + optional AppAPI and full
  WebRTC services)
- `config/`: signaling, Janus, and Coturn config used by `compose.yml`
- `runtime/generated/`: rendered remote/full-profile config generated at stack
  bring-up time
- `bin/`: operator scripts
  - `up.sh`, `down.sh`, `status.sh`: stack lifecycle
  - `bootstrap.sh`: Nextcloud/Talk bootstrap and app settings
  - `create-room.sh`: create Talk room and print call URL
  - `prepare-media.sh`: small local sample media assets (`.mp4` + `.ivf` +
    `.ogg` + `.ulaw`)
  - `prepare-synthetic-meeting.sh`: meeting-like multi-speaker media fixture
    generation
  - `prepare-synthetic-meeting.py`: TTS-backed generator used by the shell
    wrapper
  - `prepare-youtube-set.sh`: YouTube download + alignment + WebRTC transcode
  - `stream-synthetic-meeting.sh`: play a synthetic meeting fixture with
    realistic names and join delays
  - `stream-video.sh`: basic player flow using the Go rotator and local sample
    assets; one participant audible at a time unless `--all-audible` or
    `ROTATOR_ALL_AUDIBLE=1`
  - `roundtrip-synthetic-meeting.sh`: record a real Talk meeting MKV, then build
    the transcriber + publisher + viewer artifact bundle
  - `stream-three-songs.sh`: three-client synchronized player flow
  - `stream-three-songs-until.sh`: retrying loop for continuous cloud/local soak
    until a wall-clock time
  - `record-three-songs.sh`: Go recorder + three-client stream capture in one
    command
  - `verify-sync-from-report.sh`: compare final MKV stream start offsets against
    recorder report expectations
  - `verify-av-drift.sh`: compare paired audio/video elapsed time in a final MKV
  - `verify-session-artifact.sh`: validate session artifact structure beside a
    final MKV
  - `smoke.sh`: end-to-end smoke run
- `go-talk-rotator/`: Go room player used by streaming scenarios
- `media/`: test inputs and processed generated fixtures (`raw/`, `aligned/`,
  `webrtc/`, `processed/`), gitignored except placeholders/notices
- `runtime/`: runtime state (`last_call_url`, `last_room_token`, logs)
- `scenarios/`: tracked synthetic meeting scenario definitions

### 10.2 Default local ports

| Service | Port |
|---|---:|
| Nextcloud HTTP | `28080` |
| Standalone signaling HTTP | `28082` |
| Janus WebSocket (signaling -> Janus) | `28188` on loopback |
| NATS | `14222` on loopback |
| TURN | `13479` |
| Janus RTP range | `20000-20100` |
| Coturn relay range | `49160-49200` |

### 10.3 Runtime outputs

Common runtime outputs:

- `harness/runtime/last_call_url`
- `harness/runtime/last_room_token`
- `harness/runtime/generated/*` remote/full-profile rendered config
- `/tmp/gocassini-*` CI outputs and logs
- `/tmp/sessions/<meeting_id>/` recorder session artifacts
- generated media under `harness/media/processed/...`

---

## 11. Teardown reference

Bare `down` removes containers but keeps volumes. `--resume` recreates the
resolved containers and mounts those retained volumes:

```bash
./bin/cassini dev stack down
./bin/cassini dev stack up --resume
```

Stop containers and keep those exact containers resumable:

```bash
./bin/cassini dev stack down --suspend
./bin/cassini dev stack up --resume
```

Remove current project containers and volumes:

```bash
./bin/cassini dev stack down --volumes
```

Remove all known harness-owned resources, including installed ExApp containers
and volumes:

```bash
./bin/cassini dev stack down --full
```

If a stack was created with a non-default `PROJECT_NAME`, keep that environment
set for project-scoped `status`, `down`, `--resume`, or `--volumes` operations.
`--full` also sweeps the default harness projects (`spreedtest` and
`cassini-exapp-test`) in addition to the current `PROJECT_NAME`.
