"""Offline contract tests for the CI workflow and CI baseline files."""

import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
CI_PATH = REPO_ROOT / ".github" / "workflows" / "ci.yml"
CI_SPEC_PATH = REPO_ROOT / ".github" / "ci-spec.md"
CODEOWNERS_PATH = REPO_ROOT / ".github" / "CODEOWNERS"
AGENTS_PATH = REPO_ROOT / "AGENTS.md"
READINESS_PATH = REPO_ROOT / "docs" / "readiness-release.md"
INVENTORY_PATH = REPO_ROOT / ".security" / "weekly-inventory.json"

CHECKOUT_PIN = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1  # v7.0.1"
PYTHON_ACTION = "uses: ./.github/actions/setup-python"
UPLOAD_PIN = "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a  # v7.0.1"
SEMVER_RE = re.compile(
    r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)"
    r"(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?"
    r"(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$"
)


def read(path):
    return path.read_text(encoding="utf-8")


def extract_job(text, name):
    lines = text.splitlines()
    collected = []
    inside = False
    for line in lines:
        if line == f"  {name}:":
            inside = True
            collected.append(line)
            continue
        if inside:
            if re.match(r"^  [a-z0-9_-]+:", line):
                break
            collected.append(line)
    if not collected:
        raise AssertionError(f"job {name!r} not found")
    return "\n".join(collected)


def extract_steps(job_text):
    steps = []
    lines = job_text.splitlines()
    inside = False
    current = []
    for line in lines:
        if line == "    steps:":
            inside = True
            continue
        if not inside:
            continue
        if re.match(r"^    [a-z0-9_-]+:", line):
            break
        if line.startswith("      - "):
            if current:
                steps.append("\n".join(current))
            current = [line]
        elif current and (line.startswith("        ") or not line.strip()):
            current.append(line)
    if current:
        steps.append("\n".join(current))
    return steps


def step_named(steps, fragment):
    for step in steps:
        if fragment in step.splitlines()[0]:
            return step
    raise AssertionError(f"step containing {fragment!r} not found")


def step_exact(steps, name):
    for step in steps:
        if step.splitlines()[0].strip() == f"- name: {name}":
            return step
    raise AssertionError(f"step named {name!r} not found")


def step_index(steps, fragment):
    for index, step in enumerate(steps):
        if fragment in step.splitlines()[0]:
            return index
    raise AssertionError(f"step containing {fragment!r} not found")


def run_script(step):
    lines = step.splitlines()
    start = next(
        index
        for index, line in enumerate(lines)
        if re.match(r"^        run:\s*\|\s*$", line)
    )
    script = []
    for line in lines[start + 1:]:
        if line.startswith("          "):
            script.append(line[10:])
        elif not line.strip():
            script.append("")
        else:
            break
    return "\n".join(script)


def container_metadata_step(steps):
    for name in (
        "Build and verify container metadata",
        "build production images with test SemVer and verify runtime config version",
    ):
        try:
            return step_exact(steps, name)
        except AssertionError:
            continue
    for step in steps:
        if "docker image inspect" in step and "DIGITALYGO_CONTAINER_VERSION" in step:
            return step
    raise AssertionError("container metadata verification step not found")


