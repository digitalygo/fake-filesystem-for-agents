"""Adjudication and vulnerability correction tests for the Docker publish slice.

Covers exact known action pins with version comments, setup naming,
canonical ALLOWED_CHANNELS helper, pycache hygiene, toolchain parity, and
x/text floor.
"""
import importlib.util
import re
import sys
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
CI_PATH = REPO_ROOT / ".github" / "workflows" / "ci.yml"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"
MAKEFILE_PATH = REPO_ROOT / "Makefile"
GOMOD_PATH = REPO_ROOT / "go.mod"
GOSUM_PATH = REPO_ROOT / "go.sum"
GITIGNORE_PATH = REPO_ROOT / ".gitignore"
HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker-publish.py"
VERSION_HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker_publish_version.py"
COVERAGE_RUN_PATH = REPO_ROOT / "scripts" / "coverage" / "run.sh"
FEATURE_RUN_PATH = REPO_ROOT / "tests" / "feature" / "run.sh"

HELPER_SPEC = importlib.util.spec_from_file_location("docker_publish_adj", HELPER_PATH)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
helper = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = helper
HELPER_SPEC.loader.exec_module(helper)

EXPECTED_TOOLCHAIN = "golang:1.26.10-alpine3.24@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca"

EXPECTED_PINS = {
    "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1": "v7.0.1",
    "docker/login-action@dbcb813823bdd20940b903addbd779551569679f": "v4",
    "docker/build-push-action@53b7df96c91f9c12dcc8a07bcb9ccacbed38856a": "v7.3.0",
    "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a": "v7.0.1",
    "actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c": "v8.0.1",
}


