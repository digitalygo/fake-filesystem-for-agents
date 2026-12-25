"""Static contract tests for the trusted release and trigger workflows."""
import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"
TRIGGER_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "trigger-build.yml"
TRIGGER_PRIVILEGED_WORKFLOW = (
    REPO_ROOT / ".github" / "workflows" / "trigger-build-privileged.yml"
)
RELEASE_HELPER = REPO_ROOT / ".github" / "scripts" / "release.py"
RELEASE_MODEL = REPO_ROOT / ".github" / "scripts" / "release_model.py"
TRIGGER_HELPER = REPO_ROOT / ".github" / "scripts" / "trigger_build.py"
RELEASERC = REPO_ROOT / ".releaserc.json"
RENOVATE_PATHS = [
    REPO_ROOT / ".github" / "renovate.json",
    REPO_ROOT / ".github" / "renovate.json5",
    REPO_ROOT / "renovate.json",
    REPO_ROOT / "renovate.json5",
]
CHECKOUT_PIN = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1"
PYTHON_ACTION = "uses: ./.trusted-automation/.github/actions/setup-python"


def load(path):
    return path.read_text(encoding="utf-8")


def assert_pinned_actions(testcase, text):
    for line in text.splitlines():
        if "uses:" not in line:
            continue
        uses = line.split("uses:", 1)[1].strip()
        if uses.startswith("./"):
            testcase.assertEqual(uses, "./.trusted-automation/.github/actions/setup-python")
            continue
        with testcase.subTest(line=line.strip()):
            testcase.assertRegex(
                line,
                r"uses:\s*[^\s@]+\@[0-9a-f]{40}\s+#\s*v",
            )
    testcase.assertNotRegex(text, r"uses:\s*[^\s@]+\@v\d")
    testcase.assertNotIn("actions/setup-python@", text)


def assert_no_artifacts_or_caches(testcase, text):
    for forbidden in (
        "actions/download-artifact",
        "actions/upload-artifact",
        "actions/cache",
        "restore-keys:",
        "cache:",
        "artifact",
    ):
        testcase.assertNotIn(forbidden, text)


def assert_no_shell_expression_interpolation(testcase, text):
    for block in re.findall(r"run:\s*\|\n((?:\s{10,}.*\n)+)", text):
        with testcase.subTest(block=block.splitlines()[0]):
            testcase.assertNotIn("${{", block)


def extract_step(text, step_name):
    marker = f"      - name: {step_name}\n"
    start = text.index(marker)
    rest = text[start + len(marker):]
    end = rest.find("\n      - name: ")
    return rest if end == -1 else rest[:end]


def extract_run_block(text, step_name):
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


