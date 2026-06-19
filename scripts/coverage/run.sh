#!/usr/bin/env bash
# run.sh — single authoritative repository test + coverage entrypoint.
#
# Runs unit tests with repository-wide coverage inside a Docker container
# (no host Go required), then runs bootstrap feature tests against compose
# infrastructure, and fails if coverage drops below 90%.
#
# Usage:
#   ./scripts/coverage/run.sh          # full test + coverage gate
#   COVERAGE_ONLY=1 ./scripts/coverage/run.sh   # skip feature tests

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COVERAGE_DIR="${REPO_ROOT}/coverage"
COVER_PROFILE="${COVERAGE_DIR}/cover.out"
COVERAGE_TARGET=90.0
GO_IMAGE="golang:1.26.4-alpine3.22@sha256:727cfc3c40be55cd1bc9a4a059406b28a059857e3be752aa9d09531e12c20c56"
MODULE_PATH="github.com/digitalygo/fake-filesystem-for-agents"

mkdir -p "${COVERAGE_DIR}"

# ── step 1: run unit tests inside Docker ────────────────────────────────────
echo "=== step 1: unit tests (Docker) ==="

docker run --rm \
  --user "$(id -u):$(id -g)" \
  --volume "${REPO_ROOT}:/workspace" \
  --volume "${HOME}/.cache/go-build:/go-cache" \
  --env GOCACHE=/tmp/fresh-gocache \
  --env GOMODCACHE=/go/pkg/mod \
  --workdir /workspace \
  "${GO_IMAGE}" \
  sh -c "
    # Filter to production packages only. -p=1 avoids OOM in resource-constrained Docker.
    pkgs=\$(go list ./... | grep -v '/tests/' | grep -v '/scripts/')
    go clean -cache -testcache
    go test -a -p=1 -coverpkg=${MODULE_PATH}/... -coverprofile=/workspace/coverage/cover.out -count=1 \${pkgs}
  "

# ── step 2: parse unit-test coverage total ──────────────────────────────────
echo ""
echo "=== step 2: unit-test coverage report ==="

if [ ! -f "${COVER_PROFILE}" ]; then
  echo "ERROR: coverage profile not found at ${COVER_PROFILE}" >&2
  exit 1
fi

COVERAGE_TOTAL=$(docker run --rm \
  --volume "${REPO_ROOT}:/workspace" \
  --workdir /workspace \
  "${GO_IMAGE}" \
  go tool cover -func=coverage/cover.out 2>&1 | tail -1 | awk '{print $NF}' | sed 's/%//')

echo "unit-test coverage: ${COVERAGE_TOTAL}% (threshold: ${COVERAGE_TARGET}%)"

# ── step 3: feature tests ───────────────────────────────────────────────────
FEATURE_RC=0
if [ "${COVERAGE_ONLY:-}" != "1" ] && [ -x "${REPO_ROOT}/tests/feature/run.sh" ]; then
  echo ""
  echo "=== step 3: feature tests ==="
  "${REPO_ROOT}/tests/feature/run.sh" || FEATURE_RC=$?

  # Merge feature coverage if available.
  FEATURE_COVER="${COVERAGE_DIR}/feature.out"
  if [ -f "${FEATURE_COVER}" ]; then
    echo ""
    echo "=== step 3b: merging feature coverage ==="
    # Proper merge: for duplicate blocks, keep the block with the higher
    # execution count so that zero-count feature blocks don't shadow
    # positive-count unit-test blocks.
    MERGED="${COVERAGE_DIR}/merged.out"
    cat "${COVER_PROFILE}" "${FEATURE_COVER}" | awk '
      /^mode:/ { if (!seen_mode) { print; seen_mode=1 } next }
      {
        key = $1 " " $2
        count = $NF
        if (!(key in best) || count+0 > best[key]+0) {
          best[key] = $0
        }
      }
      END {
        for (k in best) print best[k]
      }
    ' > "${MERGED}"
    mv "${MERGED}" "${COVER_PROFILE}"
    COVERAGE_TOTAL=$(docker run --rm \
      --volume "${REPO_ROOT}:/workspace" \
      --workdir /workspace \
      "${GO_IMAGE}" \
      go tool cover -func=coverage/cover.out 2>&1 | tail -1 | awk '{print $NF}' | sed 's/%//')
    echo "merged coverage: ${COVERAGE_TOTAL}% (threshold: ${COVERAGE_TARGET}%)"
  fi
else
  echo ""
  echo "=== step 3: feature tests (skipped) ==="
fi

# ── result: gate uses final COVERAGE_TOTAL ──────────────────────────────────
echo ""

# awk-based floating point comparison — no bc dependency.
COVERAGE_PASS="fail"
if awk -v total="${COVERAGE_TOTAL}" -v target="${COVERAGE_TARGET}" \
  'BEGIN { if (total >= target) exit 0; exit 1 }' 2>/dev/null; then
  COVERAGE_PASS="pass"
fi

if [ "${COVERAGE_PASS}" = "fail" ]; then
  echo "FAIL: coverage ${COVERAGE_TOTAL}% below ${COVERAGE_TARGET}% threshold" >&2
  exit 1
fi

if [ "${FEATURE_RC}" -ne 0 ]; then
  echo "FAIL: feature tests returned exit code ${FEATURE_RC}" >&2
  exit "${FEATURE_RC}"
fi

echo "coverage gate PASSED"
echo "all tests PASSED"
exit 0
