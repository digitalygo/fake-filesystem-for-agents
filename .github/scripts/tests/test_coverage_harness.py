"""Deterministic regression tests for the repository coverage harness.

These tests never start containers or contact a database/S3 endpoint. They
copy scripts/coverage/run.sh into a temporary checkout, put a fake `docker`
executable on the path, and provide a fake feature-stage runner that writes
the same artifact contract as tests/feature/run.sh.
"""
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
COVERAGE_RUN_PATH = REPO_ROOT / "scripts" / "coverage" / "run.sh"
PRODUCTION_DOCKERFILE = REPO_ROOT / "Dockerfile"
COVERAGE_DOCKERFILE = REPO_ROOT / "tests" / "feature" / "coverage.Dockerfile"
COVERAGE_COMPOSE = REPO_ROOT / "tests" / "feature" / "compose.coverage.yaml"
FEATURE_RUN_PATH = REPO_ROOT / "tests" / "feature" / "run.sh"

MODULE = "github.com/digitalygo/fake-filesystem-for-agents"
UNIT_LINE = f"{MODULE}/internal/unit/unit.go:1.1,1.2 1 1"
UNCOVERED_LINE = f"{MODULE}/internal/unit/uncovered.go:1.1,1.2 100 0"
FEATURE_LINE = f"{MODULE}/tests/feature/feature.go:1.1,1.2 1 1"
BINARY_LINE = f"{MODULE}/cmd/api/main.go:1.1,1.2 1 1"
INJECTED_LINE = f"{MODULE}/cmd/converter/coverage_flush_testonly.go:1.1,1.2 1 1"
MISMATCH_LINE = f"{MODULE}/internal/unit/unit.go:1.1,1.2 2 1"
DUPLICATE_UNIT_ZERO_LINE = f"{MODULE}/internal/unit/duplicate.go:1.1,1.2 1 0"
DUPLICATE_UNIT_COVERED_LINE = f"{MODULE}/internal/unit/duplicate.go:1.1,1.2 1 1"
DUPLICATE_UNIT_CONFLICT_LINE = f"{MODULE}/internal/unit/duplicate.go:1.1,1.2 2 1"
STALE_LINE = f"{MODULE}/internal/stale/stale.go:1.1,1.2 1 1"

FAKE_DOCKER = r'''#!/usr/bin/env python3
"""Fake Docker CLI for coverage-harness tests.

Only the commands used by scripts/coverage/run.sh are interpreted:
go test and go tool covdata. Everything else is a no-op.
"""
import os
import sys
from pathlib import Path


def arg_value(args, name):
    for index, arg in enumerate(args):
        if arg == name and index + 1 < len(args):
            return args[index + 1]
        if arg.startswith(name + "="):
            return arg.split("=", 1)[1]
    return None


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def main():
    args = sys.argv[1:]
    joined = "\n".join(args)
    scenario = os.environ.get("FAKE_DOCKER_SCENARIO", "success")

    volume = arg_value(args, "--volume")
    host = None
    if volume and ":/workspace" in volume:
        host = Path(volume.rsplit(":/workspace", 1)[0])

    if "go test" in joined and "-coverprofile=/workspace/coverage/unit.out" in joined:
        if scenario == "missing-unit":
            return 0
        if scenario == "invalid-unit":
            write(host / "coverage" / "unit.out", "not a coverage profile\n")
            return 0
        if scenario == "low-total":
            write(host / "coverage" / "unit.out", "mode: set\n__UNIT_LINE__\n__UNCOVERED_LINE__\n")
            return 0
        if scenario == "duplicate-unit":
            write(
                host / "coverage" / "unit.out",
                "mode: set\n__DUPLICATE_UNIT_ZERO_LINE__\n__DUPLICATE_UNIT_COVERED_LINE__\n__DUPLICATE_UNIT_ZERO_LINE__\n",
            )
            return 0
        if scenario == "conflicting-unit":
            write(
                host / "coverage" / "unit.out",
                "mode: set\n__DUPLICATE_UNIT_COVERED_LINE__\n__DUPLICATE_UNIT_CONFLICT_LINE__\n",
            )
            return 0
        write(host / "coverage" / "unit.out", "mode: set\n__UNIT_LINE__\n")
        return 0

    if "go tool covdata" in joined:
        if scenario == "missing-binary":
            print("covdata: simulated failure", file=sys.stderr)
            return 1
        if scenario == "invalid-binary":
            write(host / "coverage" / "binary.raw.out", "not a coverage profile\n")
            return 0
        if scenario == "mismatched-binary":
            write(host / "coverage" / "binary.raw.out", "mode: atomic\n__MISMATCH_LINE__\n")
            return 0
        write(host / "coverage" / "binary.raw.out", "mode: atomic\n__BINARY_LINE__\n__INJECTED_LINE__\n")
        return 0

    return 0


if __name__ == "__main__":
    sys.exit(main())
'''.replace("__UNIT_LINE__", UNIT_LINE).replace("__UNCOVERED_LINE__", UNCOVERED_LINE).replace("__BINARY_LINE__", BINARY_LINE).replace("__INJECTED_LINE__", INJECTED_LINE).replace("__MISMATCH_LINE__", MISMATCH_LINE).replace("__DUPLICATE_UNIT_ZERO_LINE__", DUPLICATE_UNIT_ZERO_LINE).replace("__DUPLICATE_UNIT_COVERED_LINE__", DUPLICATE_UNIT_COVERED_LINE).replace("__DUPLICATE_UNIT_CONFLICT_LINE__", DUPLICATE_UNIT_CONFLICT_LINE)

