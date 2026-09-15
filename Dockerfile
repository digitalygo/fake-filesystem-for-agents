# syntax=docker/dockerfile:1
# Go 1.26.6 multi-stage build. Produces separate api, migrate, and converter binaries. Default build target: api (last stage).

# ── builder ────────────────────────────────────────────────────────────────
FROM golang:1.26.6-alpine3.24@sha256:3889b425f035be855a72fb4755265311293b6d414521f0a519d819df32222d83 AS builder
WORKDIR /build
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o api ./cmd/api
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o migrate ./cmd/migrate
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o converter ./cmd/converter

# ── migrate (one-shot migration target) ────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS migrate
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
COPY --from=builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# ── converter (internal sidecar target) ────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS converter
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]

# ── api (default target) ───────────────────────────────────────────────────
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS api
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget
COPY --from=builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]