class TestExactActionPins(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW_PATH.read_text(encoding="utf-8")

    def test_known_shas_present_with_version_comments(self):
        for pin, version in EXPECTED_PINS.items():
            with self.subTest(pin=pin):
                self.assertIn(pin, self.text)
                # Exact pin must carry its version comment on the same line.
                pattern = re.compile(re.escape(pin) + r"\s+#\s*" + re.escape(version))
                self.assertRegex(self.text, pattern, f"{pin} missing comment # {version}")

    def test_every_sha_pin_has_version_comment(self):
        for lineno, line in enumerate(self.text.splitlines(), start=1):
            if re.search(r"uses:\s*[^\s@]+@[0-9a-f]{40}", line):
                with self.subTest(line=lineno):
                    self.assertRegex(line, r"@[0-9a-f]{40}\s+#\s*v", f"line {lineno} missing version comment: {line.strip()}")

    def test_no_floating_action_tags(self):
        self.assertNotRegex(self.text, r"uses:\s*[^\s]+\@v\d")

    def test_ci_pins_have_version_comments(self):
        ci_text = CI_PATH.read_text(encoding="utf-8")
        for line in ci_text.splitlines():
            if re.search(r"uses:\s*[^\s@]+@[0-9a-f]{40}", line):
                self.assertRegex(line, r"@[0-9a-f]{40}\s+#\s*v")

    def test_unverified_runtime_setup_actions_are_replaced_by_checksum_provisioning(self):
        self.assertNotIn("actions/setup-python@", self.text)
        self.assertNotIn("docker/setup-buildx-action@", self.text)
        self.assertIn("uses: ./.trusted-automation/.github/actions/setup-python", self.text)
        for fragment in (
            "BUILDX_VERSION: v0.39.1",
            "BUILDX_ASSET_NAME: buildx-v0.39.1.linux-amd64",
            "BUILDX_LINUX_AMD64_SHA256: 903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4",
            "docker_config=\"${scratch}/config\"",
            "Create pinned Docker Buildx builder",
        ):
            self.assertIn(fragment, self.text)


class TestSetupNaming(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW_PATH.read_text(encoding="utf-8")

    def test_no_unused_setup_go_action_remains(self):
        self.assertNotIn("actions/setup-go@", self.text)
        self.assertNotIn("GOTOOLCHAIN", self.text)

    def test_install_steps_named_install_crane(self):
        self.assertNotIn("Install crane binary", self.text)
        install_names = re.findall(r"- name:\s*Install crane\s*\n", self.text)
        self.assertEqual(len(install_names), 2)

    def test_crane_install_and_verification_steps_are_distinct_in_each_job(self):
        install_names = re.findall(r"- name:\s*Install crane\s*\n", self.text)
        verify_names = re.findall(
            r"- name:\s*Verify selected crane executable\s*\n", self.text
        )
        self.assertEqual(len(install_names), 2)
        self.assertEqual(len(verify_names), 2)


class TestAllowedChannels(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.source = HELPER_PATH.read_text(encoding="utf-8")
        cls.version_source = VERSION_HELPER_PATH.read_text(encoding="utf-8")

    def test_helper_defines_allowed_channels(self):
        self.assertTrue(hasattr(helper, "ALLOWED_CHANNELS"))
        self.assertEqual(helper.ALLOWED_CHANNELS, ("stable", "alpha", "beta", "dev"))

    def test_single_definition_no_duplicate_literals(self):
        occurrences = re.findall(
            r'\(\s*["\']stable["\']\s*,\s*["\']alpha["\']\s*,\s*["\']beta["\']\s*,\s*["\']dev["\']\s*\)',
            self.source + "\n" + self.version_source,
        )
        self.assertEqual(len(occurrences), 1, f"expected one ALLOWED_CHANNELS literal, got {occurrences}")
        self.assertIn("channel not in ALLOWED_CHANNELS", self.source)
        self.assertIn("choices=list(ALLOWED_CHANNELS)", self.source)

    def test_channel_validation_uses_helper(self):
        helper.validate_coordinates(
            release_tag="v1.2.3-beta.1",
            channel="beta",
            sha="0" * 40,
            short_sha="0" * 12,
        )
        helper.validate_coordinates(
            release_tag="v1.2.3-dev.1",
            channel="dev",
            sha="0" * 40,
            short_sha="0" * 12,
        )
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(
                release_tag="v1.2.3",
                channel="rc",
                sha="0" * 40,
                short_sha="0" * 12,
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image="ghcr.io/example/repo-api",
                release_tag="v1.2.3",
                channel="rc",
                short_sha="0" * 12,
                alias_eligible=False,
            )

    def test_canonical_release_tag_errors_unified(self):
        bad_tags = ["bad", "v1.2", "v01.2.3", "v1.2.3-rc.1", "1.2.3"]
        for bad in bad_tags:
            with self.subTest(bad=bad):
                try:
                    helper.validate_coordinates(
                        release_tag=bad, channel="stable", sha="0" * 40, short_sha="0" * 12
                    )
                    self.fail(f"expected error for {bad}")
                except helper.DockerPublishError as exc:
                    self.assertIn("is not a canonical release tag", str(exc))
                try:
                    helper.promotion_tags(
                        image="ghcr.io/example/repo-api",
                        release_tag=bad,
                        channel="stable",
                        short_sha="0" * 12,
                        alias_eligible=False,
                    )
                    self.fail(f"expected error for {bad}")
                except helper.DockerPublishError as exc:
                    self.assertIn("is not a canonical release tag", str(exc))
        self.assertIn("vX.Y.Z", helper._canonical_release_tag_error("bad"))
        self.assertIn("is not a canonical release tag", helper._canonical_release_tag_error("bad"))


class TestPycacheHygiene(unittest.TestCase):
    def test_gitignore_covers_python_cache(self):
        text = GITIGNORE_PATH.read_text(encoding="utf-8")
        self.assertIn("__pycache__/", text)
        self.assertIn("*.pyc", text)

    def test_ci_python_commands_set_bytecode_env(self):
        ci_text = CI_PATH.read_text(encoding="utf-8")
        self.assertIn("PYTHONDONTWRITEBYTECODE", ci_text)
        workflow_text = WORKFLOW_PATH.read_text(encoding="utf-8")
        self.assertIn("PYTHONDONTWRITEBYTECODE", workflow_text)

    def test_no_pycache_artifacts_in_repo(self):
        offenders = [
            p for p in REPO_ROOT.rglob("__pycache__") if ".git" not in p.parts
        ]
        self.assertEqual(offenders, [], f"stale __pycache__ dirs: {offenders}")
        pyc_files = [p for p in REPO_ROOT.rglob("*.pyc") if ".git" not in p.parts]
        self.assertEqual(pyc_files, [], f"stale .pyc files: {pyc_files}")


class TestToolchainParity(unittest.TestCase):
    def test_dockerfile_builder_toolchain(self):
        text = DOCKERFILE_PATH.read_text(encoding="utf-8")
        self.assertIn(f"FROM {EXPECTED_TOOLCHAIN} AS builder", text)
        self.assertNotIn("1.26.4-alpine3.22", text)

    def test_makefile_go_image_parity(self):
        text = MAKEFILE_PATH.read_text(encoding="utf-8")
        self.assertIn(f"GO_IMAGE := {EXPECTED_TOOLCHAIN}", text)

    def test_gomod_toolchain_parity(self):
        text = GOMOD_PATH.read_text(encoding="utf-8")
        self.assertIn("go 1.26.10", text)
        self.assertNotIn("go 1.26.4", text)

    def test_helper_scripts_use_same_toolchain(self):
        coverage_text = COVERAGE_RUN_PATH.read_text(encoding="utf-8")
        feature_text = FEATURE_RUN_PATH.read_text(encoding="utf-8")
        self.assertIn(EXPECTED_TOOLCHAIN, coverage_text)
        self.assertIn(EXPECTED_TOOLCHAIN, feature_text)
        self.assertNotIn("1.26.4-alpine3.22", coverage_text)
        self.assertNotIn("1.26.4-alpine3.22", feature_text)


class TestXTextFloor(unittest.TestCase):
    def _parse_version(self, text):
        match = re.search(r"golang\.org/x/text\s+(v\d+\.\d+\.\d+)", text)
        self.assertIsNotNone(match, "x/text version not found in go.mod")
        assert match is not None
        return tuple(int(part) for part in match.group(1).lstrip("v").split("."))

    def test_x_text_minimum_0_41_0(self):
        text = GOMOD_PATH.read_text(encoding="utf-8")
        self.assertIn("golang.org/x/text v0.41.0", text)
        self.assertGreaterEqual(self._parse_version(text), (0, 41, 0))

    def test_go_sum_matches_floor(self):
        text = GOSUM_PATH.read_text(encoding="utf-8")
        self.assertIn("golang.org/x/text v0.41.0", text)
        self.assertNotIn("golang.org/x/text v0.36.0", text)


if __name__ == "__main__":
    unittest.main()
