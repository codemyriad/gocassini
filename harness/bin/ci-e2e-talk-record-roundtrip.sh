#!/usr/bin/env bash
# Full Talk-driven recording roundtrip: trigger via Talk's recording-backend
# HTTP protocol → gocassini joins the call → captures audio → transcribes →
# publishes → Levenshtein-check the transcript against the scenario's
# expected text.
#
# This is the e2e that exercises the WHOLE merged stack:
#   - PR #22 (Talk recording-backend HMAC adapter)
#   - portable transcript production and extraction
#   - PR #30 (ExApp install handshake)
#   - D-797 (explicit model installation and activation)
# The ci-transcribe-smoke-exapp.sh smoke verifies cassini build, installed
# models and transcript quality; this script also exercises the Talk recording-backend
# trigger path that PR #22 introduces.
#
# Phases:
#   1. Bring up Nextcloud + Talk + signaling (compose full profile)
#   2. Install + enable Talk (spreed app)
#   3. Run cassini-exapp container with TALK_RECORDING_SECRET set
#   4. Configure Talk's recording_servers to point at gocassini-operator
#      (verify via /api/v1/welcome that Talk can reach the backend)
#   5. Create a Talk call; spawn audio bot(s) playing a known scenario
#   6. Trigger Talk's start-recording via OCS; wait for the lifecycle to
#      complete (Talk → HMAC POST /api/v1/room/{token} → operator's
#      record job → recorder joins call → captures → stop → build →
#      publish; Talk receives status callbacks only, never an upload)
#   7. Wait for the published artifact in the gocassini container
#      (/srv/cassini-site/published/meetings/<id>.opus)
#   7b. Assert the published catalog carries the room it was recorded in
#   7c. Assert Cassini uploaded NOTHING to Talk's recording store: the room
#      owner's <attachment folder>/Recording/<room token>/ is absent or
#      holds no files (D-551 — the .opus archive is the only path)
#   7d. Decode the transcript back OUT of the published .opus (via
#      `cassini inspect --transcript`) and Levenshtein-check it against the
#      scenario's expected text — proving the .opus embeds the transcript
#
# This is the manual-install known-content quality roundtrip. All phases
# are implemented and gated; AppAPI is real, but the test starts the ExApp and
# injects its environment itself. It then registers that running container so
# AppAPI knows the same identity and secret Cassini uses for room lookups.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HARNESS_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_ROOT="$(cd "$HARNESS_DIR/.." && pwd)"
COMPOSE_FILE="$HARNESS_DIR/compose.yml"
INFO_XML="$REPO_ROOT/appinfo/info.xml"
# shellcheck source=./lib/e2e-local.sh
source "$SCRIPT_DIR/lib/e2e-local.sh"
# shellcheck source=./lib-exapp-manifest.sh
source "$SCRIPT_DIR/lib-exapp-manifest.sh"
harness_e2e_local_stack_env full legacy none

# Every phase lives in lib/talk-roundtrip.sh, shared with the scenarios that
# need the same recorded, published meeting. CI runs ci-e2e-summary-template.sh,
# which records once and runs these checks plus its own (D-1228); this script
# is the roundtrip alone, for local runs.
# shellcheck source=./lib/talk-roundtrip.sh
source "$SCRIPT_DIR/lib/talk-roundtrip.sh"
talk_rt_begin
talk_rt_phase1_stack
talk_rt_phase2_appapi
talk_rt_phase3_exapp
talk_rt_phase4_recording_servers
talk_rt_phase5_room_and_bots
talk_rt_phase6_record
talk_rt_phase7_await_publish

talk_rt_phase7b_catalog_room
talk_rt_phase7c_no_talk_upload
talk_rt_phase7d_transcript

log "FULL TALK-DRIVEN E2E PASSED — Talk record-button → gocassini → transcript"
