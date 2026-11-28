#!/usr/bin/env bash
# Publishes the example packages to an OCI registry and, with SIGN set,
# signs each with cosign (docs/12 M2 exit criterion: packages consumable
# from a registry with verified signatures).
#
#   hack/publish-examples.sh <oci-repo> [piri push flags...]
#   SIGN="--yes" hack/publish-examples.sh oci://ghcr.io/acme/piri-examples          # keyless
#   SIGN="--key cosign.key" hack/publish-examples.sh oci://localhost:5000/examples
#
# Examples depend on each other with path: dependencies, which can't be
# published. Each one is copied, its path: ../<name> dependencies become
# ref: <oci-repo>/<name>, and piri deps update locks them before the push,
# so libraries are pushed before their dependents. SIGN holds cosign sign
# flags; the pushed digest is signed (never the tag). PIRI (default
# bin/piri) and COSIGN (default cosign) are the binaries; PIRI_FLAGS are
# global flags for every piri call.
set -euo pipefail
repo=${1:?usage: $0 <oci-repo> [piri push flags...]}
shift
piri=${PIRI:-bin/piri}
cosign=${COSIGN:-cosign}
read -r -a flags <<<"${PIRI_FLAGS:-}"
read -r -a sign <<<"${SIGN:-}"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for name in monitoring redis webapp podinfo metrics-server cert-manager; do
  cp -R "examples/$name" "$work/$name"
  sed -E "s#^( *)path: \.\./([a-z0-9-]+)\$#\1ref: $repo/\2#" "examples/$name/piri.yaml" >"$work/$name/piri.yaml"
  "$piri" "${flags[@]}" deps update "$work/$name"
  "$piri" "${flags[@]}" push "$work/$name" "$repo" "$@"
  [[ -n ${SIGN:-} ]] || continue
  version=$(sed -n 's/^  version: *//p' "examples/$name/piri.yaml" | head -1)
  # The root's pinned reference (registry/repo@sha256:...).
  ref=$("$piri" "${flags[@]}" deps list "$repo/$name:${version//+/_}" -o refs | head -1)
  "$cosign" sign "${sign[@]}" "$ref"
done
