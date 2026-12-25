"""Trust-boundary tests for the split Docker publish request and privileged workflows."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
REPO_ROOT = SCRIPTS_DIR.parent.parent
REQUEST_WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish.yml"
PRIVILEGED_WORKFLOW_PATH = (
    REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
)
HELPER_PATH = SCRIPTS_DIR / "docker-publish.py"
REQUEST_HELPER_PATH = SCRIPTS_DIR / "docker_publish_request.py"

if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

request_helper = importlib.import_module("docker_publish_request")


def load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


helper = load_module("docker_publish_request_cli_helper", HELPER_PATH)

REPOSITORY = "digitalygo/fake-filesystem-for-agents"
REPOSITORY_ID = "1274268511"
WORKFLOW_SHA = "1" * 40
UPSTREAM_SHA = "2" * 40
RUN_ID = "123456789"
RELEASE_TAG = "v1.2.3-alpha.1"


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def extract_job_block(text: str, job_name: str) -> str:
    lines = text.splitlines()
    job_lines: list[str] = []
    in_job = False
    for line in lines:
        if line.startswith(f"  {job_name}:"):
            in_job = True
            job_lines.append(line)
            continue
        if in_job:
            if re.match(r"^  [a-z0-9_-]+:", line):
                break
            job_lines.append(line)
    if not job_lines:
        raise ValueError(f"job {job_name} not found in workflow")
    return "\n".join(job_lines)


def extract_steps(job_text: str) -> list[str]:
    steps: list[str] = []
    lines = job_text.splitlines()
    in_steps = False
    current: list[str] = []
    for line in lines:
        if line.startswith("    steps:"):
            in_steps = True
            continue
        if in_steps:
            if re.match(r"^    [a-z0-9_-]+:", line):
                break
            if line.startswith("      - "):
                if current:
                    steps.append("\n".join(current))
                    current = []
                current.append(line)
            elif current and (line.startswith("        ") or not line.strip()):
                current.append(line)
    if current:
        steps.append("\n".join(current))
    return steps


def extract_run_block(text: str, step_name: str) -> str:
    marker = f"- name: {step_name}\n"
    start = text.index(marker)
    run_marker = "        run: |\n"
    run_start = text.index(run_marker, start) + len(run_marker)
    lines = []
    for line in text[run_start:].splitlines():
        if line and not line.startswith("          "):
            break
        lines.append(line[10:] if line.startswith("          ") else "")
    return "\n".join(lines) + "\n"


class TestRequestWorkflow(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = read(REQUEST_WORKFLOW_PATH)

    def test_discoverable_manual_and_published_release_request_ui(self):
        self.assertTrue(self.text.startswith("name: Docker publish\n"))
        self.assertIn("run-name:", self.text)
        self.assertIn("github.event.release.tag_name", self.text)
        self.assertIn("inputs.tag", self.text)
        self.assertIn("github.sha", self.text)
        self.assertIn(
            "on:\n"
            "  release:\n"
            "    types: [published]\n"
            "  workflow_dispatch:\n"
            "    inputs:\n"
            "      tag:\n",
            self.text,
        )
        self.assertIn("description: Published release tag", self.text)
        self.assertIn("required: true", self.text)
        self.assertIn("type: string", self.text)
        self.assertNotIn("workflow_run", self.text)
        self.assertNotIn("pull_request", self.text)
        self.assertNotIn("push:", self.text)

    def test_read_only_without_secrets_checkout_artifacts_or_writes(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        for forbidden in (
            "contents: write",
            "packages: write",
            "actions: write",
            "secrets.",
            "github.token",
            "GITHUB_TOKEN",
            "KCHAT_WEBHOOK_URL",
            "SWARM_REPOSITORY_DISPATCH_TOKEN",
            "uses:",
            "actions/checkout",
            "actions/upload-artifact",
            "actions/download-artifact",
            "actions/cache",
            ".trusted-automation",
            "python3",
            "self-hosted",
            "ci-contabo",
            "ref:",
            "run-id:",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, self.text)
        self.assertIn("runs-on: ubuntu-latest", self.text)
        self.assertEqual(self.text.count("run:"), 2)
        steps = extract_steps(extract_job_block(self.text, "request"))
        self.assertEqual(len(steps), 2)
        self.assertIn("Preflight trusted public repository and hosted runner", steps[0])
        self.assertIn("id: preflight", steps[0])
        self.assertIn("Record Docker publish request", steps[1])

    def test_preflight_guards_public_visibility_runner_and_workflow_source(self):
        steps = extract_steps(extract_job_block(self.text, "request"))
        preflight = steps[0]
        for expression in (
            "github.repository",
            "github.repository_id",
            "github.event.repository.private",
            "github.event.repository.visibility",
            "github.event.repository.default_branch",
            "github.event_name",
            "github.ref",
            "github.ref_type",
            "github.workflow",
            "github.workflow_ref",
            "github.workflow_sha",
            "runner.environment",
            "runner.os",
            "runner.arch",
        ):
            with self.subTest(expression=expression):
                self.assertIn(expression, preflight)
        for required in (
            '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${REPOSITORY_ID}" == "1274268511"',
            '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
            '"${DEFAULT_BRANCH}" == "alpha"',
            '"${WORKFLOW_NAME}" == "Docker publish"',
            '"${WORKFLOW_SHA}" =~ ^[0-9a-f]{40}$',
            '"${FAMILY}" == "github-hosted"',
            '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
            'uname -s',
            'uname -m',
            '"${EUID}" -ne 0',
            'for tool in bash uname; do',
            'case "${EVENT_NAME}" in',
            'release)',
            'workflow_dispatch)',
            'digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish.yml',
        ):
            with self.subTest(required=required):
                self.assertIn(required, preflight)
        self.assertNotIn("secrets.", preflight)
        self.assertNotIn("github.token", preflight)
        self.assertNotIn("python3", preflight)
        for token in ("sudo", "apt-get", "apk add", "dnf install", "yum install"):
            self.assertNotIn(token, preflight)


class TestRequestPreflightExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            read(REQUEST_WORKFLOW_PATH),
            "Preflight trusted public repository and hosted runner",
        )

    def make_environment(self, root: Path):
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        for tool in ("bash", "uname"):
            path = bin_dir / tool
            if tool == "uname":
                content = (
                    "#!/bin/bash\n"
                    "case \"${1:-}\" in\n"
                    "  -s) printf '%s\\n' \"${FAKE_UNAME_S:-Linux}\" ;;\n"
                    "  -m) printf '%s\\n' \"${FAKE_UNAME_M:-x86_64}\" ;;\n"
                    "  *) exit 1 ;;\n"
                    "esac\n"
                )
            else:
                content = "#!/bin/bash\nexit 0\n"
            path.write_text(content, encoding="utf-8")
            path.chmod(0o755)
        environment = {
            "PATH": str(bin_dir),
            "HOME": str(root),
            "REPOSITORY": "digitalygo/fake-filesystem-for-agents",
            "REPOSITORY_ID": "1274268511",
            "VISIBILITY": "public",
            "REPOSITORY_PRIVATE": "false",
            "DEFAULT_BRANCH": "alpha",
            "EVENT_NAME": "release",
            "REF": "refs/tags/v1.2.3",
            "REF_TYPE": "tag",
            "WORKFLOW_NAME": "Docker publish",
            "WORKFLOW_REF": (
                "digitalygo/fake-filesystem-for-agents/.github/workflows/"
                "docker-publish.yml@refs/tags/v1.2.3"
            ),
            "WORKFLOW_SHA": "1" * 40,
            "FAMILY": "github-hosted",
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
        }
        return environment, bin_dir

    def run_preflight(self, environment):
        return subprocess.run(
            ["/bin/bash", "-ec", self.script],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_valid_release_and_manual_preflights_pass(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        with tempfile.TemporaryDirectory() as directory:
            environment, _ = self.make_environment(Path(directory))
            result = self.run_preflight(environment)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        with tempfile.TemporaryDirectory() as directory:
            environment, _ = self.make_environment(Path(directory))
            environment.update(
                {
                    "EVENT_NAME": "workflow_dispatch",
                    "REF": "refs/heads/alpha",
                    "REF_TYPE": "branch",
                    "WORKFLOW_REF": (
                        "digitalygo/fake-filesystem-for-agents/.github/workflows/"
                        "docker-publish.yml@refs/heads/alpha"
                    ),
                }
            )
            result = self.run_preflight(environment)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_preflight_fails_closed_on_unexpected_visibility_placement_or_event(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        cases = (
            {"REPOSITORY": "other/repo"},
            {"REPOSITORY_ID": "1"},
            {"VISIBILITY": "private"},
            {"VISIBILITY": "unknown"},
            {"REPOSITORY_PRIVATE": "true"},
            {"DEFAULT_BRANCH": "main"},
            {"EVENT_NAME": "push"},
            {"EVENT_NAME": "pull_request"},
            {"EVENT_NAME": "workflow_run"},
            {"REF": "refs/heads/main"},
            {"REF": "refs/tags/not-a-release"},
            {"REF_TYPE": "branch"},
            {"WORKFLOW_NAME": "Docker publish privileged"},
            {"WORKFLOW_REF": "digitalygo/fake-filesystem-for-agents/.github/workflows/other.yml@refs/tags/v1.2.3"},
            {"WORKFLOW_SHA": "abc"},
            {"WORKFLOW_SHA": "A" * 40},
            {"FAMILY": "self-hosted"},
            {"RUNNER_OS": "Windows"},
            {"RUNNER_ARCH": "ARM64"},
            {"FAKE_UNAME_S": "Darwin"},
            {"FAKE_UNAME_M": "aarch64"},
        )
        for overrides in cases:
            with self.subTest(overrides=overrides), tempfile.TemporaryDirectory() as directory:
                environment, _ = self.make_environment(Path(directory))
                environment.update(overrides)
                result = self.run_preflight(environment)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("::error::", result.stdout + result.stderr)

    def test_manual_preflight_rejects_malformed_branch_and_mismatched_workflow_ref(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        cases = (
            {"REF": "refs/heads/a..b"},
            {"REF": "refs/heads//bad"},
            {"REF": "refs/heads/recovery", "WORKFLOW_REF": "digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish.yml@refs/heads/alpha"},
        )
        for overrides in cases:
            with self.subTest(overrides=overrides), tempfile.TemporaryDirectory() as directory:
                environment, _ = self.make_environment(Path(directory))
                environment.update(
                    {
                        "EVENT_NAME": "workflow_dispatch",
                        "REF": "refs/heads/alpha",
                        "REF_TYPE": "branch",
                        "WORKFLOW_REF": (
                            "digitalygo/fake-filesystem-for-agents/.github/workflows/"
                            "docker-publish.yml@refs/heads/alpha"
                        ),
                    }
                )
                environment.update(overrides)
                result = self.run_preflight(environment)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("::error::", result.stdout + result.stderr)

    def test_preflight_requires_declared_host_tools(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        for tool in ("bash", "uname"):
            with self.subTest(tool=tool), tempfile.TemporaryDirectory() as directory:
                environment, bin_dir = self.make_environment(Path(directory))
                (bin_dir / tool).unlink()
                result = self.run_preflight(environment)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("::error::", result.stdout + result.stderr)


class TestPrivilegedWorkflowContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = read(PRIVILEGED_WORKFLOW_PATH)

    def test_triggers_only_completed_canonical_request_workflow(self):
        self.assertTrue(self.text.startswith("name: Docker publish privileged\n"))
        self.assertIn(
            "on:\n"
            "  workflow_run:\n"
            '    workflows: ["Docker publish"]\n'
            "    types: [completed]\n",
            self.text,
        )
        for forbidden in (
            "\n  release:",
            "\n  workflow_dispatch:",
            "\n  push:",
            "\n  pull_request:",
            "\n  schedule:",
            "branches: [",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, self.text)
        self.assertIn(
            "group: docker-publish-${{ github.event.workflow_run.id }}",
            self.text,
        )
        self.assertIn("cancel-in-progress: false", self.text)

    def test_privileged_jobs_guard_own_default_alpha_before_actions(self):
        jobs = ("validate", "build-scan", "promote", "dispatch", "notify")
        for job in jobs:
            with self.subTest(job=job):
                steps = extract_steps(extract_job_block(self.text, job))
                preflight = steps[0]
                self.assertIn("id: preflight", preflight)
                self.assertNotIn("secrets.", preflight)
                self.assertNotIn("github.token", preflight)
                for required in (
                    'DEFAULT_BRANCH: ${{ github.event.repository.default_branch }}',
                    'REF: ${{ github.ref }}',
                    'REF_TYPE: ${{ github.ref_type }}',
                    'WORKFLOW_NAME: ${{ github.workflow }}',
                    'WORKFLOW_REF: ${{ github.workflow_ref }}',
                    'WORKFLOW_SHA: ${{ github.workflow_sha }}',
                    '"${DEFAULT_BRANCH}" == "alpha"',
                    '"${REF_TYPE}" == "branch" && "${REF}" == "refs/heads/alpha"',
                    '"${WORKFLOW_NAME}" == "Docker publish privileged"',
                    '"digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish-privileged.yml@refs/heads/alpha"',
                    '"${WORKFLOW_SHA}" =~ ^[0-9a-f]{40}$',
                ):
                    self.assertIn(required, preflight)
                for index, step in enumerate(steps):
                    if any(
                        token in step
                        for token in (
                            "actions/checkout@",
                            "actions/upload-artifact@",
                            "actions/download-artifact@",
                            "docker/login-action@",
                            "secrets.",
                            "github.token",
                        )
                    ):
                        self.assertGreater(index, 0)

    def test_validate_guard_binds_upstream_metadata_and_feeds_only_data_coordinates(self):
        validate = extract_job_block(self.text, "validate")
        guard = extract_run_block(validate, "Verify trusted Docker publish request")
        for required in (
            'UPSTREAM_RUN_ID: ${{ github.event.workflow_run.id }}',
            'UPSTREAM_WORKFLOW_ID: ${{ github.event.workflow_run.workflow_id }}',
            'UPSTREAM_NAME: ${{ github.event.workflow_run.name }}',
            'UPSTREAM_PATH: ${{ github.event.workflow_run.path }}',
            'UPSTREAM_EVENT: ${{ github.event.workflow_run.event }}',
            'UPSTREAM_CONCLUSION: ${{ github.event.workflow_run.conclusion }}',
            'UPSTREAM_REPOSITORY: ${{ github.event.workflow_run.head_repository.full_name }}',
            'UPSTREAM_REPOSITORY_ID: ${{ github.event.workflow_run.head_repository.id }}',
            'UPSTREAM_BRANCH: ${{ github.event.workflow_run.head_branch }}',
            'UPSTREAM_SHA: ${{ github.event.workflow_run.head_sha }}',
            'UPSTREAM_DISPLAY_TITLE: ${{ github.event.workflow_run.display_title }}',
        ):
            with self.subTest(required=required):
                self.assertIn(required, validate)
        for required in (
            '"${UPSTREAM_WORKFLOW_ID}" == "337255950"',
            '"${UPSTREAM_NAME}" == "Docker publish"',
            '"${UPSTREAM_CONCLUSION}" == "success"',
            '"${UPSTREAM_REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${UPSTREAM_REPOSITORY_ID}" == "1274268511"',
            'release|workflow_dispatch)',
            '".github/workflows/docker-publish.yml"',
            'printf \'event=%s\\n\'',
            'printf \'tag=%s\\n\'',
            'printf \'event_sha=%s\\n\'',
            'printf \'event_release_tag=%s\\n\'',
            'printf \'run_id=%s\\n\'',
        ):
            with self.subTest(required=required):
                self.assertIn(required, guard)
        self.assertLess(
            validate.index("Verify trusted Docker publish request"),
            validate.index("Check out trusted workflow automation"),
        )
        self.assertIn("RELEASE_TAG: ${{ steps.guard.outputs.tag }}", validate)
        self.assertIn("EVENT_NAME: ${{ steps.guard.outputs.event }}", validate)
        self.assertIn("EVENT_SHA: ${{ steps.guard.outputs.event_sha }}", validate)
        self.assertIn("EVENT_RELEASE_TAG: ${{ steps.guard.outputs.event_release_tag }}", validate)
        self.assertNotIn("inputs.tag", self.text)
        self.assertNotIn("github.event.release", self.text)

    def test_api_verifies_upstream_run_and_release_metadata_before_build(self):
        validate = extract_job_block(self.text, "validate")
        self.assertIn(
            "actions: read\n      contents: read",
            validate.split("    steps:", 1)[0],
        )
        self.assertIn(
            'gh api "repos/${GITHUB_REPOSITORY}/actions/runs/${EXPECTED_RUN_ID}"',
            validate,
        )
        self.assertIn("verify-request-run", validate)
        self.assertIn("verify-release", validate)
        self.assertIn('releases/tags/${RELEASE_TAG}', validate)
        self.assertIn("EXPECTED_SHA: ${{ steps.verify.outputs.sha }}", validate)
        self.assertLess(
            validate.index("Verify upstream request run metadata"),
            validate.index("Resolve release coordinates"),
        )
        self.assertLess(
            validate.index("Resolve release coordinates"),
            validate.index("Check out exact release tag for validation"),
        )
        self.assertLess(
            validate.index("Verify tag and branch reachability"),
            validate.index("Verify published GitHub release for channel and original release commit"),
        )
        self.assertLess(
            validate.index("Verify published GitHub release for channel and original release commit"),
            validate.index("Require production Dockerfile"),
        )

    def test_no_upstream_code_artifact_or_cache_loading(self):
        self.assertNotIn("actions/cache", self.text)
        self.assertNotIn("pull_request_target", self.text)
        refs = [
            line.strip().split("ref:", 1)[1].strip()
            for line in self.text.splitlines()
            if line.strip().startswith("ref:")
        ]
        self.assertIn("${{ github.workflow_sha }}", refs)
        self.assertIn("${{ needs.validate.outputs.sha }}", refs)
        self.assertIn("${{ format('refs/tags/{0}', steps.resolve.outputs.tag) }}", refs)
        for ref in refs:
            self.assertNotIn("workflow_run", ref)
            self.assertNotIn("inputs", ref)
        for step in extract_steps(extract_job_block(self.text, "promote")):
            if "actions/download-artifact@" in step:
                self.assertNotIn("run-id:", step)
                self.assertNotIn("github.event.workflow_run", step)
        for step in extract_steps(extract_job_block(self.text, "notify")):
            if "actions/download-artifact@" in step:
                self.assertNotIn("run-id:", step)
                self.assertNotIn("github.event.workflow_run", step)


class GuardCase(unittest.TestCase):
    script = ""

    def run_script(self, overrides):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        output = Path(temp.name) / "github_output"
        output.write_text("", encoding="utf-8")
        environment = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            **overrides,
            "GITHUB_OUTPUT": str(output),
        }
        result = subprocess.run(
            ["bash", "-c", self.script],
            env=environment,
            text=True,
            capture_output=True,
        )
        return result, output.read_text(encoding="utf-8")


def request_guard_env():
    return {
        "REPOSITORY": REPOSITORY,
        "REPOSITORY_ID": REPOSITORY_ID,
        "UPSTREAM_RUN_ID": RUN_ID,
        "UPSTREAM_WORKFLOW_ID": "337255950",
        "UPSTREAM_NAME": "Docker publish",
        "UPSTREAM_PATH": ".github/workflows/docker-publish.yml",
        "UPSTREAM_EVENT": "release",
        "UPSTREAM_CONCLUSION": "success",
        "UPSTREAM_REPOSITORY": REPOSITORY,
        "UPSTREAM_REPOSITORY_ID": REPOSITORY_ID,
        "UPSTREAM_BRANCH": RELEASE_TAG,
        "UPSTREAM_SHA": UPSTREAM_SHA,
        "UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG} {UPSTREAM_SHA}",
    }


class TestRequestTrustGuard(GuardCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            read(PRIVILEGED_WORKFLOW_PATH),
            "Verify trusted Docker publish request",
        )

    def test_accepts_release_requests_with_all_canonical_path_forms(self):
        sha = "a" * 40
        for tag in (
            "v1.2.3",
            "v1.2.3-alpha.1",
            "v1.2.3-beta.2+build.5",
            "v1.2.3-dev.3",
        ):
            for path in (
                ".github/workflows/docker-publish.yml",
                f".github/workflows/docker-publish.yml@{tag}",
                f".github/workflows/docker-publish.yml@refs/tags/{tag}",
            ):
                with self.subTest(tag=tag, path=path):
                    env = request_guard_env()
                    env.update(
                        {
                            "UPSTREAM_BRANCH": tag,
                            "UPSTREAM_SHA": sha,
                            "UPSTREAM_DISPLAY_TITLE": f"release {tag} {sha}",
                            "UPSTREAM_PATH": path,
                        }
                    )
                    result, output = self.run_script(env)
                    self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                    self.assertEqual(
                        output,
                        f"event=release\ntag={tag}\nevent_sha={sha}\n"
                        f"event_release_tag={tag}\nupstream_sha={sha}\n"
                        f"upstream_branch={tag}\nrun_id={RUN_ID}\n",
                    )

    def test_accepts_manual_recovery_requests_on_unprotected_branches(self):
        for branch in ("dev", "recovery", "ci/recover-ghcr-1.1.0-alpha.5"):
            for path in (
                ".github/workflows/docker-publish.yml",
                f".github/workflows/docker-publish.yml@{branch}",
                f".github/workflows/docker-publish.yml@refs/heads/{branch}",
            ):
                with self.subTest(branch=branch, path=path):
                    env = request_guard_env()
                    env.update(
                        {
                            "UPSTREAM_EVENT": "workflow_dispatch",
                            "UPSTREAM_BRANCH": branch,
                            "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG}",
                            "UPSTREAM_PATH": path,
                        }
                    )
                    result, output = self.run_script(env)
                    self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                    self.assertEqual(
                        output,
                        f"event=workflow_dispatch\ntag={RELEASE_TAG}\nevent_sha=\n"
                        f"event_release_tag=\nupstream_sha={UPSTREAM_SHA}\n"
                        f"upstream_branch={branch}\nrun_id={RUN_ID}\n",
                    )

    def test_accepts_manual_display_title_with_matching_optional_sha(self):
        env = request_guard_env()
        env.update(
            {
                "UPSTREAM_EVENT": "workflow_dispatch",
                "UPSTREAM_BRANCH": "alpha",
                "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG} {UPSTREAM_SHA}",
            }
        )
        result, output = self.run_script(env)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn(f"event_sha={UPSTREAM_SHA}\n", output)
        self.assertIn("event_release_tag=\n", output)

    def test_rejects_spoofed_or_unbounded_metadata(self):
        cases = [
            ({"REPOSITORY": "digitalygo/other"}, "canonical repository"),
            ({"REPOSITORY_ID": "1"}, "canonical repository id"),
            ({"UPSTREAM_WORKFLOW_ID": "1"}, "canonical upstream Docker publish workflow id"),
            ({"UPSTREAM_NAME": "Other"}, "upstream Docker publish workflow"),
            ({"UPSTREAM_CONCLUSION": "failure"}, "successful upstream request"),
            ({"UPSTREAM_CONCLUSION": "cancelled"}, "successful upstream request"),
            ({"UPSTREAM_REPOSITORY": "attacker/repo"}, "canonical upstream source repository"),
            ({"UPSTREAM_REPOSITORY_ID": "1"}, "canonical upstream source repository id"),
            ({"UPSTREAM_RUN_ID": "abc"}, "exact upstream workflow run id"),
            ({"UPSTREAM_RUN_ID": "0"}, "exact upstream workflow run id"),
            ({"UPSTREAM_RUN_ID": "0123"}, "exact upstream workflow run id"),
            ({"UPSTREAM_SHA": "abc"}, "exact upstream request commit SHA"),
            ({"UPSTREAM_SHA": "A" * 40}, "exact upstream request commit SHA"),
            ({"UPSTREAM_EVENT": "push"}, "supports only release and workflow_dispatch requests"),
            ({"UPSTREAM_EVENT": "workflow_dispatch"}, "upstream display title event does not match"),
            ({"UPSTREAM_PATH": ".github/workflows/other.yml"}, "upstream workflow path"),
            (
                {"UPSTREAM_PATH": f".github/workflows/docker-publish.yml@refs/heads/{RELEASE_TAG}"},
                "upstream workflow path",
            ),
            ({"UPSTREAM_DISPLAY_TITLE": ""}, "bounded upstream request display title"),
            ({"UPSTREAM_DISPLAY_TITLE": "release " + "v" * 260}, "bounded upstream request display title"),
            (
                {"UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG} {UPSTREAM_SHA}\nextra"},
                "not a bounded canonical request coordinate",
            ),
            (
                {"UPSTREAM_DISPLAY_TITLE": f"release  {RELEASE_TAG} {UPSTREAM_SHA}"},
                "not a bounded canonical request coordinate",
            ),
            (
                {"UPSTREAM_DISPLAY_TITLE": f"release v1.2.3-rc.1 {UPSTREAM_SHA}"},
                "not a bounded canonical request coordinate",
            ),
            (
                {"UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG}"},
                "release request display title requires the original release commit SHA",
            ),
            (
                {"UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG} {'b' * 40}"},
                "release request display title SHA does not match upstream head commit",
            ),
            (
                {"UPSTREAM_BRANCH": "alpha"},
                "release request head branch does not match the published release tag",
            ),
            (
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "alpha",
                    "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG} {'b' * 40}",
                },
                "manual request display title SHA does not match upstream head commit",
            ),
            (
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "/recovery",
                    "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG}",
                },
                "manual request branch is malformed",
            ),
            (
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "a..b",
                    "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG}",
                },
                "manual request branch is malformed",
            ),
            (
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "recovery",
                    "UPSTREAM_PATH": ".github/workflows/docker-publish.yml@refs/heads/main",
                    "UPSTREAM_DISPLAY_TITLE": f"workflow_dispatch {RELEASE_TAG}",
                },
                "upstream workflow path",
            ),
        ]
        for overrides, pattern in cases:
            with self.subTest(overrides=overrides):
                result, output = self.run_script({**request_guard_env(), **overrides})
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)
                self.assertEqual(output, "")


def valid_run(**overrides):
    payload = {
        "id": int(RUN_ID),
        "workflow_id": request_helper.REQUEST_WORKFLOW_ID,
        "name": request_helper.REQUEST_WORKFLOW_NAME,
        "status": "completed",
        "conclusion": "success",
        "event": "release",
        "head_branch": RELEASE_TAG,
        "head_sha": UPSTREAM_SHA,
        "path": request_helper.REQUEST_WORKFLOW_PATH,
        "display_title": f"release {RELEASE_TAG} {UPSTREAM_SHA}",
        "repository": {
            "id": request_helper.CANONICAL_REPOSITORY_ID,
            "full_name": request_helper.CANONICAL_REPOSITORY,
        },
        "head_repository": {
            "id": request_helper.CANONICAL_REPOSITORY_ID,
            "full_name": request_helper.CANONICAL_REPOSITORY,
        },
    }
    payload.update(overrides)
    return payload


def expected_arguments(**overrides):
    payload = {
        "expected_run_id": RUN_ID,
        "expected_event": "release",
        "expected_tag": RELEASE_TAG,
        "expected_event_sha": UPSTREAM_SHA,
        "expected_upstream_sha": UPSTREAM_SHA,
        "expected_branch": RELEASE_TAG,
    }
    payload.update(overrides)
    return payload


class TestDisplayTitleParsing(unittest.TestCase):
    def test_parses_bounded_canonical_titles(self):
        release = request_helper.parse_display_title(
            f"release {RELEASE_TAG} {UPSTREAM_SHA}"
        )
        self.assertEqual(release, request_helper.RequestCoordinates("release", RELEASE_TAG, UPSTREAM_SHA))
        manual = request_helper.parse_display_title(f"workflow_dispatch {RELEASE_TAG}")
        self.assertEqual(manual, request_helper.RequestCoordinates("workflow_dispatch", RELEASE_TAG, None))
        manual_sha = request_helper.parse_display_title(
            f"workflow_dispatch v1.2.3+build.5 {'c' * 40}"
        )
        self.assertEqual(
            manual_sha,
            request_helper.RequestCoordinates("workflow_dispatch", "v1.2.3+build.5", "c" * 40),
        )

    def test_rejects_missing_malformed_or_unbounded_titles(self):
        cases = [
            None,
            123,
            "",
            "release " + "v" * 260,
            f"release {RELEASE_TAG}",
            f"release {RELEASE_TAG} {'a' * 39}",
            f"release {RELEASE_TAG} {'A' * 40}",
            f"release {RELEASE_TAG} {UPSTREAM_SHA} extra",
            f"release  {RELEASE_TAG} {UPSTREAM_SHA}",
            f"release v1.2.3-rc.1 {UPSTREAM_SHA}",
            f"release 1.2.3 {UPSTREAM_SHA}",
            f"release v01.2.3 {UPSTREAM_SHA}",
            f"push {RELEASE_TAG} {UPSTREAM_SHA}",
            f"workflow_dispatch {RELEASE_TAG}\n",
        ]
        for title in cases:
            with self.subTest(title=title):
                with self.assertRaises(ValueError):
                    request_helper.parse_display_title(title)


class TestVerifyRequestRun(unittest.TestCase):
    def test_accepts_release_and_manual_runs_with_canonical_paths(self):
        for path in (
            request_helper.REQUEST_WORKFLOW_PATH,
            f"{request_helper.REQUEST_WORKFLOW_PATH}@{RELEASE_TAG}",
            f"{request_helper.REQUEST_WORKFLOW_PATH}@refs/tags/{RELEASE_TAG}",
        ):
            with self.subTest(path=path):
                run = valid_run(path=path)
                coordinates = request_helper.verify_request_run(
                    run, **expected_arguments()
                )
                self.assertEqual(
                    coordinates,
                    request_helper.RequestCoordinates("release", RELEASE_TAG, UPSTREAM_SHA),
                )
        for path in (
            request_helper.REQUEST_WORKFLOW_PATH,
            f"{request_helper.REQUEST_WORKFLOW_PATH}@recovery",
            f"{request_helper.REQUEST_WORKFLOW_PATH}@refs/heads/recovery",
        ):
            with self.subTest(path=path):
                run = valid_run(
                    event="workflow_dispatch",
                    head_branch="recovery",
                    display_title=f"workflow_dispatch {RELEASE_TAG}",
                    path=path,
                )
                coordinates = request_helper.verify_request_run(
                    run,
                    **expected_arguments(
                        expected_event="workflow_dispatch",
                        expected_event_sha="",
                        expected_branch="recovery",
                    ),
                )
                self.assertEqual(
                    coordinates,
                    request_helper.RequestCoordinates("workflow_dispatch", RELEASE_TAG, None),
                )

    def test_accepts_manual_optional_sha(self):
        run = valid_run(
            event="workflow_dispatch",
            head_branch="recovery",
            display_title=f"workflow_dispatch {RELEASE_TAG} {UPSTREAM_SHA}",
        )
        coordinates = request_helper.verify_request_run(
            run,
            **expected_arguments(
                expected_event="workflow_dispatch",
                expected_event_sha=UPSTREAM_SHA,
                expected_branch="recovery",
            ),
        )
        self.assertEqual(
            coordinates,
            request_helper.RequestCoordinates("workflow_dispatch", RELEASE_TAG, UPSTREAM_SHA),
        )

    def test_rejects_bad_expectations_and_metadata_mismatches(self):
        expectation_cases = [
            ({"expected_run_id": "abc"}, "expected upstream run id is malformed"),
            ({"expected_event": "push"}, "expected upstream request event is invalid"),
            ({"expected_upstream_sha": "abc"}, "expected upstream head SHA is malformed"),
            ({"expected_event_sha": None}, "expected display title SHA is malformed"),
            ({"expected_event_sha": ""}, "release request requires the original release commit SHA"),
            ({"expected_event_sha": "b" * 40}, "release request display title SHA does not match upstream head commit"),
            ({"expected_tag": "1.2.3"}, "expected upstream release tag is invalid"),
            ({"expected_branch": "alpha"}, "release request branch does not match the published release tag"),
            (
                {
                    "expected_event": "workflow_dispatch",
                    "expected_event_sha": "",
                    "expected_branch": "",
                },
                "upstream request branch is missing",
            ),
            (
                {
                    "expected_event": "workflow_dispatch",
                    "expected_event_sha": "",
                    "expected_branch": "bad branch",
                },
                "upstream request branch is malformed",
            ),
            (
                {
                    "expected_event": "workflow_dispatch",
                    "expected_event_sha": "",
                    "expected_branch": "a..b",
                },
                "upstream request branch is malformed",
            ),
            (
                {
                    "expected_event": "workflow_dispatch",
                    "expected_event_sha": "",
                    "expected_branch": "recovery/",
                },
                "upstream request branch is malformed",
            ),
            (
                {
                    "expected_event": "workflow_dispatch",
                    "expected_event_sha": "b" * 40,
                    "expected_branch": "recovery",
                },
                "manual request display title SHA does not match upstream head commit",
            ),
        ]
        for overrides, pattern in expectation_cases:
            with self.subTest(overrides=overrides):
                with self.assertRaisesRegex(ValueError, pattern):
                    request_helper.verify_request_run(
                        valid_run(), **expected_arguments(**overrides)
                    )
        metadata_cases = [
            (valid_run() | {"id": 999}, "run metadata id does not match"),
            (valid_run() | {"id": True}, "upstream workflow run id is malformed"),
            (valid_run() | {"workflow_id": 1}, "canonical Docker publish workflow"),
            (valid_run() | {"name": "Other"}, "unexpected workflow name"),
            (valid_run() | {"status": "in_progress"}, "not completed"),
            (valid_run() | {"conclusion": "failure"}, "not successful"),
            (valid_run() | {"event": "workflow_dispatch"}, "event does not match"),
            (valid_run() | {"head_sha": "b" * 40}, "head SHA does not match"),
            (valid_run() | {"head_branch": "alpha"}, "head branch does not match"),
            (valid_run() | {"path": ".github/workflows/other.yml"}, "path does not match"),
            (valid_run() | {"display_title": f"release {RELEASE_TAG}"}, "display title"),
            (valid_run() | {"display_title": f"workflow_dispatch {RELEASE_TAG}"}, "display title"),
            (valid_run() | {"repository": None}, "repository does not belong"),
            (valid_run() | {"repository": {"id": 1, "full_name": request_helper.CANONICAL_REPOSITORY}}, "repository does not belong"),
            (valid_run() | {"head_repository": {"id": request_helper.CANONICAL_REPOSITORY_ID, "full_name": "other/repo"}}, "head_repository does not belong"),
            ("not-an-object", "not a JSON object"),
        ]
        for run, pattern in metadata_cases:
            with self.subTest(pattern=pattern):
                with self.assertRaisesRegex(ValueError, pattern):
                    request_helper.verify_request_run(run, **expected_arguments())

    def test_cli_verifies_raw_metadata_and_fails_closed(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run_path = root / "run.json"
            run_path.write_text(json.dumps(valid_run()), encoding="utf-8")
            stdout = io.StringIO()
            stderr = io.StringIO()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = helper.main(
                    [
                        "verify-request-run",
                        "--run-json", str(run_path),
                        "--expected-run-id", RUN_ID,
                        "--expected-event", "release",
                        "--expected-tag", RELEASE_TAG,
                        "--expected-event-sha", UPSTREAM_SHA,
                        "--expected-upstream-sha", UPSTREAM_SHA,
                        "--expected-branch", RELEASE_TAG,
                    ]
                )
            self.assertEqual(code, 0, stderr.getvalue())
            self.assertIn("verified upstream request release", stdout.getvalue())
            broken = root / "broken.json"
            broken.write_text("{broken", encoding="utf-8")
            with contextlib.redirect_stderr(io.StringIO()) as stderr:
                code = helper.main(
                    [
                        "verify-request-run",
                        "--run-json", str(broken),
                        "--expected-run-id", RUN_ID,
                        "--expected-event", "release",
                        "--expected-tag", RELEASE_TAG,
                        "--expected-event-sha", UPSTREAM_SHA,
                        "--expected-upstream-sha", UPSTREAM_SHA,
                        "--expected-branch", RELEASE_TAG,
                    ]
                )
            self.assertEqual(code, 1)
            self.assertIn("not valid JSON", stderr.getvalue())
            with contextlib.redirect_stderr(io.StringIO()) as stderr:
                code = helper.main(
                    [
                        "verify-request-run",
                        "--run-json", str(root / "missing.json"),
                        "--expected-run-id", RUN_ID,
                        "--expected-event", "release",
                        "--expected-tag", RELEASE_TAG,
                        "--expected-event-sha", UPSTREAM_SHA,
                        "--expected-upstream-sha", UPSTREAM_SHA,
                        "--expected-branch", RELEASE_TAG,
                    ]
                )
            self.assertEqual(code, 1)
            self.assertIn("failed to read upstream workflow run metadata", stderr.getvalue())
            mismatch_path = root / "mismatch.json"
            mismatch_path.write_text(json.dumps(valid_run(id=999)), encoding="utf-8")
            with contextlib.redirect_stderr(io.StringIO()) as stderr:
                code = helper.main(
                    [
                        "verify-request-run",
                        "--run-json", str(mismatch_path),
                        "--expected-run-id", RUN_ID,
                        "--expected-event", "release",
                        "--expected-tag", RELEASE_TAG,
                        "--expected-event-sha", UPSTREAM_SHA,
                        "--expected-upstream-sha", UPSTREAM_SHA,
                        "--expected-branch", RELEASE_TAG,
                    ]
                )
            self.assertEqual(code, 1)
            self.assertIn("upstream request verification failed", stderr.getvalue())


if __name__ == "__main__":
    unittest.main()
