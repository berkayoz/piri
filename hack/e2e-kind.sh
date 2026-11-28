#!/usr/bin/env bash
# M3 exit criterion (docs/12): run the apply end-to-end suite (test/e2e) on
# kind clusters for every bundled Kubernetes minor.
#
#   hack/e2e-kind.sh                 # all minors
#   hack/e2e-kind.sh 1.36            # some minors
#   KEEP=1 hack/e2e-kind.sh 1.37     # keep the clusters
set -euo pipefail
cd "$(dirname "$0")/.."

# kindest/node images for kind v0.33 (one per bundled minor).
declare -A images=(
  [1.34]=kindest/node:v1.34.11
  [1.35]=kindest/node:v1.35.8
  [1.36]=kindest/node:v1.36.4
  [1.37]=kindest/node:v1.37.0
)
minors=("$@")
[ ${#minors[@]} -gt 0 ] || minors=(1.34 1.35 1.36 1.37)

kubeconfig_dir=$(mktemp -d)
trap 'rm -rf "$kubeconfig_dir"' EXIT
failed=()
for m in "${minors[@]}"; do
  img=${images[$m]:?no kind image for $m}
  name="piri-e2e-${m/./-}"
  export KUBECONFIG="$kubeconfig_dir/$name"
  echo "=== Kubernetes $m ($img)"
  kind delete cluster --name "$name" >/dev/null 2>&1 || true
  kind create cluster --name "$name" --image "$img" --wait 3m
  log="$kubeconfig_dir/$m.log"
  if go test -tags e2e ./test/e2e -count=1 -timeout 40m -v >"$log" 2>&1; then
    grep -E '^(--- |ok)' "$log"
  else
    failed+=("$m")
    grep -E '^(--- |FAIL)' "$log" || true
    tail -60 "$log"
  fi
  [ -n "${KEEP:-}" ] || kind delete cluster --name "$name"
done
if [ ${#failed[@]} -gt 0 ]; then
  echo "FAILED on: ${failed[*]}"
  exit 1
fi
echo "e2e passed on: ${minors[*]}"
