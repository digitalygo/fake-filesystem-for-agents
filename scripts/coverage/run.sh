#!/usr/bin/env bash
# run.sh — single authoritative repository test + coverage entrypoint.
#
# Full mode (the repository gate):
#   ./scripts/coverage/run.sh
#   - runs unit tests with repository-wide instrumentation;
#   - runs the feature suite against coverage-instrumented api, migrate, and
#     converter binaries with GOCOVERDIR bound to persistent artifacts;
#   - fails when any expected artifact is missing, stale, or unreadable;
#   - merges unit-test, feature-test, and feature-binary profiles;
#   - fails when the merged repository-wide statement coverage is below 90.0%.
#
# Unit-only diagnostic mode (NOT the repository gate):
#   COVERAGE_ONLY=1 ./scripts/coverage/run.sh
#   Reports unit-test coverage without executing the feature layer. It never
#   claims that the full repository gate passed.
#
# All coverage artifacts under coverage/ are recreated on every run.
# No host Go toolchain is required; all Go execution happens in Docker.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
COVERAGE_DIR="${REPO_ROOT}/coverage"
UNIT_PROFILE="${COVERAGE_DIR}/unit.out"
FEATURE_PROFILE="${COVERAGE_DIR}/feature.out"
BINARY_RAW_PROFILE="${COVERAGE_DIR}/binary.raw.out"
BINARY_PROFILE="${COVERAGE_DIR}/binary.out"
FINAL_PROFILE="${COVERAGE_DIR}/cover.out"
COVDATA_ROOT="${COVERAGE_DIR}/covdata"
COVDATA_MERGED="${COVDATA_ROOT}/merged"
FEATURE_RUN_ID_FILE="${COVERAGE_DIR}/feature.run-id"
FEATURE_RUNNER="${REPO_ROOT}/tests/feature/run.sh"
COVERAGE_TARGET=90.0
GO_IMAGE="golang:1.26.10-alpine3.24@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca"
MODULE_PATH="github.com/digitalygo/fake-filesystem-for-agents"
DOCKER="${DOCKER:-docker}"
export DOCKER

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

rel_path() {
  printf '%s' "${1#"${REPO_ROOT}/"}"
}

require_profile() {
  local profile="$1"
  local label="$2"

  [ -f "${profile}" ] || fail "${label} coverage profile is missing: ${profile}"
  [ -r "${profile}" ] || fail "${label} coverage profile is unreadable: ${profile}"
  [ -s "${profile}" ] || fail "${label} coverage profile is empty: ${profile}"

  head -n 1 "${profile}" | grep -Eq '^mode: [a-z]+$' ||
    fail "${label} coverage profile has no valid mode header: ${profile}"

  awk 'NR > 1 && NF == 3 { found = 1 } END { if (!found) exit 1 }' "${profile}" ||
    fail "${label} coverage profile contains no statement blocks: ${profile}"

  awk 'NR > 1 && NF == 3 && $3 + 0 > 0 { found = 1 } END { if (!found) exit 1 }' "${profile}" ||
    fail "${label} coverage profile contains no executed statements: ${profile}"
}

require_covdata() {
  local dir="$1"
  local label="$2"

  [ -d "${dir}" ] || fail "${label} GOCOVERDIR is missing: ${dir}"

  find "${dir}" -maxdepth 1 -type f -name 'covmeta.*' -size +0c -print -quit | grep -q . ||
    fail "${label} GOCOVERDIR has no coverage metadata: ${dir}"

  find "${dir}" -maxdepth 1 -type f -name 'covcounters.*' -size +0c -print -quit | grep -q . ||
    fail "${label} GOCOVERDIR has no flushed coverage counters: ${dir}"
}

prepare_coverage_artifacts() {
  # Fresh artifacts on every run. Removing the directory is what prevents a
  # stale profile from a previous run from satisfying the gate.
  rm -rf "${COVERAGE_DIR}"
  mkdir -p \
    "${COVERAGE_DIR}" \
    "${COVDATA_ROOT}/api" \
    "${COVDATA_ROOT}/migrate" \
    "${COVDATA_ROOT}/converter" \
    "${COVDATA_MERGED}"

  # The api, migrate, and converter containers run as UID/GID 65534. Their
  # bind-mounted GOCOVERDIR directories must be writable by that user.
  chmod 0777 \
    "${COVDATA_ROOT}/api" \
    "${COVDATA_ROOT}/migrate" \
    "${COVDATA_ROOT}/converter" \
    "${COVDATA_MERGED}"

  COVERAGE_RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$-${RANDOM}"
  export COVERAGE_RUN_ID
  printf '%s\n' "${COVERAGE_RUN_ID}" > "${COVERAGE_DIR}/run-id"
}

