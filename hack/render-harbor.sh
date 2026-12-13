#!/usr/bin/env bash
# Render the kustomize manifests with a real Harbor registry without
# committing the registry domain to the repository.
#
#   export IMAGE_REGISTRY=<registry>/t-head/ppu
#   hack/render-harbor.sh | kubectl apply -f -
#
# Requires kubectl (which embeds kustomize). No files are modified.
set -euo pipefail

: "${IMAGE_REGISTRY:?set IMAGE_REGISTRY (e.g. <registry>/t-head/ppu)}"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

cp -R deploy/. "${tmp}/"
grep -rl 'harbor.isuanova.com/t-head/ppu' "${tmp}" \
  | xargs -r sed -i "s#harbor.isuanova.com/t-head/ppu#${IMAGE_REGISTRY}#g"

kubectl kustomize "${tmp}"
