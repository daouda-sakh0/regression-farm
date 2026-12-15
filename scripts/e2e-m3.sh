#!/usr/bin/env bash
# M3 acceptance: gating cap, tapeout priority, fair share. Requires `make up images deploy`.
set -uo pipefail
cd "$(dirname "$0")/.."
OUT=${OUT:-/tmp/m3}; mkdir -p "$OUT"
go build -o bin/regress ./cmd/regress
kubectl -n farm-system port-forward svc/farmd 18081:8080 >/dev/null 2>&1 & P1=$!
kubectl -n farm-system port-forward svc/licensed 18080:8080 >/dev/null 2>&1 & P2=$!
trap 'kill $P1 $P2 2>/dev/null' EXIT; sleep 2
export FARMD_URL=http://localhost:18081
fail=0
nolic() { curl -s localhost:18080/metrics | grep 'licensed_checkouts_total{result="no_license"}' | awk '{print $2}' | sed 's/^$/0/'; }
pend() { echo "$1" | awk '{print $1}'; }
field() { bin/regress status "$1" | tr ' ' '\n' | grep "^$2=" | cut -d= -f2; }
waitdone() { for i in $(seq 1 600); do [ "$(field "$1" done)" = true ] && return 0; sleep 1; done; return 1; }
ok() { echo "PASS: $1"; }; bad() { echo "FAIL: $1"; fail=1; }

echo "== A: 300 jobs, one team: never more than 20 running with a license"
N0=$(nolic); N0=${N0:-0}
scripts/sample.sh $OUT/a.csv 400 & S=$!
ID=$(bin/regress submit --team team-a --tier development --tests 300)
waitdone $ID && ok "A regression done ($(bin/regress status $ID))" || bad "A did not finish"
kill $S 2>/dev/null; wait $S 2>/dev/null
MAXP=$(awk -F, '{s=$2+$3+$4; if(s>m)m=s} END{print m+0}' $OUT/a.csv)
MAXU=$(awk -F, '{if($5>m)m=$5} END{print m+0}' $OUT/a.csv)
N1=$(nolic); N1=${N1:-0}
echo "max running pods=$MAXP max licensed in_use=$MAXU no_license checkouts delta=$((N1-N0))"
[ "$MAXU" -le 20 ] && [ "$MAXP" -le 20 ] && ok "A cap respected" || bad "A cap exceeded"
[ "$((N1-N0))" -eq 0 ] && ok "A invariant 3: no no_license checkouts" || bad "A no_license seen"
[ "$MAXU" -ge 15 ] && ok "A licenses well utilised (max in_use $MAXU)" || bad "A under-utilised: $MAXU"

echo "== B: tapeout submitted mid-run overtakes queued nightly"
NIGHT=$(bin/regress submit --team team-a --tier nightly --type nightly --tests 300)
sleep 15
T0=$(date +%s); TAPE=$(bin/regress submit --team team-a --tier tapeout --tests 30)
waitdone $TAPE; T1=$(date +%s)
NQ=$(field $NIGHT queued); NP=$(field $NIGHT passed)
echo "tapeout done in $((T1-T0))s; nightly at that moment: queued=$NQ passed=$NP"
[ "${NQ:-0}" -gt 50 ] && ok "B tapeout finished while nightly still had $NQ queued" || bad "B nightly was not left queued"
[ "$((T1-T0))" -le 60 ] && ok "B tapeout turnaround $((T1-T0))s" || bad "B tapeout slow"
waitdone $NIGHT && ok "B nightly eventually done ($(bin/regress status $NIGHT))" || bad "B nightly never finished"

echo "== C: two busy teams converge toward fair share"
scripts/sample.sh $OUT/c.csv 400 & S=$!
CA=$(bin/regress submit --team team-a --tier development --tests 300)
sleep 5
CB=$(bin/regress submit --team team-b --tier development --tests 300)
sleep 45   # let preemption/borrowing settle, then the sampled window is steady state
waitdone $CA; waitdone $CB
kill $S 2>/dev/null; wait $S 2>/dev/null
awk -F, -v s=$(( $(head -1 $OUT/c.csv | cut -d, -f1) + 25 )) '$1>=s && $2>0 && $3>0 {a+=$2;b+=$3;n++} END{printf "steady-state avg running: team-a=%.1f team-b=%.1f over %d samples\n", a/n, b/n, n; exit !(n>10 && (a/n-b/n<=4) && (b/n-a/n<=4))}' $OUT/c.csv \
  && ok "C shares within 4 of each other" || bad "C shares did not converge"
bin/regress status $CA; bin/regress status $CB
echo "== invariants"; bin/regress check && ok "invariants hold" || bad "invariant violation"
exit $fail
