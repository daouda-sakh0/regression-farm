.PHONY: test up down images
test:
	go test -race ./...
up:
	@echo "implemented in Task 2"; exit 1
down:
	kind delete cluster --name farm
images:
	@echo "implemented in Task 4"; exit 1