class TestReleaseWorkflow(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load(RELEASE_WORKFLOW)
        cls.helper_text = load(RELEASE_HELPER)
        cls.model_text = load(RELEASE_MODEL)

    def test_default_branch_workflow_run_triggers_for_all_releasing_branches(self):
        self.assertIn(
            "on:\n"
            "  workflow_run:\n"
            '    workflows: ["ci"]\n'
            "    types: [completed]\n"
            "    branches: [dev, alpha, beta, main]\n",
            self.text,
        )
        self.assertNotIn("\n  push:", self.text)
        self.assertNotIn("ref_protected", self.text)
        self.assertIn("github.event.workflow_run.event == 'push'", self.text)
        self.assertIn("github.event.workflow_run.conclusion == 'success'", self.text)
        self.assertIn("github.event.workflow_run.head_commit != null", self.text)
        self.assertIn(
            "!contains(github.event.workflow_run.head_commit.message, '[skip ci]')",
            self.text,
        )
        self.assertFalse(
            (
                REPO_ROOT / ".github" / "workflows" / "request-release.yml"
            ).exists()
        )

    def test_binds_upstream_workflow_path_event_repository_branch_and_exact_sha(self):
        guard = extract_run_block(self.text, "Verify trusted release request")
        for required in (
            '"${DEFAULT_BRANCH}" == "alpha"',
            '"${REF_TYPE}" == "branch" && "${REF}" == "refs/heads/alpha"',
            '"${WORKFLOW_NAME}" == "Automated Release"',
            '"digitalygo/fake-filesystem-for-agents/.github/workflows/release.yml@refs/heads/alpha"',
            '"${WORKFLOW_SHA}" =~ ^[0-9a-f]{40}$',
            '"${UPSTREAM_NAME}" == "ci"',
            '"${UPSTREAM_EVENT}" == "push"',
            '"${UPSTREAM_CONCLUSION}" == "success"',
            '"${UPSTREAM_REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${UPSTREAM_REPOSITORY_ID}" == "1274268511"',
            "dev|alpha|beta|main",
            '".github/workflows/ci.yml"',
            '"${UPSTREAM_SHA}" =~ ^[0-9a-f]{40}$',
            "printf 'branch=%s\\n' \"${UPSTREAM_BRANCH}\" >> \"${GITHUB_OUTPUT}\"",
            "printf 'sha=%s\\n' \"${UPSTREAM_SHA}\" >> \"${GITHUB_OUTPUT}\"",
        ):
            with self.subTest(required=required):
                self.assertIn(required, guard)

    def test_uses_only_release_token_from_trusted_helper_and_no_fallback(self):
        self.assertIn("RELEASE_TOKEN: ${{ secrets.RELEASE_TOKEN }}", self.text)
        self.assertIn("RELEASE_TOKEN is required for release publication", self.text)
        self.assertNotIn("GITHUB_TOKEN", self.text)
        self.assertNotIn("github.token", self.text)
        self.assertNotIn("python3 .github/scripts/release.py", self.text)
        self.assertNotIn("python3 -I -B .github/scripts/release.py", self.text)
        self.assertIn(
            "python3 -I -B .trusted-automation/.github/scripts/release.py",
            self.text,
        )
        publish = extract_step(self.text, "Publish release")
        for required in (
            "RELEASE_TOKEN: ${{ secrets.RELEASE_TOKEN }}",
            "RELEASE_REPOSITORY: ${{ github.repository }}",
            "RELEASE_BRANCH: ${{ steps.guard.outputs.branch }}",
            'RELEASE_REF: "refs/heads/${{ steps.guard.outputs.branch }}"',
            "RELEASE_SHA: ${{ steps.guard.outputs.sha }}",
            "RELEASE_WORKSPACE: ${{ github.workspace }}/release-source",
            "PYTHONDONTWRITEBYTECODE: '1'",
            "python3 -I -B .trusted-automation/.github/scripts/release.py",
        ):
            with self.subTest(required=required):
                self.assertIn(required, publish)
        for forbidden in (
            "GITHUB_REPOSITORY:",
            "GITHUB_REF:",
            "GITHUB_REF_NAME:",
            "GITHUB_SHA:",
            "GITHUB_WORKSPACE:",
            "GITHUB_EVENT_NAME:",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, publish)

    def test_hosted_ubuntu_pinned_tools_and_exact_python(self):
        self.assertIn("runs-on: ubuntu-24.04", self.text)
        self.assertNotIn("self-hosted", self.text)
        self.assertIn(CHECKOUT_PIN, self.text)
        self.assertIn(PYTHON_ACTION, self.text)
        assert_pinned_actions(self, self.text)
        assert_no_artifacts_or_caches(self, self.text)
        self.assertIn("python-version: '3.13.12'", self.text)
        self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/release-toolcache-", self.text)
        self.assertIn("EXPECTED_PYTHON_ROOT: ${{ runner.temp }}/release-toolcache-", self.text)
        self.assertNotIn("RUNNER_TOOL_CACHE", self.text)
        self.assertNotIn("pip install", self.text)
        self.assertNotIn("sudo ", self.text)
        self.assertIn("sys.version_info[:3] == (3, 13, 12)", self.text)
        assert_no_shell_expression_interpolation(self, self.text)

    def test_preflight_guard_token_and_checkout_run_in_order(self):
        steps = re.findall(r"(?m)^      - name: (.+)$", self.text)
        self.assertEqual(steps[0], "Preflight hosted runner prerequisites")
        self.assertEqual(
            steps,
            [
                "Preflight hosted runner prerequisites",
                "Verify trusted release request",
                "Require release token",
                "Check out exact release commit as data",
                "Check out trusted workflow source",
                "Verify trusted workflow source and exact release checkout",
                "Set up Python",
                "Verify Python 3.13.12 runtime",
                "Publish release",
            ],
        )
        preflight = extract_run_block(
            self.text, "Preflight hosted runner prerequisites"
        )
        for required in (
            '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${REPOSITORY_ID}" == "1274268511"',
            '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
            '"${EVENT_NAME}" == "workflow_run"',
            '"${FAMILY}" == "github-hosted"',
            '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
            '"${EUID}" -ne 0',
            'command -v "${tool}"',
            'git --version',
            '/etc/ssl/certs/ca-certificates.crt',
        ):
            self.assertIn(required, preflight)
        self.assertNotIn("python3", preflight)
        verify = extract_run_block(self.text, "Verify Python 3.13.12 runtime")
        self.assertIn("python3 -I -B -", verify)
        self.assertIn("sys.version_info[:3] == (3, 13, 12)", verify)
        self.assertIn("ssl.create_default_context().get_ca_certs()", verify)

    def test_release_checkout_is_exact_upstream_commit_data_without_credentials(self):
        data = extract_step(self.text, "Check out exact release commit as data")
        self.assertIn(CHECKOUT_PIN, data)
        self.assertIn("ref: ${{ steps.guard.outputs.sha }}", data)
        self.assertIn("path: release-source", data)
        self.assertIn("fetch-depth: 0", data)
        self.assertIn("persist-credentials: false", data)
        for forbidden in (
            "token:",
            "github.token",
            "RELEASE_TOKEN",
            "github.sha",
            "github.workflow_sha",
            "workflow_run.head_sha",
        ):
            self.assertNotIn(forbidden, data)
        verify = extract_run_block(
            self.text, "Verify trusted workflow source and exact release checkout"
        )
        for required in (
            ".trusted-automation/.github/scripts/release.py",
            ".trusted-automation/.github/scripts/release_model.py",
            "git -C .trusted-automation rev-parse HEAD",
            'git -C release-source rev-parse HEAD',
            "git -C release-source rev-parse --is-shallow-repository",
            "git -C release-source status --porcelain",
            "refs/heads/alpha:refs/remotes/origin/alpha",
            "cat-file -e \"${WORKFLOW_SHA}^{commit}\"",
            "merge-base --is-ancestor \"${WORKFLOW_SHA}\" refs/remotes/origin/alpha",
            'refs/heads/${RELEASE_BRANCH}:refs/remotes/origin/${RELEASE_BRANCH}',
            'merge-base --is-ancestor "${RELEASE_SHA}" "refs/remotes/origin/${RELEASE_BRANCH}"',
        ):
            with self.subTest(required=required):
                self.assertIn(required, verify)
        self.assertNotIn("RELEASE_TOKEN", verify)

    def test_trusted_checkout_uses_workflow_sha_without_branch_refs_or_credentials(self):
        trusted = extract_step(self.text, "Check out trusted workflow source")
        self.assertIn(CHECKOUT_PIN, trusted)
        self.assertIn("ref: ${{ github.workflow_sha }}", trusted)
        self.assertIn("path: .trusted-automation", trusted)
        self.assertIn("fetch-depth: 1", trusted)
        self.assertIn("persist-credentials: false", trusted)
        for forbidden in (
            "token:",
            "github.token",
            "RELEASE_TOKEN",
            "steps.guard.outputs",
            "workflow_run.head_sha",
            "github.sha",
        ):
            self.assertNotIn(forbidden, trusted)
        self.assertLess(
            self.text.index("- name: Check out exact release commit as data"),
            self.text.index("- name: Check out trusted workflow source"),
        )
        self.assertLess(
            self.text.index("- name: Check out trusted workflow source"),
            self.text.index("- name: Set up Python"),
        )
        verify = extract_run_block(self.text, "Verify trusted workflow source and exact release checkout")
        for path in (
            ".trusted-automation/.github/actions/setup-python/action.yml",
            ".trusted-automation/.github/actions/setup-python/setup-python.sh",
        ):
            self.assertIn(path, verify)

    def test_minimal_permissions_and_non_cancelling_concurrency(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        self.assertIn("cancel-in-progress: false", self.text)
        self.assertNotIn("permissions: write", self.text)
        self.assertIn(
            "group: ${{ github.workflow }}-${{ github.event.workflow_run.head_branch }}",
            self.text,
        )

    def test_branch_concurrency_queues_pending_release_requests(self):
        header = self.text.split("\njobs:", 1)[0]
        self.assertIn(
            "concurrency:\n"
            "  group: ${{ github.workflow }}-${{ github.event.workflow_run.head_branch }}\n"
            "  cancel-in-progress: false\n"
            "  queue: max",
            header,
        )
        self.assertNotIn("cancel-in-progress: true", header)
        self.assertEqual(
            re.findall(r"^\s+queue:\s*(\S+)\s*$", header, re.MULTILINE),
            ["max"],
        )

    def test_legacy_semantic_release_configuration_is_removed(self):
        self.assertFalse(RELEASERC.exists())
        self.assertNotIn("semantic-release", self.text)
        self.assertNotIn("cycjimmy", self.text)
        for path in RENOVATE_PATHS:
            with self.subTest(path=path):
                self.assertFalse(path.exists())

    def test_release_helper_contract(self):
        self.assertIn(
            'RELEASE_BRANCHES = ("dev", "alpha", "beta", "main")',
            self.model_text,
        )
        self.assertIn("RELEASE_TOKEN", self.helper_text)
        self.assertIn("GITHUB_TOKEN", self.helper_text)
        self.assertIn("Request", self.helper_text)


class TestTriggerRequestWorkflow(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load(TRIGGER_WORKFLOW)
        cls.helper_text = load(TRIGGER_HELPER)

    def test_triggers_manual_and_content_update_only(self):
        self.assertTrue(self.text.startswith("name: Trigger new release and build\n"))
        self.assertIn("repository_dispatch:\n    types: [content-update]", self.text)
        self.assertIn("workflow_dispatch:", self.text)
        self.assertNotIn("workflow_run", self.text)
        self.assertNotIn("push:", self.text)
        self.assertNotIn("client_payload", self.text)
        self.assertNotIn("inputs:", self.text)

    def test_read_only_without_secrets_checkout_or_trusted_refs(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        self.assertNotIn("contents: write", self.text)
        for forbidden in (
            "secrets.",
            "RELEASE_TOKEN",
            "GITHUB_TOKEN",
            "github.token",
            "uses:",
            "actions/checkout",
            "python3",
            "workflow_sha",
            ".trusted-automation",
            "self-hosted",
        ):
            self.assertNotIn(forbidden, self.text)
        assert_no_artifacts_or_caches(self, self.text)
        assert_no_shell_expression_interpolation(self, self.text)

    def test_request_shell_validates_selected_releasing_branch(self):
        validation = extract_run_block(self.text, "Validate trigger request")
        for required in (
            '"${EVENT_NAME}" == "repository_dispatch"',
            '"${EVENT_NAME}" == "workflow_dispatch"',
            "dev|alpha|beta|main",
            "not a releasing branch (dev, alpha, beta, main)",
            '"${REF}" != "refs/heads/${REF_NAME}"',
            "does not match branch",
            "unsupported trigger event",
        ):
            with self.subTest(required=required):
                self.assertIn(required, validation)

    def test_hosted_ubuntu_without_secret_or_write_permissions(self):
        self.assertIn("runs-on: ubuntu-latest", self.text)
        self.assertNotIn("self-hosted", self.text)
        self.assertIn("permissions:\n  contents: read", self.text)

    def test_preflight_guard_runs_first_and_binds_trusted_environment(self):
        steps = re.findall(r"(?m)^      - name: (.+)$", self.text)
        self.assertEqual(
            steps,
            [
                "Preflight hosted runner prerequisites",
                "Validate trigger request",
            ],
        )
        preflight = extract_run_block(
            self.text, "Preflight hosted runner prerequisites"
        )
        for required in (
            '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${REPOSITORY_ID}" == "1274268511"',
            '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
            '"${EVENT_NAME}"',
            "repository_dispatch|workflow_dispatch",
            '"${FAMILY}" == "github-hosted"',
            '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
            '"${EUID}" -ne 0',
            'command -v "${tool}"',
            'git --version',
            '/etc/ssl/certs/ca-certificates.crt',
        ):
            with self.subTest(required=required):
                self.assertIn(required, preflight)
        self.assertNotIn("secrets.", self.text)
        self.assertNotIn("GITHUB_TOKEN", self.text)
        self.assertNotIn("github.token", self.text)

    def test_trigger_helper_uses_one_empty_chore_commit(self):
        self.assertIn(
            'TRIGGER_MESSAGE = "chore: trigger release and build pipeline"',
            self.helper_text,
        )
        self.assertIn("--allow-empty", self.helper_text)
        self.assertIn("commit", self.helper_text)
        self.assertIn("push", self.helper_text)
        self.assertIn("RELEASE_BRANCHES", self.helper_text)
        self.assertIn("repository_dispatch", self.helper_text)
        self.assertNotIn("client_payload", self.helper_text)


class TestTriggerPrivilegedWorkflow(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load(TRIGGER_PRIVILEGED_WORKFLOW)
        cls.helper_text = load(TRIGGER_HELPER)

    def test_default_branch_workflow_run_for_trigger_requests(self):
        self.assertIn(
            "on:\n"
            "  workflow_run:\n"
            '    workflows: ["Trigger new release and build"]\n'
            "    types: [completed]\n"
            "    branches: [dev, alpha, beta, main]\n",
            self.text,
        )
        self.assertNotIn("\n  workflow_dispatch:", self.text)
        self.assertNotIn("\n  repository_dispatch:", self.text)
        self.assertNotIn("ref_protected", self.text)
        self.assertIn("github.event.workflow_run.conclusion == 'success'", self.text)
        self.assertIn(
            "group: trigger-release-${{ github.event.workflow_run.id }}",
            self.text,
        )
        self.assertIn("cancel-in-progress: false", self.text)

    def test_binds_upstream_and_preserves_content_update_main_target(self):
        guard = extract_run_block(self.text, "Verify trusted trigger request")
        for required in (
            '"${DEFAULT_BRANCH}" == "alpha"',
            '"${REF_TYPE}" == "branch" && "${REF}" == "refs/heads/alpha"',
            '"${WORKFLOW_NAME}" == "Execute release trigger"',
            '"digitalygo/fake-filesystem-for-agents/.github/workflows/trigger-build-privileged.yml@refs/heads/alpha"',
            '"${WORKFLOW_SHA}" =~ ^[0-9a-f]{40}$',
            '"${UPSTREAM_NAME}" == "Trigger new release and build"',
            '"${UPSTREAM_CONCLUSION}" == "success"',
            '"${UPSTREAM_REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${UPSTREAM_REPOSITORY_ID}" == "1274268511"',
            "dev|alpha|beta|main",
            '".github/workflows/trigger-build.yml"',
            '"${UPSTREAM_SHA}" =~ ^[0-9a-f]{40}$',
            "workflow_dispatch)",
            "repository_dispatch)",
            '[[ "${UPSTREAM_BRANCH}" == "alpha" ]]',
            'target_branch="main"',
            'target_ref="main"',
            "target_branch=\"${UPSTREAM_BRANCH}\"",
            "target_ref=\"${UPSTREAM_SHA}\"",
            "printf 'upstream_event=%s\\n'",
            "printf 'target_branch=%s\\n'",
            "printf 'target_ref=%s\\n'",
        ):
            with self.subTest(required=required):
                self.assertIn(required, guard)

    def test_uses_only_release_token_from_trusted_helper_without_shell_interpolation(self):
        self.assertIn("RELEASE_TOKEN: ${{ secrets.RELEASE_TOKEN }}", self.text)
        self.assertIn(
            "RELEASE_TOKEN is required to push through branch protection",
            self.text,
        )
        self.assertNotIn("GITHUB_TOKEN", self.text)
        self.assertNotIn("github.token", self.text)
        self.assertNotIn("python3 .github/scripts/trigger_build.py", self.text)
        self.assertIn(
            "python3 -I -B .trusted-automation/.github/scripts/trigger_build.py",
            self.text,
        )
        push = extract_step(self.text, "Push empty trigger commit")
        for required in (
            "RELEASE_TOKEN: ${{ secrets.RELEASE_TOKEN }}",
            "TRIGGER_EVENT_NAME: ${{ steps.guard.outputs.upstream_event }}",
            'TRIGGER_REF: "refs/heads/${{ steps.guard.outputs.upstream_branch }}"',
            "TRIGGER_REF_NAME: ${{ steps.guard.outputs.upstream_branch }}",
            "TRIGGER_SOURCE_SHA: ${{ steps.guard.outputs.upstream_sha }}",
            "TRIGGER_TARGET_BRANCH: ${{ steps.guard.outputs.target_branch }}",
            "TRIGGER_TARGET_REF: ${{ steps.guard.outputs.target_ref }}",
            "TRIGGER_WORKSPACE: ${{ github.workspace }}/target-source",
            "PYTHONDONTWRITEBYTECODE: '1'",
            "python3 -I -B .trusted-automation/.github/scripts/trigger_build.py",
        ):
            with self.subTest(required=required):
                self.assertIn(required, push)
        for forbidden in (
            "GITHUB_REPOSITORY:",
            "GITHUB_REF:",
            "GITHUB_REF_NAME:",
            "GITHUB_SHA:",
            "GITHUB_EVENT_NAME:",
            "GITHUB_WORKSPACE:",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, push)
        assert_no_shell_expression_interpolation(self, self.text)

    def test_hosted_ubuntu_pinned_tools_and_exact_python(self):
        self.assertIn("runs-on: ubuntu-24.04", self.text)
        self.assertNotIn("self-hosted", self.text)
        self.assertIn(CHECKOUT_PIN, self.text)
        self.assertIn(PYTHON_ACTION, self.text)
        assert_pinned_actions(self, self.text)
        assert_no_artifacts_or_caches(self, self.text)
        self.assertIn("python-version: '3.13.12'", self.text)
        self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/trigger-toolcache-", self.text)
        self.assertIn("EXPECTED_PYTHON_ROOT: ${{ runner.temp }}/trigger-toolcache-", self.text)
        self.assertNotIn("RUNNER_TOOL_CACHE", self.text)
        self.assertNotIn("pip install", self.text)
        self.assertNotIn("sudo ", self.text)
        self.assertIn("sys.version_info[:3] == (3, 13, 12)", self.text)

    def test_preflight_guard_token_and_checkout_run_in_order(self):
        steps = re.findall(r"(?m)^      - name: (.+)$", self.text)
        self.assertEqual(steps[0], "Preflight hosted runner prerequisites")
        self.assertEqual(
            steps,
            [
                "Preflight hosted runner prerequisites",
                "Verify trusted trigger request",
                "Require release token",
                "Check out target branch as data",
                "Check out trusted workflow source",
                "Verify trusted workflow source and target checkout",
                "Set up Python",
                "Verify Python 3.13.12 runtime",
                "Push empty trigger commit",
            ],
        )
        preflight = extract_run_block(
            self.text, "Preflight hosted runner prerequisites"
        )
        for required in (
            '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${REPOSITORY_ID}" == "1274268511"',
            '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
            '"${EVENT_NAME}" == "workflow_run"',
            '"${FAMILY}" == "github-hosted"',
            '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
            '"${EUID}" -ne 0',
            'command -v "${tool}"',
            'git --version',
            '/etc/ssl/certs/ca-certificates.crt',
        ):
            self.assertIn(required, preflight)
        self.assertNotIn("python3", preflight)
        verify = extract_run_block(self.text, "Verify Python 3.13.12 runtime")
        self.assertIn("python3 -I -B -", verify)
        self.assertIn("sys.version_info[:3] == (3, 13, 12)", verify)
        self.assertIn("ssl.create_default_context().get_ca_certs()", verify)

    def test_target_checkout_is_data_and_trusted_checkout_uses_workflow_sha(self):
        target = extract_step(self.text, "Check out target branch as data")
        self.assertIn(CHECKOUT_PIN, target)
        self.assertIn("ref: ${{ steps.guard.outputs.target_ref }}", target)
        self.assertIn("path: target-source", target)
        self.assertIn("fetch-depth: 0", target)
        self.assertIn("persist-credentials: false", target)
        for forbidden in (
            "token:",
            "github.token",
            "RELEASE_TOKEN",
            "github.workflow_sha",
            "workflow_run.head_sha",
            "steps.guard.outputs.upstream_sha",
        ):
            self.assertNotIn(forbidden, target)
        trusted = extract_step(self.text, "Check out trusted workflow source")
        self.assertIn(CHECKOUT_PIN, trusted)
        self.assertIn("ref: ${{ github.workflow_sha }}", trusted)
        self.assertIn("path: .trusted-automation", trusted)
        self.assertIn("fetch-depth: 1", trusted)
        self.assertIn("persist-credentials: false", trusted)
        for forbidden in (
            "token:",
            "github.token",
            "RELEASE_TOKEN",
            "steps.guard.outputs",
            "workflow_run.head_sha",
            "github.sha",
        ):
            self.assertNotIn(forbidden, trusted)
        self.assertLess(
            self.text.index("- name: Check out target branch as data"),
            self.text.index("- name: Check out trusted workflow source"),
        )
        self.assertLess(
            self.text.index("- name: Check out trusted workflow source"),
            self.text.index("- name: Set up Python"),
        )
        verify = extract_run_block(self.text, "Verify trusted workflow source and target checkout")
        for path in (
            ".trusted-automation/.github/actions/setup-python/action.yml",
            ".trusted-automation/.github/actions/setup-python/setup-python.sh",
        ):
            self.assertIn(path, verify)

    def test_verify_step_checks_trusted_source_and_reachability(self):
        verify = extract_run_block(
            self.text, "Verify trusted workflow source and target checkout"
        )
        for required in (
            ".trusted-automation/.github/scripts/trigger_build.py",
            "git -C .trusted-automation rev-parse HEAD",
            "git -C target-source rev-parse --is-shallow-repository",
            "git -C target-source status --porcelain",
            "refs/heads/alpha:refs/remotes/origin/alpha",
            'cat-file -e "${WORKFLOW_SHA}^{commit}"',
            'merge-base --is-ancestor "${WORKFLOW_SHA}" refs/remotes/origin/alpha',
            '[[ "$(git -C target-source rev-parse HEAD)" == "${UPSTREAM_SHA}" ]]',
            'refs/heads/${TARGET_BRANCH}:refs/remotes/origin/${TARGET_BRANCH}',
            'merge-base --is-ancestor "${UPSTREAM_SHA}" "refs/remotes/origin/${TARGET_BRANCH}"',
            '[[ "${UPSTREAM_BRANCH}" == "alpha" ]]',
            '[[ "${TARGET_BRANCH}" == "main" && "${TARGET_REF}" == "main" ]]',
            'merge-base --is-ancestor "${UPSTREAM_SHA}" refs/remotes/origin/alpha',
        ):
            with self.subTest(required=required):
                self.assertIn(required, verify)
        self.assertNotIn("RELEASE_TOKEN", verify)

    def test_minimal_permissions_and_no_fallback(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        self.assertNotIn("permissions: write", self.text)


if __name__ == "__main__":
    unittest.main()
