"""Offline tests for the canonical weekly Trivy evaluator policy."""

import contextlib
import io
import json
import sys
import tempfile
import unittest
from datetime import date
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))

import evaluate_trivy
from evaluate_trivy import InputError, evaluate


SUBJECT = "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:" + "a" * 64
ARTIFACT = "alpha/api/linux-amd64"
TODAY = date(2026, 12, 24)


def report_with(*vulnerabilities, artifact=SUBJECT, target="usr/local/bin/api"):
    return {
        "SchemaVersion": 2,
        "ArtifactName": artifact,
        "ArtifactType": "container_image",
        "Results": [
            {
                "Target": target,
                "Type": "gobinary",
                "Vulnerabilities": list(vulnerabilities),
            }
        ],
    }


def vulnerability(**overrides):
    value = {
        "VulnerabilityID": "CVE-2099-12345",
        "PkgName": "stdlib",
        "InstalledVersion": "v1.26.10",
        "Severity": "HIGH",
        "FixedVersion": "",
    }
    value.update(overrides)
    return value


def exception(**overrides):
    value = {
        "id": "CVE-2099-12345",
        "artifact": ARTIFACT,
        "subject": SUBJECT,
        "target": "usr/local/bin/api",
        "package_type": "gobinary",
        "package": "stdlib",
        "installed_version": "v1.26.10",
        "status": "risk_accepted",
        "severity": "HIGH",
        "fixed_version": "",
        "reason": "No supported fix is available yet.",
        "evidence": "Reviewed advisory and applicability evidence.",
        "owner": "Repository maintainers",
        "approval": "Security owner approval reference.",
        "expires": "2099-01-01",
    }
    value.update(overrides)
    return value


def register(*exceptions):
    return {"version": 1, "exceptions": list(exceptions)}


