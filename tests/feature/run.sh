#!/usr/bin/env bash
# run.sh — feature test layer.
#
# Validates compose infrastructure state and runs Go feature integration tests
# against real services inside Docker on the compose network.
# Requires: docker compose.
# Usage:
#   ./tests/feature/run.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COMPOSE_FILE="${REPO_ROOT}/compose.yaml"
HEALTH_TIMEOUT=90
GO_IMAGE="golang:1.26.4-alpine3.22@sha256:727cfc3c40be55cd1bc9a4a059406b28a059857e3be752aa9d09531e12c20c56"
MODULE_PATH="github.com/digitalygo/fake-filesystem-for-agents"

PASS=0
FAIL=0

pass() { PASS=$((PASS + 1)); echo "  PASS: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

docker compose -f "${COMPOSE_FILE}" down --volumes --remove-orphans 2>/dev/null || true

cleanup() {
  echo ""
  echo "=== feature: tearing down ==="
  docker compose -f "${COMPOSE_FILE}" down --volumes --remove-orphans 2>/dev/null || true
}
trap cleanup EXIT

echo "=== feature: infrastructure validation ==="

if [ ! -f "${COMPOSE_FILE}" ]; then
  fail "compose.yaml not found"
  exit 1
fi
pass "compose.yaml exists"

echo ""
echo "--- starting postgres + blob-storage ---"
docker compose -f "${COMPOSE_FILE}" up -d postgres blob-storage 2>&1 | sed 's/^/  /'
pass "compose up triggered"

echo ""
echo "--- waiting up to ${HEALTH_TIMEOUT}s for all services to become healthy ---"
ELAPSED=0
INTERVAL=3
ALL_HEALTHY=0
while [ "${ELAPSED}" -lt "${HEALTH_TIMEOUT}" ]; do
  PG_HEALTHY=0
  BS_HEALTHY=0

  PG_STATUS=$(docker compose -f "${COMPOSE_FILE}" ps --format json postgres 2>/dev/null | \
    head -1 | sed -n 's/.*"Health":"\([^"]*\)".*/\1/p')
  [ -z "${PG_STATUS}" ] && PG_STATUS="unknown"

  BS_STATUS=$(docker compose -f "${COMPOSE_FILE}" ps --format json blob-storage 2>/dev/null | \
    head -1 | sed -n 's/.*"Health":"\([^"]*\)".*/\1/p')
  [ -z "${BS_STATUS}" ] && BS_STATUS="unknown"

  [ "${PG_STATUS}" = "healthy" ] && PG_HEALTHY=1
  [ "${BS_STATUS}" = "healthy" ] && BS_HEALTHY=1

  if [ "${PG_HEALTHY}" -eq 1 ] && [ "${BS_HEALTHY}" -eq 1 ]; then
    ALL_HEALTHY=1
    echo "  both services healthy after ${ELAPSED}s"
    break
  fi

  sleep "${INTERVAL}"
  ELAPSED=$((ELAPSED + INTERVAL))
done

if [ "${ALL_HEALTHY}" -eq 1 ]; then
  pass "all services healthy"
else
  echo "  postgres: ${PG_STATUS}, blob-storage: ${BS_STATUS}"
  fail "services not healthy after ${HEALTH_TIMEOUT}s"
fi

echo ""
echo "--- compose status ---"
docker compose -f "${COMPOSE_FILE}" ps --format 'table {{.Service}}\t{{.Status}}\t{{.Health}}' 2>&1 | sed 's/^/  /'
pass "compose ps succeeded"

echo ""
echo "--- postgres connectivity ---"
if docker compose -f "${COMPOSE_FILE}" exec -T postgres pg_isready -U vfs -d vfs 2>&1 | grep -q "accepting"; then
  pass "postgres is accepting connections"
else
  fail "postgres not accepting connections"
fi

echo ""
echo "--- postgres ltree extension ---"
LTREE_COUNT=$(docker compose -f "${COMPOSE_FILE}" exec -T postgres \
  psql -U vfs -d vfs -tAc "SELECT count(*) FROM pg_available_extensions WHERE name = 'ltree';" 2>&1 || true)
if echo "${LTREE_COUNT}" | grep -q '1'; then
  pass "ltree extension available"
else
  fail "ltree extension not available (got: ${LTREE_COUNT})"
fi

echo ""
echo "--- blob-storage reachability ---"
if docker compose -f "${COMPOSE_FILE}" exec -T blob-storage \
  nc -z localhost 8333 2>/dev/null; then
  pass "blob-storage port 8333 reachable"
else
  fail "blob-storage port 8333 not reachable"
fi

echo ""
echo "--- s3 auth: wrong credentials must fail ---"
if docker compose -f "${COMPOSE_FILE}" run --rm --entrypoint aws \
  -e AWS_ACCESS_KEY_ID=wrong-key \
  -e AWS_SECRET_ACCESS_KEY=wrong-secret \
  blob-storage-init \
  --endpoint-url http://blob-storage:8333 --no-verify-ssl s3 ls 2>/dev/null; then
  fail "S3 ls with wrong credentials should have failed"
else
  pass "S3 ls rejected with wrong credentials"
fi

echo ""
echo "--- blob-storage-init (bucket creation) ---"
docker compose -f "${COMPOSE_FILE}" up --exit-code-from blob-storage-init blob-storage-init 2>/dev/null
INIT_RC=$?
if [ "${INIT_RC}" -eq 0 ]; then
  pass "blob-storage-init completed (bucket created)"
else
  fail "blob-storage-init failed (exit code ${INIT_RC})"
fi

echo ""
echo "--- s3 auth: correct credentials must succeed ---"
if docker compose -f "${COMPOSE_FILE}" run --rm --entrypoint aws \
  blob-storage-init \
  --endpoint-url http://blob-storage:8333 --no-verify-ssl s3 ls s3://vfs-blobs 2>/dev/null; then
  pass "S3 ls with correct credentials succeeded"
else
  fail "S3 ls with correct credentials failed"
fi

echo ""
echo "--- s3 warm-up probe ---"
S3_READY=0
for i in $(seq 1 30); do
  if docker compose -f "${COMPOSE_FILE}" run --rm --entrypoint aws \
    blob-storage-init \
    --endpoint-url http://blob-storage:8333 --no-verify-ssl \
    s3 ls s3://vfs-blobs 2>/dev/null; then
    S3_READY=1
    echo "  S3 ready after ${i}s"
    break
  fi
  sleep 1
done
if [ "${S3_READY}" -eq 0 ]; then
  fail "S3 not ready after 30s"
else
  pass "S3 warm-up completed"
fi

echo ""
echo "--- container runtime user ---"
PG_USER=$(docker compose -f "${COMPOSE_FILE}" exec -T postgres id -u 2>/dev/null || echo "n/a")
echo "  postgres user: ${PG_USER}"
if [ "${PG_USER}" = "999" ]; then
  pass "postgres runs as UID 999 (non-root)"
else
  fail "postgres UID is ${PG_USER}, expected 999"
fi

echo ""
echo "--- starting API + migrate (auto-depends) ---"
# docker compose up -d api auto-runs migrate first because api depends_on
# migrate with condition: service_completed_successfully.
# Enable archive jobs for feature test coverage.
ARCHIVE_JOBS_ENABLED=true docker compose -f "${COMPOSE_FILE}" up -d --build api 2>&1 | sed 's/^/  /'
API_UP_RC=$?
if [ "${API_UP_RC}" -eq 0 ]; then
  pass "API + migrate started"
else
  fail "API start failed (exit code ${API_UP_RC})"
fi

echo ""
echo "--- waiting up to 30s for API to become healthy ---"
API_ELAPSED=0
API_INTERVAL=3
API_HEALTHY=0
while [ "${API_ELAPSED}" -lt 30 ]; do
  API_STATUS=$(docker compose -f "${COMPOSE_FILE}" ps --format json api 2>/dev/null | \
    head -1 | sed -n 's/.*"Health":"\([^"]*\)".*/\1/p')
  [ -z "${API_STATUS}" ] && API_STATUS="unknown"
  if [ "${API_STATUS}" = "healthy" ]; then
    API_HEALTHY=1
    echo "  API healthy after ${API_ELAPSED}s"
    break
  fi
  sleep "${API_INTERVAL}"
  API_ELAPSED=$((API_ELAPSED + API_INTERVAL))
done

if [ "${API_HEALTHY}" -eq 1 ]; then
  pass "API service healthy"
else
  echo "  API status: ${API_STATUS}"
  docker compose -f "${COMPOSE_FILE}" logs api 2>&1 | tail -20 | sed 's/^/  /'
  fail "API service not healthy after 30s"
fi

echo ""
echo "--- API health/readiness check ---"
API_READY=$(docker compose -f "${COMPOSE_FILE}" exec -T api wget -q -O - http://localhost:8080/readyz 2>/dev/null || echo "")
if echo "${API_READY}" | grep -qF '"status":"ready"'; then
  pass "API /readyz reports ready"
else
  fail "API /readyz did not report ready (got: ${API_READY})"
fi

echo ""
echo "--- Go feature tests ---"
COMPOSE_NETWORK=$(docker inspect vfs-postgres --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{end}}' 2>/dev/null || echo "")
BLOB_IP=$(docker inspect vfs-blob-storage --format '{{(index .NetworkSettings.Networks "'"${COMPOSE_NETWORK}"'").IPAddress}}' 2>/dev/null)
API_IP=$(docker inspect vfs-api --format '{{(index .NetworkSettings.Networks "'"${COMPOSE_NETWORK}"'").IPAddress}}' 2>/dev/null)
GO_FEATURE_RC=0
docker run --rm \
  --user "$(id -u):$(id -g)" \
  --network "${COMPOSE_NETWORK}" \
  --add-host "blob-storage:${BLOB_IP}" \
  --add-host "api:${API_IP}" \
  --volume "${REPO_ROOT}:/workspace" \
  --volume "${HOME}/go/pkg/mod:/go/pkg/mod" \
  --volume "${HOME}/.cache/go-build:/go-cache" \
  --workdir /workspace \
  --env GOCACHE=/go-cache \
  --env GOMODCACHE=/go/pkg/mod \
  --env GOPATH=/go \
  --env GOFLAGS=-mod=readonly \
  --env POSTGRES_DSN="postgres://vfs:vfs-dev-password@postgres:5432/vfs?sslmode=disable" \
  --env S3_ENDPOINT="http://blob-storage:8333" \
  --env S3_ACCESS_KEY_ID="fake-api-key" \
  --env S3_SECRET_ACCESS_KEY="fake-api-secret" \
  --env S3_BUCKET="vfs-blobs" \
  --env S3_REGION="us-east-1" \
  --env S3_USE_PATH_STYLE="true" \
  --env API_HOST="api" \
  --env API_PORT="8080" \
  "${GO_IMAGE}" \
  go test -tags=feature -count=1 -timeout 120s -v -coverpkg=${MODULE_PATH}/... -coverprofile=/workspace/coverage/feature.out ./tests/feature/ 2>&1 | sed 's/^/  /' || GO_FEATURE_RC=$?
if [ "${GO_FEATURE_RC}" -eq 0 ]; then
  pass "Go feature tests passed"
else
  fail "Go feature tests failed (exit code ${GO_FEATURE_RC})"
fi

echo ""
echo "=== feature test results: ${PASS} passed, ${FAIL} failed ==="

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
exit 0