FAKE_FEATURE_RUNNER = r'''#!/usr/bin/env bash
set -euo pipefail

COVERAGE_DIR="${COVERAGE_DIR:?}"
COVERAGE_GOVERDIR="${COVERAGE_GOVERDIR:?}"
COVERAGE_FEATURE_PROFILE="${COVERAGE_FEATURE_PROFILE:?}"
COVERAGE_RUN_ID="${COVERAGE_RUN_ID:?}"
scenario="${FAKE_FEATURE_SCENARIO:-success}"

printf '%s\n' "${COVERAGE_RUN_ID}" > "${COVERAGE_DIR}/feature.run-id"
printf '%s\n' "${scenario}" >> "${COVERAGE_DIR}/feature.invocations"

if [ -e "${COVERAGE_DIR}/STALE_SENTINEL" ]; then
  echo "stale artifact survived coverage cleanup" >&2
  exit 9
fi

write_covdata() {
  local service="$1"
  local dir="${COVERAGE_GOVERDIR}/${service}"
  mkdir -p "${dir}"
  printf 'meta\n' > "${dir}/covmeta.fake"
  printf 'counters\n' > "${dir}/covcounters.fake"
}

case "${scenario}" in
  missing-feature)
    write_covdata api
    write_covdata migrate
    write_covdata converter
    exit 0
    ;;
  invalid-feature)
    write_covdata api
    write_covdata migrate
    write_covdata converter
    printf 'not a coverage profile\n' > "${COVERAGE_FEATURE_PROFILE}"
    exit 0
    ;;
  missing-converter)
    write_covdata api
    write_covdata migrate
    mkdir -p "${COVERAGE_GOVERDIR}/converter"
    printf 'meta\n' > "${COVERAGE_GOVERDIR}/converter/covmeta.fake"
    printf 'mode: set\n__FEATURE_LINE__\n' > "${COVERAGE_FEATURE_PROFILE}"
    exit 0
    ;;
  feature-fail)
    write_covdata api
    write_covdata migrate
    write_covdata converter
    printf 'mode: set\n__FEATURE_LINE__\n' > "${COVERAGE_FEATURE_PROFILE}"
    exit 2
    ;;
  *)
    write_covdata api
    write_covdata migrate
    write_covdata converter
    printf 'mode: set\n__FEATURE_LINE__\n' > "${COVERAGE_FEATURE_PROFILE}"
    ;;
esac
'''.replace("__FEATURE_LINE__", FEATURE_LINE)


