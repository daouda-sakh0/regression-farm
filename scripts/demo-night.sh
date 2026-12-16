#!/usr/bin/env bash
# M7 demo: a night on the farm. Desk users come and go, three teams run nightly and daytime
# regressions with 1% OOM and tool crashes, and a tape-out lands mid-run. Watch it on the
# dashboard (`make dashboard`); this script prints the outcome and checks invariants.
set -uo pipefail
cd "$(dirname "$0")/.."
go build -o bin/regress ./cmd/regress
kubectl -n farm-system set env deploy/farmd SIM_OOM_PCT=1 SIM_TOOL_CRASH_PCT=1 SIM_CRASH_PCT- SIM_HANG_PCT- >/dev/null
kubectl -n farm-system rollout status deploy/farmd --timeout=120s >/dev/null; sleep 3
kubectl -n farm-system port-forward svc/farmd 18086:8080 >/dev/null 2>&1 & P=$!
cleanup() { kill $P 2>/dev/null; kubectl -n farm-system scale deploy/deskusers --replicas=0 >/dev/null
  kubectl -n farm-system set env deploy/farmd SIM_OOM_PCT- SIM_TOOL_CRASH_PCT- >/dev/null; }
trap cleanup EXIT
sleep 2; export FARMD_URL=http://localhost:18086
kubectl -n farm-system set env deploy/deskusers DESK_PERIOD=240 DESK_MAX=8 >/dev/null
kubectl -n farm-system scale deploy/deskusers --replicas=1 >/dev/null
field() { bin/regress status "$1" | tr ' ' '\n' | grep "^$2=" | cut -d= -f2; }
declare -a IDS NAMES
sub() { IDS+=("$(bin/regress submit --team "$1" --tier "$2" --type "$3" --tests "$4" --owner "$5")"); NAMES+=("$1/$2/$3/$4"); }
echo "== $(date +%T) submitting the night's work"
sub team-a nightly nightly 300 nightly-bot
sub team-b nightly nightly 300 nightly-bot
sub team-c nightly nightly 300 nightly-bot
sub team-a development adhoc 150 alice
sub team-b critical adhoc 100 bob
sub team-c development adhoc 150 carol
sub team-b development adhoc 100 dan
for i in "${!IDS[@]}"; do echo "  ${IDS[$i]}  ${NAMES[$i]}"; done
sleep 60
echo "== $(date +%T) tape-out lands mid-run"
sub team-c tapeout adhoc 60 tapeout-lead; T=${IDS[${#IDS[@]}-1]}; echo "  $T  ${NAMES[${#NAMES[@]}-1]}"
t0=$(date +%s)
while :; do
  left=0; for id in "${IDS[@]}"; do [ "$(field "$id" done)" = true ] || left=$((left+1)); done
  echo "  $(date +%T) unfinished regressions: $left"
  [ $left = 0 ] && break; [ $(( $(date +%s) - t0 )) -gt 1800 ] && { echo "timed out"; break; }
  sleep 15
done
echo "== results"
for i in "${!IDS[@]}"; do printf '%-36s %-34s %s\n' "${IDS[$i]}" "${NAMES[$i]}" "$(bin/regress status "${IDS[$i]}" | grep -o 'passed=.*')"; done
for t in team-a team-b team-c; do echo "-- $t"; bin/regress report --team $t --since 2h | sed -n '3,9p'; done
bin/regress check
