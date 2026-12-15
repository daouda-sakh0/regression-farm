#!/usr/bin/env bash
# demo-gating.sh gated|ungated : run the same workload with/without license gating and record results.
# When both results exist, prints a side-by-side summary.
set -uo pipefail
cd "$(dirname "$0")/.."
MODE=${1:?gated|ungated}; TESTS=${TESTS:-200}
mkdir -p .demo; go build -o bin/regress ./cmd/regress
psql() { kubectl -n farm-system exec postgres-0 -- psql -U farm -At -c "$1"; }
kubectl -n farm-system set env deploy/farmd GATING=$([ $MODE = ungated ] && echo off || echo on) JOB_TIMEOUT=30 SIM_FLAKY_PCT=0 SIM_OOM_PCT=0 SIM_CRASH_PCT=0 SIM_HANG_PCT=0 SIM_TOOL_CRASH_PCT=0 >/dev/null
kubectl -n farm-system rollout status deploy/farmd --timeout=120s >/dev/null; sleep 3
kubectl -n farm-system port-forward svc/farmd 18081:8080 >/dev/null 2>&1 & P1=$!
kubectl -n farm-system port-forward svc/licensed 18080:8080 >/dev/null 2>&1 & P2=$!
trap 'kill $P1 $P2 2>/dev/null' EXIT; sleep 2
export FARMD_URL=http://localhost:18081
nolic() { curl -s localhost:18080/metrics | grep 'licensed_checkouts_total{result="no_license"}' | awk '{print $2}'; }
N0=$(nolic); N0=${N0:-0}
echo "== $MODE: submitting $TESTS tests (team-a, development)"
ID=$(bin/regress submit --team team-a --tier development --tests $TESTS)
for i in $(seq 1 1200); do bin/regress status $ID | grep -q "done=true" && break; sleep 1; done
S=$(bin/regress status $ID); echo "$S"
f() { echo "$S" | tr ' ' '\n' | grep "^$1=" | cut -d= -f2; }
N1=$(nolic); N1=${N1:-0}
ATT=$(psql "select count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id='$ID' and e.type='finished'")
LIC=$(psql "select count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id='$ID' and e.type='finished' and e.cause='infra:license'")
WASTE=$(psql "select coalesce(round(sum(extract(epoch from f.at - s.at))::numeric,0),0) from job_events f join job_events s on s.job_id=f.job_id and s.attempt=f.attempt and s.type='started' join jobs j on j.id=f.job_id where j.regression_id='$ID' and f.type='finished' and f.cause like 'infra:%'")
cat > .demo/$MODE.txt <<EOT
turnaround_s=$(f turnaround)
passed=$(f passed)
failed_design=$(f failed_design)
infra_exhausted=$(f infra_exhausted)
attempts_run=$ATT
license_exits=$LIC
no_license_checkouts=$((N1-N0))
wasted_pod_seconds=$WASTE
EOT
if [ -f .demo/gated.txt ] && [ -f .demo/ungated.txt ]; then
  echo; echo "== side by side ($TESTS tests, 20 licenses)"; printf "%-24s %12s %12s\n" metric ungated gated
  for k in turnaround_s passed failed_design infra_exhausted attempts_run license_exits no_license_checkouts wasted_pod_seconds; do
    printf "%-24s %12s %12s\n" $k "$(grep "^$k=" .demo/ungated.txt | cut -d= -f2)" "$(grep "^$k=" .demo/gated.txt | cut -d= -f2)"; done
fi
