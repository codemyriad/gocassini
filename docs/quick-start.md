# Quick start

This is the fastest way to exercise Zirmeto **the way it really runs**: as a
Nextcloud Talk ExApp installed through AppAPI. The locally built plain image
completes the whole vertical on the CPU — capture, transcribe, publish — and a
CUDA-capable deploy daemon with the matching `-cuda` image does the same
transcription an order of magnitude faster.

Goal:

- start a local Nextcloud + AppAPI/HaRP + Talk stack
- build and install Zirmeto as an ExApp (the production topology)
- record a Talk meeting through Talk's record button
- watch build -> seal -> publish and open the meeting — on a GPU-less host the
  plain image transcribes on the CPU, more slowly, and reports which device it
  used

## Before you begin

Assumptions:

- you are at the repo root
- Docker is available (the ExApp image is built and run via Docker)

> Why the ExApp path is the default here: it exercises the real runtime —
> AppAPI/HaRP proxy → ExApp → operator → recorder → publish → viewer. Bugs that
> only appear on that path (AppAPI env allow-listing, publish-step regressions,
> Talk conversation-name resolution) are invisible to the lighter
> individual-service path and to unit tests. See the "Why this is the default"
> note below and Linear **D-453**.

## 1. Bring up the full ExApp stack

From the repo root:

```bash
./bin/zirmeto-nc dev stack up \
  --public-mode local-http \
  --services full \
  --zirmeto installed-exapp \
  --recording-backend installed-exapp \
  --build
```

This one command:

- starts local Nextcloud + AppAPI/HaRP + the full Talk signaling stack;
- creates the private recordings owner account;
- builds and tags the Zirmeto ExApp image from `appinfo/info.xml`;
- installs/reinstalls Zirmeto via AppAPI;
- passes both Talk secrets as deploy env, and points Talk's `recording_servers`
  at the installed ExApp proxy path.

The first run is slow — it builds the ExApp image. Later runs without `--build`
reuse the existing image. Keep `--build` when validating changes in the current
checkout; otherwise the harness deliberately runs the previously built image,
which may be an older release even though Git is on your feature branch.

The installed app writes recordings to the `zirmeto` account's private
`ZirmetoRecordings/meetings` tree and creates direct Nextcloud Files shares for the
captured audience: everyone in the Talk room by default, or only the people who
were in the call while it was recorded, or only the room's moderators, when
**Share recordings with** is set to one of those options. See
[Recording permissions](./exapp-nextcloud-recordings-permissions.md).

When it finishes, open Nextcloud and sign in as `admin` / `admin`:

- `http://127.0.0.1:28080/`

Verify the install:

- **Zirmeto** appears for logged-in users and opens the viewer;
- administrators can open the **Operator** section inside Zirmeto;
- `/operator/status` reports both `secret_configured` and
  `signaling_internal_secret_configured` as `true`. With the plain local image,
  `stt.device=cpu` and `stt.device_usable=true` are expected on a ready CPU
  installation. HTTP 503 indicates a readiness problem; read the response
  details rather than treating it as normal for a CPU host.

## 2. Record a meeting

**Manual:** create or join a Talk room, speak for 20–60 seconds, and use Talk's
**record** button. Because Talk's recording backend points at the installed
ExApp, the operator joins as the recorder and runs the pipeline.

**Automated (recommended for a first end-to-end check):**

Materialize the one known audible LFS fixture, then run a single recording:

```bash
git lfs pull \
  --include="harness/media/processed/showcase-lantern-festival-v1/mira.ivf,harness/media/processed/showcase-lantern-festival-v1/mira.ogg"

./harness/bin/validate-installed-exapp-private-talk.sh \
  --expect-build-blocked \
  --nextcloud-host 127.0.0.1 \
  --run-count 1 \
  --media-prefix "$PWD/harness/media/processed/showcase-lantern-festival-v1/mira" \
  --duration 30
```

This creates/reuses a private one-to-one conversation and triggers one Talk
recording through the installed ExApp. A pass requires a ready Talk run bundle,
non-empty audio with packets, and a published meeting whose transcript has
positive segments and decoded words — on the plain image that transcript is
produced on the CPU. There is no recording retry. `--expect-build-blocked`
remains for the case a build genuinely cannot run (an explicit CUDA override on
a host with no usable GPU); the validator then
requires a succeeded job, Files-backed `.opus`, positive segments, and decoded
words.

