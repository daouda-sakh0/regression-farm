#!/usr/bin/env bash
# M5 acceptance: progress updates live from the aggregator; failing tests are listed with
# log tails; the nightly CronJob submits once per night; the team report shows turnaround
# p50/p95 and pass rates. Requires `make up images deploy`.
set -uo pipefail
cd "$(dirname "$0")/.."
go build -o bin/regress ./cmd/regress
kubectl -n farm-system port-forward svc/farmd 18083:8080 >/dev/null 2>&1 & P1=$!
trap 'kill $P1 2>/dev/null' EXIT
export FARMD_URL=http://localhost:18083
FF=$(mktemp); RF=$(mktemp)
fail=0; ok() { echo "PASS: $1"; }; bad() { echo "FAIL: $1"; fail=1; }
field() { bin/regress status "$1" | tr ' ' '\n' | grep "^$2=" | cut -d= -f2; }
waitdone() { for i in $(seq 1 900); do [ "$(field "$1" done)" = true ] && return 0; sleep 1; done; return 1; }
psql() { kubectl -n farm-system exec postgres-0 -- psql -U farm -At -c "$1"; }
kubectl -n farm-system set env deploy/farmd SIM_TOOL_CRASH_PCT=2 SIM_OOM_PCT=0 SIM_CRASH_PCT=0 SIM_HANG_PCT=0 SIM_FLAKY_PCT- >/dev/null
kubectl -n farm-system rollout status deploy/farmd --timeout=120s >/dev/null; sleep 3
kill $P1 2>/dev/null; kubectl -n farm-system port-forward svc/farmd 18083:8080 >/dev/null 2>&1 & P1=$!; sleep 2

echo "== live progress (300 tests, 2% tool crashes)"
R=$(bin/regress submit --team team-c --tier development --tests 300 --owner dave)
seen=(); for i in $(seq 1 600); do
  line=$(bin/regress status "$R"); p=$(echo "$line" | tr ' ' '\n' | grep '^passed=' | cut -d= -f2)
  [ "${#seen[@]}" = 0 ] || [ "${seen[${#seen[@]}-1]}" != "$p" ] && seen+=("$p")
  echo "$line" | grep -q 'done=true' && break; sleep 2
done
echo "distinct passed counts seen while running: ${seen[*]}"
[ "${#seen[@]}" -ge 4 ] && ok "progress advanced through ${#seen[@]} distinct values" || bad "progress did not update live"
[ "$(field $R done)" = true ] && ok "regression done" || bad "regression not done"
row=$(psql "select total, queued+running+passed+failed_design+flaky+infra_exhausted, done from regression_progress where regression_id='$R'")
[ "$row" = "300|300|t" ] && ok "regression_progress row adds up and is done ($row)" || bad "regression_progress row: $row"

echo "== failures with log tails"
bin/regress failures "$R" | tee "$FF" | head -20
FD=$(field $R failed_design)
DS=$(sed -n '/^== DESIGN/,/^== FLAKY/p' "$FF")
NE=$(echo "$DS" | grep -c '^-- '); NT=$(echo "$DS" | grep -c '^   |.*TEST FAILED')
[ "$FD" -ge 1 ] && [ "$NE" = "$FD" ] && [ "$NT" = "$FD" ] && ok "$FD design failures listed, each with a TEST FAILED log tail" || bad "design failures $FD, listed $NE, tails with TEST FAILED $NT"
rm -f "$FF"

echo "== nightly CronJob: two fires on the same night submit once"
T=$(date +%s)
kubectl -n farm-system create job --from=cronjob/nightly-team-a nightly-e2e-$T-1 >/dev/null
kubectl -n farm-system create job --from=cronjob/nightly-team-a nightly-e2e-$T-2 >/dev/null
kubectl -n farm-system wait --for=condition=complete job/nightly-e2e-$T-1 job/nightly-e2e-$T-2 --timeout=120s >/dev/null
N1=$(kubectl -n farm-system logs job/nightly-e2e-$T-1); N2=$(kubectl -n farm-system logs job/nightly-e2e-$T-2)
echo "fire 1 -> $N1, fire 2 -> $N2"
[ -n "$N1" ] && [ "$N1" = "$N2" ] && ok "both fires returned the same regression" || bad "nightly double-submitted"
K=$(psql "select idempotency_key||' '||tier||' '||type from regressions where id='$N1'")
echo "$K" | grep -q "^nightly-team-a-$(date -u +%F) nightly nightly$" && ok "nightly regression keyed by date ($K)" || bad "nightly regression: $K"
waitdone "$N1" && ok "nightly regression finished" || bad "nightly stuck"

echo "== team reports"
bin/regress report --team team-c --since 1h | tee "$RF"
grep -Eq 'p50=[0-9.]+s p95=[0-9.]+s \(n=[1-9]' "$RF" && grep -q 'pass rate: [0-9]' "$RF" && ok "team-c report has turnaround p50/p95 and pass rate" || bad "team-c report"
grep -q 'infra retry rate: [1-9]' "$RF" && ok "infra retry rate reflects injected crashes" || bad "infra retry rate is zero"
bin/regress report --team team-a --since 1h | grep -E 'nightly +p50' && ok "team-a report breaks out the nightly tier" || bad "no nightly tier in team-a report"
rm -f "$RF"

kubectl -n farm-system set env deploy/farmd SIM_TOOL_CRASH_PCT- >/dev/null
kubectl -n farm-system rollout status deploy/farmd --timeout=120s >/dev/null; sleep 3
kill $P1 2>/dev/null; kubectl -n farm-system port-forward svc/farmd 18083:8080 >/dev/null 2>&1 & P1=$!; sleep 2
bin/regress check && ok "regress check" || bad "regress check"
exit $fail
