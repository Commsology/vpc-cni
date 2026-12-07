#!/usr/bin/env bash
# Evaluates the capture admission policy's command rule with the CEL library,
# against commands it must accept and commands it must refuse (an extra -w or
# -z, a reordered prefix, a long timeout...). This module is separate from the
# main one so the CEL library is not a dependency of the operator. Needs go,
# helm and yq (v4).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
chart="$here/../../deploy/helm/rovs-vpc-cni-lite"
vap=$(mktemp)
trap 'rm -f "$vap"' EXIT
helm template rel "$chart" -n rovs-vpc-cni-lite -f "$chart/values-example.yaml" --set capture.enabled=true --set gateway.image=reg/router@sha256:abc \
  | yq 'select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name|test("capture$")))' > "$vap"
cd "$here" && go run . "$vap"
