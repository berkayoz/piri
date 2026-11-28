#!/usr/bin/env bash
# Consumes the published examples (see publish-examples.sh) the way a user
# would: verifies each application and its locked dependencies against a
# trust policy, renders it from the registry with --verify, and checks the
# output is byte-identical to a render of the local example.
#
#   hack/verify-examples.sh <oci-repo> <trust-policy>
set -euo pipefail
repo=${1:?usage: $0 <oci-repo> <trust-policy>}
policy=${2:?usage: $0 <oci-repo> <trust-policy>}
piri=${PIRI:-bin/piri}
read -r -a flags <<<"${PIRI_FLAGS:-}"
flags+=(--trust-policy "$policy")
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

for name in monitoring redis webapp podinfo metrics-server cert-manager; do
  version=$(sed -n 's/^  version: *//p' "examples/$name/piri.yaml" | head -1)
  "$piri" "${flags[@]}" verify "$repo/$name:$version"
  grep -q 'type: library' "examples/$name/piri.yaml" && continue
  "$piri" "${flags[@]}" render "$repo/$name" --version "$version" --verify >"$out/$name.oci.yaml"
  "$piri" render "examples/$name" >"$out/$name.local.yaml"
  if ! cmp -s "$out/$name.oci.yaml" "$out/$name.local.yaml"; then
    echo "error: $name rendered from $repo differs from examples/$name" >&2
    diff "$out/$name.local.yaml" "$out/$name.oci.yaml" | head -40 >&2
    exit 1
  fi
  echo "$name: rendered from $repo/$name:$version, identical to examples/$name"
done
