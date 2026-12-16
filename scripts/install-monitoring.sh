#!/usr/bin/env bash
# Installs kube-prometheus-stack (pinned) with farm scrape config, alert rules and the
# "Regression farm" Grafana dashboard.
set -euo pipefail
cd "$(dirname "$0")/.."
CHART_VERSION=96.2.2
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts >/dev/null 2>&1 || true
helm repo update prometheus-community >/dev/null
kubectl get ns monitoring >/dev/null 2>&1 || kubectl create ns monitoring
helm upgrade --install monitoring prometheus-community/kube-prometheus-stack --version "$CHART_VERSION" \
  -n monitoring -f deploy/monitoring/values.yaml --wait --timeout 10m
kubectl apply -f deploy/monitoring/scrape-and-rules.yaml -f deploy/monitoring/dashboard.yaml
