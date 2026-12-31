#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=./common.sh
source "$SCRIPT_DIR/common.sh"

if [[ -n "${CASSINI_HARNESS_SEED_PUBLISHED_DIR:-}${CASSINI_HARNESS_SEED_OPERATOR_DIR:-}" ]]; then
  python3 "$SCRIPT_DIR/validate-seeds.py" --published "${CASSINI_HARNESS_SEED_PUBLISHED_DIR:-}" --operator "${CASSINI_HARNESS_SEED_OPERATOR_DIR:-}"
fi
harness_stack_init
harness_check_existing_resources_for_up
harness_prepare_exapp_image
harness_render_stack_configs
harness_start_compose_stack
harness_verify_lan_signaling_reachability

wait_for_nextcloud 420
"$SCRIPT_DIR/bootstrap.sh"
harness_configure_appapi_phase
harness_install_exapp_phase

if [[ -n "${CASSINI_HARNESS_SEED_OPERATOR_DIR:-}" ]]; then
  "$SCRIPT_DIR/seed-operator-volume.sh" --pack "$CASSINI_HARNESS_SEED_OPERATOR_DIR"
fi

if [[ -n "${CASSINI_HARNESS_SEED_PUBLISHED_DIR:-}" ]]; then
  "$SCRIPT_DIR/seed-published.sh" --pack "$CASSINI_HARNESS_SEED_PUBLISHED_DIR"
fi

log "Stack is up."
log "Create a room: $REPO_ROOT/bin/zirmeto-nc dev room create --name 'Local room'"
log "Stream media:  $REPO_ROOT/harness/bin/stream-video.sh --duration 20"
