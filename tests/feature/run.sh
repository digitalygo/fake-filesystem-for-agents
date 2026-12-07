#!/usr/bin/env bash
# run.sh — feature test layer.
#
# Validates compose infrastructure state and runs Go feature integration tests
# against real services inside Docker on the compose network.
#
# The api, migrate, and converter images are built from the test-only
# tests/feature/coverage.Dockerfile through tests/feature/compose.coverage.yaml,
# so the repository coverage harness receives GOCOVERDIR counters from all
# three binaries. Production Dockerfile and compose.yaml are not modified.
#
# Requires: docker compose.
# Usage:
#   ./tests/feature/run.sh
#
# Coverage artifacts (written under coverage/ by default):
#   feature.out                       Go feature-test profile
#   covdata/{api,migrate,converter}/  raw GOCOVERDIR counter directories
#   feature.run-id                    provenance marker checked by
#                                     scripts/coverage/run.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COMPOSE_FILE="${REPO_ROOT}/compose.yaml"
COVERAGE_COMPOSE_FILE="${REPO_ROOT}/tests/feature/compose.coverage.yaml"
HEALTH_TIMEOUT=90
GO_IMAGE="golang:1.26.10-alpine3.24@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca"
MODULE_PATH="github.com/digitalygo/fake-filesystem-for-agents"
DOCKER_BIN="${DOCKER:-docker}"

COVERAGE_DIR="${COVERAGE_DIR:-${REPO_ROOT}/coverage}"
COVERAGE_GOVERDIR="${COVERAGE_GOVERDIR:-${COVERAGE_DIR}/covdata}"
COVERAGE_FEATURE_PROFILE="${COVERAGE_FEATURE_PROFILE:-${COVERAGE_DIR}/feature.out}"
COVERAGE_RUN_ID="${COVERAGE_RUN_ID:-}"

PASS=0
FAIL=0
COVERAGE_FLUSHED=0

