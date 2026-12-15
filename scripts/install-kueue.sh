#!/usr/bin/env bash
# Install pinned Kueue with fair sharing enabled.
set -euo pipefail
V="${KUEUE_VERSION:-v0.21.1}"
curl -sfL "https://github.com/kubernetes-sigs/kueue/releases/download/$V/manifests.yaml" \
 | sed 's/^    kind: Configuration$/    kind: Configuration\n    fairSharing:\n      preemptionStrategies: [LessThanOrEqualToFinalShare, LessThanInitialShare]/' \
 | kubectl apply --server-side --force-conflicts -f -
kubectl -n kueue-system rollout status deploy/kueue-controller-manager --timeout=180s
