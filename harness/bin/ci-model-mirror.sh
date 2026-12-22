#!/usr/bin/env bash
# Make sure the runner's model mirror is running, and print its URL (D-1227).
#
# Every GPU job installs the transcription model, and each install used to
# download it again from dist.gocassini.com: four downloads, about 4.5 GB and
# 3–4 minutes per workflow run. The mirror is a long-lived nginx caching proxy
# (harness/config/model-mirror/default.conf) with its cache on a volume, so a
# model version is downloaded once per runner. Jobs point the installer at it
# with CASSINI_MODEL_MIRROR=<printed URL>. Files are still checked against the
# catalogue's sha256, so the mirror only ever saves bandwidth.
#
# The mirror listens on the Docker bridge gateway, which both host-network
# containers (the Talk roundtrip's operator) and bridge containers (the
# transcribe smoke) can reach. Its name does not match any stale-run sweep
# prefix, and prunes skip it because it is running.
#
# Does NOT cover: hosted runners (each job starts on a fresh VM, so there is
# nothing to reuse) or the origin's own DNS/TLS, which the hosted smoke jobs
# still download through.
#
# Usage: url=$(harness/bin/ci-model-mirror.sh)

set -euo pipefail

NAME=cassini-ci-model-mirror
VOLUME=cassini-ci-model-mirror-cache
IMAGE="${MODEL_MIRROR_IMAGE:-nginx:1.31-alpine}"
# shellcheck source=./lib/ci-ports.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib/ci-ports.sh"
PORT="$MODEL_MIRROR_PORT"
CONF="$(cd "$(dirname "${BASH_SOURCE[0]}")/../config/model-mirror" && pwd)/default.conf"

log() { printf '[model-mirror] %s\n' "$*" >&2; }

gateway=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}')
[[ -n "$gateway" ]] || { log "FAIL no gateway on the default bridge network"; exit 1; }

# Recreate the container when its config, image or address changed; the
# cache volume survives that.
want="$(sha256sum "$CONF" | cut -c1-16) $IMAGE $gateway:$PORT"
have=$(docker inspect -f '{{index .Config.Labels "cassini.mirror.config"}}' "$NAME" 2>/dev/null || true)
running=$(docker inspect -f '{{.State.Running}}' "$NAME" 2>/dev/null || true)
if [[ "$have" != "$want" || "$running" != "true" ]]; then
  log "starting $NAME ($want)"
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  # Copied in rather than bind-mounted: the checkout is rewritten every job.
  docker create --name "$NAME" --restart unless-stopped \
    --label "cassini.mirror.config=$want" \
    -p "$gateway:$PORT:80" \
    -v "$VOLUME:/var/cache/model-mirror" \
    "$IMAGE" >/dev/null
  docker cp "$CONF" "$NAME:/etc/nginx/conf.d/default.conf"
  docker start "$NAME" >/dev/null
fi

url="http://$gateway:$PORT"
for _ in $(seq 1 20); do
  if curl -fsS --max-time 2 "$url/healthz" >/dev/null 2>&1; then
    echo "$url"
    exit 0
  fi
  sleep 0.5
done
log "FAIL $url/healthz did not answer"
docker logs --tail 40 "$NAME" >&2 || true
exit 1
