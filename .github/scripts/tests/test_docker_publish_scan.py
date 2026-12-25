"""Exact-digest scan gate and sanitized diagnostics tests."""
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


def vulnerability(
    vulnerability_id="CVE-2026-0001",
    package="libfoo",
    installed="1.0.0-r0",
    severity="HIGH",
    fixed="1.0.1-r0",
):
    payload = {
        "VulnerabilityID": vulnerability_id,
        "PkgName": package,
        "InstalledVersion": installed,
        "Severity": severity,
    }
    if fixed is not None:
        payload["FixedVersion"] = fixed
    return payload


def vuln_report(results):
    return make_report(results)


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


class ReportFiles:
    def __init__(self, vuln_payload=None, secret_payload=None):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.vuln_path = self.root / "vulnerabilities.json"
        self.secret_path = self.root / "secrets.json"
        if vuln_payload is not None:
            if isinstance(vuln_payload, bytes):
                self.vuln_path.write_bytes(vuln_payload)
            elif isinstance(vuln_payload, str):
                self.vuln_path.write_text(vuln_payload, encoding="utf-8")
            else:
                self.vuln_path.write_text(json.dumps(vuln_payload), encoding="utf-8")
        if secret_payload is not None:
            if isinstance(secret_payload, bytes):
                self.secret_path.write_bytes(secret_payload)
            elif isinstance(secret_payload, str):
                self.secret_path.write_text(secret_payload, encoding="utf-8")
            else:
                self.secret_path.write_text(json.dumps(secret_payload), encoding="utf-8")

    def cleanup(self):
        self.directory.cleanup()


def evaluate(files, *, vuln_exit=0, secret_exit=0, component="api"):
    return scan.evaluate_scan_gate(
        reference=REFERENCE,
        vuln_report_path=str(files.vuln_path),
        secret_report_path=str(files.secret_path),
        vuln_exit_code=vuln_exit,
        secret_exit_code=secret_exit,
        component=component,
    )


