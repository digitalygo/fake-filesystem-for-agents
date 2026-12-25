"""Offline deadline, partial summary, and report bridge tests for weekly monitoring."""

import io
import json
import os
import shlex
import signal
import sys
import tempfile
import time
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

import weekly_vulnerability
from weekly_common import (
    COMPONENTS,
    DEFAULT_SCAN_BUDGET_SECONDS,
    IMAGE_BY_COMPONENT,
    LABEL,
    REPOSITORY,
    SCAN_BUDGET_EXCEEDED,
    SCAN_FINALIZATION_RESERVE_SECONDS,
    SCAN_INCOMPLETE,
    validate_summary,
    decode_summary,
    docker_tag_for_version,
    immutable_tag_for_version,
    marker_line,
    summary_result,
)
from weekly_report import run_report
from weekly_scan import (
    CommandFailure,
    LegError,
    ScanDeadline,
    SubprocessRunner,
    resolve_scan_budget_seconds,
)
from weekly_scan_test_support import RELEASES_PATH, ScanTestCase
from weekly_test_support import SCANNED_COMMIT, add_vulnerability
from test_weekly_report import FakeReportGitHub


class FakeClock:
    def __init__(self, value=0.0):
        self.value = value

    def __call__(self):
        return self.value

    def advance(self, seconds):
        self.value += seconds


class DeadlineBudgetResolutionTests(unittest.TestCase):
    def test_budget_constants_reserve_job_finalization_time(self):
        self.assertEqual(DEFAULT_SCAN_BUDGET_SECONDS, 35 * 60)
        self.assertEqual(SCAN_FINALIZATION_RESERVE_SECONDS, 10 * 60)
        self.assertEqual(
            DEFAULT_SCAN_BUDGET_SECONDS + SCAN_FINALIZATION_RESERVE_SECONDS,
            45 * 60,
        )

    def test_monotonic_deadline_primitives_fail_closed(self):
        clock = FakeClock(100.0)
        deadline = ScanDeadline(clock, 10)
        self.assertEqual(deadline.remaining(), 10)
        self.assertFalse(deadline.expired())
        self.assertEqual(deadline.timeout(120, "stage"), 10)
        clock.advance(10)
        self.assertTrue(deadline.expired())
        with self.assertRaises(LegError) as check_error:
            deadline.check("stage")
        self.assertEqual(check_error.exception.error, SCAN_BUDGET_EXCEEDED)
        with self.assertRaises(LegError) as timeout_error:
            deadline.timeout(120, "stage")
        self.assertEqual(timeout_error.exception.error, SCAN_BUDGET_EXCEEDED)

    def test_exported_deadline_uses_remaining_time_and_clamps(self):
        self.assertEqual(resolve_scan_budget_seconds({}, lambda: 1000), 2100)
        self.assertEqual(
            resolve_scan_budget_seconds(
                {"WEEKLY_SCAN_DEADLINE_EPOCH": "1100"}, lambda: 1000
            ),
            100,
        )
        self.assertEqual(
            resolve_scan_budget_seconds(
                {"WEEKLY_SCAN_DEADLINE_EPOCH": "999999"}, lambda: 1000
            ),
            2100,
        )
        self.assertEqual(
            resolve_scan_budget_seconds(
                {"WEEKLY_SCAN_DEADLINE_EPOCH": "900"}, lambda: 1000
            ),
            0,
        )
        for raw in ("bad", "-1", "1.5", "99999999999999"):
            with self.subTest(raw=raw):
                self.assertEqual(
                    resolve_scan_budget_seconds(
                        {"WEEKLY_SCAN_DEADLINE_EPOCH": raw}, lambda: 1000
                    ),
                    0,
                )