normalize_coverage() {
  # Normalize one or more textual profiles into a single unique-block stream.
  #
  # go test -coverpkg emits the same block once per test package, and feature
  # and binary profiles can overlap those blocks too. The block position ($1)
  # is the identity: numStmt must agree everywhere it appears, and the
  # highest count wins so an executed duplicate cannot be hidden by a zero
  # count from another test package.
  awk '
    FNR == 1 && /^mode: / { next }
    NF == 0 { next }
    NF != 3 {
      printf "invalid coverage line in %s: %s\n", FILENAME, $0 > "/dev/stderr"
      bad = 1
      next
    }
    $2 !~ /^[0-9]+$/ || $3 !~ /^[0-9]+$/ {
      printf "invalid numStmt or count in %s: %s\n", FILENAME, $0 > "/dev/stderr"
      bad = 1
      next
    }
    {
      key = $1
      if (key in stmts && stmts[key] + 0 != $2 + 0) {
        printf "numStmt mismatch for %s in %s\n", key, FILENAME > "/dev/stderr"
        bad = 1
        next
      }
      stmts[key] = $2 + 0
      if (!(key in counts) || ($3 + 0) > (counts[key] + 0)) {
        counts[key] = $3 + 0
        best[key] = $0
      }
    }
    END {
      if (bad) exit 2
      for (key in best) printf "%s\t%s\n", key, best[key]
    }
  ' "$@" | LC_ALL=C sort -t "$(printf '\t')" -k1,1 | cut -f2-
}

coverage_total() {
  local profile="$1"
  local total

  # Statement coverage from a textual profile. Normalize first so duplicate
  # block identities, including the repeated blocks in raw unit-test output,
  # contribute their numStmt exactly once. Each covered block is then the one
  # whose maximum count is greater than zero.
  if ! total="$(normalize_coverage "${profile}" | awk '
    { total += $2 + 0; if ($3 + 0 > 0) covered += $2 + 0 }
    END {
      if (total == 0) exit 2
      printf "%.1f", 100 * covered / total
    }
  ')"; then
    fail "could not compute coverage total from ${profile}"
  fi

  printf '%s\n' "${total}"
}

run_unit_stage() {
  local unit_rel
  unit_rel="$(rel_path "${UNIT_PROFILE}")"

  echo "=== step 1: unit tests (Docker) ==="
  "${DOCKER}" run --rm \
    --user "$(id -u):$(id -g)" \
    --volume "${REPO_ROOT}:/workspace" \
    --env GOCACHE=/tmp/fresh-gocache \
    --env GOMODCACHE=/tmp/gomodcache \
    --workdir /workspace \
    "${GO_IMAGE}" \
    sh -c "
      # Filter to production packages only. -p=1 avoids OOM in resource-constrained Docker.
      pkgs=\$(go list ./... | grep -v '/tests/' | grep -v '/scripts/')
      go clean -cache -testcache
      go test -a -p=1 -coverpkg=${MODULE_PATH}/... -coverprofile=/workspace/${unit_rel} -count=1 \${pkgs}
    "

  require_profile "${UNIT_PROFILE}" "unit-test"
}

run_feature_stage() {
  [ -f "${FEATURE_RUNNER}" ] ||
    fail "feature stage is missing in full mode: ${FEATURE_RUNNER}"
  [ -x "${FEATURE_RUNNER}" ] ||
    fail "feature stage is not executable in full mode: ${FEATURE_RUNNER}"

  echo ""
  echo "=== step 3: feature tests (coverage-instrumented binaries) ==="
  COVERAGE_DIR="${COVERAGE_DIR}" \
  COVERAGE_RUN_ID="${COVERAGE_RUN_ID}" \
  COVERAGE_GOVERDIR="${COVDATA_ROOT}" \
  COVERAGE_FEATURE_PROFILE="${FEATURE_PROFILE}" \
    "${FEATURE_RUNNER}"
}

verify_feature_artifacts() {
  [ -f "${FEATURE_RUN_ID_FILE}" ] ||
    fail "feature stage did not record a run marker: ${FEATURE_RUN_ID_FILE}"

  local actual_run_id
  actual_run_id="$(cat "${FEATURE_RUN_ID_FILE}")"
  [ "${actual_run_id}" = "${COVERAGE_RUN_ID}" ] ||
    fail "stale feature coverage marker: expected ${COVERAGE_RUN_ID}, got ${actual_run_id}"

  require_profile "${FEATURE_PROFILE}" "feature-test"
  require_covdata "${COVDATA_ROOT}/api" "api"
  require_covdata "${COVDATA_ROOT}/migrate" "migrate"
  require_covdata "${COVDATA_ROOT}/converter" "converter"
}

