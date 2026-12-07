# syntax=docker/dockerfile:1
# Test-only image build for the coverage harness.
#
# Production builds and compose.yaml continue to use the root Dockerfile with
# the normal binaries. This Dockerfile is used only by
# tests/feature/compose.coverage.yaml, which tests/feature/run.sh selects.
#
# All three binaries are built with repository-wide coverage instrumentation.
# The converter has no graceful shutdown in production main, so a build-tagged
# test-only signal helper is copied into its package inside this image build
# and enabled with -tags coverageflush. The host source tree, production
# Dockerfile, and production binary behavior are unchanged.
FROM golang:1.26.10-alpine3.24@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca AS coverage-builder
WORKDIR /build
COPY . .
ARG COVERAGE_PACKAGE=github.com/digitalygo/fake-filesystem-for-agents/...
COPY tests/feature/coveragesupport/converter_coverage_flush.go /build/cmd/converter/coverage_flush_testonly.go
RUN CGO_ENABLED=0 go build -trimpath -cover -covermode=atomic -coverpkg="${COVERAGE_PACKAGE}" -o api ./cmd/api \
    && CGO_ENABLED=0 go build -trimpath -cover -covermode=atomic -coverpkg="${COVERAGE_PACKAGE}" -o migrate ./cmd/migrate \
    && CGO_ENABLED=0 go build -trimpath -cover -covermode=atomic -coverpkg="${COVERAGE_PACKAGE}" -tags coverageflush -o converter ./cmd/converter

# ── migrate (one-shot coverage target) ─────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS coverage-migrate
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
COPY --from=coverage-builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# ── converter (internal sidecar coverage target) ───────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS coverage-converter
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=coverage-builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]

# ── api (coverage target) ──────────────────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS coverage-api
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget
COPY --from=coverage-builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]