FAKE_CONTAINER_DOCKER = r'''
import json
import os
import sys
from pathlib import Path


def option_value(args, name):
    for index, arg in enumerate(args):
        if arg == name and index + 1 < len(args):
            return args[index + 1]
        if arg.startswith(name + "="):
            return arg.split("=", 1)[1]
    return None


def load_images():
    return json.loads(Path(os.environ["FAKE_DOCKER_FIXTURES"]).read_text(encoding="utf-8"))


def find_image(images, reference):
    for image in images:
        if reference == image.get("Id") or reference in image.get("RepoTags", []):
            return image
    return None


def render_inspect(image, template):
    config = image.get("Config") or {}
    if template == "{{range .Config.Env}}{{println .}}{{end}}":
        return "".join(f"{entry}\n" for entry in config.get("Env") or [])
    label_prefix = '{{index .Config.Labels "'
    if template.startswith(label_prefix) and template.endswith('"}}'):
        name = template[len(label_prefix):-3]
        return f"{(config.get('Labels') or {}).get(name, '')}\n"
    raise SystemExit(f"unsupported inspect format: {template}")


def main():
    args = sys.argv[1:]
    with open(os.environ["FAKE_DOCKER_LOG"], "a", encoding="utf-8") as log:
        log.write(json.dumps(args) + "\n")
    if not args:
        print("empty docker command", file=sys.stderr)
        return 125
    if args[0] == "build":
        if not option_value(args, "--tag") or not option_value(args, "--target"):
            print("invalid build invocation", file=sys.stderr)
            return 125
        return 0
    if args[0] == "image" and len(args) >= 3 and args[1] == "inspect":
        reference = args[-1]
        image = find_image(load_images(), reference)
        if image is None:
            print(f"Error: No such image: {reference}", file=sys.stderr)
            return 1
        template = option_value(args, "--format")
        if template is None:
            print(json.dumps([image]))
        else:
            sys.stdout.write(render_inspect(image, template))
        return 0
    print(f"unsupported docker invocation: {' '.join(args)}", file=sys.stderr)
    return 125


if __name__ == "__main__":
    sys.exit(main())
'''


class TestCiWorkflowContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = read(CI_PATH)
        cls.job = extract_job(cls.text, "ci")
        cls.steps = extract_steps(cls.job)

    def test_single_ci_check_and_canonical_triggers(self):
        self.assertTrue(self.text.startswith("name: ci\n"))
        jobs_text = self.text.split("\njobs:\n", 1)[1]
        self.assertEqual(re.findall(r"(?m)^  ([a-z0-9_-]+):$", jobs_text), ["ci"])
        self.assertNotIn("\n    name:", self.job)
        self.assertIn(
            "on:\n"
            "  push:\n"
            "    branches: [dev, alpha, beta, main]\n"
            "  pull_request:\n"
            "    branches: [dev, alpha, beta, main]\n",
            self.text,
        )
        for forbidden in ("workflow_dispatch:", "workflow_call:", "schedule:", "repository_dispatch:"):
            self.assertNotIn(forbidden, self.text.split("\npermissions:\n", 1)[0])

    def test_public_hosted_read_only_and_no_secret_or_push_path(self):
        self.assertIn("permissions:\n  contents: read\n", self.text)
        self.assertIn("    runs-on: ubuntu-24.04\n", self.job)
        self.assertEqual(self.job.count("runs-on:"), 1)
        self.assertNotIn("self-hosted", self.text)
        self.assertNotIn("ci-contabo", self.text)
        self.assertNotIn("pull_request_target", self.text)
        self.assertNotIn("secrets.", self.text)
        self.assertNotIn("github.token", self.text)
        for forbidden in (
            "contents: write",
            "packages: write",
            "issues: write",
            "id-token:",
            "docker login",
            "docker push",
            "registry:",
            "actions/cache",
            "cache: true",
            "pip install",
            "sudo ",
            "apt-get",
            "apk add",
        ):
            self.assertNotIn(forbidden, self.text)
        self.assertNotRegex(self.text, r"(?m)^\s+cache:")

    def test_action_pins_and_checkout_contract(self):
        self.assertIn(CHECKOUT_PIN, self.text)
        self.assertIn(PYTHON_ACTION, self.text)
        self.assertIn(UPLOAD_PIN, self.text)
        self.assertNotIn("actions/setup-python@", self.text)
        for line in self.text.splitlines():
            if "uses:" not in line:
                continue
            uses = line.split("uses:", 1)[1].strip()
            if uses.startswith("./"):
                self.assertEqual(uses, "./.github/actions/setup-python")
            else:
                self.assertRegex(line, r"uses:\s+[^\s@]+@[0-9a-f]{40}\s+#\s+v")
        self.assertNotRegex(self.text, r"uses:\s+[^\s@]+@v\d")
        checkout = step_named(self.steps, "Check out exact commit")
        self.assertIn(CHECKOUT_PIN, checkout)
        self.assertIn("ref: ${{ github.sha }}", checkout)
        self.assertIn("fetch-depth: 1", checkout)
        self.assertIn("persist-credentials: false", checkout)
        self.assertNotIn("persist-credentials: true", self.text)

    def test_preflight_is_first_and_precedes_bootstrap(self):
        preflight = self.steps[0]
        self.assertIn("Preflight hosted runner and Docker Compose prerequisites", preflight)
        self.assertIn("id: preflight", preflight)
        checkout_index = step_index(self.steps, "Check out exact commit")
        python_index = step_index(self.steps, "Prepare Python 3.13.12")
        self.assertEqual(checkout_index, 1)
        self.assertGreater(python_index, checkout_index)
        script = run_script(preflight)
        for required in (
            '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
            '"${REPOSITORY_ID}" == "1274268511"',
            '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
            '"${EVENT_NAME}" == "push" || "${EVENT_NAME}" == "pull_request"',
            '"${FAMILY}" == "github-hosted"',
            '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
            'uname -s',
            'uname -m',
            '"${EUID}" -ne 0',
            'command -v "${tool}"',
            '/etc/ssl/certs/ca-certificates.crt',
            "docker --version",
            "docker compose version",
            "docker info",
        ):
            self.assertIn(required, script)

    def test_python_runtime_is_exact_and_job_scoped(self):
        setup = step_named(self.steps, "Prepare Python 3.13.12")
        self.assertIn(PYTHON_ACTION, setup)
        self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/ci-toolcache-${{ github.run_id }}-${{ github.run_attempt }}", setup)
        self.assertNotIn("RUNNER_TOOL_CACHE", setup)
        self.assertIn("python-version: '3.13.12'", setup)
        self.assertIn("architecture: x64", setup)
        self.assertIn("check-latest: false", setup)
        self.assertIn("update-environment: 'true'", setup)
        self.assertNotIn("cache:", setup)
        verify = step_named(self.steps, "Verify Python 3.13.12 runtime")
        self.assertIn("EXPECTED_PYTHON_ROOT: ${{ runner.temp }}/ci-toolcache-${{ github.run_id }}-${{ github.run_attempt }}", verify)
        self.assertNotIn("RUNNER_TOOL_CACHE", verify)
        self.assertNotIn("RUNNER_TOOL_CACHE", self.text)
        script = run_script(verify)
        self.assertIn("python3 -I -B -", script)
        self.assertIn("sys.version_info[:3] == (3, 13, 12)", script)
        self.assertIn("ssl.create_default_context().get_ca_certs()", script)
        self.assertIn("PYTHONDONTWRITEBYTECODE: '1'", self.job)
        self.assertIn("PYTHONNOUSERSITE: '1'", self.job)

    def test_lint_compile_all_scripts_and_full_python_suite(self):
        lint = step_named(self.steps, "lint")
        self.assertIn("run: make lint", lint)
        compile_step = step_named(self.steps, "compile Python gate sources")
        self.assertIn(
            "PYTHONPYCACHEPREFIX: ${{ runner.temp }}/ci-pycache-${{ github.run_id }}-${{ github.run_attempt }}",
            compile_step,
        )
        script = run_script(compile_step)
        self.assertIn(".github/scripts/docker-publish.py", script)
        self.assertIn("mkdir -p \"${PYTHONPYCACHEPREFIX}\"", script)
        self.assertIn("python3 -m py_compile .github/scripts/*.py .github/scripts/tests/*.py", script)
        self.assertIn("find .github", script)
        self.assertIn("__pycache__", script)
        self.assertIn("*.pyc", script)
        tests_step = step_named(self.steps, "Python gate tests")
        self.assertIn("python3 -m unittest discover -s .github/scripts/tests -v", tests_step)
        self.assertNotIn("COVERAGE_ONLY", self.text)
        self.assertLess(step_index(self.steps, "lint"), step_index(self.steps, "compile Python gate sources"))
        self.assertLess(step_index(self.steps, "compile Python gate sources"), step_index(self.steps, "Python gate tests"))

    def test_compose_configs_and_authoritative_test_gate(self):
        first = step_exact(self.steps, "compose config")
        self.assertIn("run: docker compose config", first)
        second = step_exact(self.steps, "compose config (app profile)")
        self.assertIn("run: docker compose --profile app config", second)
        test_step = step_exact(self.steps, "test")
        self.assertIn("run: make test", test_step)
        self.assertNotIn("COVERAGE_ONLY", test_step)
        self.assertNotIn("--profile", test_step)
        self.assertLess(self.steps.index(first), self.steps.index(test_step))
        self.assertLess(self.steps.index(second), self.steps.index(test_step))

    def test_production_images_use_test_semver_and_verify_runtime_config(self):
        build = step_named(self.steps, "build production images")
        match = re.search(r"TEST_VERSION:\s*'([^']+)'", build)
        self.assertIsNotNone(match)
        assert match is not None
        version = match.group(1)
        self.assertRegex(version, SEMVER_RE)
        self.assertIn("+", version)
        self.assertIn("-", version.split("+", 1)[0])
        self.assertIn("TEST_REVISION: ${{ github.sha }}", build)
        for target in ("api", "migrate", "converter"):
            self.assertIn(f"--target {target} \\", build)
        self.assertIn('--build-arg "DIGITALYGO_CONTAINER_VERSION=${TEST_VERSION}"', build)
        self.assertIn('--build-arg "DIGITALYGO_CONTAINER_REVISION=${TEST_REVISION}"', build)
        script = run_script(build)
        self.assertIn("for component in api migrate converter; do", script)
        self.assertIn("docker image inspect", script)
        self.assertIn(".Config.Env", script)
        self.assertIn("DIGITALYGO_CONTAINER_VERSION=${TEST_VERSION}", script)
        self.assertIn("expected_entry=\"DIGITALYGO_CONTAINER_VERSION=${TEST_VERSION}\"", script)
        self.assertIn("org.opencontainers.image.version", script)
        self.assertIn("org.opencontainers.image.revision", script)
        self.assertIn("::error::Production image", script)
        self.assertNotIn("docker push", script)
        self.assertNotIn("docker login", script)

    def test_coverage_upload_contract_is_preserved(self):
        upload = step_named(self.steps, "upload coverage")
        self.assertIn(UPLOAD_PIN, upload)
        self.assertIn("if: success() || failure()", upload)
        self.assertIn("name: coverage", upload)
        self.assertIn("path: coverage/", upload)
        self.assertIn("if-no-files-found: error", upload)
        self.assertEqual(self.text.count("actions/upload-artifact@"), 1)
        self.assertEqual(step_index(self.steps, "upload coverage"), len(self.steps) - 1)


