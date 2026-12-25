# syntax=docker/dockerfile:1
# Go 1.26.10 multi-stage build. Produces separate api, migrate, and converter binaries. Default build target: api (last stage).

# ── builder ────────────────────────────────────────────────────────────────
FROM golang:1.26.10-alpine3.24@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca AS builder
WORKDIR /build
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o api ./cmd/api
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o migrate ./cmd/migrate
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o converter ./cmd/converter

# ── migrate (one-shot migration target) ────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS migrate
ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local
ARG DIGITALYGO_CONTAINER_REVISION=unknown
ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}
LABEL org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}" org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
COPY --from=builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# ── converter (internal sidecar target) ────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS converter
ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local
ARG DIGITALYGO_CONTAINER_REVISION=unknown
ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}
LABEL org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}" org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]

# ── api (default target) ───────────────────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS api
ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local
ARG DIGITALYGO_CONTAINER_REVISION=unknown
ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}
LABEL org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}" org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget
COPY --from=builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]
