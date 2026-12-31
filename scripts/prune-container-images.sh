#!/usr/bin/env bash
# Registry maintenance only; never part of image/release qualification.
# Default to a read-only plan. A scheduled/manual workflow explicitly opts into
# deletion, preserving named tags, retained index children and the upload grace.
set -euo pipefail
: "${OWNER:?repository owner required}"
: "${GH_TOKEN:?GitHub package access required}"
: "${RUNNER_TEMP:?isolated maintenance directory required}"
DRY_RUN="${DRY_RUN:-true}"
case "$DRY_RUN" in true|false) ;; *) echo 'DRY_RUN must be true or false' >&2; exit 1 ;; esac

delete_version() {
  if [[ "$DRY_RUN" == true ]]; then
    echo "DRY RUN: would delete ${PACKAGE} version $1"
  else
    gh api -X DELETE -H "Accept: application/vnd.github+json" \
      "/orgs/${OWNER}/packages/container/${PACKAGE}/versions/$1"
  fi
}

# Empty output, an incomplete index or an unknown document must stop a
# prune. A regular image (including the build cache) has no child manifests.
manifest_children() {
  jq -rs '
    if length != 1 or .[0].schemaVersion != 2 then error("Expected one image manifest or index")
    else .[0] end
    | if has("manifests") then
        if (.manifests | type) != "array" or (.manifests | length) == 0 then error("Invalid index")
        else .manifests[].digest
             | if type == "string" and length > 0 then . else error("Missing child digest") end
        end
      elif (.config | type) == "object" and (.layers | type) == "array" then empty
      else error("Unrecognised manifest") end
  '
}

