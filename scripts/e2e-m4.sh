#!/usr/bin/env bash
# M4 acceptance: fault injection is classified infra and retried; design failures are stable;
# exhausted retries notify with the cause. Requires `make up images deploy`.
set -uo pipefail
cd "$(dirname "$0")/.."
go build -o bin/regress ./cmd/regress
kubectl -n farm-system port-forward svc/farmd 18081:8080 >/dev/null 2>&1 & P1=$!
trap 'kill $P1 2>/dev/null' EXIT
export FARMD_URL=http://localhost:18081
fail=0; ok() { echo "PASS: $1"; }; bad() { echo "FAIL: $1"; fail=1; }
field() { bin/regress status "$1" | tr ' ' '\n' | grep "^$2=" | cut -d= -f2; }
waitdone() { for i in $(seq 1 900); do [ "$(field "$1" done)" = true ] && return 0; sleep 1; done; return 1; }
psql() { kubectl -n farm-system exec postgres-0 -- psql -U farm -At -c "$1"; }
setfaults() { kubectl -n farm-system set env deploy/farmd "$@" >/dev/null; kubectl -n farm-system rollout status deploy/farmd --timeout=120s >/dev/null; sleep 3
  pkill -f "port-forward svc/farmd" 2>/dev/null; kubectl -n farm-system port-forward svc/farmd 18081:8080 >/dev/null 2>&1 & P1=$!; sleep 2; }

echo "== baseline (no faults): which tests fail by design?"
setfaults SIM_FLAKY_PCT=0 SIM_OOM_PCT- SIM_CRASH_PCT- SIM_HANG_PCT- SIM_TOOL_CRASH_PCT- JOB_TIMEOUT=20
B=$(bin/regress submit --team team-a --tier development --tests 300); waitdone $B
BD=$(field $B failed_design); echo "baseline failed_design=$BD $(bin/regress status $B)"

echo "== chaos: OOM, CRASH, HANG, TOOL_CRASH at 2% each"
setfaults SIM_OOM_PCT=2 SIM_CRASH_PCT=2 SIM_HANG_PCT=2 SIM_TOOL_CRASH_PCT=2
C=$(bin/regress submit --team team-a --tier development --tests 300); waitdone $C && ok "chaos regression finished" || bad "chaos regression stuck"
bin/regress status $C
CD=$(field $C failed_design)
[ "$CD" = "$BD" ] && ok "design failures identical to baseline ($CD): faults never became design failures, design failures never retried away" || bad "failed_design $CD != baseline $BD"
echo "causes of finished attempts in chaos run:"
psql "select coalesce(cause,'-'),count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id='$C' and e.type='finished' group by 1 order by 2 desc"
for cause in infra:oom infra:timeout infra:tool_crash; do
  n=$(psql "select count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id='$C' and e.type='finished' and e.cause='$cause'")
  [ "$n" -ge 1 ] && ok "saw $n x $cause" || bad "no $cause observed"
done
R=$(psql "select count(*) from jobs where regression_id='$C' and attempt>1")
[ "$R" -ge 1 ] && ok "$R jobs were retried" || bad "no retries"
D=$(psql "select count(*) from jobs j where j.regression_id='$C' and j.status='failed_design' and exists (select 1 from job_events e where e.job_id=j.id and e.type='finished' and e.attempt=j.attempt and e.cause like 'infra:%')")
[ "$D" = 0 ] && ok "no failed_design job's last attempt is infra" || bad "$D mis-reported"

echo "== exhaustion: every attempt crashes -> notification with cause"
setfaults SIM_OOM_PCT=0 SIM_CRASH_PCT=0 SIM_HANG_PCT=0 SIM_TOOL_CRASH_PCT=100
X=$(bin/regress submit --team team-b --tier development --tests 5 --owner carol); waitdone $X
bin/regress status $X
[ "$(field $X infra_exhausted)" = 5 ] && [ "$(field $X failed_design)" = 0 ] && ok "5 infra_exhausted, 0 failed_design" || bad "exhaustion counts wrong"
N=$(curl -s "localhost:18081/v1/notifications?owner=carol" | grep -o '"cause":"infra:tool_crash"' | wc -l | tr -d ' ')
[ "$N" = 5 ] && ok "5 notifications with cause infra:tool_crash" || bad "notifications: $N"
sleep 4; U=$(psql "select count(*) from notifications where not sent"); [ "$U" = 0 ] && ok "notifier delivered (logged) all" || bad "$U unsent"

setfaults SIM_TOOL_CRASH_PCT-
echo "== invariants (2: leases returned, 4: infra never design)"
L=$(psql "select count(*) from license_leases where released_at is null"); [ "$L" = 0 ] && ok "no active leases left" || bad "$L leases still active"
sleep 35; IU=$(kubectl -n farm-system port-forward svc/licensed 18082:8080 >/dev/null 2>&1 & sleep 2; curl -s localhost:18082/usage; pkill -f "port-forward svc/licensed")
echo "licensed usage after TTL: $IU"; echo "$IU" | grep -q '"in_use":0' && ok "license server back to 0 in use" || bad "licenses leaked"
bin/regress check && ok "regress check" || bad "regress check"
exit $fail
