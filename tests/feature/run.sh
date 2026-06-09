#!/usr/bin/env bash
# run.sh — bootstrap feature test layer for Plan 1.
#
# Validates compose infrastructure state through real runtime boundaries.
# Does NOT pretend API or DB migrations exist. Verifies truthful Plan 1
# behavior: postgres starts healthy, blob-storage starts healthy,
# blob-storage-init creates the bucket, and containers respond to healthchecks.
#
# Requires: docker compose.
# Usage:
#   ./tests/feature/run.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COMPOSE_FILE="${REPO_ROOT}/compose.yaml"
HEALTH_TIMEOUT=90

PASS=0
FAIL=0

pass() { PASS=$((PASS + 1)); echo "  PASS: $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

# Force clean state before starting.
docker compose -f "${COMPOSE_FILE}" down --volumes --remove-orphans 2>/dev/null || true

cleanup() {
  echo ""
  echo "=== feature: tearing down ==="
  docker compose -f "${COMPOSE_FILE}" down --volumes --remove-orphans 2>/dev/null || true
}
trap cleanup EXIT

echo "=== feature: bootstrap infrastructure validation ==="

# Pre-flight: compose file must exist.
if [ ! -f "${COMPOSE_FILE}" ]; then
  fail "compose.yaml not found"
  exit 1
fi
pass "compose.yaml exists"

# ── start infrastructure ────────────────────────────────────────────────────
echo ""
echo "--- starting postgres + blob-storage ---"
docker compose -f "${COMPOSE_FILE}" up -d postgres blob-storage 2>&1 | sed 's/^/  /'
pass "compose up triggered"

# ── wait for both services to report healthy ─────────────────────────────────
echo ""
echo "--- waiting up to ${HEALTH_TIMEOUT}s for all services to become healthy ---"
ELAPSED=0
INTERVAL=3
ALL_HEALTHY=0
while [ "${ELAPSED}" -lt "${HEALTH_TIMEOUT}" ]; do
  # Check health status of both required services.
  # Extract "Health" field from docker compose ps JSON output using only grep+sed.
  # Format: {"Health":"healthy","Service":"postgres",...}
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

# ── compose status ──────────────────────────────────────────────────────────
echo ""
echo "--- compose status ---"
docker compose -f "${COMPOSE_FILE}" ps --format 'table {{.Service}}\t{{.Status}}\t{{.Health}}' 2>&1 | sed 's/^/  /'
pass "compose ps succeeded"

# ── postgres connectivity ───────────────────────────────────────────────────
echo ""
echo "--- postgres connectivity ---"
if docker compose -f "${COMPOSE_FILE}" exec -T postgres pg_isready -U vfs -d vfs 2>&1 | grep -q "accepting"; then
  pass "postgres is accepting connections"
else
  fail "postgres not accepting connections"
fi

# ── postgres ltree extension ────────────────────────────────────────────────
echo ""
echo "--- postgres ltree extension ---"
LTREE_COUNT=$(docker compose -f "${COMPOSE_FILE}" exec -T postgres \
  psql -U vfs -d vfs -tAc "SELECT count(*) FROM pg_available_extensions WHERE name = 'ltree';" 2>&1 || true)
if echo "${LTREE_COUNT}" | grep -q '1'; then
  pass "ltree extension available"
else
  fail "ltree extension not available (got: ${LTREE_COUNT})"
fi

# ── blob-storage reachability ───────────────────────────────────────────────
# Internal TCP port probe via nc: auth-agnostic, no host port exposure needed.
echo ""
echo "--- blob-storage reachability ---"
if docker compose -f "${COMPOSE_FILE}" exec -T blob-storage \
  nc -z localhost 8333 2>/dev/null; then
  pass "blob-storage port 8333 reachable"
else
  fail "blob-storage port 8333 not reachable"
fi

# ── S3 auth: wrong credentials must fail ─────────────────────────────────────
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

# ── blob-storage-init (bucket creation) ─────────────────────────────────────
echo ""
echo "--- blob-storage-init (bucket creation) ---"
docker compose -f "${COMPOSE_FILE}" up --exit-code-from blob-storage-init blob-storage-init 2>/dev/null
INIT_RC=$?
if [ "${INIT_RC}" -eq 0 ]; then
  pass "blob-storage-init completed (bucket created)"
else
  fail "blob-storage-init failed (exit code ${INIT_RC})"
fi

# ── S3 auth: correct credentials must succeed ────────────────────────────────
echo ""
echo "--- s3 auth: correct credentials must succeed ---"
if docker compose -f "${COMPOSE_FILE}" run --rm --entrypoint aws \
  blob-storage-init \
  --endpoint-url http://blob-storage:8333 --no-verify-ssl s3 ls s3://vfs-blobs 2>/dev/null; then
  pass "S3 ls with correct credentials succeeded"
else
  fail "S3 ls with correct credentials failed"
fi

# ── container runtime user ──────────────────────────────────────────────────
echo ""
echo "--- container runtime user ---"
PG_USER=$(docker compose -f "${COMPOSE_FILE}" exec -T postgres id -u 2>/dev/null || echo "n/a")
echo "  postgres user: ${PG_USER}"
if [ "${PG_USER}" = "999" ]; then
  pass "postgres runs as UID 999 (non-root)"
else
  fail "postgres UID is ${PG_USER}, expected 999"
fi

# ── summary ──────────────────────────────────────────────────────────────────
echo ""
echo "=== feature test results: ${PASS} passed, ${FAIL} failed ==="

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
exit 0
