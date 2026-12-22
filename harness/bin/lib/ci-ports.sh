# shellcheck shell=bash
# The model mirror outlives the GPU jobs. Share its port with the Talk
# harness because a wildcard Docker publish also binds the bridge address.
: "${MODEL_MIRROR_PORT:=28480}"

harness_talk_nextcloud_port() {
  local pid=$1
  local port="${NEXTCLOUD_HOST_PORT:-$((28100 + pid % 900))}"
  # Janus listens on the host network at 28188. Two fallback ports
  # cover a custom mirror that happens to use one of them.
  local candidate
  for candidate in "$port" 28189 28190; do
    if [[ "$candidate" != 28188 && "$candidate" != "$MODEL_MIRROR_PORT" ]]; then
      printf '%s\n' "$candidate"
      return
    fi
  done
}
