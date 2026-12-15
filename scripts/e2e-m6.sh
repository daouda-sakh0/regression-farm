#!/usr/bin/env bash
# M6 acceptance: with desk users active, license quotas track desk usage and the farm's
# no-license exits stay rare; with licensed down, dispatch and admission pause and resume on
# recovery, and no job is charged as a design failure. Requires `make up images deploy`.
set -uo pipefail
cd "$(dirname "$0")/.."
go build -o bin/regress ./cmd/regress
kubectl -n farm-system port-forward svc/farmd 18084:8080 >/dev/null 2>&1 & P1=$!
kubectl -n farm-system port-forward svc/licensed 18085:8080 >/dev/null 2>&1 & P2=$!
trap 'kill $P1 $P2 2>/dev/null; kubectl -n farm-system scale deploy/deskusers --replicas=0 >/dev/null; curl -s -XPOST localhost:18085/admin/faults -d "{}" >/dev/null' EXIT
sleep 2
export FARMD_URL=http://localhost:18084
fail=0; ok() { echo "PASS: $1"; }; bad() { echo "FAIL: $1"; fail=1; }
field() { bin/regress status "$1" | tr ' ' '\n' | grep "^$2=" | cut -d= -f2; }
done_() { [ "$(field "$1" done)" = true ]; }
psql() { kubectl -n farm-system exec postgres-0 -- psql -U farm -At -c "$1"; }
qsum() { kubectl get clusterqueues cq-team-a cq-team-b cq-team-c -o jsonpath='{range .items[*]}{.spec.resourceGroups[0].flavors[0].resources[2].nominalQuota}{"\n"}{end}' | paste -sd+ - | bc; }

echo "== desk users on a 120 s wave (0..8 licenses) while two teams run 400 tests each"
kubectl -n farm-system set env deploy/deskusers DESK_PERIOD=120 DESK_MAX=8 >/dev/null
kubectl -n farm-system scale deploy/deskusers --replicas=1 >/dev/null
kubectl -n farm-system rollout status deploy/deskusers --timeout=60s >/dev/null
A=$(bin/regress submit --team team-a --tier development --tests 400 --owner erin)
B=$(bin/regress submit --team team-b --tier development --tests 400 --owner erin)
maxd=0; qmin=99; qmax=0; q_at_maxd=99; t0=$(date +%s)
echo "  t(s) desk_est quota_sum"
while :; do
  d=$(psql "select greatest(0,desk_estimate) from license_snapshots order by at desc limit 1"); q=$(qsum)
  echo "  $(( $(date +%s) - t0 )) $d $q"
  [ "$q" -lt "$qmin" ] && qmin=$q; [ "$q" -gt "$qmax" ] && qmax=$q
  if [ "$d" -gt "$maxd" ]; then maxd=$d; q_at_maxd=$q; fi
  done_ "$A" && done_ "$B" && [ $(( $(date +%s) - t0 )) -ge 130 ] && break
  [ $(( $(date +%s) - t0 )) -gt 900 ] && break
  sleep 5
done
kubectl -n farm-system scale deploy/deskusers --replicas=0 >/dev/null
echo "desk estimate peaked at $maxd (quota sum then $q_at_maxd); quota sum ranged $qmin..$qmax"
[ "$maxd" -ge 5 ] && ok "desk users were seen (peak estimate $maxd)" || bad "desk estimate never rose (peak $maxd)"
[ "$qmax" -ge 17 ] && [ "$qmin" -le 14 ] && ok "quotas moved with the wave ($qmin..$qmax)" || bad "quotas did not track desk usage ($qmin..$qmax)"
[ $(( q_at_maxd + maxd )) -le 22 ] && ok "at peak desk use, quota sum + desk ($q_at_maxd + $maxd) stayed within pool + slack" || bad "quota ignored desk peak: $q_at_maxd + $maxd"
done_ "$A" && done_ "$B" && ok "both regressions finished" || bad "regressions unfinished"
read -r LIC ALL < <(psql "select count(*) filter (where e.cause='infra:license'), count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id in ('$A','$B') and e.type='finished'" | tr '|' ' ')
echo "farm no-license exits: $LIC of $ALL attempts"
[ $(( LIC * 100 )) -lt $(( ALL * 5 )) ] && ok "no-license exits rare (<5%)" || bad "no-license exits $LIC/$ALL"

echo "== license server down for 30 s mid-run"
sleep 10 # let desk-free snapshots restore quotas
C=$(bin/regress submit --team team-c --tier development --tests 200 --owner frank)
sleep 15
curl -s -XPOST localhost:18085/admin/faults -d '{"down":true}' >/dev/null; echo "licensed down at $(date +%T)"
sleep 10
P0=$(psql "select count(*) from jobs where regression_id='$C' and status='pending'"); Q0=$(qsum)
sleep 20
P1n=$(psql "select count(*) from jobs where regression_id='$C' and status='pending'")
curl -s -XPOST localhost:18085/admin/faults -d '{}' >/dev/null; echo "licensed up at $(date +%T)"
echo "pending after 10 s down: $P0, after 30 s down: $P1n; quota sum while down: $Q0"
[ "$Q0" = 0 ] && ok "admission held: license quotas 0 while down" || bad "quotas while down: $Q0"
[ "$P1n" -ge "$P0" ] && ok "nothing dispatched while paused (pending $P0 -> $P1n)" || bad "pending fell while paused ($P0 -> $P1n)"
for i in $(seq 1 600); do done_ "$C" && break; sleep 1; done
done_ "$C" && ok "regression finished after recovery" || bad "regression stuck after recovery"
LOG=$(kubectl -n farm-system logs deploy/farmd --since=10m)
echo "$LOG" | grep -q "dispatch paused" && echo "$LOG" | grep -q "dispatch resumes" && ok "farmd logged pause and resume" || bad "no pause/resume in farmd log"
bin/regress status "$C"
M=$(psql "select count(*) from jobs j where j.regression_id='$C' and j.status='failed_design' and not exists (select 1 from job_events e where e.job_id=j.id and e.attempt=j.attempt and e.type='finished' and e.cause='design')")
[ "$M" = 0 ] && ok "every failed_design job's last attempt was a real design failure" || bad "$M jobs charged as design failures"
psql "select coalesce(e.cause,'-'), count(*) from job_events e join jobs j on j.id=e.job_id where j.regression_id='$C' and e.type='finished' group by 1 order by 2 desc"
sleep 6; bin/regress check && ok "regress check" || bad "regress check"
exit $fail
