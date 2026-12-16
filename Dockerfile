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
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS migrate
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
COPY --from=builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# ── converter (internal sidecar target) ────────────────────────────────────
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS converter
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]

# ── api (default target) ───────────────────────────────────────────────────
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS api
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget
COPY --from=builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]
