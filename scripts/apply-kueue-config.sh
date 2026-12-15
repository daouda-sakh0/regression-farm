#!/usr/bin/env bash
# Apply Kueue objects, retrying until the admission webhook is serving.
set -euo pipefail
for i in $(seq 1 30); do
  if kubectl apply -f deploy/kueue/resourceflavor.yaml -f deploy/kueue/priorityclasses.yaml \
       -f deploy/kueue/clusterqueues.yaml -f deploy/kueue/localqueues.yaml -f deploy/kueue/ungated.yaml; then exit 0; fi
  echo "webhook not ready, retry $i"; sleep 3
done
exit 1
