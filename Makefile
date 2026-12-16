.PHONY: test up down images help
test: ## Run Go tests (with a throwaway DB)
	./scripts/with-db.sh go test -race ./...
help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "; print "Usage: make <target>\n"} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
up: ## Create the kind cluster, Kueue, queues and Postgres
	kind get clusters | grep -qx farm || kind create cluster --config deploy/kind/kind-config.yaml
	kubectl config use-context kind-farm
	./scripts/advertise-licenses.sh
	./scripts/install-kueue.sh
	kubectl apply -f deploy/farm/namespace.yaml
	./scripts/apply-kueue-config.sh
	kubectl apply -f deploy/farm/postgres.yaml
	kubectl -n farm-system rollout status statefulset/postgres --timeout=180s
down: ## Delete the kind cluster
	kind delete cluster --name farm
CMDS ?= licensed fakesim farmd regress deskusers
images: ## Build arm64 images and load them into kind
	@for c in $(CMDS); do \
	  docker build --platform linux/arm64 -f deploy/docker/Dockerfile --build-arg CMD=$$c -t farm/$$c:dev . || exit 1; \
	  kind load docker-image farm/$$c:dev --name farm || exit 1; \
	done
	docker build --platform linux/arm64 -f deploy/docker/Dockerfile.runner -t farm/runner:dev .
	kind load docker-image farm/runner:dev --name farm
deploy: ## Apply farm manifests and restart licensed + farmd
	kubectl apply -f deploy/farm/licensed.yaml -f deploy/farm/farmd.yaml -f deploy/farm/nightly-cronjob.yaml -f deploy/farm/deskusers.yaml
	kubectl -n farm-system rollout restart deploy/licensed deploy/farmd
	kubectl -n farm-system rollout status deploy/farmd --timeout=120s
.PHONY: deploy

.PHONY: demo-gated demo-ungated demo-desk demo-tapeout demo-chaos demo-night monitoring dashboard e2e check
demo-tapeout: ## Demo: tape-out preempts lower tiers (e2e-m3)
	./scripts/e2e-m3.sh
demo-chaos: ## Demo: infra failures, retries and license leaks (e2e-m4)
	./scripts/e2e-m4.sh
demo-night: ## Demo: a full night on the farm, then check the dashboard
	./scripts/demo-night.sh
	./scripts/check-dashboard.sh
monitoring: ## Install Prometheus + Grafana and the farm dashboard
	./scripts/install-monitoring.sh
dashboard: ## Port-forward Grafana to http://localhost:3000 (admin / farm)
	@kubectl -n monitoring get svc monitoring-grafana >/dev/null 2>&1 || ./scripts/install-monitoring.sh
	@echo "Grafana: http://localhost:3000/d/regression-farm  (admin / farm)   Ctrl-C to stop"
	kubectl -n monitoring port-forward svc/monitoring-grafana 3000:80
demo-desk: ## Demo: desk users competing for licenses (e2e-m6)
	./scripts/e2e-m6.sh
check: ## Run the invariant checks against farmd
	@kubectl -n farm-system port-forward svc/farmd 18080:8080 >/dev/null 2>&1 & pf=$$!; sleep 2; \
	  go run ./cmd/regress --server http://127.0.0.1:18080 check; rc=$$?; kill $$pf; exit $$rc
demo-gated: ## Demo: run the workload with license gating ON
	./scripts/demo-gating.sh gated
demo-ungated: ## Demo: run the workload with license gating OFF
	./scripts/demo-gating.sh ungated
e2e: ## Run all end-to-end milestone checks (m3-m6)
	./scripts/e2e-m3.sh && ./scripts/e2e-m4.sh && ./scripts/e2e-m5.sh && ./scripts/e2e-m6.sh
