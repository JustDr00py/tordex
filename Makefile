# Everything runs in containers; the host needs only docker or podman.
# Override the compose command with: make COMPOSE="docker compose" ...

COMPOSE ?= $(shell \
	if command -v docker >/dev/null 2>&1; then echo "docker compose"; \
	elif command -v podman-compose >/dev/null 2>&1; then echo "podman-compose"; \
	else echo "podman compose"; fi)

DEV := $(COMPOSE) --profile dev run --rm dev

.PHONY: help build image-multiarch up up-dht down logs ps tidy fmt lint test test-integration ci

help: ## show targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-18s %s\n", $$1, $$2}'

build: ## build the tordex image
	$(COMPOSE) build tordex

PLATFORMS ?= linux/amd64,linux/arm64
IMAGE ?= localhost/tordex:$(or $(TORDEX_VERSION),dev)

image-multiarch: ## build a multi-arch image (PLATFORMS, IMAGE; PUSH=1 to push)
	@if command -v docker >/dev/null 2>&1 && docker buildx version >/dev/null 2>&1; then \
		docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(or $(TORDEX_VERSION),dev) \
			-t $(IMAGE) $(if $(PUSH),--push,) . ; \
	else \
		podman manifest rm $(IMAGE) >/dev/null 2>&1 || true; \
		podman build --platform $(PLATFORMS) --build-arg VERSION=$(or $(TORDEX_VERSION),dev) --manifest $(IMAGE) . && \
		$(if $(PUSH),podman manifest push --all $(IMAGE),true) ; \
	fi

up: build ## (re)build and start postgres + tordex in the background
	$(COMPOSE) up -d postgres
	# podman-compose keeps a running container on its old image even after a
	# rebuild, so recreate tordex explicitly (postgres is left alone).
	$(COMPOSE) up -d --no-deps --force-recreate tordex

up-dht: up ## also start the DHT crawler container
	$(COMPOSE) --profile dht up -d --no-deps --force-recreate tordex-dht

down: ## stop the stack (keeps volumes)
	$(COMPOSE) down

logs: ## follow tordex logs
	$(COMPOSE) logs -f tordex

ps: ## show service status
	$(COMPOSE) ps

tidy: ## go mod tidy
	$(DEV) go mod tidy

fmt: ## gofmt all files
	$(DEV) gofmt -w .

lint: ## gofmt check + go vet
	$(DEV) sh -c 'out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi; go vet ./...'

test: ## unit tests
	$(DEV) go test ./...

test-integration: ## integration tests against the compose postgres
	$(COMPOSE) up -d postgres
	$(DEV) go test -tags integration -count=1 ./...

ci: lint test build ## what CI runs
