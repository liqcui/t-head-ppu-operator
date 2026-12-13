#!/usr/bin/env bash
# Render the sample PPUClusterPolicy with a real registry without modifying
# the repository.
#
#   export IMAGE_REGISTRY=<registry>/t-head/ppu
#   hack/render-policy.sh | kubectl apply -f -
set -euo pipefail

: "${IMAGE_REGISTRY:?set IMAGE_REGISTRY (e.g. <registry>/t-head/ppu)}"

sed "s#harbor.isuanova.com/t-head/ppu#${IMAGE_REGISTRY}#g" \
  deploy/samples/ppuclusterpolicy_default.yaml
