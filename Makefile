.PHONY: test up down images
test:
	./scripts/with-db.sh go test -race ./...
up:
	kind get clusters | grep -qx farm || kind create cluster --config deploy/kind/kind-config.yaml
	kubectl config use-context kind-farm
	./scripts/advertise-licenses.sh
	./scripts/install-kueue.sh
	kubectl apply -f deploy/farm/namespace.yaml
	./scripts/apply-kueue-config.sh
	kubectl apply -f deploy/farm/postgres.yaml
	kubectl -n farm-system rollout status statefulset/postgres --timeout=180s
down:
	kind delete cluster --name farm
CMDS ?= licensed fakesim farmd
images:
	@for c in $(CMDS); do \
	  docker build --platform linux/arm64 -f deploy/docker/Dockerfile --build-arg CMD=$$c -t farm/$$c:dev . || exit 1; \
	  kind load docker-image farm/$$c:dev --name farm || exit 1; \
	done
	docker build --platform linux/arm64 -f deploy/docker/Dockerfile.runner -t farm/runner:dev .
	kind load docker-image farm/runner:dev --name farm
deploy:
	kubectl apply -f deploy/farm/licensed.yaml -f deploy/farm/farmd.yaml
	kubectl -n farm-system rollout restart deploy/licensed deploy/farmd
	kubectl -n farm-system rollout status deploy/farmd --timeout=120s
.PHONY: deploy

.PHONY: demo-gated demo-ungated e2e
demo-gated:
	./scripts/demo-gating.sh gated
demo-ungated:
	./scripts/demo-gating.sh ungated
e2e:
	./scripts/e2e-m3.sh && ./scripts/e2e-m4.sh
