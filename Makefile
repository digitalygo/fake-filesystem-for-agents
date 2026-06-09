.PHONY: fmt test up down logs lint smoke

GO_IMAGE := golang:1.26.4-alpine3.22@sha256:727cfc3c40be55cd1bc9a4a059406b28a059857e3be752aa9d09531e12c20c56
REPO_ROOT := $(shell pwd)
GO_CACHE_HOST := $(HOME)/.cache/go-build
GO_UID := $(shell id -u)
GO_GID := $(shell id -g)

DOCKER_GO_RUN = docker run --rm \
		--user "$(GO_UID):$(GO_GID)" \
		--volume "${REPO_ROOT}:/workspace" \
		--volume "$(GO_CACHE_HOST):/go-cache" \
		--env GOCACHE=/go-cache \
		--env GOMODCACHE=/go/pkg/mod \
		--workdir /workspace \
		$(GO_IMAGE)

# fmt formats Go source files inside a Docker container (no host Go required).
fmt:
	$(DOCKER_GO_RUN) go fmt ./...

# test runs the authoritative test + coverage entrypoint.
# No host Go required — all Go execution happens inside Docker.
test:
	chmod +x ./scripts/coverage/run.sh ./tests/feature/run.sh
	./scripts/coverage/run.sh

# up starts containerized infrastructure via Docker Compose.
up:
	docker compose up --build -d

# down stops and removes containers, networks, and volumes.
down:
	docker compose down --volumes

# logs follows container logs for all services.
logs:
	docker compose logs -f

# lint runs go vet inside Docker (no host Go required).
lint:
	$(DOCKER_GO_RUN) go vet ./...

# smoke runs the bootstrap feature test suite as a quick infrastructure check.
smoke:
	chmod +x ./tests/feature/run.sh
	./tests/feature/run.sh