class CoverageHarnessTestCase(unittest.TestCase):
    def make_repo(self, *, include_feature_runner=True):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)

        scripts = root / "scripts" / "coverage"
        scripts.mkdir(parents=True)
        shutil.copy2(COVERAGE_RUN_PATH, scripts / "run.sh")
        (scripts / "run.sh").chmod(0o755)

        feature_dir = root / "tests" / "feature"
        feature_dir.mkdir(parents=True)
        if include_feature_runner:
            runner = feature_dir / "run.sh"
            runner.write_text(FAKE_FEATURE_RUNNER, encoding="utf-8")
            runner.chmod(0o755)

        fake_bin = root / "fake-bin"
        fake_bin.mkdir()
        docker = fake_bin / "docker"
        docker.write_text(FAKE_DOCKER, encoding="utf-8")
        docker.chmod(0o755)

        return root, docker

    def seed_stale_artifacts(self, root):
        coverage = root / "coverage"
        (coverage / "covdata" / "api").mkdir(parents=True)
        (coverage / "unit.out").write_text(f"mode: set\n{STALE_LINE}\n", encoding="utf-8")
        (coverage / "feature.out").write_text(f"mode: set\n{STALE_LINE}\n", encoding="utf-8")
        (coverage / "cover.out").write_text(f"mode: set\n{STALE_LINE}\n", encoding="utf-8")
        (coverage / "covdata" / "api" / "covmeta.old").write_text("old\n", encoding="utf-8")
        (coverage / "covdata" / "api" / "covcounters.old").write_text("old\n", encoding="utf-8")
        (coverage / "STALE_SENTINEL").write_text("stale\n", encoding="utf-8")

    def run_harness(self, root, docker, *, scenario="success", feature_scenario="success", extra_env=None):
        env = os.environ.copy()
        env.update(
            {
                "DOCKER": str(docker),
                "PATH": f"{docker.parent}{os.pathsep}{env.get('PATH', '')}",
                "FAKE_DOCKER_SCENARIO": scenario,
                "FAKE_FEATURE_SCENARIO": feature_scenario,
                "PYTHONDONTWRITEBYTECODE": "1",
            }
        )
        env.pop("COVERAGE_ONLY", None)
        if extra_env:
            env.update(extra_env)

        return subprocess.run(
            ["bash", str(root / "scripts" / "coverage" / "run.sh")],
            cwd=root,
            env=env,
            text=True,
            capture_output=True,
            timeout=30,
        )

    def assert_merged_profile(self, root):
        final = (root / "coverage" / "cover.out").read_text(encoding="utf-8")
        for line in (UNIT_LINE, FEATURE_LINE, BINARY_LINE):
            self.assertIn(line, final)
        self.assertEqual(
            sum(1 for line in final.splitlines() if line.startswith("mode:")),
            1,
            "merged profile must contain exactly one mode header",
        )
        self.assertNotIn("stale", final.lower())
        self.assertNotIn(INJECTED_LINE, final)
        return final


class TestCoverageHarnessArtifacts(CoverageHarnessTestCase):
    def test_full_run_merges_unit_feature_and_binary_profiles(self):
        root, docker = self.make_repo()
        self.seed_stale_artifacts(root)

        result = self.run_harness(root, docker)
        output = result.stdout + result.stderr

        self.assertEqual(result.returncode, 0, output)
        self.assertIn("coverage gate PASSED", result.stdout)
        self.assertIn("all tests PASSED", result.stdout)
        self.assert_merged_profile(root)
        self.assertFalse((root / "coverage" / "STALE_SENTINEL").exists())
        self.assertFalse((root / "coverage" / "binary.raw.out").exists())
        self.assertTrue((root / "coverage" / "feature.run-id").is_file())
        self.assertTrue((root / "coverage" / "feature.invocations").is_file())

        for service in ("api", "migrate", "converter"):
            self.assertTrue(
                (root / "coverage" / "covdata" / service / "covcounters.fake").is_file(),
                f"{service} counters missing",
            )

    def test_missing_feature_profile_fails_and_never_reuses_stale_profile(self):
        root, docker = self.make_repo()
        self.seed_stale_artifacts(root)

        result = self.run_harness(root, docker, feature_scenario="missing-feature")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("feature-test coverage profile is missing", output)
        self.assertFalse((root / "coverage" / "cover.out").exists())
        self.assertFalse((root / "coverage" / "STALE_SENTINEL").exists())

    def test_missing_unit_profile_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="missing-unit")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("unit-test coverage profile is missing", output)

    def test_invalid_unit_profile_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="invalid-unit")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("unit-test coverage profile has no valid mode header", output)

    def test_invalid_feature_profile_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, feature_scenario="invalid-feature")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("feature-test coverage profile has no valid mode header", output)

    def test_missing_converter_counters_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, feature_scenario="missing-converter")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("converter GOCOVERDIR has no flushed coverage counters", output)

    def test_missing_binary_conversion_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="missing-binary")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("covdata: simulated failure", output)

    def test_invalid_binary_profile_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="invalid-binary")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("instrumented-binary coverage profile has no valid mode header", output)

    def test_mismatched_block_statement_counts_fail(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="mismatched-binary")
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("numStmt mismatch", output)

    def test_absent_feature_stage_fails_full_mode(self):
        root, docker = self.make_repo(include_feature_runner=False)

        result = self.run_harness(root, docker)
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("feature stage is missing in full mode", output)

    def test_feature_failure_is_not_masked_by_coverage(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, feature_scenario="feature-fail")
        output = result.stdout + result.stderr

        self.assertEqual(result.returncode, 2, output)
        self.assertIn("feature tests returned exit code 2", output)
        self.assertTrue((root / "coverage" / "cover.out").is_file())

    def test_duplicate_unit_blocks_are_counted_once(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="duplicate-unit")
        output = result.stdout + result.stderr

        self.assertEqual(result.returncode, 0, output)
        self.assertIn("unit-test coverage: 100.0%", result.stdout)
        self.assertIn("merged coverage: 100.0%", result.stdout)
        self.assertIn("coverage gate PASSED", result.stdout)

    def test_conflicting_duplicate_num_stmt_fails_unit_diagnostic(self):
        root, docker = self.make_repo(include_feature_runner=False)

        result = self.run_harness(
            root,
            docker,
            scenario="conflicting-unit",
            extra_env={"COVERAGE_ONLY": "1"},
        )
        output = result.stdout + result.stderr

        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("numStmt mismatch", output)
        self.assertNotIn("unit-only mode", result.stdout)
        self.assertNotIn("unit tests PASSED", result.stdout)
        self.assertFalse((root / "coverage" / "cover.out").exists())

    def test_merged_coverage_below_threshold_fails(self):
        root, docker = self.make_repo()

        result = self.run_harness(root, docker, scenario="low-total")
        output = result.stdout + result.stderr

        self.assertEqual(result.returncode, 1, output)
        self.assertIn("below 90.0% threshold", output)
        self.assertTrue((root / "coverage" / "cover.out").is_file())

    def test_unit_only_mode_never_claims_the_repository_gate(self):
        root, docker = self.make_repo(include_feature_runner=False)

        result = self.run_harness(
            root,
            docker,
            scenario="low-total",
            extra_env={"COVERAGE_ONLY": "1"},
        )
        output = result.stdout + result.stderr

        self.assertEqual(result.returncode, 0, output)
        self.assertIn("full repository coverage gate NOT evaluated", result.stdout)
        self.assertNotIn("coverage gate PASSED", result.stdout)
        self.assertTrue((root / "coverage" / "unit.out").is_file())
        self.assertFalse((root / "coverage" / "cover.out").exists())
        self.assertFalse((root / "coverage" / "feature.invocations").exists())


