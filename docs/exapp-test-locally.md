# Trying the ExApp image in a local Nextcloud

Use the lowest tier that exercises the surface you care about.

## Tier 1 — Image-only checks (no Nextcloud)

Verifies that the ExApp image builds and that the HTTP plane works: operator
API, lifecycle endpoints, AppAPI middleware, control panel, and viewer assets.
This does **not** validate Nextcloud/AppAPI registration or Talk recording.

```bash
# Build the image locally
docker build -f deployment/Dockerfile.exapp -t zirmeto-exapp:local .

# Smoke test: image in dev mode (no APP_SECRET, middleware off)
IMAGE_REF=zirmeto-exapp:local ./harness/bin/ci-smoke-exapp.sh

# E2E: image with APP_SECRET set; asserts middleware refuses without auth,
# accepts valid AppAPI headers, lifecycle works, state survives restart
IMAGE_REF=zirmeto-exapp:local ./harness/bin/ci-e2e-exapp.sh
```

You can also pull a published image instead of building. `:latest` is main's
newest build; use `:X.Y.Z` for a release:

```bash
docker pull ghcr.io/codemyriad/zirmeto-nc:latest
IMAGE_REF=ghcr.io/codemyriad/zirmeto-nc:latest ./harness/bin/ci-smoke-exapp.sh
```

## Tier 2 — Installed Nextcloud/AppAPI and Talk checks

[`harness/bin/ci-nextcloud-compatibility.sh`](../harness/bin/ci-nextcloud-compatibility.sh)
installs Zirmeto into a locked Nextcloud stack through AppAPI and validates:

- AppAPI registration;
- AppAPI proxy route ACLs;
- control panel and viewer routes;
- AppAPI lifecycle callbacks;
- persistent state survival;
- Talk recording, publication, participant access, and browser playback.

Run it on a dedicated Docker host with no retained Zirmeto fixture. See the
[compatibility guide](nextcloud-compatibility.md) for the required tools and
fixture cleanup behavior.

```bash
docker build -f deployment/Dockerfile.exapp -t zirmeto-exapp:local .
IMAGE_REF=zirmeto-exapp:local LOG_DIR=/tmp/zirmeto-nc35 \
  ./harness/bin/ci-nextcloud-compatibility.sh nc35
```

## Tier 3 — Production-shaped AppAPI/HaRP + Talk harness

This is the D-395 surface: Nextcloud + AppAPI + HaRP/reverse proxy + full Talk
signaling stack, with Zirmeto installed as an ExApp and Talk pointed at the
AppAPI proxy base:

```text
Talk record button
→ /index.php/apps/app_api/proxy/zirmeto/api/v1/room/<token>
→ AppAPI route check
→ HaRP / ExApp container
→ zirmeto-operator
→ HPB-internal recorder
→ publish into APP_PERSISTENT_STORAGE
→ viewer through the ExApp proxy
```

### Local host

From the repo root:

```bash
./bin/zirmeto-nc dev stack up \
  --services full \
  --zirmeto installed-exapp \
  --recording-backend installed-exapp \
  --build
```

The stack command starts the harness, builds/tags the ExApp image from
`appinfo/info.xml`, installs/reinstalls Zirmeto via AppAPI, passes both Talk
secrets, and configures Talk's `recording_servers` to the installed ExApp proxy
path. Use `./bin/zirmeto-nc dev stack plan ...` with the
same flags to inspect the resolved config without mutating containers.

### `dev-vm`

For the Multipass VM used by the D-395 validation, run from the mounted repo
inside the VM:

```bash
multipass exec dev-vm -- bash -lc '
  cd /home/ubuntu/dev/workspace
  ./bin/zirmeto-nc dev stack up \
    --services full \
    --zirmeto installed-exapp \
    --recording-backend installed-exapp \
    --build
'
```

Open Nextcloud at `http://<vm-ip>:28080/` (`admin` / `admin`) and verify:

- **Zirmeto** appears for logged-in users and opens the viewer;
- administrators can open the **Operator** section inside Zirmeto;
- `GET /api/v1/welcome` through the AppAPI proxy returns `{"version":1}`;
- `/operator/status` reports both `secret_configured` and
  `signaling_internal_secret_configured` as true.

### Installed-ExApp private Talk validation

After the harness is up, validate the real Talk recording path with the D-395
helper:

```bash
multipass exec dev-vm -- bash -lc '
  cd /home/ubuntu/dev/workspace
  ./harness/bin/validate-installed-exapp-private-talk.sh \
    --expect-build-blocked \
    --nextcloud-host <vm-ip> \
    --duration 60
'
```

The helper uses `./bin/zirmeto-nc dev play-private` to create/reuse the admin +
Erlich Bachman private one-to-one conversation and triggers recording through
Talk. With the locally built plain image, `--expect-build-blocked` proves both
recordings retain non-empty audio, immediately enter `build/blocked` with no
retry timestamp and an actionable CUDA error, never launch CPU ASR, and do not
disturb the existing viewer catalog. On a CUDA daemon with the matching `-cuda`
image, omit that flag to require both transcripts in the viewer catalog.

### Archive preservation checks

The validation helper captures catalog IDs before recording. Either device mode
fails if the second publish removes the first new job or any pre-existing ID;
the blocked-build mode (`--expect-build-blocked`, for a host that genuinely
cannot run the configured device) requires all prior IDs to remain and neither
blocked job to appear. For manual inspection of the AppAPI persistent volume:

```bash
docker exec nc_app_zirmeto sh -lc 'find "$APP_PERSISTENT_STORAGE/operator/jobs/current" -maxdepth 1 -name "*.meeting" | sort'
docker exec nc_app_zirmeto sh -lc 'python3 - <<PY
import json, os
p=os.path.join(os.environ["APP_PERSISTENT_STORAGE"], "site/published/catalog.json")
d=json.load(open(p))
print(len(d.get("meetings", [])))
print([m.get("id") for m in d.get("meetings", [])])
PY'
```

Expected result: at least the two new job IDs remain in `catalog.json`, on the
CPU as well as on CUDA. In the blocked-build mode they remain absent until the
blocking condition is resolved and an admin retries the jobs; any catalog IDs
that existed before the run remain in every mode.

## Related direct-container Talk test

[`harness/bin/ci-e2e-talk-record-roundtrip.sh`](../harness/bin/ci-e2e-talk-record-roundtrip.sh)
validates Talk's recording-backend protocol against a directly run
`zirmeto-operator` container. It is still valuable for fast
recording-lifecycle regressions, but it bypasses AppAPI/HaRP, ExApp deploy env allow-listing, and
Nextcloud's installed app UI. Use Tier 3 for production-shaped validation.

## Teardown

For the AppAPI/HaRP harness:

```bash
./bin/zirmeto-nc dev stack down --full
```

For the VM harness, use the same command inside `/home/ubuntu/dev/workspace` or
use the helper documented by the script output.