class TestCiPreflightExecution(unittest.TestCase):
    REQUIRED_TOOLS = (
        "awk",
        "bash",
        "chmod",
        "curl",
        "cut",
        "date",
        "docker",
        "find",
        "git",
        "grep",
        "id",
        "ln",
        "make",
        "mkdir",
        "mktemp",
        "mv",
        "readlink",
        "rm",
        "sed",
        "sha256sum",
        "sort",
        "tar",
        "uname",
        "wc",
    )

    @classmethod
    def setUpClass(cls):
        text = read(CI_PATH)
        job = extract_job(text, "ci")
        cls.script = run_script(extract_steps(job)[0])

    def make_env(self, root):
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        log = root / "docker.log"
        for tool in self.REQUIRED_TOOLS:
            if tool == "docker":
                continue
            path = bin_dir / tool
            path.write_text("#!/bin/bash\nexit 0\n", encoding="utf-8")
            path.chmod(0o755)
        uname = bin_dir / "uname"
        uname.write_text(
            "#!/bin/bash\n"
            "case \"${1:-}\" in\n"
            "  -s) printf '%s\\n' \"${FAKE_UNAME_S:-Linux}\" ;;\n"
            "  -m) printf '%s\\n' \"${FAKE_UNAME_M:-x86_64}\" ;;\n"
            "  *) exit 1 ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        uname.chmod(0o755)
        docker = bin_dir / "docker"
        docker.write_text(
            "#!/bin/bash\n"
            "set -euo pipefail\n"
            "printf '%s\\n' \"$*\" >> \"${FAKE_DOCKER_LOG}\"\n"
            "case \"${1:-}\" in\n"
            "  --version) [ \"${FAKE_DOCKER_FAIL:-}\" != version ] ;;\n"
            "  compose) [ \"${FAKE_DOCKER_FAIL:-}\" != compose ] ;;\n"
            "  info) [ \"${FAKE_DOCKER_FAIL:-}\" != info ] ;;\n"
            "  *) exit 1 ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        docker.chmod(0o755)
        env = {
            "PATH": str(bin_dir),
            "HOME": str(root),
            "FAKE_DOCKER_LOG": str(log),
            "FAKE_UNAME_S": "Linux",
            "FAKE_UNAME_M": "x86_64",
            "REPOSITORY": "digitalygo/fake-filesystem-for-agents",
            "REPOSITORY_ID": "1274268511",
            "VISIBILITY": "public",
            "REPOSITORY_PRIVATE": "false",
            "EVENT_NAME": "push",
            "FAMILY": "github-hosted",
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
        }
        return env, log

    def run_preflight(self, root, overrides):
        env, log = self.make_env(root)
        env.update(overrides)
        result = subprocess.run(
            ["/bin/bash", "-ec", self.script],
            env=env,
            text=True,
            capture_output=True,
        )
        return result, log

    def test_valid_hosted_preflight_passes_and_checks_docker(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        with tempfile.TemporaryDirectory() as directory:
            result, log = self.run_preflight(Path(directory), {})
            self.assertEqual(result.returncode, 0, result.stderr)
            lines = log.read_text(encoding="utf-8").splitlines()
            self.assertIn("--version", lines)
            self.assertIn("compose version", lines)
            self.assertIn("info", lines)

    def test_preflight_fails_closed_on_placement_or_input_mismatch(self):
        cases = [
            {"REPOSITORY": "other/repo"},
            {"REPOSITORY_ID": "1"},
            {"VISIBILITY": "private"},
            {"REPOSITORY_PRIVATE": "true"},
            {"VISIBILITY": "unknown"},
            {"EVENT_NAME": "workflow_dispatch"},
            {"EVENT_NAME": "pull_request_target"},
            {"FAMILY": "self-hosted"},
            {"RUNNER_OS": "Windows"},
            {"RUNNER_ARCH": "ARM64"},
            {"FAKE_UNAME_S": "Darwin"},
            {"FAKE_UNAME_M": "aarch64"},
        ]
        for overrides in cases:
            with self.subTest(overrides=overrides):
                with tempfile.TemporaryDirectory() as directory:
                    result, _ = self.run_preflight(Path(directory), overrides)
                    self.assertNotEqual(result.returncode, 0, overrides)
                    self.assertIn("::error::", result.stdout + result.stderr)

    def test_preflight_requires_docker_compose_and_daemon(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        for failure in ("version", "compose", "info"):
            with self.subTest(failure=failure):
                with tempfile.TemporaryDirectory() as directory:
                    result, _ = self.run_preflight(Path(directory), {"FAKE_DOCKER_FAIL": failure})
                    self.assertNotEqual(result.returncode, 0, failure)


class TestCiContainerMetadataExecution(unittest.TestCase):
    COMPONENTS = ("api", "migrate", "converter")
    REVISION = "831dbcebb641d7caa91ca239018bc8a8678bad51"
    RUN_ID = "4200"
    RUN_ATTEMPT = "2"
    INSPECT_FORMATS = (
        "{{range .Config.Env}}{{println .}}{{end}}",
        '{{index .Config.Labels "org.opencontainers.image.version"}}',
        '{{index .Config.Labels "org.opencontainers.image.revision"}}',
    )

    @classmethod
    def setUpClass(cls):
        text = read(CI_PATH)
        job = extract_job(text, "ci")
        step = container_metadata_step(extract_steps(job))
        cls.script = run_script(step)
        version_match = re.search(r"TEST_VERSION:\s*'([^']+)'", step)
        prefix_match = re.search(r"IMAGE_PREFIX:\s*([^\s]+)", step)
        if version_match is None or prefix_match is None:
            raise AssertionError("container metadata step is missing version or image prefix")
        cls.version = version_match.group(1)
        cls.image_prefix = prefix_match.group(1)

    def tag(self, component):
        return f"{self.image_prefix}-{component}:{self.RUN_ID}-{self.RUN_ATTEMPT}"

    def expected_build_calls(self):
        return [
            [
                "build",
                "--target",
                component,
                "--build-arg",
                f"DIGITALYGO_CONTAINER_VERSION={self.version}",
                "--build-arg",
                f"DIGITALYGO_CONTAINER_REVISION={self.REVISION}",
                "--tag",
                self.tag(component),
                ".",
            ]
            for component in self.COMPONENTS
        ]

    def expected_inspect_calls(self):
        calls = []
        for component in self.COMPONENTS:
            for template in self.INSPECT_FORMATS:
                calls.append(
                    ["image", "inspect", "--format", template, self.tag(component)]
                )
        return calls

    def image_record(
        self,
        component,
        *,
        env_version=None,
        version_label=None,
        revision_label=None,
        omit_env=False,
        omit_version_label=False,
        omit_revision_label=False,
    ):
        env_entries = [
            "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
        ]
        if not omit_env:
            env_entries.append(
                f"DIGITALYGO_CONTAINER_VERSION={self.version if env_version is None else env_version}"
            )
        labels = {}
        if not omit_version_label:
            labels["org.opencontainers.image.version"] = (
                self.version if version_label is None else version_label
            )
        if not omit_revision_label:
            labels["org.opencontainers.image.revision"] = (
                self.REVISION if revision_label is None else revision_label
            )
        return {
            "Id": f"sha256:{component.encode().hex().ljust(64, '0')}",
            "RepoTags": [self.tag(component)],
            "Architecture": "amd64",
            "Os": "linux",
            "Config": {"Env": env_entries, "Labels": labels},
        }

    def fixture_images(self, overrides=None):
        overrides = overrides or {}
        return [
            self.image_record(component, **overrides.get(component, {}))
            for component in self.COMPONENTS
        ]

    def run_build_and_verify(self, root, images):
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        fixtures = root / "docker-inspect.json"
        fixtures.write_text(json.dumps(images, indent=2), encoding="utf-8")
        docker = bin_dir / "docker"
        docker.write_text(f"#!{sys.executable}\n{FAKE_CONTAINER_DOCKER}", encoding="utf-8")
        docker.chmod(0o700)
        log = root / "docker-calls.jsonl"
        environment = {
            "PATH": f"{bin_dir}:/usr/bin:/bin",
            "HOME": str(root),
            "FAKE_DOCKER_FIXTURES": str(fixtures),
            "FAKE_DOCKER_LOG": str(log),
            "TEST_VERSION": self.version,
            "TEST_REVISION": self.REVISION,
            "IMAGE_PREFIX": self.image_prefix,
            "GITHUB_RUN_ID": self.RUN_ID,
            "GITHUB_RUN_ATTEMPT": self.RUN_ATTEMPT,
        }
        result = subprocess.run(
            ["/bin/bash", "-ec", self.script],
            cwd=root,
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )
        calls = []
        if log.exists():
            calls = [
                json.loads(line)
                for line in log.read_text(encoding="utf-8").splitlines()
            ]
        return result, calls

    def test_valid_metadata_passes_all_three_with_exact_read_only_commands(self):
        self.assertEqual(self.version, "1.2.3-alpha.1+build.42")
        self.assertEqual(self.image_prefix, "ci-fake-filesystem")
        with tempfile.TemporaryDirectory() as directory:
            result, calls = self.run_build_and_verify(
                Path(directory), self.fixture_images()
            )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual(result.stderr, "")
        expected_calls = self.expected_build_calls() + self.expected_inspect_calls()
        self.assertEqual(calls, expected_calls)
        self.assertTrue(all(call[0] in ("build", "image") for call in calls))
        self.assertNotIn("ghcr.io", json.dumps(calls))
        for build_call in self.expected_build_calls():
            tag = build_call[build_call.index("--tag") + 1]
            self.assertNotIn("/", tag)
        for forbidden in (
            "docker login",
            "docker push",
            "docker tag",
            "--push",
            "ghcr.io",
            "registry",
            "secrets.",
            "packages: write",
        ):
            self.assertNotIn(forbidden, self.script)

    def test_each_missing_or_incorrect_metadata_field_fails_closed(self):
        wrong_version = "1.2.3-alpha.1+build.43"
        wrong_revision = "f" * 40
        faults = {
            "missing_runtime_config_version": (
                "runtime config version",
                {"omit_env": True},
                "",
            ),
            "incorrect_runtime_config_version": (
                "runtime config version",
                {"env_version": wrong_version},
                f"DIGITALYGO_CONTAINER_VERSION={wrong_version}",
            ),
            "missing_oci_version_label": (
                "OCI version label",
                {"omit_version_label": True},
                "",
            ),
            "incorrect_oci_version_label": (
                "OCI version label",
                {"version_label": wrong_version},
                wrong_version,
            ),
            "missing_oci_revision_label": (
                "OCI revision label",
                {"omit_revision_label": True},
                "",
            ),
            "incorrect_oci_revision_label": (
                "OCI revision label",
                {"revision_label": wrong_revision},
                wrong_revision,
            ),
        }
        expected_builds = self.expected_build_calls()
        for component in self.COMPONENTS:
            for fault_name, (field, overrides, got) in faults.items():
                with self.subTest(component=component, fault=fault_name):
                    images = self.fixture_images({component: overrides})
                    with tempfile.TemporaryDirectory() as directory:
                        result, calls = self.run_build_and_verify(
                            Path(directory), images
                        )
                    expected_value = (
                        f"DIGITALYGO_CONTAINER_VERSION={self.version}"
                        if field == "runtime config version"
                        else self.version
                        if field == "OCI version label"
                        else self.REVISION
                    )
                    expected_error = (
                        f"::error::Production image {component} {field} mismatch: "
                        f"expected {expected_value}, got {got}\n"
                    )
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertEqual(result.stdout, "")
                    self.assertEqual(result.stderr, expected_error)
                    self.assertEqual(calls[:3], expected_builds)
                    self.assertTrue(
                        all(call and call[0] in ("build", "image") for call in calls)
                    )


class TestBaselineContracts(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.codeowners = read(CODEOWNERS_PATH)
        cls.agents = read(AGENTS_PATH)
        cls.spec = read(CI_SPEC_PATH)
        cls.readiness = read(READINESS_PATH)

    def test_codeowners_preserves_ownership_and_adds_security_owners(self):
        for line in (
            "* @lorenzocamporesi",
            "*.md @lucanori @lorenzocamporesi",
            ".github/** @lucanori",
            ".security/** @lucanori @lorenzocamporesi",
            "Dockerfile @lucanori",
            "docker* @lucanori",
            ".docker* @lucanori",
            ".env* @lucanori",
            ".markdownlint* @lucanori",
            "docs/** @lucanori",
            "substrate/directives/** @lucanori",
            "substrate/expectations/** @lucanori",
            "substrate/traces/**",
        ):
            self.assertIn(line, self.codeowners.splitlines())
        self.assertNotIn(".releaserc.json", self.codeowners)
        self.assertNotIn("renovate", self.codeowners.lower())

    def test_agents_merges_canonical_baseline_and_readability_preference(self):
        self.assertTrue(self.agents.startswith("# Agents quality baseline\n"))
        self.assertEqual(len(re.findall(r"(?m)^# ", self.agents)), 1)
        for fragment in (
            "## Delta tests",
            "Never weaken, skip, or delete a test to make a run green.",
            "between 80% and 100%",
            "## File length",
            "aim for ~500 lines but never sacrifice test depth or coverage",
            "not a numerical cap or hard limit",
            "100 to 200 lines over",
            "split across multiple files by behavior, not thinned",
            "## Code comments",
            "Never write code comments.",
        ):
            self.assertIn(fragment, self.agents)

    def test_ci_spec_documents_canonical_contracts_and_post_cutover_state(self):
        inventory = json.loads(read(INVENTORY_PATH))
        alpha_sources = {
            source["id"]: source
            for channel in inventory["channels"]
            if channel["branch"] == "alpha"
            for source in channel["sources"]
        }
        current = alpha_sources["alpha-current"]
        rollback = alpha_sources["alpha-rollback-v1.1.0-alpha.3"]
        for fragment in (
            "releasing branches: dev, alpha, beta, main",
            "[skip release] is read from the commit message source only",
            "historical authorization",
            "renovate-run",
            "routine Renovate is disabled and must not be reintroduced",
            "Docker tag mapping replaces '+' with '_'",
            "immutable digest",
            "complete set",
            "exact-digest post-push secret scan",
            "no vulnerability scanner flag, severity gate, triage step, or release disposition step",
            "stage: post-cutover",
            "https://github.com/digitalygo/fake-filesystem-for-agents/actions/runs/51747644433",
            "https://github.com/digitalygo/fake-filesystem-for-agents/issues/11",
            "source SHA: 009093c50eacc7de98841693d93681b9284a0351 on branch alpha",
            "no operational failures across all 6 pinned subjects",
            "no ad-hoc release or deploy integration change",
            "recorded risk exceptions: none",
            "separate trusted job",
            "no raw vulnerability or secret report is uploaded",
            "cutover condition",
            "v1.1.0-alpha.3",
            "conditional and inactive",
            ".security/weekly-inventory.json",
            ".security/vulnerabilities.json",
            "weekly_report.py",
            "weekly_tools.sh",
            "AGENT_TOOLSDIRECTORY under runner.temp",
            "EXPECTED_PYTHON_ROOT",
        ):
            self.assertIn(fragment, self.spec)
        self.assertEqual(inventory["default_branch"], "alpha")
        self.assertEqual(inventory["platform"], "linux/amd64")
        self.assertEqual(current["version"], "1.1.0-alpha.6")
        self.assertEqual(current["alias_tag"], "alpha")
        self.assertEqual(current["immutable_tag"], "1.1.0-alpha.6-b46c1c6fc7df")
        self.assertEqual(current["source_sha"], "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62")
        self.assertEqual(rollback["version"], "1.1.0-alpha.3")
        self.assertIsNone(rollback["alias_tag"])
        self.assertEqual(rollback["immutable_tag"], "1.1.0-alpha.3-688a99b722fe")
        self.assertEqual(rollback["source_sha"], "688a99b722fe8825968fc0472293b602dc8a3f6f")
        self.assertEqual(
            [channel["branch"] for channel in inventory["channels"] if channel["status"] == "conditional"],
            ["dev", "beta", "main"],
        )
        self.assertNotIn("stage: pre-cutover", self.spec)
        self.assertNotIn(
            "the existing Docker publish fixable HIGH/CRITICAL vulnerability gate remains active",
            self.spec,
        )
        for subject in (
            "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:3162dab9986e7a05fde6330878b791f2edf84f089cdbc70a59930643e4cca838",
            "ghcr.io/digitalygo/fake-filesystem-for-agents-migrate@sha256:9aedd9af9a004b3764cd54708e2262533e7b4bdc8f69e102226390a63e116bf6",
            "ghcr.io/digitalygo/fake-filesystem-for-agents-converter@sha256:7cb079768059c34e866da000c895ccc0fcb67d80d1794433c2a7db20da588d8b",
            "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:c11141ec21a9013b88bd416f417585686674be88665fb9686ffd475ea405eb89",
            "ghcr.io/digitalygo/fake-filesystem-for-agents-migrate@sha256:995b12d0e4b0a78f603959655d84b347d970a2be72f381663ed10d5a69ec747b",
            "ghcr.io/digitalygo/fake-filesystem-for-agents-converter@sha256:8c5945570fa11df13c91eeb84684f04e30c243d6e711991191c39d9069217d7e",
        ):
            self.assertIn(subject, self.spec)
        for path in (
            ".github/workflows/weekly-vulnerability-monitoring.yml",
            ".github/scripts/weekly_vulnerability.py",
            ".github/scripts/weekly_scan.py",
            ".github/scripts/weekly_coverage.py",
            ".github/scripts/weekly_inventory.py",
            ".github/scripts/weekly_common.py",
            ".github/scripts/evaluate_trivy.py",
            ".github/scripts/weekly_report.py",
            ".github/scripts/weekly_tools.sh",
        ):
            self.assertTrue((REPO_ROOT / path).is_file(), path)

    def test_readiness_document_marks_old_authorization_historical_and_updates_live_step(self):
        self.assertIn("### Historical commit and branch push boundary during the semantic-release era (`[skip release]`)", self.readiness)
        self.assertIn("That authorization and its procedure are historical", self.readiness)
        self.assertIn("cycjimmy/semantic-release-action", self.readiness)
        self.assertIn("`[skip ci]` was not used", self.readiness)
        self.assertNotIn("non-skipped release", self.readiness)
        self.assertIn("Current release automation no longer uses semantic-release", self.readiness)
        self.assertIn(".github/workflows/trigger-build.yml` when an empty trigger commit is needed", self.readiness)
        self.assertIn("Current release markers and manual trigger behavior are documented in `.github/ci-spec.md`", self.readiness)


if __name__ == "__main__":
    unittest.main()