class EvaluatorPolicyTests(unittest.TestCase):
    def findings(self, report=None, registry=None, **overrides):
        parameters = {
            "artifact": ARTIFACT,
            "subject": SUBJECT,
            "expected_scan_name": SUBJECT,
            "today": TODAY,
        }
        parameters.update(overrides)
        return evaluate(
            report if report is not None else report_with(vulnerability()),
            registry if registry is not None else register(),
            **parameters,
        )

    def test_new_unfixed_high_is_actionable(self):
        finding = self.findings()[0]
        self.assertEqual(finding["disposition"], "unreviewed")
        self.assertTrue(finding["attention"])
        self.assertEqual(finding["fixed_version"], "")

    def test_accepted_risk_is_suppressed_only_for_exact_scope(self):
        finding = self.findings(
            report_with(vulnerability(AvailableFix="")),
            register(exception(approval="approved")),
        )[0]
        self.assertEqual(finding["disposition"], "risk_accepted")
        self.assertFalse(finding["attention"])

    def test_wildcard_and_glob_scope_selectors_are_rejected(self):
        selectors = ("*", "?", "CVE-2099-*", "usr/local/bin/[a-z]*", "api[0-9]")
        for field in evaluate_trivy.SCOPE:
            for selector in selectors:
                with self.subTest(field=field, selector=selector):
                    with self.assertRaises(InputError):
                        self.findings(
                            registry=register(exception(**{field: selector}))
                        )

    def test_exact_scope_with_punctuation_is_retained(self):
        exact_target = "usr/local/bin/api (gobinary)"
        exact_package = "github.com/aws/aws-sdk-go-v2/service.s3"
        finding = self.findings(
            report_with(
                vulnerability(PkgName=exact_package),
                target=exact_target,
            ),
            register(
                exception(target=exact_target, package=exact_package)
            ),
        )[0]
        self.assertEqual(finding["disposition"], "risk_accepted")
        self.assertFalse(finding["attention"])

    def test_expiry_is_exclusive_at_start_of_date(self):
        expired = self.findings(
            report_with(vulnerability()),
            register(exception(expires="2026-12-24")),
        )[0]
        self.assertEqual(expired["disposition"], "exception_expired")
        self.assertTrue(expired["attention"])

    def test_new_fix_invalidates_exception(self):
        finding = self.findings(
            report_with(vulnerability(FixedVersion="v1.26.11")),
            register(exception()),
        )[0]
        self.assertEqual(finding["disposition"], "fixed_version_changed")
        self.assertTrue(finding["attention"])

    def test_fixed_version_set_order_is_normalized(self):
        finding = self.findings(
            report_with(vulnerability(FixedVersion="2.0, 1.0")),
            register(exception(fixed_version="1.0,2.0")),
        )[0]
        self.assertEqual(finding["disposition"], "risk_accepted")

    def test_severity_change_invalidates_exception(self):
        finding = self.findings(
            report_with(vulnerability(Severity="CRITICAL")),
            register(exception()),
        )[0]
        self.assertEqual(finding["disposition"], "severity_changed")
        self.assertTrue(finding["attention"])

    def test_any_scope_change_invalidates_exception(self):
        cases = {
            "artifact": {"artifact": "alpha/migrate/linux-amd64"},
            "subject": {"subject": "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:" + "b" * 64},
            "id": {"id": "CVE-2099-99999"},
            "package": {"package": "fresh"},
            "installed_version": {"installed_version": "v1.26.11"},
        }
        for name, change in cases.items():
            with self.subTest(name=name):
                report = report_with(
                    vulnerability(
                        **{
                            "PkgName": change.get("package", "stdlib"),
                            "InstalledVersion": change.get("installed_version", "v1.26.10"),
                            "VulnerabilityID": change.get("id", "CVE-2099-12345"),
                        }
                    )
                )
                if "subject" in change:
                    report["ArtifactName"] = change["subject"]
                finding = self.findings(
                    report,
                    register(exception()),
                    **(
                        {
                            "artifact": change["artifact"]
                            if "artifact" in change
                            else ARTIFACT,
                            "subject": change["subject"]
                            if "subject" in change
                            else SUBJECT,
                            "expected_scan_name": change["subject"]
                            if "subject" in change
                            else SUBJECT,
                        }
                    ),
                )[0]
                self.assertNotEqual(finding["disposition"], "risk_accepted")
                self.assertTrue(finding["attention"])

    def test_target_and_package_type_scope_mismatch(self):
        changed_target = exception(target="other")
        changed_type = exception(package_type="alpine")
        for candidate in (changed_target, changed_type):
            with self.subTest(candidate=candidate):
                finding = self.findings(registry=register(candidate))[0]
                self.assertEqual(finding["disposition"], "unreviewed")
                self.assertTrue(finding["attention"])

    def test_not_affected_omits_approval(self):
        item = exception(status="not_affected")
        del item["approval"]
        finding = self.findings(registry=register(item))[0]
        self.assertEqual(finding["disposition"], "not_affected")
        self.assertFalse(finding["attention"])

    def test_low_and_medium_do_not_alert_without_exception(self):
        for severity in ("LOW", "MEDIUM", "UNKNOWN"):
            with self.subTest(severity=severity):
                finding = self.findings(report_with(vulnerability(Severity=severity)))[0]
                self.assertEqual(finding["disposition"], "unreviewed")
                self.assertFalse(finding["attention"])

    def test_empty_results_are_allowed_by_evaluator(self):
        report = report_with()
        report.pop("Results")
        self.assertEqual(self.findings(report), [])

    def test_malformed_report_and_register_raise_input_error(self):
        bad_reports = [
            {},
            {"SchemaVersion": 1, "ArtifactName": SUBJECT, "ArtifactType": "container_image"},
            {"SchemaVersion": 2, "ArtifactName": "wrong", "ArtifactType": "container_image"},
            {
                "SchemaVersion": 2,
                "ArtifactName": SUBJECT,
                "ArtifactType": "container_image",
                "Results": [{"Target": "x", "Type": "y", "ExperimentalModifiedFindings": [{}]}],
            },
            {"SchemaVersion": 2, "ArtifactName": SUBJECT, "Results": []},
            {
                "SchemaVersion": 2,
                "ArtifactName": SUBJECT,
                "ArtifactType": "container_image",
                "Results": "not-a-list",
            },
        ]
        for report in bad_reports:
            with self.subTest(report=report):
                with self.assertRaises(InputError):
                    self.findings(report)
        bad_registers = [
            {"version": 2, "exceptions": []},
            {"version": 1, "exceptions": [], "extra": []},
            {"version": 1, "exceptions": [exception(severity="SEVERE")]},
            {"version": 1, "exceptions": [exception(expires="2099-1-1")]},
            {"version": 1, "exceptions": [exception(status="ignored")]},
            {"version": 1, "exceptions": [exception(fixed_version=None)]},
            {"version": 1, "exceptions": [exception(), exception()]},
        ]
        for registry in bad_registers:
            with self.subTest(registry=registry):
                with self.assertRaises(InputError):
                    self.findings(registry=registry)
        missing_approval = exception()
        del missing_approval["approval"]
        with self.assertRaises(InputError):
            self.findings(registry=register(missing_approval))
        with self.assertRaises(InputError):
            self.findings(report_with({"VulnerabilityID": "CVE", "PkgName": "p"}))

    def test_duplicate_json_keys_are_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "register.json"
            path.write_text('{"version":1,"exceptions":[],"version":1}', encoding="utf-8")
            with self.assertRaises(InputError):
                evaluate_trivy.read_json(path, "register")

    def test_cli_exit_codes_and_output_protection(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            report = root / "report.json"
            registry = root / "register.json"
            output = root / "triage.json"
            report.write_text(json.dumps(report_with(vulnerability())), encoding="utf-8")
            registry.write_text(json.dumps(register()), encoding="utf-8")
            args = [
                "evaluate_trivy.py",
                "--report",
                str(report),
                "--register",
                str(registry),
                "--artifact",
                ARTIFACT,
                "--subject",
                SUBJECT,
                "--output",
                str(output),
            ]
            with patch.object(sys, "argv", args), contextlib.redirect_stdout(
                io.StringIO()
            ), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(evaluate_trivy.main(), 1)
            saved = json.loads(output.read_text(encoding="utf-8"))
            self.assertEqual(saved[0]["disposition"], "unreviewed")
            registry.write_text(
                json.dumps(register(exception(expires="2026-01-01"))), encoding="utf-8"
            )
            with patch.object(sys, "argv", args), contextlib.redirect_stdout(
                io.StringIO()
            ), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(evaluate_trivy.main(), 1)
            report.write_text(
                json.dumps(report_with(vulnerability(Severity="LOW"))), encoding="utf-8"
            )
            with patch.object(sys, "argv", args), contextlib.redirect_stdout(
                io.StringIO()
            ), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(evaluate_trivy.main(), 0)
            overwrite = list(args)
            overwrite[-1] = str(report)
            with patch.object(sys, "argv", overwrite), contextlib.redirect_stdout(
                io.StringIO()
            ), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(evaluate_trivy.main(), 2)
            report.write_text('{"SchemaVersion":2,"SchemaVersion":2}', encoding="utf-8")
            with patch.object(sys, "argv", args), contextlib.redirect_stdout(
                io.StringIO()
            ), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(evaluate_trivy.main(), 2)


if __name__ == "__main__":
    unittest.main()