For the exact-image, stack-owning CI equivalent, start from a clean stack and
provide the already-built image explicitly:

```bash
IMAGE_REF=zirmeto-exapp:local-faithful
docker build -f deployment/Dockerfile.exapp -t "$IMAGE_REF" .
CASSINI_EXPECT_GPU_UNAVAILABLE=1 IMAGE_REF="$IMAGE_REF" \
  ./harness/bin/ci-e2e-installed-exapp-talk.sh
```

That command installs the exact image through AppAPI/HaRP, performs one Talk
capture/block run, writes machine-readable evidence, and always tears down
its owned containers, network, and volumes. It is Linux-only and requires native
Docker Engine/Compose, Docker socket access, Go, `git-lfs`, `jq`, `xmllint`,
`curl`, and Python 3. It does not require Kokoro or `uv` because it uses the
materialized Mira pair above.

## 3. Retry on CUDA and open the result

The plain image deliberately leaves the captured job in `build/blocked` while
preserving its run bundle and audio. Install/redeploy the matching `-cuda` image
on a CUDA deploy daemon, open **Zirmeto’s Operator section**, and choose **Rerun** for the
blocked job. The new attempt reuses the recording, then builds, seals, and
publishes it. Open **Zirmeto** inside Nextcloud. The published meeting shows its
**Talk conversation name** and **real recording date** — the operator resolves
the conversation name through the AppAPI-authenticated Talk API.

## Why this is the default

The installed-ExApp path is the only local topology that faithfully exercises
the production AppAPI manifest/install boundary:

- The **AppAPI/HaRP proxy + manifest allow-list** is in the request path, so it
  catches env/allow-list bugs (e.g. D-403) that a direct operator container
  never sees.
- The **operator has AppAPI credentials**, so Talk conversation-name resolution
  actually runs — the standalone bundle can only show the "Untitled meeting" +
  date fallback.
- It drives the real Talk capture path on every host. With a CUDA image it also
  drives **build -> publish -> viewer**, catching publish-path regressions (for
  example D-462) that unit tests structurally cannot.

This is the same argument behind making the ExApp harness the default for CI
test runners — see Linear **D-453**.

## Teardown

Per local-dev hygiene, tear the stack down at the end of a run:

```bash
./bin/zirmeto-nc dev stack down --volumes \
  --public-mode local-http \
  --services full \
  --zirmeto installed-exapp \
  --recording-backend installed-exapp
```

Drop `--volumes` if you want to keep the Nextcloud state. The canonical stack
command also owns AppAPI-created ExApp resources such as `nc_app_zirmeto`;
do not replace it with raw Compose teardown.

## Lighter path: individual services

If you only need the **viewer** or are iterating on a **single component**, you
can run the services directly instead of the full ExApp. This is faster but
does **not** exercise AppAPI/HaRP, Talk's record button, or conversation-name
resolution — treat it as a component-development convenience, not an end-to-end
check.

The two-stack individual flow (local Talk harness + the operator / control
panel / viewer deployment bundle) is documented in full here:

- [Running the local developer stack](./local-developer-stack.md)

Condensed:

```bash
# 1. Local Talk harness
./bin/zirmeto-nc dev stack up
CALL_URL="$(./bin/zirmeto-nc dev room create --name "Local demo" | tail -n1)"

# 2. Operator + viewer bundle
cd deployment && docker compose up -d --build
#   operator :4000  viewer :8765

# 3. Run the app’s Operator UI separately
cd ..
npm ci
cd zirmeto-app
CASSINI_OPERATOR_URL=http://127.0.0.1:4000 npm run dev
```

Open the Vite address, choose **Operator**, and paste `CALL_URL` to submit a recording. The bundled
standalone operator image transcribes on the CPU like the plain ExApp image; a
GPU only changes how fast the build stage runs. For
viewer-only work, `zirmeto-viewer`'s own dev server (`npm run dev`) is lighter
still.

## Where to go next

- The mental model behind the flow: [Mental model](./mental-model.md)
- The full local runtime layout: [Running the local developer stack](./local-developer-stack.md)
- Tiered ExApp-in-Nextcloud testing (image-only → AppAPI → full Talk):
  [Trying the ExApp image in a local Nextcloud](./exapp-test-locally.md)
- The stage-by-stage pipeline: [Core pipeline](./core-pipeline.md)
