#!/usr/bin/env bash
# Consumes the published examples (see publish-examples.sh) the way a user
# would: resolves each package's pinned references (itself and its locked
# dependencies), verifies every one with cosign, renders the verified
# digest from the registry and checks the output is byte-identical to a
# render of the local example.
#
#   hack/verify-examples.sh <oci-repo> <cosign verify flags...>
#   hack/verify-examples.sh oci://localhost:5000/examples --key cosign.pub
#   hack/verify-examples.sh oci://ghcr.io/acme/piri-examples \
#     --certificate-oidc-issuer https://token.actions.githubusercontent.com \
#     --certificate-identity-regexp '^https://github.com/acme/piri/'
#
# A signature on a published package covers its embedded piri.lock, which
# pins every dependency by digest, so verifying the root is enough; the
# dependencies are verified too because they are published here as well.
set -euo pipefail
repo=${1:?usage: $0 <oci-repo> <cosign verify flags...>}
shift
(($#)) || { echo "usage: $0 <oci-repo> <cosign verify flags...>" >&2; exit 2; }
piri=${PIRI:-bin/piri}
cosign=${COSIGN:-cosign}
read -r -a flags <<<"${PIRI_FLAGS:-}"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

for name in monitoring redis webapp podinfo metrics-server cert-manager; do
  version=$(sed -n 's/^  version: *//p' "examples/$name/piri.yaml" | head -1)
  mapfile -t refs < <("$piri" "${flags[@]}" deps list "$repo/$name" --version "$version" -o refs)
  for ref in "${refs[@]}"; do
    "$cosign" verify "$@" "$ref" >/dev/null
    echo "$name: verified $ref"
  done
  grep -q 'type: library' "examples/$name/piri.yaml" && continue
  # Render the digest that was verified, not the tag.
  "$piri" "${flags[@]}" render "oci://${refs[0]}" >"$out/$name.oci.yaml"
  "$piri" render "examples/$name" >"$out/$name.local.yaml"
  if ! cmp -s "$out/$name.oci.yaml" "$out/$name.local.yaml"; then
    echo "error: $name rendered from $repo differs from examples/$name" >&2
    diff "$out/$name.local.yaml" "$out/$name.oci.yaml" | head -40 >&2
    exit 1
  fi
  echo "$name: rendered ${refs[0]}, identical to examples/$name"
done