convert_binary_coverage() {
  local covdata_rel
  local binary_raw_rel
  covdata_rel="$(rel_path "${COVDATA_ROOT}")"
  binary_raw_rel="$(rel_path "${BINARY_RAW_PROFILE}")"

  rm -rf "${COVDATA_MERGED}"
  mkdir -p "${COVDATA_MERGED}"
  chmod 0777 "${COVDATA_MERGED}"

  echo ""
  echo "=== step 4: converting GOCOVERDIR counters ==="
  "${DOCKER}" run --rm \
    --user "$(id -u):$(id -g)" \
    --volume "${REPO_ROOT}:/workspace" \
    --env GOCACHE=/tmp/gocache \
    --env GOMODCACHE=/tmp/gomodcache \
    --workdir /workspace \
    "${GO_IMAGE}" \
    sh -c "
      set -e
      go tool covdata merge -pcombine \
        -i=/workspace/${covdata_rel}/api,/workspace/${covdata_rel}/migrate,/workspace/${covdata_rel}/converter \
        -o=/workspace/${covdata_rel}/merged
      go tool covdata textfmt -i=/workspace/${covdata_rel}/merged -o=/workspace/${binary_raw_rel}
    "

  [ -s "${BINARY_RAW_PROFILE}" ] ||
    fail "covdata textfmt did not produce a binary profile: ${BINARY_RAW_PROFILE}"

  # The converter coverage build injects a build-tagged, test-only signal
  # helper into cmd/converter. It is not production code and does not exist
  # in the workspace, so keep it out of the final profile. Production files
  # are never filtered.
  awk 'NR == 1 || $1 !~ /coverage_flush_testonly[.]go:/' "${BINARY_RAW_PROFILE}" > "${BINARY_PROFILE}"
  rm -f "${BINARY_RAW_PROFILE}"

  require_profile "${BINARY_PROFILE}" "instrumented-binary"
}

merge_coverage_profiles() {
  local output="$1"
  shift
  local tmp="${output}.tmp"
  local input

  for input in "$@"; do
    require_profile "${input}" "merge input"
  done

  # Normalization is shared with coverage_total so the unit diagnostic and the
  # merged gate deduplicate block identities the same way.
  {
    printf 'mode: atomic\n'
    normalize_coverage "$@"
  } > "${tmp}" || {
    rm -f "${tmp}"
    fail "failed to merge coverage profiles"
  }

  if [ "$(wc -l < "${tmp}")" -le 1 ]; then
    rm -f "${tmp}"
    fail "merged coverage profile contains no statement blocks"
  fi

  mv "${tmp}" "${output}"
}

prepare_coverage_artifacts

run_unit_stage
UNIT_TOTAL="$(coverage_total "${UNIT_PROFILE}")"
echo "unit-test coverage: ${UNIT_TOTAL}% (diagnostic; full gate merges feature layers)"

if [ "${COVERAGE_ONLY:-0}" = "1" ]; then
  echo ""
  echo "unit-only mode (COVERAGE_ONLY=1): full repository coverage gate NOT evaluated"
  echo "unit tests PASSED"
  exit 0
fi

FEATURE_RC=0
run_feature_stage || FEATURE_RC=$?

verify_feature_artifacts
convert_binary_coverage
merge_coverage_profiles "${FINAL_PROFILE}" \
  "${UNIT_PROFILE}" \
  "${FEATURE_PROFILE}" \
  "${BINARY_PROFILE}"

MERGED_TOTAL="$(coverage_total "${FINAL_PROFILE}")"
echo ""
echo "merged coverage: ${MERGED_TOTAL}% (threshold: ${COVERAGE_TARGET}%)"

if [ "${FEATURE_RC}" -ne 0 ]; then
  echo "FAIL: feature tests returned exit code ${FEATURE_RC}" >&2
  exit "${FEATURE_RC}"
fi

if ! awk -v total="${MERGED_TOTAL}" -v target="${COVERAGE_TARGET}" \
  'BEGIN { exit (total + 0 >= target + 0) ? 0 : 1 }'; then
  echo "FAIL: merged coverage ${MERGED_TOTAL}% below ${COVERAGE_TARGET}% threshold" >&2
  exit 1
fi

echo "coverage gate PASSED"
echo "all tests PASSED"
exit 0
