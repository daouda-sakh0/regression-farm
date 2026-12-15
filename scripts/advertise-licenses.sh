#!/usr/bin/env bash
# Advertise a large capacity of the extended resource on every worker node.
# The Kueue quota, not the node, is the real license limit. Safe to re-run.
set -euo pipefail
CAP="${1:-1000}"
kubectl proxy --port=8011 >/dev/null 2>&1 &
PROXY=$!
trap 'kill $PROXY 2>/dev/null || true' EXIT
for i in $(seq 1 20); do curl -sf localhost:8011/healthz >/dev/null && break; sleep 0.5; done
for node in $(kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o jsonpath='{.items[*].metadata.name}'); do
  curl -sf --header "Content-Type: application/json-patch+json" --request PATCH \
    --data "[{\"op\":\"add\",\"path\":\"/status/capacity/example.com~1vcs-license\",\"value\":\"$CAP\"}]" \
    "localhost:8011/api/v1/nodes/$node/status" >/dev/null
  echo "advertised $CAP example.com/vcs-license on $node"
done