class TestCoverageHarnessContract(unittest.TestCase):
    def test_harness_shell_scripts_parse(self):
        for path in (COVERAGE_RUN_PATH, FEATURE_RUN_PATH):
            with self.subTest(path=path.name):
                subprocess.run(["bash", "-n", str(path)], check=True, capture_output=True)

    def test_production_dockerfile_is_not_coverage_instrumented(self):
        text = PRODUCTION_DOCKERFILE.read_text(encoding="utf-8")
        self.assertNotIn("-cover", text)
        self.assertNotIn("GOCOVERDIR", text)
        self.assertNotIn("coverageflush", text)

    def test_coverage_dockerfile_instruments_all_three_binaries(self):
        text = COVERAGE_DOCKERFILE.read_text(encoding="utf-8")
        self.assertIn("-coverpkg=", text)
        self.assertIn("-covermode=atomic", text)
        self.assertIn("-o api ./cmd/api", text)
        self.assertIn("-o migrate ./cmd/migrate", text)
        self.assertIn("-tags coverageflush -o converter ./cmd/converter", text)
        self.assertIn("converter_coverage_flush.go", text)
        self.assertNotIn("-overlay=", text)

    def test_compose_overlay_targets_and_counter_mounts_all_services(self):
        text = COVERAGE_COMPOSE.read_text(encoding="utf-8")
        for target in ("coverage-api", "coverage-migrate", "coverage-converter"):
            with self.subTest(target=target):
                self.assertIn(f"target: {target}", text)
        for service in ("api", "migrate", "converter"):
            with self.subTest(service=service):
                self.assertIn(f"${{COVERAGE_GOVERDIR:", text)
                self.assertIn(f"}}/{service}:/coverage", text)
        self.assertEqual(text.count("GOCOVERDIR: /coverage"), 3)

    def test_feature_runner_uses_coverage_overlay_and_flushes_before_teardown(self):
        text = FEATURE_RUN_PATH.read_text(encoding="utf-8")
        self.assertIn("compose.coverage.yaml", text)
        self.assertIn("stop --timeout 20 api converter", text)
        self.assertIn("flush_coverage_counters", text)
        self.assertIn("feature.run-id", text)


if __name__ == "__main__":
    unittest.main()
