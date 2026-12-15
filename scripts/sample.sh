#!/usr/bin/env bash
# sample.sh OUT SECONDS : every ~0.5s record  ts,team-a,team-b,team-c,licensed_in_use
# Needs licensed port-forwarded on localhost:18080.
OUT=$1; END=$(( $(date +%s) + $2 ))
: > "$OUT"
while [ "$(date +%s)" -lt "$END" ]; do
  P=$(kubectl -n farm-jobs get pods --field-selector=status.phase=Running -o custom-columns=T:.metadata.labels.farm/team --no-headers 2>/dev/null)
  A=$(echo "$P" | grep -c team-a); B=$(echo "$P" | grep -c team-b); C=$(echo "$P" | grep -c team-c)
  U=$(curl -s localhost:18080/usage | sed -E 's/.*"in_use":([0-9]+).*/\1/')
  echo "$(date +%s),$A,$B,$C,$U" >> "$OUT"
  sleep 0.3
done