case "${1:-}" in
  images|cuda-base)
    if [[ "$1" == cuda-base ]]; then
      PACKAGE=zirmeto-nc-cuda-base
      KEEP="${KEEP:-5}"
    else
      PACKAGE=zirmeto-nc
      KEEP="${KEEP:-10}"
    fi
    UNTAGGED_GRACE_SECONDS="${UNTAGGED_GRACE_SECONDS:-7200}"
    if [[ ! "$KEEP" =~ ^[1-9][0-9]{0,8}$ || ! "$UNTAGGED_GRACE_SECONDS" =~ ^(0|[1-9][0-9]{0,8})$ ]]; then
      echo 'Invalid retention count or upload grace' >&2
      exit 1
    fi
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT

    # Fetch every version before making any retention decision.
    if ! gh api --paginate \
        -H "Accept: application/vnd.github+json" \
        "/orgs/${OWNER}/packages/container/${PACKAGE}/versions" \
        > "$tmp/versions.json"; then
      echo "::error::Failed to list ${PACKAGE} versions; aborting prune" >&2
      exit 1
    fi

    # Even a single-platform CUDA base can be an index with untagged
    # children (image and build attestations). Count tagged versions only.
    # Parse all timestamps before pruning. An invalid date must never make
    # an in-progress upload look old enough to delete.
    cutoff=$(( $(date +%s) - UNTAGGED_GRACE_SECONDS ))
    jq -s --arg mode "$1" --argjson keep "$KEEP" --argjson cutoff "$cutoff" '
      def permanent:
        if $mode == "cuda-base" then . == "buildcache"
        else . == "latest" or . == "latest-cuda" or . == "latest-rocm"
             or . == "cuda" or startswith("v")
             or test("^[0-9]+\\.[0-9]+\\.[0-9]+")
        end;
      def timestamp: sub("(\\.[0-9]+)?(Z|\\+00:00)$"; "Z") | fromdateiso8601;
      if length == 0 or any(.[]; type != "array") then error("Invalid version listing") else add end
      | map(.metadata.container.tags as $tags
            | if (.id | type) != "number" or (.name | type) != "string" or (.name | length) == 0
                 or ($tags | type) != "array" or any($tags[]; type != "string" or length == 0)
              then error("Invalid registry version") else . end
            | {id, name, created_at, created: (.created_at | timestamp),
               tags: $tags, permanent: [$tags[] | select(permanent)]})
      | sort_by(.created) | reverse
      | (map(select((.tags | length) > 0 and (.permanent | length) == 0))[:$keep] | map(.id)) as $rolling
      | map(.id as $id | . + {state:
          (if (.permanent | length) > 0 or ($rolling | index($id) != null) then "retain"
           elif (.tags | length) > 0 then "expired"
           elif .created > $cutoff then "upload"
           else "orphan" end)})
    ' "$tmp/versions.json" > "$tmp/plan.json"

    # The independent verify step uses exactly the permanent app tags.
    if [[ "$1" == images ]]; then
      jq -r '.[].permanent[]' "$tmp/plan.json" | sort -u > "${RUNNER_TEMP}/keep-tags.txt"
    fi
    jq -r '.[] | select(.state == "retain") | .tags[]' "$tmp/plan.json" \
      | sort -u > "$tmp/all-retained-tags.txt"

    if [[ ! -s "$tmp/all-retained-tags.txt" || ( "$1" == images && ! -s "$RUNNER_TEMP/keep-tags.txt" ) ]]; then
      echo "::error::No retained tags found for ${PACKAGE}; refusing to prune" >&2
      exit 1
    fi

    # Resolve all retained tags before deleting any old image or child.
    echo "${GH_TOKEN}" | docker login ghcr.io -u "${OWNER}" --password-stdin >/dev/null
    : > "$tmp/protected.txt"
    while read -r tag; do
      [[ -z "$tag" ]] && continue
      if ! raw="$(docker buildx imagetools inspect --raw "ghcr.io/${OWNER}/${PACKAGE}:${tag}")"; then
        echo "::error::Failed to inspect retained tag ghcr.io/${OWNER}/${PACKAGE}:${tag}; aborting prune to protect manifests" >&2
        exit 1
      fi
      manifest_children <<< "$raw" >> "$tmp/protected.txt"
    done < "$tmp/all-retained-tags.txt"
    sort -u -o "$tmp/protected.txt" "$tmp/protected.txt"
    echo "Protected $(wc -l < "$tmp/protected.txt") child manifest(s) referenced by kept tags."

    jq -r '
      .[] | select(.state == "retain" or .state == "upload")
      | "KEEP \(.id) reason=\(.state) tags=\(.tags | join(","))"
    ' "$tmp/plan.json"

    # Expire old tags before their unreferenced children. Either kind of
    # version can still be a child of a retained index.
    jq -r --rawfile refs "$tmp/protected.txt" '
      ($refs | split("\n")) as $protected
      | ((.[] | select(.state == "expired")), (.[] | select(.state == "orphan")))
      | .name as $digest | select($protected | index($digest) == null)
      | [.id, .name, .created_at, (.tags | join(","))] | @tsv
    ' "$tmp/plan.json" > "$tmp/candidates.tsv"
    while IFS=$'\t' read -r id digest created tags; do
      echo "DELETE id=${id} digest=${digest} created=${created} tags=${tags}"
      delete_version "$id"
    done < "$tmp/candidates.tsv"
    ;;
  verify)
    PACKAGE=zirmeto-nc
    echo "${GH_TOKEN}" | docker login ghcr.io -u "${OWNER}" --password-stdin >/dev/null

    # Written by the Prune step from the same predicate it keeps by. A
    # missing or empty list means the keep rule matched nothing, which
    # would silently verify zero tags — the exact failure mode this gate
    # exists to prevent. Fail instead.
    keep_tags="${RUNNER_TEMP}/keep-tags.txt"
    if [ ! -s "${keep_tags}" ]; then
      echo "FAIL: no keep-forever tags resolved from the prune step; refusing to verify nothing"
      exit 1
    fi
    echo "Verifying $(wc -l < "${keep_tags}") keep-forever tag(s)."

    failed=0
    while read -r tag; do
      ref="ghcr.io/${OWNER}/${PACKAGE}:${tag}"
      if ! raw=$(docker buildx imagetools inspect --raw "${ref}" 2>/dev/null); then
        echo "FAIL ${tag}: tag does not resolve"; failed=1; continue
      fi
      # For an index, every referenced child must itself resolve.
      if ! children=$(manifest_children <<< "$raw"); then
        echo "FAIL ${tag}: unreadable index or manifest"; failed=1; continue
      fi
      tag_ok=1
      while read -r child; do
        [[ -z "$child" ]] && continue
        if ! docker buildx imagetools inspect --raw \
             "ghcr.io/${OWNER}/${PACKAGE}@${child}" >/dev/null 2>&1; then
          echo "FAIL ${tag}: child ${child} is missing from the registry"
          tag_ok=0
          failed=1
        fi
      done <<< "$children"
      if [ "${tag_ok}" -eq 1 ]; then echo "OK   ${tag}"; fi
    done < "${keep_tags}"
    if [ "${failed}" -ne 0 ]; then
      echo "::error::A keep-forever tag is not pullable. Either the manifest was"
      echo "::error::pruned out from under it, or the tag was never fully published."
      echo "::error::A dangling tag cannot be repaired by retagging — it needs a rebuild"
      echo "::error::at that source ref, or deletion if the version is not worth restoring."
    fi
    exit "${failed}"
    ;;
  *) echo 'Usage: prune-container-images.sh images|cuda-base|verify' >&2; exit 2 ;;
esac