pass() { PASS=$((PASS + 1)); echo "  PASS: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

case "${COVERAGE_FEATURE_PROFILE}" in
  "${REPO_ROOT}"/*) ;;
  *)
    echo "ERROR: COVERAGE_FEATURE_PROFILE must be inside the repository: ${COVERAGE_FEATURE_PROFILE}" >&2
    exit 1
    ;;
esac
FEATURE_PROFILE_CONTAINER="/workspace/${COVERAGE_FEATURE_PROFILE#"${REPO_ROOT}/"}"

export COVERAGE_GOVERDIR

COMPOSE=("${DOCKER_BIN}" compose -f "${COMPOSE_FILE}" -f "${COVERAGE_COMPOSE_FILE}")

flush_coverage_counters() {
  if [ "${COVERAGE_FLUSHED}" -eq 1 ]; then
    return 0
  fi
  COVERAGE_FLUSHED=1

  echo ""
  echo "=== feature: stopping api + converter to flush coverage counters ==="
  # Graceful stop first. api handles SIGTERM and exits normally; the converter
  # coverage build has a test-only SIGTERM handler that writes counters before
  # exiting. migrate already flushed on its normal one-shot exit.
  "${COMPOSE[@]}" stop --timeout 20 api converter 2>/dev/null || true

  local service count
  for service in api migrate converter; do
    count=$(find "${COVERAGE_GOVERDIR}/${service}" -maxdepth 1 -type f -name 'covcounters.*' 2>/dev/null | wc -l | tr -d ' ' || true)
    echo "  ${service}: ${count:-0} coverage counter file(s)"
  done
}

# shellcheck disable=SC2329 # Invoked indirectly by the EXIT trap below.
cleanup() {
  flush_coverage_counters
  echo ""
  echo "=== feature: tearing down ==="
  "${COMPOSE[@]}" down --volumes --remove-orphans 2>/dev/null || true
}
trap cleanup EXIT

# Tear down any previous stack before recreating coverage directories. Old
# coverage-instrumented containers must not flush counters into the new run's
# artifact directories while they shut down.
"${COMPOSE[@]}" down --volumes --remove-orphans 2>/dev/null || true

# Fresh feature-layer artifacts for this run. scripts/coverage/run.sh also
# recreates the whole coverage directory; this keeps the feature layer usable
# standalone without reusing old counters.
mkdir -p "${COVERAGE_DIR}"
rm -f "${COVERAGE_FEATURE_PROFILE}" "${COVERAGE_DIR}/feature.run-id"
rm -rf \
  "${COVERAGE_GOVERDIR}/api" \
  "${COVERAGE_GOVERDIR}/migrate" \
  "${COVERAGE_GOVERDIR}/converter"
mkdir -p \
  "${COVERAGE_GOVERDIR}/api" \
  "${COVERAGE_GOVERDIR}/migrate" \
  "${COVERAGE_GOVERDIR}/converter"
# The binaries run as UID/GID 65534 and must write to these bind mounts.
chmod 0777 \
  "${COVERAGE_GOVERDIR}/api" \
  "${COVERAGE_GOVERDIR}/migrate" \
  "${COVERAGE_GOVERDIR}/converter"

if [ -n "${COVERAGE_RUN_ID}" ]; then
  printf '%s\n' "${COVERAGE_RUN_ID}" > "${COVERAGE_DIR}/feature.run-id"
fi

echo "=== feature: infrastructure validation ==="

if [ ! -f "${COMPOSE_FILE}" ]; then
  fail "compose.yaml not found"
  exit 1
fi
pass "compose.yaml exists"

if [ ! -f "${COVERAGE_COMPOSE_FILE}" ]; then
  fail "coverage compose overlay not found"
  exit 1
fi
if [ ! -f "${REPO_ROOT}/tests/feature/coverage.Dockerfile" ]; then
  fail "coverage Dockerfile not found"
  exit 1
fi
pass "coverage build assets exist"

echo ""
echo "--- starting postgres + blob-storage ---"
"${COMPOSE[@]}" up -d postgres blob-storage 2>&1 | sed 's/^/  /'
pass "compose up triggered"

echo ""
echo "--- waiting up to ${HEALTH_TIMEOUT}s for all services to become healthy ---"
ELAPSED=0
INTERVAL=3
ALL_HEALTHY=0
while [ "${ELAPSED}" -lt "${HEALTH_TIMEOUT}" ]; do
  PG_HEALTHY=0
  BS_HEALTHY=0

  PG_STATUS=$("${COMPOSE[@]}" ps --format json postgres 2>/dev/null | \
    head -1 | sed -n 's/.*"Health":"\([^"]*\)".*/\1/p')
  [ -z "${PG_STATUS}" ] && PG_STATUS="unknown"

  BS_STATUS=$("${COMPOSE[@]}" ps --format json blob-storage 2>/dev/null | \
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
"${COMPOSE[@]}" ps --format 'table {{.Service}}\t{{.Status}}\t{{.Health}}' 2>&1 | sed 's/^/  /'
pass "compose ps succeeded"

echo ""
echo "--- postgres connectivity ---"
if "${COMPOSE[@]}" exec -T postgres pg_isready -U vfs -d vfs 2>&1 | grep -q "accepting"; then
  pass "postgres is accepting connections"
else
  fail "postgres not accepting connections"
fi

echo ""
echo "--- postgres ltree extension ---"
LTREE_COUNT=$("${COMPOSE[@]}" exec -T postgres \
  psql -U vfs -d vfs -tAc "SELECT count(*) FROM pg_available_extensions WHERE name = 'ltree';" 2>&1 || true)
if echo "${LTREE_COUNT}" | grep -q '1'; then
  pass "ltree extension available"
else
  fail "ltree extension not available (got: ${LTREE_COUNT})"
fi

echo ""
echo "--- blob-storage reachability ---"
if "${COMPOSE[@]}" exec -T blob-storage \
  nc -z localhost 8333 2>/dev/null; then
  pass "blob-storage port 8333 reachable"
else
  fail "blob-storage port 8333 not reachable"
fi

echo ""
echo "--- s3 auth: wrong credentials must fail ---"
if "${COMPOSE[@]}" run --rm --entrypoint aws \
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
"${COMPOSE[@]}" up --exit-code-from blob-storage-init blob-storage-init 2>/dev/null
INIT_RC=$?
if [ "${INIT_RC}" -eq 0 ]; then
  pass "blob-storage-init completed (bucket created)"
else
  fail "blob-storage-init failed (exit code ${INIT_RC})"
fi

echo ""
echo "--- s3 auth: correct credentials must succeed ---"
if "${COMPOSE[@]}" run --rm --entrypoint aws \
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
  if "${COMPOSE[@]}" run --rm --entrypoint aws \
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
PG_USER=$("${COMPOSE[@]}" exec -T postgres id -u 2>/dev/null || echo "n/a")
echo "  postgres user: ${PG_USER}"
if [ "${PG_USER}" = "999" ]; then
  pass "postgres runs as UID 999 (non-root)"
else
  fail "postgres UID is ${PG_USER}, expected 999"
fi

echo ""
echo "--- building coverage-instrumented api + migrate + converter ---"
# Build all three explicitly so a previous normal image can never satisfy a
# service dependency. The coverage overlay selects the instrumented targets.
if ! "${COMPOSE[@]}" build api migrate converter 2>&1 | sed 's/^/  /'; then
  fail "coverage image build failed"
  exit 1
fi
pass "coverage images built"

echo ""
echo "--- starting coverage-instrumented API + migrate + converter ---"
# docker compose up -d api auto-runs migrate first because api depends_on
# migrate with condition: service_completed_successfully. The coverage overlay
# also starts the instrumented converter required by the API.
# Enable archive jobs for feature test coverage.
ARCHIVE_JOBS_ENABLED=true "${COMPOSE[@]}" up -d api 2>&1 | sed 's/^/  /'
API_UP_RC=$?
if [ "${API_UP_RC}" -eq 0 ]; then
  pass "API + migrate + converter started"
else
  fail "API start failed (exit code ${API_UP_RC})"
fi

echo ""
echo "--- waiting up to 30s for API to become healthy ---"
API_ELAPSED=0
API_INTERVAL=3
API_HEALTHY=0
while [ "${API_ELAPSED}" -lt 30 ]; do
  API_STATUS=$("${COMPOSE[@]}" ps --format json api 2>/dev/null | \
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
  "${COMPOSE[@]}" logs api 2>&1 | tail -20 | sed 's/^/  /'
  fail "API service not healthy after 30s"
fi

echo ""
echo "--- API health/readiness check ---"
API_READY=$("${COMPOSE[@]}" exec -T api wget -q -O - http://localhost:8080/readyz 2>/dev/null || echo "")
if echo "${API_READY}" | grep -qF '"status":"ready"'; then
  pass "API /readyz reports ready"
else
  fail "API /readyz did not report ready (got: ${API_READY})"
fi

echo ""
echo "--- Go feature tests ---"
# shellcheck disable=SC2016 # Go template expressions are not shell expansions.
COMPOSE_NETWORK=$("${DOCKER_BIN}" inspect vfs-postgres --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{end}}' 2>/dev/null || echo "")
BLOB_IP=$("${DOCKER_BIN}" inspect vfs-blob-storage --format '{{(index .NetworkSettings.Networks "'"${COMPOSE_NETWORK}"'").IPAddress}}' 2>/dev/null)
API_IP=$("${DOCKER_BIN}" inspect vfs-api --format '{{(index .NetworkSettings.Networks "'"${COMPOSE_NETWORK}"'").IPAddress}}' 2>/dev/null)
GO_FEATURE_RC=0
"${DOCKER_BIN}" run --rm \
  --user "$(id -u):$(id -g)" \
  --network "${COMPOSE_NETWORK}" \
  --add-host "blob-storage:${BLOB_IP}" \
  --add-host "api:${API_IP}" \
  --volume "${REPO_ROOT}:/workspace" \
  --workdir /workspace \
  --env GOCACHE=/tmp/gocache \
  --env GOMODCACHE=/tmp/gomodcache \
  --env GOPATH=/go \
  --env GOFLAGS=-mod=readonly \
  --env POSTGRES_DSN="postgres://vfs:vfs-dev-password@postgres:5432/vfs?sslmode=disable" \
  --env S3_ENDPOINT="http://blob-storage:8333" \
  --env S3_ACCESS_KEY_ID="fake-api-key" \
  --env S3_SECRET_ACCESS_KEY="fake-api-secret" \
  --env S3_BUCKET="vfs-blobs" \
  --env S3_KEY_PREFIX="vfs/local" \
  --env S3_REGION="us-east-1" \
  --env S3_USE_PATH_STYLE="true" \
  --env API_HOST="api" \
  --env API_PORT="8080" \
  "${GO_IMAGE}" \
  go test -tags=feature -count=1 -timeout 120s -v -coverpkg=${MODULE_PATH}/... -coverprofile="${FEATURE_PROFILE_CONTAINER}" ./tests/feature/ ./internal/vfs/managed/ 2>&1 | sed 's/^/  /' || GO_FEATURE_RC=$?
if [ "${GO_FEATURE_RC}" -eq 0 ]; then
  pass "Go feature tests passed"
else
  fail "Go feature tests failed (exit code ${GO_FEATURE_RC})"
fi

echo ""
echo "--- flushing coverage counters before teardown ---"
flush_coverage_counters

echo ""
echo "=== feature test results: ${PASS} passed, ${FAIL} failed ==="

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
exit 0
