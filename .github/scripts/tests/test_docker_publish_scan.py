"""Exact-digest secret scan gate and sanitized diagnostics tests."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
import textwrap

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
HELPER_PATH = SCRIPTS_DIR / "docker-publish.py"
SCAN_PATH = SCRIPTS_DIR / "docker_publish_scan.py"


def load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


helper = load_module("docker_publish_scan_helper", HELPER_PATH)
scan = load_module("docker_publish_scan_under_test", SCAN_PATH)

REPOSITORY = "ghcr.io/example/fake-filesystem-for-agents-api"
DIGEST = "sha256:" + "ab" * 32
REFERENCE = f"{REPOSITORY}@{DIGEST}"
OTHER_DIGEST = "sha256:" + "cd" * 32
SECRET_MATCH = "AKIAIOSFODNN7EXAMPLE-do-not-print"
CONFIG_SECRET_MATCH = "AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY-do-not-print"


def make_report(results, artifact=REFERENCE, **overrides):
    payload = {
        "SchemaVersion": 2,
        "CreatedAt": "2026-12-01T00:00:00Z",
        "ArtifactName": artifact,
        "ArtifactType": "container_image",
        "Metadata": {
            "ImageID": "sha256:" + "12" * 32,
            "RepoDigests": [artifact],
            "ImageConfig": {"architecture": "amd64", "os": "linux"},
        },
        "Results": results,
    }
    payload.update(overrides)
    return payload


def secret_report(findings):
    return make_report(
        [
            {
                "Class": "secret",
                "Type": "secret",
                "Secrets": findings,
            }
        ]
    )


def image_config_secret_report(findings):
    return make_report(
        [
            {
                "Target": REFERENCE,
                "Class": "secret",
                "Secrets": findings,
            }
        ]
    )


class SecretReportFile:
    def __init__(self, payload=None):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.path = self.root / "secrets.json"
        if payload is not None:
            if isinstance(payload, bytes):
                self.path.write_bytes(payload)
            elif isinstance(payload, str):
                self.path.write_text(payload, encoding="utf-8")
            else:
                self.path.write_text(json.dumps(payload), encoding="utf-8")

    def cleanup(self):
        self.directory.cleanup()


def evaluate(files, *, secret_exit=0, component="api"):
    return scan.evaluate_secret_scan(
        reference=REFERENCE,
        secret_report_path=str(files.path),
        secret_exit_code=secret_exit,
        component=component,
    )


class TestSecretScanEvaluation(unittest.TestCase):
    def setUp(self):
        self.files = SecretReportFile(secret_report([]))
        self.addCleanup(self.files.cleanup)

    def test_clean_exact_digest_report_passes(self):
        result = evaluate(self.files)
        self.assertFalse(result.failed)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn(REFERENCE, text)
        self.assertIn("linux/amd64", text)
        self.assertIn("scan gate passed", text)

    def test_missing_results_on_clean_report_is_allowed(self):
        payload = make_report([])
        del payload["Results"]
        files = SecretReportFile(payload)
        self.addCleanup(files.cleanup)
        self.assertFalse(evaluate(files).failed)

    def test_vulnerability_only_results_do_not_gate_secret_scan(self):
        payload = make_report(
            [
                {
                    "Class": "os-pkgs",
                    "Vulnerabilities": [
                        {
                            "VulnerabilityID": "CVE-2026-1111",
                            "PkgName": "libfoo",
                            "InstalledVersion": "1.0.0-r0",
                            "Severity": "HIGH",
                            "FixedVersion": "1.0.1-r0",
                        }
                    ],
                }
            ]
        )
        files = SecretReportFile(payload)
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertFalse(result.failed)
        self.assertEqual(result.secret_findings, ())
        text = "\n".join(scan.format_diagnostics(result))
        self.assertNotIn("CVE-2026-1111", text)

    def test_any_secret_finding_blocks_and_never_exposes_match(self):
        findings = [
            {
                "RuleID": "aws-access-key-id",
                "Category": "AWS",
                "Severity": "LOW",
                "Title": "AWS Access Key",
                "StartLine": 4,
                "EndLine": 4,
                "Match": SECRET_MATCH,
            }
        ]
        files = SecretReportFile(secret_report(findings))
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(len(result.secret_findings), 1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret finding", text)
        self.assertIn("aws-access-key-id", text)
        self.assertIn("LOW", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertNotIn("AKIA", text)
        self.assertNotIn("Match", text)
        self.assertNotIn("StartLine", text)

    def test_image_config_secret_blocks_without_exposing_raw_values_or_snippets(self):
        findings = [
            {
                "RuleID": "aws-access-key-id",
                "Category": "AWS",
                "Title": "AWS Access Key ID",
                "Severity": "CRITICAL",
                "StartLine": 34,
                "EndLine": 34,
                "Match": CONFIG_SECRET_MATCH,
                "Code": {"Lines": [{"Number": 34, "Content": CONFIG_SECRET_MATCH}]},
            }
        ]
        files = SecretReportFile(image_config_secret_report(findings))
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(result.operational_failures, ())
        self.assertEqual(len(result.secret_findings), 1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn(REFERENCE, text)
        self.assertIn("secret finding", text)
        self.assertIn("aws-access-key-id", text)
        self.assertIn("CRITICAL", text)
        for forbidden in (
            CONFIG_SECRET_MATCH,
            "AWS_SECRET_ACCESS_KEY",
            "Code",
            "Lines",
            "Match",
            "StartLine",
        ):
            self.assertNotIn(forbidden, text)

    def test_layer_and_image_config_secret_results_are_both_accepted(self):
        payload = make_report(
            [
                {
                    "Target": "/app/settings.env",
                    "Class": "secret",
                    "Secrets": [
                        {
                            "RuleID": "generic-api-key",
                            "Severity": "MEDIUM",
                            "Match": SECRET_MATCH,
                        }
                    ],
                },
                {
                    "Target": REFERENCE,
                    "Class": "secret",
                    "Secrets": [
                        {
                            "RuleID": "aws-access-key-id",
                            "Severity": "CRITICAL",
                            "Match": CONFIG_SECRET_MATCH,
                            "Code": {
                                "Lines": [
                                    {"Number": 34, "Content": CONFIG_SECRET_MATCH}
                                ]
                            },
                        }
                    ],
                },
            ]
        )
        files = SecretReportFile(payload)
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(result.operational_failures, ())
        self.assertEqual(len(result.secret_findings), 2)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("generic-api-key", text)
        self.assertIn("aws-access-key-id", text)
        for forbidden in (SECRET_MATCH, CONFIG_SECRET_MATCH, "Code", "Lines"):
            self.assertNotIn(forbidden, text)


class TestSecretScanIdentityAndValidation(unittest.TestCase):
    def assert_invalid_report(self, secret_payload=None, **kwargs):
        if secret_payload is None:
            secret_payload = secret_report([])
        files = SecretReportFile(secret_payload)
        self.addCleanup(files.cleanup)
        result = evaluate(files, **kwargs)
        self.assertTrue(result.failed)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("operational or incomplete scan failure", text)
        return result, text

    def test_wrong_artifact_name_and_digest_are_rejected(self):
        _, text = self.assert_invalid_report(
            make_report([], artifact=f"{REPOSITORY}@{OTHER_DIGEST}")
        )
        self.assertIn("exact published digest reference", text)
        _, text = self.assert_invalid_report(
            make_report([], artifact="ghcr.io/example/other@sha256:" + "ab" * 32)
        )
        self.assertIn("exact published digest reference", text)

    def test_foreign_digest_in_metadata_is_rejected(self):
        payload = secret_report([])
        payload["Metadata"]["RepoDigests"] = [REFERENCE, f"{REPOSITORY}@{OTHER_DIGEST}"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("foreign digest", text)

    def test_missing_or_wrong_platform_identity_is_rejected(self):
        for field, value in (("architecture", "arm64"), ("os", "windows")):
            with self.subTest(field=field):
                payload = secret_report([])
                payload["Metadata"]["ImageConfig"][field] = value
                _, text = self.assert_invalid_report(payload)
                self.assertIn("platform", text)

    def test_missing_metadata_or_image_id_is_rejected(self):
        payload = secret_report([])
        del payload["Metadata"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("identity metadata", text)
        payload = secret_report([])
        del payload["Metadata"]["ImageID"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("ImageID", text)

    def test_schema_type_and_malformed_report_rejected(self):
        cases = [
            make_report([], SchemaVersion=1),
            make_report([], ArtifactType="filesystem"),
            make_report([], Results="not-a-list"),
            make_report(["not-a-result"]),
        ]
        for payload in cases:
            with self.subTest(payload=payload):
                _, text = self.assert_invalid_report(payload)
                self.assertIn("secret scan failed", text)

    def test_malformed_secret_report_rejected(self):
        cases = (
            make_report([{"Class": "secret", "Secrets": "not-a-list"}]),
            make_report([{"Class": "secret", "Secrets": [{"Match": SECRET_MATCH}]}]),
            make_report([{"Class": "secret", "Secrets": ["not-a-secret"]}]),
            make_report([{"Class": "secret", "Secrets": [{"RuleID": "x", "Severity": "HUGE"}]}]),
        )
        for payload in cases:
            with self.subTest(payload=payload):
                _, text = self.assert_invalid_report(secret_payload=payload)
                self.assertIn("secret scan failed", text)
                self.assertNotIn(SECRET_MATCH, text)

    def test_invalid_expected_reference_platform_or_exit_code_raises(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = Path(tmp) / "s.json"
            secret.write_text(json.dumps(secret_report([])), encoding="utf-8")
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_secret_scan(
                    reference="not-a-reference",
                    secret_report_path=str(secret),
                    secret_exit_code=0,
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_secret_scan(
                    reference=REFERENCE,
                    secret_report_path=str(secret),
                    secret_exit_code=0,
                    platform="linux/arm64",
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_secret_scan(
                    reference=REFERENCE,
                    secret_report_path=str(secret),
                    secret_exit_code=-1,
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_secret_scan(
                    reference=REFERENCE,
                    secret_report_path=str(secret),
                    secret_exit_code=True,
                )


class TestOperationalFailures(unittest.TestCase):
    def test_nonzero_exit_code_is_distinct_operational_failure(self):
        files = SecretReportFile(secret_report([]))
        self.addCleanup(files.cleanup)
        result = evaluate(files, secret_exit=2)
        self.assertTrue(result.failed)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret scan command failed with exit status 2", text)
        self.assertNotIn("secret finding rule=", text)

    def test_missing_empty_and_malformed_reports_fail_closed(self):
        for payload in (None, "", "{broken"):
            with self.subTest(payload=payload):
                files = SecretReportFile(payload)
                if payload is None and files.path.exists():
                    files.path.unlink()
                self.addCleanup(files.cleanup)
                result = evaluate(files)
                self.assertTrue(result.failed)
                self.assertTrue(
                    any("secret scan failed" in item for item in result.operational_failures)
                )

    def test_nonzero_exit_does_not_hide_secret_finding(self):
        files = SecretReportFile(
            secret_report(
                [
                    {
                        "RuleID": "generic-api-key",
                        "Severity": "MEDIUM",
                        "Match": SECRET_MATCH,
                    }
                ]
            )
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files, secret_exit=2)
        self.assertTrue(result.failed)
        self.assertTrue(result.operational_failures)
        self.assertEqual(len(result.secret_findings), 1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret scan command failed", text)
        self.assertIn("generic-api-key", text)
        self.assertNotIn(SECRET_MATCH, text)

    def test_invalid_utf8_secret_report_preserves_sanitized_diagnostics(self):
        invalid = (
            b'{"SchemaVersion": 2, "ArtifactName": "'
            + REFERENCE.encode("utf-8")
            + b'", "Results": [], "secret": "'
            + CONFIG_SECRET_MATCH.encode("utf-8")
            + b'\x80\xff"}'
        )
        files = SecretReportFile(invalid)
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(result.secret_findings, ())
        self.assertEqual(len(result.operational_failures), 1)
        self.assertIn("secret scan failed", result.operational_failures[0])
        self.assertIn("UTF-8", result.operational_failures[0])
        lines = scan.format_diagnostics(result)
        for line in lines:
            self.assertIn(f"target={REFERENCE}", line)
            self.assertIn("platform=linux/amd64", line)
            self.assertIn("component=api", line)
        text = "\n".join(lines)
        self.assertIn("operational or incomplete scan failure", text)
        self.assertNotIn(CONFIG_SECRET_MATCH, text)
        self.assertNotIn("\\x80", text)


class TestOperationalLogCauses(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.secret_report = self.root / "secrets.json"
        self.secret_log = self.root / "secrets.log"
        self.secret_report.write_text(json.dumps(secret_report([])), encoding="utf-8")
        self.secret_log.write_text("", encoding="utf-8")

    def evaluate(
        self,
        *,
        secret_log="",
        secret_exit=1,
        secret_log_path=None,
    ):
        self.secret_log.write_text(secret_log, encoding="utf-8")
        return scan.evaluate_secret_scan(
            reference=REFERENCE,
            secret_report_path=str(self.secret_report),
            secret_exit_code=secret_exit,
            component="api",
            secret_log_path=str(secret_log_path or self.secret_log),
        )

    def test_classes_classify_db_registry_config_and_unknown_causes(self):
        cases = (
            (
                "FATAL failed to download vulnerability DB: blob download failed",
                "DB download/cache failure",
            ),
            ("Error: UNAUTHORIZED: authentication required", "registry credentials failure"),
            (
                "DENIED: requested access to the resource is denied",
                "registry access failure",
            ),
            ("MANIFEST_UNKNOWN: manifest unknown", "registry missing artifact"),
            ("dial tcp: lookup ghcr.io: no such host", "registry network failure"),
            ("context deadline exceeded", "network timeout"),
            (
                "FATAL failed to write output: open /tmp/report.json: no such file or directory",
                "output/error configuration failure",
            ),
            ("FATAL unknown flag: --bogus", "output/error configuration failure"),
            (
                "unexpected scanner collapse without a known category",
                "unknown scanner failure",
            ),
        )
        for log_text, expected in cases:
            with self.subTest(log_text=log_text):
                result = self.evaluate(secret_log=log_text, secret_exit=1)
                text = "\n".join(scan.format_diagnostics(result))
                self.assertIn(expected, text)
                self.assertIn(REFERENCE, text)
                self.assertIn("linux/amd64", text)
                self.assertIn("component=api", text)
                self.assertIn("secret scan command failed with exit status 1", text)
                self.assertNotEqual(result.operational_failures, ())
                self.assertEqual(result.secret_findings, ())
        result = self.evaluate(secret_log="unexpected scanner collapse")
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("troubleshooting", text)
        self.assertLess(max(len(line) for line in text.splitlines()), 600)

    def test_secret_scan_operational_cause_is_sanitized(self):
        secret_log = (
            f"FATAL failed to write output: {CONFIG_SECRET_MATCH}\n"
            "\x1b[31mraw scanner line with AKIAIOSFODNN7EXAMPLE\x1b[0m\n"
            "raw report body {\"Match\":\"" + SECRET_MATCH + "\"}\n"
        )
        result = self.evaluate(secret_log=secret_log, secret_exit=1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret scan command failed with exit status 1", text)
        self.assertIn("output/error configuration failure", text)
        self.assertEqual(len(result.operational_failures), 1)
        for line in scan.format_diagnostics(result):
            self.assertIn(REFERENCE, line)
            self.assertIn("linux/amd64", line)
            self.assertIn("component=api", line)
        for forbidden in (
            SECRET_MATCH,
            CONFIG_SECRET_MATCH,
            "AKIAIOSFODNN7EXAMPLE",
            "raw scanner line",
            "raw report body",
            "\x1b",
            "report.json",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, text)

    def test_adversarial_report_values_are_not_echoed_in_identity_failures(self):
        payload = make_report(
            [],
            artifact=f"{REFERENCE}-{SECRET_MATCH}-AKIAIOSFODNN7EXAMPLE",
        )
        self.secret_report.write_text(json.dumps(payload), encoding="utf-8")
        result = self.evaluate(secret_log="", secret_exit=0)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("exact published digest reference", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertNotIn("AKIAIOSFODNN7EXAMPLE", text)
        malformed = make_report(
            [
                {
                    "Class": "secret",
                    "Secrets": [
                        {
                            "RuleID": SECRET_MATCH,
                            "Severity": "LOW",
                        }
                    ],
                }
            ]
        )
        self.secret_report.write_text(json.dumps(malformed), encoding="utf-8")
        result = self.evaluate(secret_log="", secret_exit=0)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret finding", text)
        self.assertIn("redacted-rule-id", text)
        self.assertNotIn(SECRET_MATCH, text)

    def test_missing_unreadable_and_empty_logs_are_sanitized_and_bounded(self):
        missing = self.root / f"missing-{SECRET_MATCH}.log"
        result = self.evaluate(
            secret_log="",
            secret_exit=1,
            secret_log_path=missing,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("output/error configuration failure", text)
        self.assertIn("scanner log is missing or unreadable", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertNotIn(str(missing), text)
        empty = self.evaluate(secret_log="", secret_exit=1)
        text = "\n".join(scan.format_diagnostics(empty))
        self.assertIn("unknown scanner failure", text)
        self.assertIn("troubleshooting", text)
        huge = self.evaluate(
            secret_log=("adversarial " + SECRET_MATCH + "\n") * 20000,
        )
        text = "\n".join(scan.format_diagnostics(huge))
        self.assertIn("unknown scanner failure", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertLess(max(len(line) for line in text.splitlines()), 600)

    def test_realistic_mixed_trivy_log_reports_credentials(self):
        log_text = "\n".join(
            (
                "2026-12-24T10:00:00.000000000Z INFO [vulndb] Need to update DB",
                "2026-12-24T10:00:00.000000000Z INFO [vulndb] Downloading vulnerability DB...",
                '2026-12-24T10:00:00.000000000Z INFO [vulndb] Downloading artifact... repo="ghcr.io/aquasecurity/trivy-db:2"',
                "2026-12-24T10:00:00.100000000Z 44.78 MiB / 87.19 MiB [-------->] 51.36% ? p/s",
                '2026-12-24T10:00:01.000000000Z INFO [vulndb] Artifact successfully downloaded repo="ghcr.io/aquasecurity/trivy-db:2"',
                "2026-12-24T10:00:01.000000000Z INFO [vuln] Vulnerability scanning is enabled",
                "2026-12-24T10:00:01.000000000Z INFO [secret] Secret scanning is enabled",
                "2026-12-24T10:00:01.000000000Z INFO [image] Detected OS: alpine",
                "2026-12-24T10:00:02.000000000Z WARN [image] Registry token refresh requested",
                f"2026-12-24T10:00:02.000000000Z FATAL [image] image scan error: scan failed: failed analysis: failed to download image: GET https://ghcr.io/v2/example: UNAUTHORIZED: authentication required {SECRET_MATCH}",
            )
        ) + "\n"
        result = self.evaluate(secret_log=log_text, secret_exit=1)
        self.assertEqual(len(result.operational_failures), 1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret scan command failed with exit status 1", text)
        self.assertIn("registry credentials failure", text)
        self.assertNotIn("DB download/cache failure", text)
        self.assertIn(REFERENCE, text)
        self.assertIn("linux/amd64", text)
        self.assertIn("component=api", text)
        for forbidden in (
            SECRET_MATCH,
            "UNAUTHORIZED",
            "FATAL",
            "vulndb",
            "Artifact successfully downloaded",
            "Downloading vulnerability DB",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, text)

    def test_info_only_db_success_log_is_unknown_without_guessing(self):
        log_text = "\n".join(
            (
                "2026-12-24T10:00:00.000000000Z INFO [vulndb] Downloading vulnerability DB...",
                '2026-12-24T10:00:01.000000000Z INFO [vulndb] Artifact successfully downloaded repo="ghcr.io/aquasecurity/trivy-db:2"',
                "2026-12-24T10:00:01.000000000Z INFO [vuln] Vulnerability scanning is enabled",
            )
        ) + "\n"
        result = self.evaluate(secret_log=log_text, secret_exit=1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("unknown scanner failure", text)
        self.assertIn("troubleshooting", text)
        self.assertNotIn("DB download/cache failure", text)
        self.assertNotIn("registry credentials failure", text)

    def test_clean_scan_ignores_log_noise_and_report_failure_reports_cause(self):
        result = self.evaluate(
            secret_log="failed to download vulnerability DB",
            secret_exit=0,
        )
        self.assertFalse(result.failed)
        self.assertEqual(result.operational_failures, ())
        self.secret_report.unlink()
        result = self.evaluate(
            secret_log="FATAL failed to write output: permission denied",
            secret_exit=0,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertTrue(result.failed)
        self.assertIn("secret scan failed", text)
        self.assertIn("output/error configuration failure", text)

    def test_cli_passes_log_paths_and_prints_sanitized_causes(self):
        secret_log = self.root / "cli-secret.log"
        secret_log.write_text(
            f"FATAL failed to write output: {CONFIG_SECRET_MATCH}\n",
            encoding="utf-8",
        )
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(
                [
                    "evaluate-secret-scan",
                    "--reference", REFERENCE,
                    "--component", "api",
                    "--platform", "linux/amd64",
                    "--secret-report", str(self.secret_report),
                    "--secret-exit", "1",
                    "--secret-log", str(secret_log),
                ]
            )
        self.assertEqual(code, 1)
        combined = stderr.getvalue() + stdout.getvalue()
        self.assertIn("output/error configuration failure", combined)
        self.assertIn(REFERENCE, combined)
        self.assertIn("linux/amd64", combined)
        for forbidden in (SECRET_MATCH, CONFIG_SECRET_MATCH, "cli-secret.log"):
            self.assertNotIn(forbidden, combined)


class TestEvaluateSecretScanCli(unittest.TestCase):
    def run_cli(self, argv):
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(argv)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_clean_cli_passes_and_prints_sanitized_target(self):
        files = SecretReportFile(secret_report([]))
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-secret-scan",
                "--reference", REFERENCE,
                "--component", "api",
                "--platform", "linux/amd64",
                "--secret-report", str(files.path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 0, stderr)
        self.assertIn("scan gate passed", stdout)
        self.assertIn(REFERENCE, stdout)
        self.assertEqual(stderr, "")

    def test_failure_cli_exits_nonzero_and_never_prints_secret_match(self):
        files = SecretReportFile(
            secret_report(
                [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "HIGH",
                        "Match": SECRET_MATCH,
                    }
                ]
            )
        )
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-secret-scan",
                "--reference", REFERENCE,
                "--component", "api",
                "--secret-report", str(files.path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 1)
        self.assertIn("::error::", stderr)
        self.assertIn("aws-access-key-id", stderr)
        self.assertNotIn(SECRET_MATCH, stderr)
        self.assertNotIn(SECRET_MATCH, stdout)
        self.assertNotIn("Match", stderr)

    def test_cli_image_config_secret_fails_without_raw_values_or_snippets(self):
        files = SecretReportFile(
            image_config_secret_report(
                [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "CRITICAL",
                        "Match": CONFIG_SECRET_MATCH,
                        "Code": {"Lines": [{"Number": 34, "Content": CONFIG_SECRET_MATCH}]},
                    }
                ]
            )
        )
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-secret-scan",
                "--reference", REFERENCE,
                "--component", "api",
                "--secret-report", str(files.path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 1)
        self.assertIn("::error::", stderr)
        self.assertIn("aws-access-key-id", stderr)
        self.assertNotIn("operational", stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, stdout)
        self.assertNotIn("Code", stderr)
        self.assertNotIn("Lines", stderr)

    def test_cli_invalid_reference_fails_cleanly(self):
        files = SecretReportFile(secret_report([]))
        self.addCleanup(files.cleanup)
        code, _, stderr = self.run_cli(
            [
                "evaluate-secret-scan",
                "--reference", "invalid",
                "--secret-report", str(files.path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 1)
        self.assertIn("error:", stderr)

    def test_cli_rejects_vulnerability_and_disposition_flags(self):
        files = SecretReportFile(secret_report([]))
        self.addCleanup(files.cleanup)
        base = [
            "evaluate-secret-scan",
            "--reference", REFERENCE,
            "--secret-report", str(files.path),
            "--secret-exit", "0",
        ]
        for flag in (
            "--vuln-report",
            "--vuln-exit",
            "--vuln-log",
            "--triage",
            "--disposition",
        ):
            with self.subTest(flag=flag):
                stderr = io.StringIO()
                with contextlib.redirect_stderr(stderr):
                    with self.assertRaises(SystemExit) as raised:
                        helper.main([*base, flag, "unused"])
                self.assertEqual(raised.exception.code, 2)
                self.assertIn("unrecognized arguments", stderr.getvalue())

    def test_cli_rejects_legacy_evaluate_scans_command(self):
        files = SecretReportFile(secret_report([]))
        self.addCleanup(files.cleanup)
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            with self.assertRaises(SystemExit) as raised:
                helper.main(
                    [
                        "evaluate-scans",
                        "--reference", REFERENCE,
                        "--secret-report", str(files.path),
                        "--secret-exit", "0",
                    ]
                )
        self.assertEqual(raised.exception.code, 2)
        self.assertIn("invalid choice", stderr.getvalue())


class TestWorkflowScanStepBehavior(unittest.TestCase):
    """Run the real scan shell step against a stub scanner with deterministic fixtures."""

    @classmethod
    def setUpClass(cls):
        workflow = (SCRIPTS_DIR.parent.parent / ".github" / "workflows" / "docker-publish-privileged.yml").read_text(encoding="utf-8")
        step = workflow.split(
            "      - name: Scan exact pushed digest for secrets in image layers and config\n", 1
        )[1].split("\n      - name:", 1)[0]
        raw = step.split("        run: |\n", 1)[1]
        lines = raw.splitlines()
        cls.script = textwrap.dedent(
            "\n".join(line[10:] if line.startswith("          ") else line for line in lines)
        )

    def _run_with_stub(
        self,
        secret_result_payload,
        *,
        secret_exit=0,
        secret_stderr="",
    ):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        workspace = root / "workspace"
        workspace.mkdir()
        (workspace / ".trusted-automation").symlink_to(SCRIPTS_DIR.parent.parent)
        scratch = root / "scan"
        (scratch / "bin").mkdir(parents=True)
        (scratch / "cache").mkdir()
        (scratch / "reports").mkdir()
        (scratch / "logs").mkdir()
        (scratch / "tmp").mkdir()
        calls = root / "trivy-calls.jsonl"
        stub = scratch / "bin" / "trivy"
        stub.write_text(
            "#!/usr/bin/env python3\n"
            "import json, os, sys\n"
            f"CALLS = {str(calls)!r}\n"
            "with open(CALLS, 'a', encoding='utf-8') as handle:\n"
            "    handle.write(json.dumps(sys.argv[1:]) + '\\n')\n"
            "args = sys.argv[1:]\n"
            "output = args[args.index('--output') + 1]\n"
            "reference = args[-1]\n"
            "payload = {\n"
            "    'SchemaVersion': 2,\n"
            "    'ArtifactName': reference,\n"
            "    'ArtifactType': 'container_image',\n"
            "    'Metadata': {\n"
            "        'ImageID': 'sha256:' + '12' * 32,\n"
            "        'RepoDigests': [reference],\n"
            "        'ImageConfig': {'architecture': 'amd64', 'os': 'linux'},\n"
            "    },\n"
            f"    'Results': {secret_result_payload!r},\n"
            "}\n"
            f"SECRET_EXIT = {secret_exit!r}\n"
            f"SECRET_STDERR = {secret_stderr!r}\n"
            "if SECRET_EXIT:\n"
            "    sys.stderr.write(SECRET_STDERR)\n"
            "    sys.exit(SECRET_EXIT)\n"
            "with open(output, 'w', encoding='utf-8') as handle:\n"
            "    json.dump(payload, handle)\n",
            encoding="utf-8",
        )
        stub.chmod(stub.stat().st_mode | stat.S_IEXEC)
        environment = {
            "GITHUB_WORKSPACE": str(workspace),
            "HOME": str(root),
            "PYTHONDONTWRITEBYTECODE": "1",
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "COMPONENT": "api",
            "REFERENCE": REFERENCE,
            "TRIVY_USERNAME": "actor",
            "TRIVY_PASSWORD": "token",
            "TRIVY_SCRATCH": str(scratch),
            "TRIVY_CACHE_DIR": str(scratch / "cache"),
            "TRIVY_BIN": str(scratch / "bin"),
        }
        result = subprocess.run(
            ["bash", "-c", self.script],
            capture_output=True,
            text=True,
            env=environment,
            check=False,
        )
        return result, calls, scratch

    def test_secret_scan_uses_exact_secrets_only_invocation_and_blocks_config_secret(self):
        secret_results = image_config_secret_report(
            [
                {
                    "RuleID": "aws-access-key-id",
                    "Severity": "CRITICAL",
                    "Match": CONFIG_SECRET_MATCH,
                    "Code": {"Lines": [{"Number": 34, "Content": CONFIG_SECRET_MATCH}]},
                }
            ]
        )["Results"]
        result, calls, scratch = self._run_with_stub(secret_results)
        self.assertEqual(result.returncode, 1, result.stderr)
        invocations = [
            json.loads(line)
            for line in calls.read_text(encoding="utf-8").strip().splitlines()
        ]
        self.assertEqual(
            invocations,
            [
                [
                    "image",
                    "--cache-dir", str(scratch / "cache"),
                    "--image-src", "remote",
                    "--platform", "linux/amd64",
                    "--ignorefile", "/dev/null",
                    "--scanners", "secret",
                    "--image-config-scanners", "secret",
                    "--severity", "UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL",
                    "--exit-code", "0",
                    "--format", "json",
                    "--output", str(scratch / "reports" / "secrets.json"),
                    REFERENCE,
                ]
            ],
        )
        for forbidden in (
            "--scanners vuln",
            "--pkg-types",
            "--ignore-unfixed",
            "vulnerabilities",
            "vuln_status",
            "vuln_report",
            "vuln_log",
            "--vuln-",
            "triage",
            "disposition",
            "evaluate-scans",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, self.script)
        self.assertIn("secret finding", result.stderr)
        self.assertIn("aws-access-key-id", result.stderr)
        self.assertNotIn("operational", result.stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, result.stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, result.stdout)
        self.assertNotIn("Code", result.stderr)
        self.assertNotIn("Lines", result.stderr)
        self.assertFalse((scratch / "reports" / "secrets.json").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())
        self.assertEqual(list(scratch.rglob("*vuln*")), [])

    def test_secret_scan_uses_exact_secrets_only_invocation_and_blocks_layer_secret(self):
        layer_match = "AKIAIOSFODNN7EXAMPLE-layer-canary-do-not-print"
        layer_code = "synthetic-layer-code-canary-do-not-print"
        layer_results = [
            {
                "Target": "/app/settings.env",
                "Class": "secret",
                "Secrets": [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "HIGH",
                        "Match": layer_match,
                        "Code": {
                            "Lines": [{"Number": 12, "Content": layer_code}]
                        },
                    }
                ],
            }
        ]
        result, calls, scratch = self._run_with_stub(layer_results)
        self.assertEqual(result.returncode, 1, result.stderr)
        invocations = [
            json.loads(line)
            for line in calls.read_text(encoding="utf-8").strip().splitlines()
        ]
        self.assertEqual(
            invocations,
            [
                [
                    "image",
                    "--cache-dir", str(scratch / "cache"),
                    "--image-src", "remote",
                    "--platform", "linux/amd64",
                    "--ignorefile", "/dev/null",
                    "--scanners", "secret",
                    "--image-config-scanners", "secret",
                    "--severity", "UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL",
                    "--exit-code", "0",
                    "--format", "json",
                    "--output", str(scratch / "reports" / "secrets.json"),
                    REFERENCE,
                ]
            ],
        )
        combined = result.stderr + result.stdout
        for expected in (
            "::error::",
            REFERENCE,
            "linux/amd64",
            "component=api",
            "secret finding",
            "aws-access-key-id",
            "HIGH",
            "scan gate failed",
        ):
            with self.subTest(expected=expected):
                self.assertIn(expected, result.stderr)
        self.assertNotIn("operational", result.stderr)
        self.assertNotIn("scan gate passed", combined)
        for forbidden in (
            layer_match,
            layer_code,
            "AKIA",
            "Match",
            "Code",
            "Lines",
            "StartLine",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, combined)
        self.assertFalse((scratch / "reports" / "secrets.json").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())
        self.assertEqual(list(scratch.rglob("*vuln*")), [])

    def test_clean_secret_scan_passes_and_removes_scratch_outputs(self):
        result, calls, scratch = self._run_with_stub([])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(
            len(calls.read_text(encoding="utf-8").strip().splitlines()), 1
        )
        self.assertIn("scan gate passed", result.stdout)
        self.assertIn(REFERENCE, result.stdout)
        self.assertIn("linux/amd64", result.stdout)
        self.assertFalse((scratch / "reports" / "secrets.json").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())

    def test_operational_log_reports_sanitized_cause(self):
        result, calls, scratch = self._run_with_stub(
            [],
            secret_exit=1,
            secret_stderr=(
                f"UNAUTHORIZED: authentication required {CONFIG_SECRET_MATCH}\n"
            ),
        )
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual(
            len(calls.read_text(encoding="utf-8").strip().splitlines()), 1
        )
        combined = result.stderr + result.stdout
        self.assertIn("registry credentials failure", combined)
        self.assertIn(REFERENCE, combined)
        self.assertIn("linux/amd64", combined)
        self.assertIn("component=api", combined)
        for forbidden in (
            SECRET_MATCH,
            CONFIG_SECRET_MATCH,
            "UNAUTHORIZED",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, combined)
        self.assertFalse((scratch / "reports" / "secrets.json").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())
        self.assertEqual(list(scratch.rglob("*vuln*")), [])


if __name__ == "__main__":
    unittest.main()
