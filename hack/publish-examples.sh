#!/usr/bin/env bash
# Publishes the example packages to an OCI registry (docs/12 M2 exit
# criterion: packages consumable from a registry with verified signatures).
#
#   hack/publish-examples.sh <oci-repo> [piri push flags...]
#   hack/publish-examples.sh oci://ghcr.io/acme/piri-examples --sign
#
# Examples depend on each other with path: dependencies, which can't be
# published. Each one is copied, its path: ../<name> dependencies become
# ref: <oci-repo>/<name>, and piri deps update locks them before the push,
# so libraries are pushed before their dependents. PIRI (default bin/piri)
# is the binary; PIRI_FLAGS are global flags for every call.
set -euo pipefail
repo=${1:?usage: $0 <oci-repo> [piri push flags...]}
shift
piri=${PIRI:-bin/piri}
read -r -a flags <<<"${PIRI_FLAGS:-}"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for name in monitoring redis webapp podinfo metrics-server cert-manager; do
  cp -R "examples/$name" "$work/$name"
  sed -E "s#^( *)path: \.\./([a-z0-9-]+)\$#\1ref: $repo/\2#" "examples/$name/piri.yaml" >"$work/$name/piri.yaml"
  "$piri" "${flags[@]}" deps update "$work/$name"
  "$piri" "${flags[@]}" push "$work/$name" "$repo" "$@"
done