class TestScanGateEvaluation(unittest.TestCase):
    def setUp(self):
        self.files = ReportFiles(
            vuln_report([]),
            secret_report([]),
        )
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
        files = ReportFiles(payload, secret_report([]))
        self.addCleanup(files.cleanup)
        self.assertFalse(evaluate(files).failed)

    def test_fixable_high_and_critical_are_sanitized_blockers(self):
        blocking = [
            vulnerability("CVE-2026-1111", "libfoo", "1.0.0-r0", "HIGH", "1.0.1-r0"),
            vulnerability("CVE-2026-2222", "libbar", "2.0.0-r0", "CRITICAL", "2.0.1-r0"),
        ]
        files = ReportFiles(
            vuln_report([{"Class": "os-pkgs", "Vulnerabilities": blocking}]),
            secret_report([]),
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(len(result.vulnerability_findings), 2)
        text = "\n".join(scan.format_diagnostics(result))
        for token in (
            "CVE-2026-1111",
            "libfoo",
            "1.0.0-r0",
            "HIGH",
            "1.0.1-r0",
            "CVE-2026-2222",
            "libbar",
            "2.0.0-r0",
            "CRITICAL",
            "2.0.1-r0",
            REFERENCE,
            "linux/amd64",
            "component=api",
        ):
            self.assertIn(token, text)
        self.assertIn("scan gate failed", text)

    def test_unfixed_nonblocking_and_lower_severities_are_not_reported_as_cause(self):
        results = [
            {
                "Class": "os-pkgs",
                "Vulnerabilities": [
                    vulnerability("CVE-UNFIXED-HIGH", "ignored-high", "1.0", "HIGH", None),
                    vulnerability("CVE-LOW", "low-pkg", "1.0", "LOW", "1.1"),
                    vulnerability("CVE-MEDIUM", "medium-pkg", "1.0", "MEDIUM", "1.1"),
                ],
            }
        ]
        files = ReportFiles(vuln_report(results), secret_report([]))
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertFalse(result.failed)
        text = "\n".join(scan.format_diagnostics(result))
        for token in ("CVE-UNFIXED-HIGH", "ignored-high", "CVE-LOW", "medium-pkg"):
            self.assertNotIn(token, text)

    def test_mixed_vulnerabilities_only_lists_fixable_blockers(self):
        results = [
            {
                "Class": "os-pkgs",
                "Vulnerabilities": [
                    vulnerability("CVE-FIXABLE", "fixed-pkg", "1.0", "HIGH", "1.1"),
                    vulnerability("CVE-UNFIXED", "unfixed-pkg", "1.0", "CRITICAL", None),
                    vulnerability("CVE-LOW", "low-pkg", "1.0", "LOW", "1.1"),
                ],
            }
        ]
        files = ReportFiles(vuln_report(results), secret_report([]))
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("CVE-FIXABLE", text)
        self.assertIn("fixed-pkg", text)
        self.assertNotIn("CVE-UNFIXED", text)
        self.assertNotIn("unfixed-pkg", text)
        self.assertNotIn("CVE-LOW", text)
        self.assertNotIn("low-pkg", text)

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
        files = ReportFiles(vuln_report([]), secret_report(findings))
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
        files = ReportFiles(vuln_report([]), image_config_secret_report(findings))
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
        files = ReportFiles(vuln_report([]), payload)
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

    def test_vulnerability_and_secret_findings_both_reported(self):
        files = ReportFiles(
            vuln_report(
                [{"Class": "os-pkgs", "Vulnerabilities": [vulnerability()]}]
            ),
            secret_report([{"RuleID": "private-key", "Severity": "HIGH", "Match": SECRET_MATCH}]),
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("CVE-2026-0001", text)
        self.assertIn("private-key", text)
        self.assertNotIn(SECRET_MATCH, text)


class TestScanIdentityAndValidation(unittest.TestCase):
    def assert_invalid_report(self, vuln_payload=None, secret_payload=None, **kwargs):
        if vuln_payload is None:
            vuln_payload = vuln_report([])
        if secret_payload is None:
            secret_payload = secret_report([])
        files = ReportFiles(vuln_payload, secret_payload)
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
        payload = vuln_report([])
        payload["Metadata"]["RepoDigests"] = [REFERENCE, f"{REPOSITORY}@{OTHER_DIGEST}"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("foreign digest", text)

    def test_missing_or_wrong_platform_identity_is_rejected(self):
        for field, value in (("architecture", "arm64"), ("os", "windows")):
            with self.subTest(field=field):
                payload = vuln_report([])
                payload["Metadata"]["ImageConfig"][field] = value
                _, text = self.assert_invalid_report(payload)
                self.assertIn("platform", text)

    def test_missing_metadata_or_image_id_is_rejected(self):
        payload = vuln_report([])
        del payload["Metadata"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("identity metadata", text)
        payload = vuln_report([])
        del payload["Metadata"]["ImageID"]
        _, text = self.assert_invalid_report(payload)
        self.assertIn("ImageID", text)

    def test_schema_type_and_malformed_report_rejected(self):
        cases = [
            make_report([], SchemaVersion=1),
            make_report([], ArtifactType="filesystem"),
            make_report([], Results="not-a-list"),
            make_report([{"Class": "os-pkgs", "Vulnerabilities": "not-a-list"}]),
            make_report([{"Class": "os-pkgs", "Vulnerabilities": [{"Severity": "HIGH"}]}]),
            make_report(
                [
                    {
                        "Class": "os-pkgs",
                        "Vulnerabilities": [vulnerability(fixed=["1.0"])],
                    }
                ]
            ),
            make_report(
                [
                    {
                        "Class": "os-pkgs",
                        "Vulnerabilities": [vulnerability(severity="HUGE")],
                    }
                ]
            ),
        ]
        for payload in cases:
            with self.subTest(payload=payload):
                _, text = self.assert_invalid_report(payload)
                self.assertIn("vulnerability scan failed", text)

    def test_malformed_secret_report_rejected(self):
        for secrets in (
            "not-a-list",
            [{"Match": SECRET_MATCH}],
            [{"RuleID": "x", "Severity": "HUGE"}],
        ):
            with self.subTest(secrets=secrets):
                payload = make_report([{"Class": "secret", "Secrets": secrets}])
                _, text = self.assert_invalid_report(secret_payload=payload)
                self.assertIn("secret scan failed", text)
                self.assertNotIn(SECRET_MATCH, text)

    def test_invalid_expected_reference_platform_or_exit_code_raises(self):
        with tempfile.TemporaryDirectory() as tmp:
            vuln = Path(tmp) / "v.json"
            secret = Path(tmp) / "s.json"
            vuln.write_text(json.dumps(vuln_report([])), encoding="utf-8")
            secret.write_text(json.dumps(secret_report([])), encoding="utf-8")
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_scan_gate(
                    reference="not-a-reference",
                    vuln_report_path=str(vuln),
                    secret_report_path=str(secret),
                    vuln_exit_code=0,
                    secret_exit_code=0,
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_scan_gate(
                    reference=REFERENCE,
                    vuln_report_path=str(vuln),
                    secret_report_path=str(secret),
                    vuln_exit_code=0,
                    secret_exit_code=0,
                    platform="linux/arm64",
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_scan_gate(
                    reference=REFERENCE,
                    vuln_report_path=str(vuln),
                    secret_report_path=str(secret),
                    vuln_exit_code=-1,
                    secret_exit_code=0,
                )
            with self.assertRaises(scan.ScanValidationError):
                scan.evaluate_scan_gate(
                    reference=REFERENCE,
                    vuln_report_path=str(vuln),
                    secret_report_path=str(secret),
                    vuln_exit_code=True,
                    secret_exit_code=0,
                )


class TestOperationalFailures(unittest.TestCase):
    def test_nonzero_exit_code_is_distinct_operational_failure(self):
        files = ReportFiles(vuln_report([]), secret_report([]))
        self.addCleanup(files.cleanup)
        result = evaluate(files, vuln_exit=2)
        self.assertTrue(result.failed)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("vulnerability scan command failed with exit status 2", text)
        self.assertNotIn("blocking fixable", text)
        self.assertNotIn("secret finding rule=", text)

    def test_missing_empty_and_malformed_reports_fail_closed(self):
        for payload in (None, "", "{broken"):
            with self.subTest(payload=payload):
                files = ReportFiles(
                    payload if payload is not None else None,
                    secret_report([]),
                )
                if payload is None and files.vuln_path.exists():
                    files.vuln_path.unlink()
                self.addCleanup(files.cleanup)
                result = evaluate(files)
                self.assertTrue(result.failed)
                self.assertTrue(
                    any("vulnerability scan failed" in item for item in result.operational_failures)
                )

    def test_one_scan_failure_does_not_hide_the_other_scan_findings(self):
        files = ReportFiles(
            "not-json",
            secret_report([{"RuleID": "generic-api-key", "Severity": "MEDIUM", "Match": SECRET_MATCH}]),
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files, vuln_exit=2)
        self.assertTrue(result.failed)
        self.assertTrue(result.operational_failures)
        self.assertEqual(len(result.secret_findings), 1)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("vulnerability scan command failed", text)
        self.assertIn("generic-api-key", text)
        self.assertNotIn(SECRET_MATCH, text)

    def test_invalid_utf8_vulnerability_report_preserves_secret_findings_and_diagnostics(self):
        invalid = (
            b'{"SchemaVersion": 2, "ArtifactName": "'
            + REFERENCE.encode("utf-8")
            + b'", "Results": [], "secret": "'
            + SECRET_MATCH.encode("utf-8")
            + b'\xff\xfe"}'
        )
        files = ReportFiles(
            invalid,
            secret_report(
                [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "HIGH",
                        "Match": SECRET_MATCH,
                    }
                ]
            ),
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(result.vulnerability_findings, ())
        self.assertEqual(len(result.secret_findings), 1)
        self.assertEqual(len(result.operational_failures), 1)
        self.assertIn("vulnerability scan failed", result.operational_failures[0])
        self.assertIn("UTF-8", result.operational_failures[0])
        lines = scan.format_diagnostics(result)
        for line in lines:
            self.assertIn(f"target={REFERENCE}", line)
            self.assertIn("platform=linux/amd64", line)
            self.assertIn("component=api", line)
        text = "\n".join(lines)
        self.assertIn("operational or incomplete scan failure", text)
        self.assertIn("secret finding", text)
        self.assertIn("aws-access-key-id", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertNotIn("\\xff", text)

    def test_invalid_utf8_secret_report_preserves_vulnerability_findings_and_diagnostics(self):
        invalid = (
            b'{"SchemaVersion": 2, "ArtifactName": "'
            + REFERENCE.encode("utf-8")
            + b'", "Results": [], "secret": "'
            + CONFIG_SECRET_MATCH.encode("utf-8")
            + b'\x80\xff"}'
        )
        files = ReportFiles(
            vuln_report([{"Class": "os-pkgs", "Vulnerabilities": [vulnerability()]}]),
            invalid,
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertTrue(result.failed)
        self.assertEqual(len(result.vulnerability_findings), 1)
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
        self.assertIn("CVE-2026-0001", text)
        self.assertNotIn(CONFIG_SECRET_MATCH, text)
        self.assertNotIn("\\x80", text)

    def test_vulnerability_finding_does_not_stop_secret_evaluation(self):
        files = ReportFiles(
            vuln_report([{"Class": "os-pkgs", "Vulnerabilities": [vulnerability()]}]),
            secret_report([{"RuleID": "aws-access-key-id", "Severity": "HIGH"}]),
        )
        self.addCleanup(files.cleanup)
        result = evaluate(files)
        self.assertEqual(len(result.vulnerability_findings), 1)
        self.assertEqual(len(result.secret_findings), 1)


class TestOperationalLogCauses(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.vuln_report = self.root / "vulnerabilities.json"
        self.secret_report = self.root / "secrets.json"
        self.vuln_log = self.root / "vulnerabilities.log"
        self.secret_log = self.root / "secrets.log"
        self.vuln_report.write_text(json.dumps(vuln_report([])), encoding="utf-8")
        self.secret_report.write_text(json.dumps(secret_report([])), encoding="utf-8")
        self.vuln_log.write_text("", encoding="utf-8")
        self.secret_log.write_text("", encoding="utf-8")

    def evaluate(
        self,
        *,
        vuln_log="",
        secret_log="",
        vuln_exit=1,
        secret_exit=0,
        vuln_log_path=None,
        secret_log_path=None,
    ):
        self.vuln_log.write_text(vuln_log, encoding="utf-8")
        self.secret_log.write_text(secret_log, encoding="utf-8")
        return scan.evaluate_scan_gate(
            reference=REFERENCE,
            vuln_report_path=str(self.vuln_report),
            secret_report_path=str(self.secret_report),
            vuln_exit_code=vuln_exit,
            secret_exit_code=secret_exit,
            component="api",
            vuln_log_path=str(vuln_log_path or self.vuln_log),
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
            for leg in ("vulnerability", "secret"):
                with self.subTest(log_text=log_text, leg=leg):
                    if leg == "vulnerability":
                        result = self.evaluate(
                            vuln_log=log_text, vuln_exit=1, secret_exit=0
                        )
                    else:
                        result = self.evaluate(
                            vuln_log="",
                            vuln_exit=0,
                            secret_log=log_text,
                            secret_exit=1,
                        )
                    text = "\n".join(scan.format_diagnostics(result))
                    self.assertIn(expected, text)
                    self.assertIn(REFERENCE, text)
                    self.assertIn("linux/amd64", text)
                    self.assertIn("component=api", text)
                    self.assertIn(
                        f"{leg} scan command failed with exit status 1", text
                    )
                    self.assertNotEqual(result.operational_failures, ())
                    self.assertEqual(result.vulnerability_findings, ())
                    self.assertEqual(result.secret_findings, ())
        result = self.evaluate(vuln_log="unexpected scanner collapse")
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("troubleshooting", text)
        self.assertLess(max(len(line) for line in text.splitlines()), 600)

    def test_both_scan_legs_report_separate_sanitized_causes_from_same_logs(self):
        vuln_log = (
            f"FATAL failed to download vulnerability DB: {SECRET_MATCH}\n"
            "\x1b[31mraw scanner line with AKIAIOSFODNN7EXAMPLE\x1b[0m\n"
        )
        secret_log = (
            f"FATAL failed to write output: {CONFIG_SECRET_MATCH}\n"
            "raw report body {\"Match\":\"" + SECRET_MATCH + "\"}\n"
        )
        result = self.evaluate(
            vuln_log=vuln_log,
            secret_log=secret_log,
            vuln_exit=1,
            secret_exit=1,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("vulnerability scan command failed with exit status 1", text)
        self.assertIn("DB download/cache failure", text)
        self.assertIn("secret scan command failed with exit status 1", text)
        self.assertIn("output/error configuration failure", text)
        self.assertEqual(len(result.operational_failures), 2)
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
        self.vuln_report.write_text(json.dumps(payload), encoding="utf-8")
        result = self.evaluate(vuln_log="", vuln_exit=0, secret_exit=0)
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
        result = self.evaluate(
            vuln_log="",
            vuln_exit=0,
            secret_log="",
            secret_exit=0,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("secret finding", text)
        self.assertIn("redacted-rule-id", text)
        self.assertNotIn(SECRET_MATCH, text)

    def test_missing_unreadable_and_empty_logs_are_sanitized_and_bounded(self):
        missing = self.root / f"missing-{SECRET_MATCH}.log"
        result = self.evaluate(
            vuln_log="",
            vuln_exit=1,
            vuln_log_path=missing,
            secret_exit=0,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("output/error configuration failure", text)
        self.assertIn("scanner log is missing or unreadable", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertNotIn(str(missing), text)
        empty = self.evaluate(vuln_log="", vuln_exit=1)
        text = "\n".join(scan.format_diagnostics(empty))
        self.assertIn("unknown scanner failure", text)
        self.assertIn("troubleshooting", text)
        huge = self.evaluate(
            vuln_log=("adversarial " + SECRET_MATCH + "\n") * 20000,
        )
        text = "\n".join(scan.format_diagnostics(huge))
        self.assertIn("unknown scanner failure", text)
        self.assertNotIn(SECRET_MATCH, text)
        self.assertLess(max(len(line) for line in text.splitlines()), 600)

    def test_realistic_mixed_trivy_log_reports_credentials_for_both_legs(self):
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
        for leg in ("vulnerability", "secret"):
            with self.subTest(leg=leg):
                if leg == "vulnerability":
                    result = self.evaluate(
                        vuln_log=log_text, vuln_exit=1, secret_exit=0
                    )
                else:
                    result = self.evaluate(
                        vuln_log="",
                        vuln_exit=0,
                        secret_log=log_text,
                        secret_exit=1,
                    )
                self.assertEqual(len(result.operational_failures), 1)
                text = "\n".join(scan.format_diagnostics(result))
                self.assertIn(f"{leg} scan command failed with exit status 1", text)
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
                    with self.subTest(leg=leg, forbidden=forbidden):
                        self.assertNotIn(forbidden, text)

    def test_info_only_db_success_log_is_unknown_without_guessing(self):
        log_text = "\n".join(
            (
                "2026-12-24T10:00:00.000000000Z INFO [vulndb] Downloading vulnerability DB...",
                '2026-12-24T10:00:01.000000000Z INFO [vulndb] Artifact successfully downloaded repo="ghcr.io/aquasecurity/trivy-db:2"',
                "2026-12-24T10:00:01.000000000Z INFO [vuln] Vulnerability scanning is enabled",
            )
        ) + "\n"
        result = self.evaluate(vuln_log=log_text, vuln_exit=1, secret_exit=0)
        text = "\n".join(scan.format_diagnostics(result))
        self.assertIn("unknown scanner failure", text)
        self.assertIn("troubleshooting", text)
        self.assertNotIn("DB download/cache failure", text)
        self.assertNotIn("registry credentials failure", text)

    def test_clean_scan_ignores_log_noise_and_report_failure_reports_cause(self):
        result = self.evaluate(
            vuln_log="failed to download vulnerability DB",
            vuln_exit=0,
            secret_exit=0,
        )
        self.assertFalse(result.failed)
        self.assertEqual(result.operational_failures, ())
        self.vuln_report.unlink()
        result = self.evaluate(
            vuln_log="FATAL failed to write output: permission denied",
            vuln_exit=0,
            secret_exit=0,
        )
        text = "\n".join(scan.format_diagnostics(result))
        self.assertTrue(result.failed)
        self.assertIn("vulnerability scan failed", text)
        self.assertIn("output/error configuration failure", text)

    def test_cli_passes_log_paths_and_prints_sanitized_causes(self):
        vuln_log = self.root / "cli-vuln.log"
        secret_log = self.root / "cli-secret.log"
        vuln_log.write_text(
            f"FATAL failed to download vulnerability DB: {SECRET_MATCH}\n",
            encoding="utf-8",
        )
        secret_log.write_text(
            f"UNAUTHORIZED: authentication required {CONFIG_SECRET_MATCH}\n",
            encoding="utf-8",
        )
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(
                [
                    "evaluate-scans",
                    "--reference", REFERENCE,
                    "--component", "api",
                    "--platform", "linux/amd64",
                    "--vuln-report", str(self.vuln_report),
                    "--vuln-exit", "1",
                    "--vuln-log", str(vuln_log),
                    "--secret-report", str(self.secret_report),
                    "--secret-exit", "1",
                    "--secret-log", str(secret_log),
                ]
            )
        self.assertEqual(code, 1)
        combined = stderr.getvalue() + stdout.getvalue()
        self.assertIn("DB download/cache failure", combined)
        self.assertIn("registry credentials failure", combined)
        self.assertIn(REFERENCE, combined)
        self.assertIn("linux/amd64", combined)
        for forbidden in (SECRET_MATCH, CONFIG_SECRET_MATCH, "cli-vuln.log"):
            self.assertNotIn(forbidden, combined)


class TestEvaluateScansCli(unittest.TestCase):
    def run_cli(self, argv):
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(argv)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_clean_cli_passes_and_prints_sanitized_target(self):
        files = ReportFiles(vuln_report([]), secret_report([]))
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-scans",
                "--reference", REFERENCE,
                "--component", "api",
                "--platform", "linux/amd64",
                "--vuln-report", str(files.vuln_path),
                "--vuln-exit", "0",
                "--secret-report", str(files.secret_path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 0, stderr)
        self.assertIn("scan gate passed", stdout)
        self.assertIn(REFERENCE, stdout)
        self.assertEqual(stderr, "")

    def test_failure_cli_exits_nonzero_and_never_prints_secret_match(self):
        files = ReportFiles(
            vuln_report([{"Class": "os-pkgs", "Vulnerabilities": [vulnerability()]}]),
            secret_report(
                [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "HIGH",
                        "Match": SECRET_MATCH,
                    }
                ]
            ),
        )
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-scans",
                "--reference", REFERENCE,
                "--component", "api",
                "--vuln-report", str(files.vuln_path),
                "--vuln-exit", "0",
                "--secret-report", str(files.secret_path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 1)
        self.assertIn("::error::", stderr)
        self.assertIn("CVE-2026-0001", stderr)
        self.assertIn("aws-access-key-id", stderr)
        self.assertNotIn(SECRET_MATCH, stderr)
        self.assertNotIn(SECRET_MATCH, stdout)
        self.assertNotIn("Match", stderr)

    def test_cli_image_config_secret_fails_without_raw_values_or_snippets(self):
        files = ReportFiles(
            vuln_report([]),
            image_config_secret_report(
                [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "CRITICAL",
                        "Match": CONFIG_SECRET_MATCH,
                        "Code": {"Lines": [{"Number": 34, "Content": CONFIG_SECRET_MATCH}]},
                    }
                ]
            ),
        )
        self.addCleanup(files.cleanup)
        code, stdout, stderr = self.run_cli(
            [
                "evaluate-scans",
                "--reference", REFERENCE,
                "--component", "api",
                "--vuln-report", str(files.vuln_path),
                "--vuln-exit", "0",
                "--secret-report", str(files.secret_path),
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
        files = ReportFiles(vuln_report([]), secret_report([]))
        self.addCleanup(files.cleanup)
        code, _, stderr = self.run_cli(
            [
                "evaluate-scans",
                "--reference", "invalid",
                "--vuln-report", str(files.vuln_path),
                "--vuln-exit", "0",
                "--secret-report", str(files.secret_path),
                "--secret-exit", "0",
            ]
        )
        self.assertEqual(code, 1)
        self.assertIn("error:", stderr)


class TestWorkflowScanStepBehavior(unittest.TestCase):
    """Run the real scan shell step against a stub scanner; no real Trivy needs the leader cache."""

    @classmethod
    def setUpClass(cls):
        workflow = (SCRIPTS_DIR.parent.parent / ".github" / "workflows" / "docker-publish-privileged.yml").read_text(encoding="utf-8")
        step = workflow.split(
            "      - name: Scan exact pushed digest for vulnerabilities and secrets\n", 1
        )[1].split("\n      - name:", 1)[0]
        raw = step.split("        run: |\n", 1)[1]
        lines = raw.splitlines()
        cls.script = textwrap.dedent(
            "\n".join(line[10:] if line.startswith("          ") else line for line in lines)
        )

    def _run_with_stub(
        self,
        vuln_result_payload,
        secret_result_payload,
        *,
        vuln_exit=0,
        secret_exit=0,
        vuln_stderr="",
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
            "scanner = args[args.index('--scanners') + 1]\n"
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
            f"    'Results': {vuln_result_payload!r} if scanner == 'vuln' else {secret_result_payload!r},\n"
            "}\n"
            f"VULN_EXIT = {vuln_exit!r}\n"
            f"SECRET_EXIT = {secret_exit!r}\n"
            f"VULN_STDERR = {vuln_stderr!r}\n"
            f"SECRET_STDERR = {secret_stderr!r}\n"
            "if scanner == 'vuln' and VULN_EXIT:\n"
            "    sys.stderr.write(VULN_STDERR)\n"
            "    sys.exit(VULN_EXIT)\n"
            "if scanner == 'secret' and SECRET_EXIT:\n"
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

    def test_secret_scan_enables_image_config_scanner_and_blocks_config_secret(self):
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
        result, calls, _ = self._run_with_stub([], secret_results)
        self.assertEqual(result.returncode, 1, result.stderr)
        invocations = [
            json.loads(line)
            for line in calls.read_text(encoding="utf-8").strip().splitlines()
        ]
        self.assertEqual(len(invocations), 2)
        vuln_args, secret_args = invocations
        self.assertEqual(vuln_args[vuln_args.index("--scanners") + 1], "vuln")
        self.assertNotIn("--image-config-scanners", vuln_args)
        self.assertEqual(secret_args[secret_args.index("--scanners") + 1], "secret")
        self.assertEqual(
            secret_args[secret_args.index("--image-config-scanners") + 1],
            "secret",
        )
        self.assertIn("secret finding", result.stderr)
        self.assertIn("aws-access-key-id", result.stderr)
        self.assertNotIn("operational", result.stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, result.stderr)
        self.assertNotIn(CONFIG_SECRET_MATCH, result.stdout)
        self.assertNotIn("Code", result.stderr)
        self.assertNotIn("Lines", result.stderr)

    def test_operational_logs_report_sanitized_causes_for_both_scan_legs(self):
        result, _, scratch = self._run_with_stub(
            [],
            [],
            vuln_exit=1,
            secret_exit=1,
            vuln_stderr=(
                f"FATAL failed to download vulnerability DB: {SECRET_MATCH}\n"
            ),
            secret_stderr=(
                f"UNAUTHORIZED: authentication required {CONFIG_SECRET_MATCH}\n"
            ),
        )
        self.assertEqual(result.returncode, 1, result.stderr)
        combined = result.stderr + result.stdout
        self.assertIn("DB download/cache failure", combined)
        self.assertIn("registry credentials failure", combined)
        self.assertIn(REFERENCE, combined)
        self.assertIn("linux/amd64", combined)
        self.assertIn("component=api", combined)
        for forbidden in (
            SECRET_MATCH,
            CONFIG_SECRET_MATCH,
            "FATAL failed to download",
            "UNAUTHORIZED",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, combined)
        self.assertFalse((scratch / "logs" / "vulnerabilities.log").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())

    def test_both_scanners_run_and_fail_with_sanitized_diagnostics(self):
        vuln = [
            {
                "Class": "os-pkgs",
                "Vulnerabilities": [vulnerability()],
            }
        ]
        secret = [
            {
                "Class": "secret",
                "Secrets": [
                    {
                        "RuleID": "aws-access-key-id",
                        "Severity": "HIGH",
                        "Match": SECRET_MATCH,
                    }
                ],
            }
        ]
        result, calls, scratch = self._run_with_stub(vuln, secret)
        self.assertEqual(result.returncode, 1, result.stderr)
        invocations = calls.read_text(encoding="utf-8").strip().splitlines()
        self.assertEqual(len(invocations), 2)
        self.assertIn('"vuln"', invocations[0])
        self.assertIn('"secret"', invocations[1])
        for invocation in invocations:
            self.assertIn(REFERENCE, invocation)
            self.assertNotIn("--severity HIGH,CRITICAL,", invocation)
        self.assertIn("CVE-2026-0001", result.stderr)
        self.assertIn("aws-access-key-id", result.stderr)
        self.assertNotIn(SECRET_MATCH, result.stderr)
        self.assertNotIn(SECRET_MATCH, result.stdout)
        self.assertFalse((scratch / "reports" / "vulnerabilities.json").exists())
        self.assertFalse((scratch / "reports" / "secrets.json").exists())
        self.assertFalse((scratch / "logs" / "vulnerabilities.log").exists())
        self.assertFalse((scratch / "logs" / "secrets.log").exists())


if __name__ == "__main__":
    unittest.main()
