"""Offline contract tests for the weekly vulnerability workflow and tool provisioning."""

import io
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
SCRIPTS = REPO_ROOT / ".github" / "scripts"
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = SCRIPTS / "tests"
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))
from weekly_common import (
    COMPONENTS,
    DEFAULT_SCAN_BUDGET_SECONDS,
    IMAGE_BY_COMPONENT,
    LABEL,
    REPOSITORY,
    SCAN_FINALIZATION_RESERVE_SECONDS,
    decode_summary,
    summary_result,
    validate_summary,
)
from weekly_report import run_report
from weekly_test_support import (
    CURRENT_SHA,
    CURRENT_VERSION,
    ROLLBACK_SHA,
    ROLLBACK_VERSION,
    SCANNED_COMMIT,
)
from test_weekly_report import FakeReportGitHub
WORKFLOW = REPO_ROOT / ".github" / "workflows" / "weekly-vulnerability-monitoring.yml"
TOOLS = REPO_ROOT / ".github" / "scripts" / "weekly_tools.sh"
CHECKOUT_PIN = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
PYTHON_ACTION = "uses: ./.github/actions/setup-python"


def extract_job(text, name):
    lines = text.splitlines()
    collected = []
    inside = False
    for line in lines:
        if line.startswith(f"  {name}:"):
            inside = True
            collected.append(line)
            continue
        if inside:
            if re.match(r"^  [a-z0-9_-]+:", line):
                break
            collected.append(line)
    if not collected:
        raise ValueError(f"job {name} not found")
    return "\n".join(collected)


def extract_steps(job_text):
    steps = []
    lines = job_text.splitlines()
    inside = False
    current = []
    for line in lines:
        if line.startswith("    steps:"):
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


def step_by_name(steps, fragment):
    for step in steps:
        first = step.splitlines()[0]
        if fragment in first:
            return step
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


def parse_github_output(path):
    return dict(
        line.split("=", 1)
        for line in Path(path).read_text(encoding="utf-8").splitlines()
    )


def make_scan_summary(result):
    sources = (
        ("alpha-current", "channel", CURRENT_VERSION, CURRENT_SHA, "1"),
        (
            "alpha-rollback-v1.1.0-alpha.3",
            "pinned",
            ROLLBACK_VERSION,
            ROLLBACK_SHA,
            "2",
        ),
    )
    legs = []
    for source_id, source_kind, version, source_sha, digest_digit in sources:
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            digest = "sha256:" + digest_digit * 64
            actionable = (
                result in {"findings", "both"}
                and source_id == "alpha-current"
                and component == "api"
            )
            legs.append(
                {
                    "source_id": source_id,
                    "source_kind": source_kind,
                    "release_tag": f"v{version}",
                    "version": version,
                    "source_sha": source_sha,
                    "artifact": f"alpha/{component}/linux-amd64",
                    "component": component,
                    "image": image,
                    "digest": digest,
                    "subject": f"{image}@{digest}",
                    "outcome": "actionable" if actionable else "clean",
                    "stage": None,
                    "error": None,
                    "finding_count": 1 if actionable else 0,
                    "actionable_count": 1 if actionable else 0,
                }
            )
    error = "release-discovery-failed" if result in {"operational", "both"} else None
    return {
        "schema_version": 1,
        "repository": REPOSITORY,
        "platform": "linux/amd64",
        "scanned_commit": SCANNED_COMMIT,
        "branches": [{"branch": "alpha", "error": error, "legs": legs}],
    }


class WeeklyWorkflowContractTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW.read_text(encoding="utf-8")
        cls.scan = extract_job(cls.text, "scan")
        cls.report = extract_job(cls.text, "report")
        cls.scan_steps = extract_steps(cls.scan)
        cls.report_steps = extract_steps(cls.report)

    def test_triggers_permissions_and_concurrency(self):
        self.assertIn("on:\n  schedule:\n    - cron: '37 6 * * 2'\n  workflow_dispatch:\n", self.text)
        for forbidden in (
            "pull_request:",
            "pull_request_target:",
            "push:",
            "workflow_call:",
            "workflow_dispatch:\n    inputs:",
            "workflow_dispatch:\n      inputs:",
        ):
            self.assertNotIn(forbidden, self.text)
        self.assertRegex(self.text, r"(?m)^permissions:\n  contents: read$")
        self.assertIn("cancel-in-progress: false", self.text)
        self.assertNotIn("secrets.", self.text)
        self.assertNotIn("continue-on-error", self.text)
        self.assertNotIn("upload-artifact", self.text)
        self.assertNotIn("download-artifact", self.text)
        self.assertNotIn("trivy-action", self.text)
        self.assertNotIn("aquasecurity/setup-trivy", self.text)
        self.assertNotIn("self-hosted", self.text)
        self.assertNotIn("ci-contabo", self.text)
        self.assertNotIn("ubuntu-latest", self.text)
        self.assertNotIn("GITHUB_PATH", self.text)
        self.assertNotRegex(self.text, r"contents:\s*write|packages:\s*write|deployments:|\bid-token:")
        jobs_text = self.text.split("\njobs:\n", 1)[1]
        self.assertEqual(list(re.findall(r"(?m)^  ([a-z0-9_-]+):$", jobs_text)), ["scan", "report"])

    def test_jobs_routes_permissions_and_pins(self):
        self.assertEqual(self.scan.count("runs-on: ubuntu-24.04"), 1)
        self.assertEqual(self.report.count("runs-on: ubuntu-24.04"), 1)
        self.assertIn("    permissions:\n      contents: read\n      packages: read\n", self.scan)
        self.assertIn(
            "    permissions:\n      actions: read\n      contents: read\n      issues: write\n",
            self.report,
        )
        self.assertIn("    outputs:\n      summary_b64: ${{ steps.finalize.outputs.summary_b64 }}\n      result: ${{ steps.finalize.outputs.result }}", self.scan)
        self.assertIn("    needs: scan\n", self.report)
        self.assertIn("needs.scan.result == 'success' || needs.scan.result == 'failure'", self.report)
        self.assertIn("!cancelled()", self.report)
        self.assertIn("github.ref == 'refs/heads/alpha'", self.report)
        self.assertIn("github.event.repository.default_branch == 'alpha'", self.report)
        self.assertIn("github.repository == 'digitalygo/fake-filesystem-for-agents'", self.report)
        self.assertIn(
            "group: weekly-security-scan-issue-${{ github.repository }}-${{ github.ref }}",
            self.report,
        )
        for job in (self.scan, self.report):
            self.assertIn("timeout-minutes:", job)
            self.assertNotIn("always()", job.split("    steps:")[0])
        for lineno, line in enumerate(self.text.splitlines(), start=1):
            if "uses:" not in line:
                continue
            uses = line.split("uses:", 1)[1].strip()
            if uses.startswith("./"):
                self.assertEqual(uses, "./.github/actions/setup-python", f"line {lineno}")
            else:
                self.assertRegex(line, r"uses:\s+[^\s@]+@[0-9a-f]{40}\s+#\s+v", f"line {lineno}")
        self.assertNotIn("actions/setup-python@", self.text)
        uses = re.findall(r"uses:\s+([^\s]+)", self.text)
        self.assertEqual(
            sorted(uses),
            sorted(
                [
                    CHECKOUT_PIN,
                    "./.github/actions/setup-python",
                    CHECKOUT_PIN,
                    "./.github/actions/setup-python",
                ]
            ),
        )
        self.assertEqual(self.text.count("persist-credentials: false"), 2)
        self.assertEqual(self.text.count("ref: ${{ github.workflow_sha }}"), 2)
        for step in self.scan_steps + self.report_steps:
            if "actions/checkout@" in step:
                self.assertIn("persist-credentials: false", step)
                self.assertIn("fetch-depth: 1", step)
                self.assertNotIn("secrets.", step)

    def test_guard_is_first_and_fails_closed_on_wrong_branch(self):
        for steps in (self.scan_steps, self.report_steps):
            self.assertIn("Verify trusted default alpha", steps[0].splitlines()[0])
            self.assertIn("id: guard", steps[0])
            checkout_index = next(
                index for index, step in enumerate(steps) if "actions/checkout@" in step
            )
            self.assertGreater(checkout_index, 0)
        guard = run_script(self.scan_steps[0])
        report_guard = run_script(self.report_steps[0])
        for expression in (
            "github.repository",
            "github.repository_id",
            "github.event.repository.private",
            "github.event.repository.visibility",
            "github.event.repository.default_branch",
            "github.ref",
            "github.ref_type",
            "github.event_name",
            "runner.environment",
            "runner.os",
            "runner.arch",
        ):
            self.assertIn(expression, self.text)
        base = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "REPOSITORY": "digitalygo/fake-filesystem-for-agents",
            "REPOSITORY_ID": "1274268511",
            "VISIBILITY": "public",
            "REPOSITORY_PRIVATE": "false",
            "DEFAULT_BRANCH": "alpha",
            "REF": "refs/heads/alpha",
            "REF_TYPE": "branch",
            "EVENT_NAME": "schedule",
            "FAMILY": "github-hosted",
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
        }
        for event in ("schedule", "workflow_dispatch"):
            for script in (guard, report_guard):
                subprocess.run(
                    ["/bin/bash", "-ec", script],
                    env=base | {"EVENT_NAME": event},
                    check=True,
                    capture_output=True,
                )
        invalid = [
            {"REF": "refs/heads/dev"},
            {"REF": "refs/heads/main"},
            {"REF": "refs/tags/alpha"},
            {"REF_TYPE": "tag"},
            {"DEFAULT_BRANCH": "main"},
            {"EVENT_NAME": "pull_request"},
            {"EVENT_NAME": "push"},
            {"REPOSITORY": "other/repo"},
            {"REPOSITORY_ID": "1"},
            {"VISIBILITY": "private"},
            {"REPOSITORY_PRIVATE": "true"},
            {"VISIBILITY": "unknown"},
            {"FAMILY": "self-hosted"},
            {"RUNNER_OS": "Windows"},
            {"RUNNER_ARCH": "ARM64"},
            {"PATH": "/nonexistent"},
        ]
        for change in invalid:
            with self.subTest(change=change):
                for script in (guard, report_guard):
                    result = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env=base | change,
                        capture_output=True,
                    )
                    self.assertNotEqual(result.returncode, 0, change)

    def test_python_and_tool_provisioning_are_job_scoped(self):
        python_steps = [
            step
            for step in self.scan_steps + self.report_steps
            if PYTHON_ACTION in step
        ]
        self.assertEqual(len(python_steps), 2)
        for step in python_steps:
            checkout_index = next(
                index
                for index, candidate in enumerate(
                    self.scan_steps if step in self.scan_steps else self.report_steps
                )
                if "actions/checkout@" in candidate
            )
            steps = self.scan_steps if step in self.scan_steps else self.report_steps
            self.assertGreater(steps.index(step), checkout_index)
        self.assertNotIn("RUNNER_TOOL_CACHE", self.text)
        for step in python_steps:
            self.assertIn("python-version: '3.13.12'", step)
            self.assertIn("architecture: x64", step)
            self.assertIn("check-latest: false", step)
            self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/", step)
            self.assertNotIn("RUNNER_TOOL_CACHE", step)
            self.assertNotRegex(step, r"AGENT_TOOLSDIRECTORY: /(?:opt|usr|home)")
            self.assertNotRegex(step, r"\bcache:\s*['\"]?(?:pip|pipenv|poetry)")
        verify_steps = [
            step
            for step in self.scan_steps + self.report_steps
            if "Verify Python 3.13.12 runtime" in step.splitlines()[0]
        ]
        self.assertEqual(len(verify_steps), 2)
        for step in verify_steps:
            script = run_script(step)
            self.assertIn("EXPECTED_PYTHON_ROOT: ${{ runner.temp }}/", step)
            self.assertNotIn("RUNNER_TOOL_CACHE", step)
            self.assertNotIn("RUNNER_TOOL_CACHE", script)
            self.assertIn("sys.version_info[:3] == (3, 13, 12)", script)
            self.assertIn("ssl.create_default_context()", script)
        tools_step = step_by_name(self.scan_steps, "Provision checksum-pinned")
        self.assertIn("bash .github/scripts/weekly_tools.sh", run_script(tools_step))
        tools_text = TOOLS.read_text(encoding="utf-8")
        self.assertIn("go-containerregistry_Linux_x86_64.tar.gz", tools_text)
        self.assertIn('TRIVY_VERSION="v0.77.0"', tools_text)
        self.assertIn("trivy_${TRIVY_VERSION#v}_Linux-64bit.tar.gz", tools_text)
        self.assertIn("0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0", tools_text)
        self.assertIn("c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6", tools_text)
        self.assertLess(
            tools_text.index("sha256sum --check"),
            tools_text.index("tar -xzf"),
        )
        self.assertNotIn("sudo", tools_text)
        self.assertNotIn("apt-get", tools_text)
        self.assertNotRegex(tools_text, r"/opt/|/usr/local/bin")
        for option in (
            "--connect-timeout 10",
            "--max-time 45",
            "--retry 3",
            "--retry-delay 2",
            "--retry-max-time 90",
        ):
            self.assertIn(option, tools_text)

    def test_scan_budget_guard_export_reserves_finalization_time(self):
        self.assertIn("timeout-minutes: 45", self.scan)
        self.assertIn("timeout-minutes: 10", self.report)
        self.assertEqual(
            DEFAULT_SCAN_BUDGET_SECONDS + SCAN_FINALIZATION_RESERVE_SECONDS,
            45 * 60,
        )
        self.assertIn(
            f"WEEKLY_SCAN_BUDGET_SECONDS: '{DEFAULT_SCAN_BUDGET_SECONDS}'",
            self.scan,
        )
        guard = run_script(self.scan_steps[0])
        self.assertIn("WEEKLY_SCAN_DEADLINE_EPOCH", guard)
        self.assertIn("GITHUB_ENV", guard)
        base = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "REPOSITORY": "digitalygo/fake-filesystem-for-agents",
            "REPOSITORY_ID": "1274268511",
            "VISIBILITY": "public",
            "REPOSITORY_PRIVATE": "false",
            "DEFAULT_BRANCH": "alpha",
            "REF": "refs/heads/alpha",
            "REF_TYPE": "branch",
            "EVENT_NAME": "schedule",
            "FAMILY": "github-hosted",
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
            "WEEKLY_SCAN_BUDGET_SECONDS": "120",
        }
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "github-env"
            output.write_text("", encoding="utf-8")
            before = int(time.time())
            subprocess.run(
                ["/bin/bash", "-ec", guard],
                env=base | {"GITHUB_ENV": str(output)},
                check=True,
                capture_output=True,
            )
            after = int(time.time())
            lines = output.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lines), 1)
            key, value = lines[0].split("=", 1)
            self.assertEqual(key, "WEEKLY_SCAN_DEADLINE_EPOCH")
            deadline = int(value)
            self.assertGreaterEqual(deadline, before + 120)
            self.assertLessEqual(deadline, after + 121)
            invalid = subprocess.run(
                ["/bin/bash", "-ec", guard],
                env=base
                | {
                    "GITHUB_ENV": str(output),
                    "WEEKLY_SCAN_BUDGET_SECONDS": "bad",
                },
                capture_output=True,
            )
            self.assertNotEqual(invalid.returncode, 0)

    def test_job_env_never_uses_runner_context_and_scratch_is_step_scoped(self):
        for job in (self.scan, self.report):
            job_header = job.split("    steps:", 1)[0]
            self.assertNotIn("runner.temp", job_header)
            self.assertNotIn("SCRATCH:", job_header)
        expected_scratch = (
            "${{ runner.temp }}/weekly-vulnerability-"
            "${{ github.run_id }}-${{ github.run_attempt }}"
        )
        scratch_steps = [
            step for step in self.scan_steps if "SCRATCH" in step or "weekly_tools.sh" in step
        ]
        self.assertEqual(len(scratch_steps), 3)
        for step in scratch_steps:
            self.assertIn(f"SCRATCH: {expected_scratch}", step)
        self.assertNotRegex(self.text, r"SCRATCH:\s*/(?:tmp|home|opt|usr)")

    def test_scan_finalize_and_fail_steps(self):
        guard = self.scan_steps[0]
        self.assertIn("id: guard", guard)
        scan_step = step_by_name(self.scan_steps, "Scan released images")
        self.assertIn("id: scan", scan_step)
        scan_script = run_script(scan_step)
        self.assertIn("weekly_vulnerability.py scan", scan_script)
        self.assertIn("--inventory .security/weekly-inventory.json", scan_script)
        self.assertIn("--register .security/vulnerabilities.json", scan_script)
        self.assertIn("--trusted-branch alpha", scan_script)
        self.assertIn("--scanned-commit", scan_script)
        self.assertIn("--summary", scan_script)
        self.assertIn("--crane-bin", scan_script)
        self.assertIn("--trivy-bin", scan_script)
        self.assertIn("printf 'scan_status=%s\\n'", scan_script)
        self.assertNotIn("python3 -I -B .github/scripts", self.text)
        self.assertNotIn("python3 -B .github/scripts", self.text)
        self.assertIn('"${PYTHON_PATH}" -B .github/scripts/weekly_vulnerability.py', scan_script)
        self.assertIn("PYTHON_PATH: ${{ steps.setup-python.outputs.python-path }}", scan_step)
        self.assertIn("Verified Python runtime path is required", scan_script)
        self.assertNotIn("cat ", scan_script)
        finalize = step_by_name(self.scan_steps, "Finalize sanitized scan outcome")
        self.assertIn(
            "if: always() && steps.guard.outcome == 'success' && steps.verify-python.outcome == 'success'",
            finalize,
        )
        self.assertIn("id: finalize", finalize)
        self.assertIn("weekly_vulnerability.py finalize-scan", run_script(finalize))
        self.assertIn('"${PYTHON_PATH}" -B .github/scripts/weekly_vulnerability.py', run_script(finalize))
        self.assertIn("PYTHON_PATH: ${{ steps.setup-python.outputs.python-path }}", finalize)
        self.assertIn('--status "${SCAN_STATUS:-2}"', run_script(finalize))
        fail_step = step_by_name(self.scan_steps, "Fail scan job on operational scan failure")
        self.assertIn("if: always() && steps.guard.outcome == 'success' && !cancelled()", fail_step)
        fail_script = run_script(fail_step)
        self.assertIn("clean|findings)", fail_script)
        self.assertIn("exit 1", fail_script)
        self.assertNotIn("steps.finalize.conclusion", fail_script)

    def test_stage_caps_and_verified_runtime_handoffs(self):
        for job, steps in ((self.scan, self.scan_steps), (self.report, self.report_steps)):
            for step in steps:
                first = step.splitlines()[0]
                if any(
                    fragment in first
                    for fragment in (
                        "Verify trusted default alpha",
                        "Check out trusted",
                        "Prepare Python 3.13.12",
                        "Verify Python 3.13.12 runtime",
                        "Provision checksum-pinned",
                    )
                ):
                    match = re.search(r"(?m)^        timeout-minutes:\s*([0-9]+)\s*$", step)
                    self.assertIsNotNone(match, first)
                    assert match is not None
                    self.assertGreater(int(match.group(1)), 0, first)
                    self.assertLess(int(match.group(1)), 45 if job == self.scan else 10, first)
        verify_steps = [
            step
            for step in self.scan_steps + self.report_steps
            if "Verify Python 3.13.12 runtime" in step.splitlines()[0]
        ]
        self.assertEqual(len(verify_steps), 2)
        for step in verify_steps:
            self.assertIn("id: verify-python", step)
        checkout_steps = [
            step
            for step in self.scan_steps + self.report_steps
            if "actions/checkout@" in step
        ]
        self.assertEqual(len(checkout_steps), 2)
        for step in checkout_steps:
            self.assertRegex(step, r"(?m)^        timeout-minutes:\s*[1-9][0-9]*\s*$")
        setup_steps = [
            step
            for step in self.scan_steps + self.report_steps
            if "steps.setup-python.outputs.python-path" in step
            and "Verify Python 3.13.12 runtime" not in step.splitlines()[0]
        ]
        self.assertEqual(len(setup_steps), 3)
        for step in setup_steps:
            script = run_script(step)
            self.assertIn('[[ -n "${PYTHON_PATH:-}" && "${PYTHON_PATH}" == /* ]]', script)
            self.assertNotIn("python3 -B .github/scripts", script)
            self.assertIn('"${PYTHON_PATH}" -B .github/scripts/', script)
        report_step = step_by_name(self.report_steps, "Report sanitized weekly vulnerability issues")
        self.assertIn("PYTHON_PATH: ${{ steps.setup-python.outputs.python-path }}", report_step)
        self.assertIn('"${PYTHON_PATH}" -B .github/scripts/weekly_report.py', run_script(report_step))
        for value in re.findall(r"(?m)^\s*timeout-minutes:\s*([0-9]+)\s*$", self.text):
            self.assertGreater(int(value), 0)
            self.assertLessEqual(int(value), 360)
        bootstrap_caps = []
        for step in self.scan_steps:
            if any(
                fragment in step.splitlines()[0]
                for fragment in (
                    "Verify trusted default alpha",
                    "Check out trusted workflow commit",
                    "Prepare Python 3.13.12",
                    "Verify Python 3.13.12 runtime",
                    "Provision checksum-pinned",
                )
            ):
                bootstrap_caps.append(
                    int(re.search(r"(?m)^        timeout-minutes:\s*([0-9]+)\s*$", step).group(1))
                )
        self.assertEqual(len(bootstrap_caps), 5)
        self.assertLessEqual(sum(bootstrap_caps), DEFAULT_SCAN_BUDGET_SECONDS // 60)
        budget_guard = run_script(self.scan_steps[0])
        self.assertIn("WEEKLY_SCAN_DEADLINE_EPOCH", budget_guard)

    def test_missing_verified_python_never_invokes_host_interpreter(self):
        scripts = [
            run_script(step_by_name(self.scan_steps, "Scan released images")),
            run_script(step_by_name(self.scan_steps, "Finalize sanitized scan outcome")),
            run_script(step_by_name(self.report_steps, "Report sanitized weekly vulnerability issues")),
        ]
        for script in scripts:
            with self.subTest(script=script.splitlines()[-1]):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    fakebin = root / "fakebin"
                    fakebin.mkdir()
                    marker = root / "host-python-invoked"
                    python = fakebin / "python3"
                    python.write_text(
                        f"#!/usr/bin/env bash\nprintf invoked > {shlex.quote(str(marker))}\nexit 99\n",
                        encoding="utf-8",
                    )
                    python.chmod(0o755)
                    result = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env={
                            "PATH": f"{fakebin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                            "PYTHON_PATH": "",
                        },
                        capture_output=True,
                        text=True,
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(marker.exists())
                    self.assertIn("Verified Python runtime path is required", result.stdout + result.stderr)

    def test_reporter_missing_scan_outcome_reports_operational(self):
        client = FakeReportGitHub()
        client.labels.add(LABEL)
        output = io.StringIO()
        result = run_report(
            summary_b64="",
            repository=REPOSITORY,
            server_url="https://github.com",
            run_id="100",
            run_number="10",
            run_attempt="1",
            workflow_sha=SCANNED_COMMIT,
            workflow_ref="refs/heads/alpha",
            event_name="workflow_dispatch",
            client=client,
            output=lambda line: output.write(line + "\n"),
        )
        self.assertEqual(result, 2)
        self.assertEqual(len(client.issues), 1)
        body = client.issues[0]["body"]
        self.assertIn("- Result: `operational`", body)
        self.assertIn("error: `scan-summary-invalid`", body)
        self.assertIn("- Scanned commit: `" + SCANNED_COMMIT + "`", body)

    def test_reporter_is_separate_trusted_and_sanitized(self):
        report_step = step_by_name(self.report_steps, "Report sanitized weekly vulnerability issues")
        script = run_script(report_step)
        self.assertIn("weekly_report.py", script)
        self.assertIn("--summary-b64 \"${SUMMARY_B64:-}\"", script)
        self.assertIn("--repository \"${GITHUB_REPOSITORY}\"", script)
        self.assertIn("--run-id \"${GITHUB_RUN_ID}\"", script)
        self.assertIn("--run-number \"${GITHUB_RUN_NUMBER}\"", script)
        self.assertIn("--run-attempt \"${GITHUB_RUN_ATTEMPT}\"", script)
        self.assertIn("--workflow-sha \"${GITHUB_SHA}\"", script)
        self.assertIn("--workflow-ref \"${GITHUB_REF}\"", script)
        self.assertIn("--event-name \"${GITHUB_EVENT_NAME}\"", script)
        self.assertIn("GITHUB_TOKEN: ${{ github.token }}", report_step)
        self.assertIn("SUMMARY_B64: ${{ needs.scan.outputs.summary_b64 }}", report_step)
        self.assertIn("--server-url \"${GITHUB_SERVER_URL}\"", script)
        self.assertNotIn("reports", script)
        self.assertNotIn("trivy", script.lower())
        self.assertNotIn("crane", script.lower())
        self.assertNotIn("needs.scan.outputs.result", report_step)
        self.assertEqual(len(self.report_steps), 5)
        self.assertNotIn("weekly_tools.sh", self.report)
        self.assertNotIn("weekly_vulnerability.py", self.report)


class WeeklyScanJobExecutionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = WORKFLOW.read_text(encoding="utf-8")
        steps = extract_steps(extract_job(text, "scan"))
        cls.scan_script = run_script(
            step_by_name(steps, "Scan released images")
        )
        cls.finalize_script = run_script(
            step_by_name(steps, "Finalize sanitized scan outcome")
        )
        cls.fail_script = run_script(
            step_by_name(steps, "Fail scan job on operational scan failure")
        )

    def create_synthetic_workspace(self, root):
        workspace = root / "workspace"
        scripts = workspace / ".github" / "scripts"
        scripts.mkdir(parents=True)
        security = workspace / ".security"
        security.mkdir()
        (security / "weekly-inventory.json").write_text("{}\n", encoding="utf-8")
        (security / "vulnerabilities.json").write_text("{}\n", encoding="utf-8")
        scratch = root / "scratch"
        bin_dir = scratch / "bin"
        bin_dir.mkdir(parents=True)
        for name in ("crane", "trivy"):
            tool = bin_dir / name
            tool.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            tool.chmod(0o755)
        scanner_source = "\n".join(
            [
                "import os",
                "import sys",
                "from pathlib import Path",
                "args = sys.argv[1:]",
                "if not args or args[0] != \"scan\":",
                "    sys.exit(90)",
                "required = (",
                "    \"--repository\",",
                "    \"--trusted-branch\",",
                "    \"--scanned-commit\",",
                "    \"--inventory\",",
                "    \"--register\",",
                "    \"--scratch\",",
                "    \"--summary\",",
                "    \"--crane-bin\",",
                "    \"--trivy-bin\",",
                ")",
                "for option in required:",
                "    if args.count(option) != 1:",
                "        sys.exit(91)",
                "if args[args.index(\"--trusted-branch\") + 1] != \"alpha\":",
                "    sys.exit(92)",
                "for option in (\"--inventory\", \"--register\"):",
                "    if not Path(args[args.index(option) + 1]).is_file():",
                "        sys.exit(93)",
                "for option in (\"--crane-bin\", \"--trivy-bin\"):",
                "    tool = Path(args[args.index(option) + 1])",
                "    if not tool.is_file() or not os.access(tool, os.X_OK):",
                "        sys.exit(94)",
                "summary_path = Path(args[args.index(\"--summary\") + 1])",
                "summary_path.parent.mkdir(parents=True, exist_ok=True)",
                "summary_path.write_bytes(",
                "    Path(os.environ[\"SYNTHETIC_SUMMARY_FILE\"]).read_bytes()",
                ")",
                "log = os.environ.get(\"SYNTHETIC_SCAN_LOG\")",
                "if log:",
                "    Path(log).write_text(\"\\n\".join(args) + \"\\n\", encoding=\"utf-8\")",
                "sys.exit(int(os.environ[\"SYNTHETIC_SCAN_STATUS\"]))",
            ]
        ) + "\n"
        (scripts / "weekly_vulnerability.py").write_text(
            scanner_source, encoding="utf-8"
        )
        return workspace, scratch

    def execute_scan_job_blocks(self, result, scan_status):
        summary = make_scan_summary(result)
        self.assertEqual(summary_result(summary), result)
        self.assertEqual(validate_summary(summary), summary)
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            fixture = root / "fixture-summary.json"
            fixture.write_text(
                json.dumps(summary, indent=2, sort_keys=True) + "\n",
                encoding="utf-8",
            )
            workspace, scratch = self.create_synthetic_workspace(root)
            scan_output = root / "scan-output"
            scan_run = subprocess.run(
                ["/bin/bash", "-ec", self.scan_script],
                cwd=workspace,
                env={
                    "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
                    "REPOSITORY": REPOSITORY,
                    "SCANNED_COMMIT": SCANNED_COMMIT,
                    "GITHUB_TOKEN": "test-token-value",
                    "GITHUB_ACTOR": "tester",
                    "SCRATCH": str(scratch),
                    "PYTHON_PATH": str(Path(sys.executable).resolve()),
                    "PYTHONDONTWRITEBYTECODE": "1",
                    "GITHUB_OUTPUT": str(scan_output),
                    "SYNTHETIC_SUMMARY_FILE": str(fixture),
                    "SYNTHETIC_SCAN_STATUS": str(scan_status),
                    "SYNTHETIC_SCAN_LOG": str(root / "scan.log"),
                },
                capture_output=True,
                text=True,
            )
            self.assertEqual(scan_run.returncode, 0, scan_run.stderr)
            self.assertEqual(
                parse_github_output(scan_output),
                {"scan_status": str(scan_status)},
            )
            scan_args = (root / "scan.log").read_text(
                encoding="utf-8"
            ).splitlines()
            self.assertEqual(scan_args[0], "scan")
            self.assertEqual(
                scan_args[scan_args.index("--trusted-branch") + 1], "alpha"
            )
            self.assertEqual(
                scan_args[scan_args.index("--scanned-commit") + 1],
                SCANNED_COMMIT,
            )
            self.assertEqual(
                scan_args[scan_args.index("--scratch") + 1], str(scratch)
            )
            self.assertEqual(
                scan_args[scan_args.index("--summary") + 1],
                str(scratch / "summary.json"),
            )
            self.assertEqual(
                scan_args[scan_args.index("--crane-bin") + 1],
                str(scratch / "bin" / "crane"),
            )
            self.assertEqual(
                scan_args[scan_args.index("--trivy-bin") + 1],
                str(scratch / "bin" / "trivy"),
            )
            self.assertEqual(
                (scratch / "summary.json").read_bytes(),
                fixture.read_bytes(),
            )

            finalize_output = root / "finalize-output"
            finalize_run = subprocess.run(
                ["/bin/bash", "-ec", self.finalize_script],
                cwd=REPO_ROOT,
                env={
                    "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
                    "SCAN_STATUS": str(scan_status),
                    "REPOSITORY": REPOSITORY,
                    "SCANNED_COMMIT": SCANNED_COMMIT,
                    "SCRATCH": str(scratch),
                    "PYTHON_PATH": str(Path(sys.executable).resolve()),
                    "PYTHONDONTWRITEBYTECODE": "1",
                    "GITHUB_OUTPUT": str(finalize_output),
                },
                capture_output=True,
                text=True,
            )
            self.assertEqual(finalize_run.returncode, 0, finalize_run.stderr)
            finalize_values = parse_github_output(finalize_output)
            self.assertEqual(set(finalize_values), {"summary_b64", "result"})
            self.assertEqual(finalize_values["result"], result)
            decoded = decode_summary(finalize_values["summary_b64"])
            self.assertEqual(decoded, summary)
            self.assertEqual(validate_summary(decoded), summary)
            finalize_bytes = finalize_output.read_bytes()

            fail_run = subprocess.run(
                ["/bin/bash", "-ec", self.fail_script],
                cwd=REPO_ROOT,
                env={
                    "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
                    "SCAN_RESULT": finalize_values["result"],
                },
                capture_output=True,
                text=True,
            )
            if result in {"clean", "findings"}:
                self.assertEqual(fail_run.returncode, 0, fail_run.stderr)
                self.assertEqual(fail_run.stderr, "")
            else:
                self.assertNotEqual(fail_run.returncode, 0)
                self.assertIn(
                    "::error::Weekly vulnerability monitoring could not complete",
                    fail_run.stdout,
                )
            self.assertEqual(finalize_output.read_bytes(), finalize_bytes)

            client = FakeReportGitHub()
            client.labels.add(LABEL)
            report_output = io.StringIO()
            report_code = run_report(
                summary_b64=finalize_values["summary_b64"],
                repository=REPOSITORY,
                server_url="https://github.com",
                run_id="100",
                run_number="10",
                run_attempt="1",
                workflow_sha=SCANNED_COMMIT,
                workflow_ref="refs/heads/alpha",
                event_name="workflow_dispatch",
                client=client,
                output=lambda line: report_output.write(line + "\n"),
            )
            self.assertEqual(report_code, 0)
            if result == "clean":
                self.assertEqual(client.issues, [])
                self.assertEqual(client.writes, [])
                self.assertIn("clean", report_output.getvalue())
                return
            self.assertEqual(len(client.issues), 1)
            body = client.issues[0]["body"]
            self.assertIn(f"- Result: `{result}`", body)
            self.assertNotIn("scan-summary-invalid", body)
            self.assertNotIn("test-token-value", body)
            for source_id in (
                "alpha-current",
                "alpha-rollback-v1.1.0-alpha.3",
            ):
                for component in COMPONENTS:
                    self.assertIn(
                        f"- `{source_id}` / `{component}/linux-amd64`:", body
                    )
            if result in {"operational", "both"}:
                self.assertIn(
                    "- Branch inventory or orchestration error: "
                    "`release-discovery-failed`",
                    body,
                )
            else:
                self.assertNotIn("Branch inventory or orchestration error", body)
            if result in {"findings", "both"}:
                self.assertIn("outcome `actionable`", body)
                self.assertIn("1 actionable of 1 findings", body)
            else:
                self.assertNotIn("outcome `actionable`", body)

    def test_scan_finalize_and_fail_run_blocks_for_outcome_statuses(self):
        for result, scan_status in (
            ("clean", 0),
            ("findings", 1),
            ("operational", 2),
            ("both", 2),
        ):
            with self.subTest(result=result):
                self.execute_scan_job_blocks(result, scan_status)


class WeeklyToolsScriptTests(unittest.TestCase):
    def make_fakes(
        self,
        root,
        *,
        checksum_ok=True,
        failing_checksum_tools=(),
        failing_download_tools=(),
        failing_extraction_tools=(),
        crane_output="0.22.1\n",
        trivy_output="Version: 0.77.0\n",
    ):
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        payload_dir = root / "payloads"
        payload_dir.mkdir()
        failing = set(failing_checksum_tools)
        if not checksum_ok:
            failing = {"crane", "trivy"}
        failing_download = set(failing_download_tools)
        failing_extraction = set(failing_extraction_tools)
        log = root / "calls.log"
        (payload_dir / "crane").write_text(
            "#!/bin/sh\n"
            f"printf '%s\\n' \"crane $*\" >> \"{log}\"\n"
            "printf %s " + shlex.quote(crane_output) + "\n",
            encoding="utf-8",
        )
        (payload_dir / "trivy").write_text(
            "#!/bin/sh\n"
            f"printf '%s\\n' \"trivy $* TRIVY_CACHE_DIR=${{TRIVY_CACHE_DIR:-}}\" >> \"{log}\"\n"
            "printf %s " + shlex.quote(trivy_output) + "\n",
            encoding="utf-8",
        )
        pins = root / "pins.log"
        urls = root / "urls.log"
        tar_log = root / "tar.log"
        scripts = {
            "curl": f'''#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "{urls}"
out=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == "-o" ]]; then out="$2"; shift 2; else shift; fi
done
case "$out" in
  *"/crane.tar.gz") failing={1 if "crane" in failing_download else 0} ;;
  *"/trivy.tar.gz") failing={1 if "trivy" in failing_download else 0} ;;
  *) failing=1 ;;
esac
if [[ "$failing" == "1" ]]; then
  printf 'UNTRUSTED-DOWNLOAD-DIAGNOSTIC %s\\n' "$*" >&2
  exit 22
fi
printf 'fake-archive' > "$out"
''',
            "sha256sum": f'''#!/usr/bin/env bash
set -euo pipefail
line="$(cat)"
printf '%s\\n' "$line" >> "{pins}"
case "$line" in
  *"/crane.tar.gz") exit {1 if "crane" in failing else 0} ;;
  *"/trivy.tar.gz") exit {1 if "trivy" in failing else 0} ;;
  *) exit 1 ;;
esac
''',
            "tar": f'''#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "{tar_log}"
name="${{@: -1}}"
dest="${{@: -3:1}}"
case "$name" in
  crane) failing={1 if "crane" in failing_extraction else 0} ;;
  trivy) failing={1 if "trivy" in failing_extraction else 0} ;;
  *) exit 1 ;;
esac
if [[ "$failing" == "1" ]]; then
  printf 'partial' > "${{SCRATCH}}/bin/$name"
  printf 'UNTRUSTED-EXTRACTION-DIAGNOSTIC %s\\n' "$*" >&2
  exit 2
fi
cp "{payload_dir}/$name" "${{SCRATCH}}/bin/$name"
chmod +x "${{SCRATCH}}/bin/$name"
''',
        }
        for name, content in scripts.items():
            path = bin_dir / name
            path.write_text(content, encoding="utf-8")
            path.chmod(0o700)
        return bin_dir, urls, pins, tar_log, crane_output, trivy_output

    def run_tools(
        self,
        root,
        *,
        checksum_ok=True,
        failing_checksum_tools=(),
        failing_download_tools=(),
        failing_extraction_tools=(),
        crane_output="0.22.1\n",
        trivy_output="Version: 0.77.0\n",
    ):
        scratch = root / "scratch"
        bin_dir, urls, pins, tar_log, crane_output, trivy_output = self.make_fakes(
            root,
            checksum_ok=checksum_ok,
            failing_checksum_tools=failing_checksum_tools,
            failing_download_tools=failing_download_tools,
            failing_extraction_tools=failing_extraction_tools,
            crane_output=crane_output,
            trivy_output=trivy_output,
        )
        env = {
            "PATH": f"{bin_dir}:/usr/bin:/bin",
            "SCRATCH": str(scratch),
            "HOME": str(root),
        }
        result = subprocess.run(
            ["bash", str(TOOLS)],
            env=env,
            cwd=REPO_ROOT,
            capture_output=True,
            text=True,
        )
        return result, scratch, urls, pins, tar_log

    def test_checksum_pinned_tool_installation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            result, scratch, urls, pins, tar_log = self.run_tools(root)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("go-containerregistry/releases/download/v0.22.1", urls.read_text())
            self.assertIn("trivy/releases/download/v0.77.0", urls.read_text())
            pins_text = pins.read_text()
            self.assertIn("0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0", pins_text)
            self.assertIn("c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6", pins_text)
            self.assertEqual(len(tar_log.read_text().splitlines()), 2)
            self.assertTrue((scratch / "bin" / "crane").is_file())
            self.assertTrue((scratch / "bin" / "trivy").is_file())
            self.assertEqual((scratch / "bin" / "crane").stat().st_mode & 0o777, 0o755)
            self.assertEqual(scratch.stat().st_mode & 0o777, 0o700)
            self.assertEqual((scratch / "docker").stat().st_mode & 0o777, 0o700)
            self.assertFalse((root / "toolcache").exists())
            calls = (root / "calls.log").read_text().splitlines()
            self.assertEqual(
                calls,
                [
                    "crane version",
                    f"trivy --version TRIVY_CACHE_DIR={scratch}/version-cache",
                ],
            )
            self.assertIn('TRIVY_CACHE_DIR="${SCRATCH}/version-cache"', TOOLS.read_text())

    def test_crane_version_output_must_match_exactly(self):
        with tempfile.TemporaryDirectory() as directory:
            result, _, _, _, _ = self.run_tools(Path(directory), crane_output="0.22.1\n")
            self.assertEqual(result.returncode, 0, result.stderr)
        for output in (
            "v0.22.1\n",
            "0.22.10\n",
            " 0.22.1\n",
            "0.22.1\nunexpected\n",
            "0.22.1\n\n",
            "UNTRUSTED-CRANE-OUTPUT\n",
            "",
        ):
            with self.subTest(output=output):
                with tempfile.TemporaryDirectory() as directory:
                    result, _, _, _, _ = self.run_tools(Path(directory), crane_output=output)
                    self.assertNotEqual(result.returncode, 0, output)
                    self.assertEqual(
                        result.stderr,
                        "::error::Weekly tool provisioning failed at version stage for crane: "
                        "unexpected crane version output; refusing execution\n",
                    )
                    self.assertNotIn("UNTRUSTED-CRANE-OUTPUT", result.stderr)

    def test_trivy_version_output_must_match_exactly(self):
        with tempfile.TemporaryDirectory() as directory:
            result, _, _, _, _ = self.run_tools(Path(directory), trivy_output="Version: 0.77.0\n")
            self.assertEqual(result.returncode, 0, result.stderr)
        with tempfile.TemporaryDirectory() as directory:
            result, _, _, _, _ = self.run_tools(
                Path(directory),
                trivy_output="Version: 0.77.0\nVulnerability DB:\n  Version: 2\n",
            )
            self.assertEqual(result.returncode, 0, result.stderr)
        for output in (
            "Version: 0.76.0\n",
            "0.77.0\n",
            " Version: 0.77.0\n",
            "Version: 0.77.0-extra\n",
            "version: 0.77.0\n",
            "UNTRUSTED-TRIVY-OUTPUT\n",
            "",
        ):
            with self.subTest(output=output):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    result, scratch, _, _, _ = self.run_tools(root, trivy_output=output)
                    self.assertNotEqual(result.returncode, 0, output)
                    self.assertEqual(
                        result.stderr,
                        "::error::Weekly tool provisioning failed at version stage for trivy: "
                        "unexpected trivy version output; refusing execution\n",
                    )
                    self.assertNotIn("UNTRUSTED-TRIVY-OUTPUT", result.stderr)
                    self.assertIn(
                        f"trivy --version TRIVY_CACHE_DIR={scratch}/version-cache",
                        (root / "calls.log").read_text(),
                    )

    def test_download_failure_names_tool_and_stage_before_extraction(self):
        for failing_tool in ("crane", "trivy"):
            with self.subTest(failing_tool=failing_tool):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    result, scratch, urls, pins, tar_log = self.run_tools(
                        root, failing_download_tools=(failing_tool,)
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(
                        result.stderr,
                        "::error::Weekly tool provisioning failed at download stage "
                        f"for {failing_tool}: download failed; refusing extraction "
                        "and execution\n",
                    )
                    self.assertNotIn("UNTRUSTED-DOWNLOAD-DIAGNOSTIC", result.stderr)
                    self.assertNotIn("https://", result.stderr)
                    self.assertNotIn(str(scratch), result.stderr)
                    pins_text = pins.read_text() if pins.exists() else ""
                    self.assertNotIn(f"/{failing_tool}.tar.gz", pins_text)
                    self.assertFalse(
                        (scratch / "tmp" / f"{failing_tool}.tar.gz").exists()
                    )
                    tar_calls = tar_log.read_text().splitlines() if tar_log.exists() else []
                    self.assertFalse(any(failing_tool in line for line in tar_calls))
                    self.assertFalse((scratch / "bin" / failing_tool).exists())
                    self.assertFalse((root / "calls.log").exists())
                    if failing_tool == "crane":
                        self.assertEqual(tar_calls, [])
                        self.assertFalse((scratch / "bin" / "trivy").exists())
                        self.assertEqual(len(urls.read_text().splitlines()), 1)
                    else:
                        self.assertEqual(len(tar_calls), 1)
                        self.assertIn("crane", tar_calls[0])
                        self.assertTrue((scratch / "bin" / "crane").is_file())
                        self.assertEqual(len(urls.read_text().splitlines()), 2)

    def test_extraction_failure_names_tool_and_stage_before_activation(self):
        for failing_tool in ("crane", "trivy"):
            with self.subTest(failing_tool=failing_tool):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    result, scratch, urls, pins, tar_log = self.run_tools(
                        root, failing_extraction_tools=(failing_tool,)
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(
                        result.stderr,
                        "::error::Weekly tool provisioning failed at extraction stage "
                        f"for {failing_tool}: extraction failed; refusing execution\n",
                    )
                    self.assertNotIn("UNTRUSTED-EXTRACTION-DIAGNOSTIC", result.stderr)
                    self.assertNotIn("https://", result.stderr)
                    self.assertNotIn(str(scratch), result.stderr)
                    pins_text = pins.read_text()
                    self.assertIn(f"/{failing_tool}.tar.gz", pins_text)
                    self.assertFalse(
                        (scratch / "tmp" / f"{failing_tool}.tar.gz").exists()
                    )
                    tar_calls = tar_log.read_text().splitlines()
                    self.assertTrue(any(failing_tool in line for line in tar_calls))
                    self.assertFalse((scratch / "bin" / failing_tool).exists())
                    self.assertFalse((root / "calls.log").exists())
                    if failing_tool == "crane":
                        self.assertEqual(len(tar_calls), 1)
                        self.assertFalse((scratch / "bin" / "trivy").exists())
                        self.assertEqual(len(urls.read_text().splitlines()), 1)
                    else:
                        self.assertEqual(len(tar_calls), 2)
                        self.assertTrue((scratch / "bin" / "crane").is_file())
                        self.assertEqual(len(urls.read_text().splitlines()), 2)

    def test_bad_checksum_fails_before_extraction(self):
        for failing_tool in ("crane", "trivy"):
            with self.subTest(failing_tool=failing_tool):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    result, scratch, urls, pins, tar_log = self.run_tools(
                        root, failing_checksum_tools=(failing_tool,)
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(
                        result.stderr,
                        "::error::Weekly tool provisioning failed at checksum stage "
                        f"for {failing_tool}: checksum mismatch; refusing extraction "
                        "and execution\n",
                    )
                    pins_text = pins.read_text()
                    self.assertIn(f"/{failing_tool}.tar.gz", pins_text)
                    self.assertNotIn("https://", result.stderr)
                    self.assertNotIn(str(scratch), result.stderr)
                    tar_calls = tar_log.read_text().splitlines() if tar_log.exists() else []
                    self.assertFalse(any(failing_tool in line for line in tar_calls))
                    self.assertFalse((scratch / "bin" / failing_tool).exists())
                    self.assertFalse((root / "calls.log").exists())
                    if failing_tool == "crane":
                        self.assertEqual(tar_calls, [])
                        self.assertFalse((scratch / "bin" / "trivy").exists())
                        self.assertNotIn("trivy.tar.gz", pins_text)
                        self.assertEqual(len(urls.read_text().splitlines()), 1)
                    else:
                        self.assertEqual(len(tar_calls), 1)
                        self.assertIn("crane", tar_calls[0])
                        self.assertTrue((scratch / "bin" / "crane").is_file())


if __name__ == "__main__":
    unittest.main()
