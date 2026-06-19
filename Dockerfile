# syntax=docker/dockerfile:1
# Go 1.26.4 multi-stage build — produces separate api, migrate, and converter binaries.

# ── builder ────────────────────────────────────────────────────────────────
FROM golang:1.26.4-alpine3.22@sha256:727cfc3c40be55cd1bc9a4a059406b28a059857e3be752aa9d09531e12c20c56 AS builder
WORKDIR /build
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o api ./cmd/api
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o migrate ./cmd/migrate
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o converter ./cmd/converter

# ── api (default target) ───────────────────────────────────────────────────
FROM alpine:3.22@sha256:310c62b5e7ca5b08167e4384c68db0fd2905dd9c7493756d356e893909057601 AS api
RUN apk add --no-cache ca-certificates tzdata wget
COPY --from=builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]

# ── migrate (one-shot migration target) ────────────────────────────────────
FROM alpine:3.22@sha256:310c62b5e7ca5b08167e4384c68db0fd2905dd9c7493756d356e893909057601 AS migrate
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# ── converter (internal sidecar target) ────────────────────────────────────
FROM alpine:3.22@sha256:310c62b5e7ca5b08167e4384c68db0fd2905dd9c7493756d356e893909057601 AS converter
RUN apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]
