#!/usr/bin/env bash
# Runs every panel query of the "Regression farm" dashboard and reports which have data:
# Prometheus panels against Prometheus, table panels through Grafana's Postgres datasource.
set -uo pipefail
cd "$(dirname "$0")/.."
kubectl -n monitoring port-forward svc/monitoring-kube-prometheus-prometheus 19090:9090 >/dev/null 2>&1 & A=$!
kubectl -n monitoring port-forward svc/monitoring-grafana 13000:80 >/dev/null 2>&1 & B=$!
trap 'kill $A $B 2>/dev/null' EXIT
sleep 3
fail=0
D=$(kubectl -n monitoring get cm regression-farm-dashboard -o jsonpath='{.data.regression-farm\.json}')
curl -s -u admin:farm 'localhost:13000/api/search?query=Regression%20farm' | jq -e '.[] | select(.uid=="regression-farm")' >/dev/null \
  && echo "OK    grafana has dashboard 'Regression farm'" || { echo "FAIL  dashboard not loaded in grafana"; fail=1; }
while IFS=$'\t' read -r title expr; do
  n=$(curl -s localhost:19090/api/v1/query --data-urlencode "query=$expr" | jq '.data.result | map(select(.value[1] != "NaN")) | length')
  if [ "${n:-0}" -gt 0 ]; then printf 'OK    %-55s %s series\n' "$title" "$n"; else printf 'EMPTY %-55s %s\n' "$title" "$expr"; fail=1; fi
done < <(echo "$D" | jq -r '.panels[] | select(.datasource.type=="prometheus") | .title as $t | .targets[] | [$t, .expr] | @tsv')
while IFS=$'\t' read -r title sql; do
  body=$(jq -n --arg sql "$sql" '{queries:[{refId:"A",datasource:{uid:"farm-postgres"},rawSql:$sql,format:"table"}],from:"now-1h",to:"now"}')
  r=$(curl -s -u admin:farm -H 'Content-Type: application/json' localhost:13000/api/ds/query -d "$body")
  err=$(echo "$r" | jq -r '.results.A.error // empty'); rows=$(echo "$r" | jq '[.results.A.frames[]?.data.values[0] | length] | add // 0')
  if [ -z "$err" ]; then printf 'OK    %-55s %s rows\n' "$title" "$rows"; else printf 'FAIL  %-55s %s\n' "$title" "$err"; fail=1; fi
done < <(echo "$D" | jq -r '.panels[] | select(.type=="table") | [.title, (.targets[0].rawSql | gsub("\n"; " "))] | @tsv')
exit $fail
