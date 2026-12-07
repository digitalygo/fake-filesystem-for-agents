"""Adjudication and vulnerability correction tests for candidate B.

Covers exact known action pins with version comments, setup naming,
ALLOWED_CHANNELS helper, pycache hygiene, toolchain parity, and x/text floor.
"""
import importlib.util
import re
import sys
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish.yml"
CI_PATH = REPO_ROOT / ".github" / "workflows" / "ci.yml"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"
MAKEFILE_PATH = REPO_ROOT / "Makefile"
GOMOD_PATH = REPO_ROOT / "go.mod"
GOSUM_PATH = REPO_ROOT / "go.sum"
GITIGNORE_PATH = REPO_ROOT / ".gitignore"
HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker-publish.py"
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
    "docker/setup-buildx-action@37fe631027851001ddb9b187196cc803df7f5f0e": "v4",
    "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e": "v7.0.0",
    "docker/build-push-action@53b7df96c91f9c12dcc8a07bcb9ccacbed38856a": "v7.3.0",
    "aquasecurity/trivy-action@57a97c7e7821a5776cebc9bb87c984fa69cba8f1": "v0.35.0",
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


class TestSetupNaming(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW_PATH.read_text(encoding="utf-8")

    def test_setup_go_steps_named_set_up_go(self):
        setup_blocks = re.findall(r"- name:\s*(.+)\n\s*uses:\s*actions/setup-go@", self.text)
        self.assertEqual(len(setup_blocks), 2)
        for name in setup_blocks:
            self.assertEqual(name.strip(), "Set up Go")

    def test_install_steps_named_install_crane(self):
        self.assertNotIn("Install crane binary", self.text)
        install_names = re.findall(r"- name:\s*Install crane\s*\n", self.text)
        self.assertEqual(len(install_names), 2)

    def test_no_duplicate_crane_setup_naming(self):
        # Setup-go steps must not reuse the install step name.
        for match in re.finditer(r"- name:\s*(.+)\n\s*uses:\s*actions/setup-go@", self.text):
            self.assertNotEqual(match.group(1).strip(), "Install crane")
        # Within each job the two crane-related steps are distinct.
        self.assertIn("- name: Set up Go", self.text)
        self.assertIn("- name: Install crane", self.text)


class TestAllowedChannels(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.source = HELPER_PATH.read_text(encoding="utf-8")

    def test_helper_defines_allowed_channels(self):
        self.assertTrue(hasattr(helper, "ALLOWED_CHANNELS"))
        self.assertEqual(helper.ALLOWED_CHANNELS, ("stable", "alpha"))

    def test_single_definition_no_duplicate_literals(self):
        occurrences = re.findall(r'\(\s*["\']stable["\']\s*,\s*["\']alpha["\']\s*\)', self.source)
        self.assertEqual(len(occurrences), 1, f"expected one ALLOWED_CHANNELS literal, got {occurrences}")
        self.assertIn("channel not in ALLOWED_CHANNELS", self.source)
        self.assertIn("choices=list(ALLOWED_CHANNELS)", self.source)

    def test_channel_validation_uses_helper(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(
                release_tag="v1.2.3",
                channel="beta",
                sha="0" * 40,
                short_sha="0" * 12,
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image="ghcr.io/example/repo-api",
                release_tag="v1.2.3",
                channel="beta",
                short_sha="0" * 12,
                alias_eligible=False,
            )

    def test_canonical_release_tag_errors_unified(self):
        bad_tags = ["bad", "v1.2", "v01.2.3", "v1.2.3-beta.1"]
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
