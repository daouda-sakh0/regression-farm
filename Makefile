.PHONY: test up down images
test:
	go test -race ./...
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
CMDS ?= licensed fakesim
images:
	@for c in $(CMDS); do \
	  docker build --platform linux/arm64 -f deploy/docker/Dockerfile --build-arg CMD=$$c -t farm/$$c:dev . || exit 1; \
	  kind load docker-image farm/$$c:dev --name farm || exit 1; \
	done
