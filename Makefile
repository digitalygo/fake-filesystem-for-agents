.PHONY: fmt test up down logs lint smoke

GO_IMAGE := golang:1.26.6-alpine3.24@sha256:3889b425f035be855a72fb4755265311293b6d414521f0a519d819df32222d83
REPO_ROOT := $(shell pwd)
GO_UID := $(shell id -u)
GO_GID := $(shell id -g)

DOCKER_GO_RUN = docker run --rm \
		--user "$(GO_UID):$(GO_GID)" \
		--volume "${REPO_ROOT}:/workspace" \
		--env GOCACHE=/tmp/gocache \
		--env GOMODCACHE=/tmp/gomodcache \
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