class DeadlineScanTests(ScanTestCase):
    def add_release(self, version, sha):
        self.github.add_release(
            f"v{version}",
            sha,
            published_at="2026-12-20T12:00:00Z",
            prerelease=True,
            target="alpha",
        )

    def expose_release(self, version, sha):
        version_tag = docker_tag_for_version(version)
        pin_tag = immutable_tag_for_version(version, sha[:12])
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            for tag in (version_tag, pin_tag):
                self.runner.digests[(image, tag)] = "sha256:" + "7" * 64
        return version_tag, pin_tag

    def branch_entry(self, summary, branch):
        return next(
            (entry for entry in summary["branches"] if entry["branch"] == branch),
            None,
        )

    def assert_bound_calls(self, runner_calls, request_calls, remaining):
        for call in runner_calls:
            self.assertGreater(call["timeout"], 0)
            self.assertLessEqual(call["timeout"], remaining)
            if call["name"] == "crane":
                self.assertLessEqual(call["timeout"], 120)
            elif call["args"][1] == "version":
                self.assertLessEqual(call["timeout"], 60)
            elif call["args"][1] == "image":
                self.assertLessEqual(call["timeout"], 600)
        for call in request_calls:
            self.assertIsNotNone(call["timeout"])
            self.assertGreater(call["timeout"], 0)
            self.assertLessEqual(call["timeout"], remaining)
            self.assertLessEqual(call["timeout"], 30)

    def test_expired_budget_marks_every_expected_leg_and_branch_operational(self):
        clock = FakeClock(50.0)

        status, summary, _ = self.run_scan(
            clock=clock, scan_budget_seconds=0
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        alpha = self.branch_entry(summary, "alpha")
        self.assertEqual(alpha["error"], SCAN_BUDGET_EXCEEDED)
        self.assertEqual(len(alpha["legs"]), 6)
        for leg in alpha["legs"]:
            self.assertEqual(leg["outcome"], "operational")
            self.assertEqual(leg["stage"], "deadline")
            self.assertEqual(leg["error"], SCAN_BUDGET_EXCEEDED)
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], SCAN_BUDGET_EXCEEDED)
            self.assertEqual(entry["legs"], [])
        self.assertEqual(self.runner.calls, [])
        self.assertEqual(self.github.calls, [])
        saved = json.loads((self.scratch / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(saved, summary)

    def test_slow_leg_preserves_first_finding_and_reports_unseen_scope(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        clock = FakeClock(100.0)
        migrate_subject = self.images[("current", "migrate")]["subject"]

        def delay_for(args):
            if (
                Path(args[0]).name == "trivy"
                and len(args) > 2
                and args[1] == "image"
                and args[-1] == migrate_subject
            ):
                return 2000.0
            return None

        self.runner.clock = clock
        self.runner.delay_for = delay_for
        status, summary, output = self.run_scan(
            clock=clock, scan_budget_seconds=500
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        alpha = self.branch_entry(summary, "alpha")
        self.assertEqual(alpha["error"], SCAN_BUDGET_EXCEEDED)
        self.assertEqual(len(alpha["legs"]), 6)
        api = self.leg(summary, "alpha-current", "api")
        self.assertEqual(api["outcome"], "actionable")
        self.assertEqual(api["finding_count"], 1)
        self.assertEqual(api["actionable_count"], 1)
        migrate = self.leg(summary, "alpha-current", "migrate")
        self.assertEqual(migrate["outcome"], "operational")
        self.assertEqual(migrate["stage"], "scan")
        self.assertEqual(migrate["error"], SCAN_BUDGET_EXCEEDED)
        for source_id, component in (
            ("alpha-current", "converter"),
            ("alpha-rollback-v1.1.0-alpha.3", "api"),
            ("alpha-rollback-v1.1.0-alpha.3", "migrate"),
            ("alpha-rollback-v1.1.0-alpha.3", "converter"),
        ):
            leg = self.leg(summary, source_id, component)
            self.assertEqual(leg["outcome"], "operational")
            self.assertEqual(leg["stage"], "deadline")
            self.assertEqual(leg["error"], SCAN_BUDGET_EXCEEDED)
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], SCAN_BUDGET_EXCEEDED)
            self.assertEqual(entry["legs"], [])
        image_calls = [
            call
            for call in self.runner.calls
            if call["name"] == "trivy" and call["args"][1] == "image"
        ]
        self.assertEqual(len(image_calls), 2)
        self.assertLessEqual(image_calls[1]["timeout"], 500)
        self.assert_bound_calls(self.runner.calls, self.github.request_calls, 500)
        self.assertIn("outcome=operational stage=scan error=scan-budget-exceeded", output)

        output_path = Path(self.temp) / "github-output"
        finalized, result = weekly_vulnerability.finalize_scan(
            self.scratch / "summary.json",
            "2",
            trusted_branch="alpha",
            scanned_commit=SCANNED_COMMIT,
            repository=REPOSITORY,
            github_output=output_path,
        )
        self.assertEqual(result, "both")
        self.assertEqual(finalized, summary)
        values = dict(
            line.split("=", 1)
            for line in output_path.read_text(encoding="utf-8").splitlines()
        )
        self.assertEqual(values["result"], "both")
        self.assertEqual(decode_summary(values["summary_b64"]), summary)

        client = FakeReportGitHub()
        client.labels.add(LABEL)
        report_output = io.StringIO()
        report_result = run_report(
            summary_b64=values["summary_b64"],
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
        self.assertEqual(report_result, 0)
        self.assertEqual(len(client.issues), 4)
        alpha_issue = next(
            issue
            for issue in client.issues
            if marker_line("alpha") in issue["body"]
        )
        body = alpha_issue["body"]
        self.assertIn("Result: `both`", body)
        self.assertIn("outcome `actionable`", body)
        self.assertIn("1 actionable of 1 findings", body)
        self.assertIn("outcome `operational`", body)
        self.assertIn(f"error `{SCAN_BUDGET_EXCEEDED}`", body)
        self.assertIn(
            f"Branch inventory or orchestration error: `{SCAN_BUDGET_EXCEEDED}`",
            body,
        )

    def test_hard_interruption_preserves_completed_finding_and_incomplete_scope(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        clock = FakeClock(100.0)
        observed = {}
        migrate_subject = self.images[("current", "migrate")]["subject"]

        def abort_after_first_finding(args):
            if (
                Path(args[0]).name == "trivy"
                and len(args) > 2
                and args[1] == "image"
                and args[-1] == migrate_subject
            ):
                observed["summary"] = json.loads(
                    (self.scratch / "summary.json").read_text(encoding="utf-8")
                )
                raise SystemExit(99)
            return None

        self.runner.clock = clock
        self.runner.delay_for = abort_after_first_finding
        with self.assertRaises(SystemExit):
            self.run_scan(clock=clock, scan_budget_seconds=500)
        checkpoint = observed["summary"]
        self.assertEqual(validate_summary(checkpoint), checkpoint)
        self.assertEqual(summary_result(checkpoint), "both")
        api = self.leg(checkpoint, "alpha-current", "api")
        self.assertEqual(api["outcome"], "actionable")
        self.assertEqual(api["finding_count"], 1)
        self.assertEqual(api["actionable_count"], 1)
        alpha = self.branch_entry(checkpoint, "alpha")
        self.assertEqual(alpha["error"], SCAN_INCOMPLETE)
        for source_id, component in (
            ("alpha-current", "migrate"),
            ("alpha-current", "converter"),
            ("alpha-rollback-v1.1.0-alpha.3", "api"),
            ("alpha-rollback-v1.1.0-alpha.3", "migrate"),
            ("alpha-rollback-v1.1.0-alpha.3", "converter"),
        ):
            leg = self.leg(checkpoint, source_id, component)
            self.assertEqual(leg["outcome"], "operational")
            self.assertEqual(leg["stage"], "scan")
            self.assertEqual(leg["error"], SCAN_INCOMPLETE)
            self.assertIsNone(leg["finding_count"])
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(checkpoint, branch)
            self.assertEqual(entry["error"], SCAN_INCOMPLETE)
            self.assertEqual(entry["legs"], [])
        saved = json.loads((self.scratch / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(saved, checkpoint)
        output_path = Path(self.temp) / "github-output"
        finalized, result = weekly_vulnerability.finalize_scan(
            self.scratch / "summary.json",
            "2",
            trusted_branch="alpha",
            scanned_commit=SCANNED_COMMIT,
            repository=REPOSITORY,
            github_output=output_path,
        )
        self.assertEqual(result, "both")
        self.assertEqual(finalized, checkpoint)

    def test_hard_interruption_before_completed_leg_never_reports_clean(self):
        clock = FakeClock(100.0)
        observed = {}

        def abort_on_first_scan(args):
            if Path(args[0]).name == "trivy" and len(args) > 2 and args[1] == "image":
                observed["summary"] = json.loads(
                    (self.scratch / "summary.json").read_text(encoding="utf-8")
                )
                raise SystemExit(98)
            return None

        self.runner.clock = clock
        self.runner.delay_for = abort_on_first_scan
        with self.assertRaises(SystemExit):
            self.run_scan(clock=clock, scan_budget_seconds=500)
        checkpoint = observed["summary"]
        self.assertEqual(validate_summary(checkpoint), checkpoint)
        self.assertEqual(summary_result(checkpoint), "operational")
        for leg in self.branch_entry(checkpoint, "alpha")["legs"]:
            self.assertEqual(leg["outcome"], "operational")
            self.assertEqual(leg["error"], SCAN_INCOMPLETE)

    def test_slow_release_verification_deadline_marks_all_expected_legs(self):
        clock = FakeClock(0.0)
        self.github.clock = clock

        def delay_for(path, query):
            if "/releases/tags/" in path:
                return 1000.0
            return None

        self.github.delay_for = delay_for
        status, summary, _ = self.run_scan(
            clock=clock, scan_budget_seconds=10
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        alpha = self.branch_entry(summary, "alpha")
        self.assertEqual(alpha["error"], SCAN_BUDGET_EXCEEDED)
        self.assertEqual(len(alpha["legs"]), 6)
        for source_id, stage in (
            ("alpha-current", "release"),
            ("alpha-rollback-v1.1.0-alpha.3", "deadline"),
        ):
            for component in COMPONENTS:
                leg = self.leg(summary, source_id, component)
                self.assertEqual(leg["outcome"], "operational")
                self.assertEqual(leg["stage"], stage)
                self.assertEqual(leg["error"], SCAN_BUDGET_EXCEEDED)
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], SCAN_BUDGET_EXCEEDED)
        verification_calls = [
            call
            for call in self.github.request_calls
            if "/releases/tags/" in call["path"]
        ]
        self.assertEqual(len(verification_calls), 1)
        self.assertEqual(verification_calls[0]["timeout"], 10)
        self.assertEqual(self.runner.calls, [])

    def test_slow_release_batch_deadline_preserves_findings_and_marks_branches(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        clock = FakeClock(10.0)
        self.github.clock = clock

        def delay_for(path, query):
            if path == RELEASES_PATH:
                return 2000.0
            return None

        self.github.delay_for = delay_for
        status, summary, _ = self.run_scan(
            clock=clock, scan_budget_seconds=20
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        alpha = self.branch_entry(summary, "alpha")
        self.assertEqual(alpha["error"], SCAN_BUDGET_EXCEEDED)
        self.assertEqual(len(alpha["legs"]), 6)
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["outcome"], "actionable"
        )
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["actionable_count"], 1
        )
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], SCAN_BUDGET_EXCEEDED)
        release_calls = [
            call
            for call in self.github.request_calls
            if call["path"] == RELEASES_PATH
        ]
        self.assertEqual(len(release_calls), 1)
        self.assertEqual(release_calls[0]["timeout"], 20)
        self.assert_bound_calls(self.runner.calls, self.github.request_calls, 20)

    def test_slow_registry_discovery_probe_deadline_marks_branch_operational(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        version = "1.1.0-alpha.7"
        sha = "7" * 40
        self.add_release(version, sha)
        version_tag, pin_tag = self.expose_release(version, sha)
        clock = FakeClock(0.0)

        def delay_for(args):
            if (
                Path(args[0]).name == "crane"
                and len(args) == 3
                and args[1] == "digest"
                and args[2].startswith(IMAGE_BY_COMPONENT["api"] + ":")
                and args[2].rsplit(":", 1)[1] == version_tag
            ):
                return 500.0
            return None

        self.runner.clock = clock
        self.runner.delay_for = delay_for
        status, summary, _ = self.run_scan(
            clock=clock, scan_budget_seconds=50
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        alpha = self.branch_entry(summary, "alpha")
        self.assertEqual(alpha["error"], SCAN_BUDGET_EXCEEDED)
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["outcome"], "actionable"
        )
        probe_calls = [
            call
            for call in self.runner.calls
            if call["name"] == "crane"
            and call["args"][1] == "digest"
            and call["args"][-1] == f"{IMAGE_BY_COMPONENT['api']}:{version_tag}"
        ]
        self.assertEqual(len(probe_calls), 1)
        self.assertEqual(probe_calls[0]["timeout"], 50)
        digest_refs = [
            call["args"][-1]
            for call in self.runner.calls
            if call["name"] == "crane"
            and call["args"][1] == "digest"
        ]
        self.assertFalse(any(ref.endswith(":" + pin_tag) for ref in digest_refs))
        self.assert_bound_calls(self.runner.calls, self.github.request_calls, 50)

    def test_conditional_alias_probe_budget_expiry_marks_unseen_branches(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        clock = FakeClock(0.0)

        def delay_for(args):
            if (
                Path(args[0]).name == "crane"
                and len(args) == 3
                and args[1] == "digest"
                and args[2].endswith(":dev")
            ):
                return 500.0
            return None

        self.runner.clock = clock
        self.runner.delay_for = delay_for
        status, summary, _ = self.run_scan(
            clock=clock, scan_budget_seconds=50
        )

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        alpha = self.branch_entry(summary, "alpha")
        self.assertIsNone(alpha["error"])
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["outcome"], "actionable"
        )
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], SCAN_BUDGET_EXCEEDED)
            self.assertEqual(entry["legs"], [])
        probe_calls = [
            call
            for call in self.runner.calls
            if call["name"] == "crane"
            and call["args"][1] == "digest"
            and call["args"][-1].endswith(":dev")
        ]
        self.assertEqual(len(probe_calls), 1)
        self.assertEqual(probe_calls[0]["timeout"], 50)
        self.assert_bound_calls(self.runner.calls, self.github.request_calls, 50)


class SubprocessTimeoutTests(unittest.TestCase):
    def test_tool_process_group_and_children_are_killed_at_deadline(self):
        runner = SubprocessRunner()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            pid_path = root / "child.pid"
            script = (
                "sleep 5 & echo $! > "
                + shlex.quote(str(pid_path))
                + "; wait"
            )
            started = time.monotonic()
            with self.assertRaises(CommandFailure):
                runner(
                    ["/bin/sh", "-c", script],
                    cwd=root,
                    env={"PATH": "/usr/bin:/bin"},
                    timeout=0.3,
                )
            elapsed = time.monotonic() - started
            self.assertLess(elapsed, 1.5)
            child_pid = int(pid_path.read_text(encoding="utf-8").strip())
            try:
                try:
                    os.kill(child_pid, 0)
                except ProcessLookupError:
                    return
                stat = Path(f"/proc/{child_pid}/stat")
                if stat.exists():
                    state = stat.read_text(encoding="utf-8").rsplit(")", 1)[1].split()[0]
                    if state == "Z":
                        return
                self.fail("child process survived the tool deadline")
            finally:
                try:
                    os.kill(child_pid, signal.SIGKILL)
                except OSError:
                    pass


if __name__ == "__main__":
    unittest.main()
