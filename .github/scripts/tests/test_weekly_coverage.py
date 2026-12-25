"""Offline tests for weekly Trivy image runtime package coverage validation."""

import copy
import sys
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import InputError
from weekly_coverage import CoverageError, validate_report_coverage
from weekly_test_support import (
    GO_PSEUDO_VERSION,
    add_go_dependency,
    add_vulnerability,
    build_image,
    digest_bytes,
    replace_go_version,
)


class CoverageValidationTests(unittest.TestCase):
    def setUp(self):
        self.image = build_image("api", "coverage-api")
        self.report = self.image["report"]
        self.kwargs = {
            "component": "api",
            "artifact": "alpha/api/linux-amd64",
            "image": f"ghcr.io/digitalygo/fake-filesystem-for-agents-api",
            "subject": self.image["subject"],
            "digest": self.image["digest"],
            "config_digest": self.image["config_digest"],
        }

    def validate(self):
        return validate_report_coverage(self.report, **self.kwargs)

    def reject(self, mutate):
        candidate = copy.deepcopy(self.report)
        mutate(candidate)
        with self.assertRaises((CoverageError, InputError)):
            validate_report_coverage(candidate, **self.kwargs)

    def test_valid_os_and_go_runtime_coverage(self):
        result = self.validate()
        self.assertEqual(result["packages"], 5 + 5)
        self.assertEqual(result["vulnerabilities"], 0)

    def test_all_components_cover_expected_runtime_packages(self):
        for component in ("api", "migrate", "converter"):
            with self.subTest(component=component):
                image = build_image(component, f"coverage-{component}")
                report = image["report"]
                if component == "converter":
                    report["Results"][1]["Packages"] = report["Results"][1]["Packages"][:2]
                result = validate_report_coverage(
                    report,
                    component=component,
                    artifact=f"alpha/{component}/linux-amd64",
                    image=image["subject"].split("@", 1)[0],
                    subject=image["subject"],
                    digest=image["digest"],
                    config_digest=image["config_digest"],
                )
                self.assertGreaterEqual(result["packages"], 7)

    def test_metadata_and_report_identity_rejections(self):
        self.reject(lambda report: report.update(SchemaVersion=1))
        self.reject(lambda report: report.update(ArtifactName="wrong"))
        self.reject(lambda report: report.update(ArtifactType="filesystem"))
        self.reject(lambda report: report["Trivy"].update(Version="0.69.3"))
        self.reject(lambda report: report["Metadata"].update(ImageID="sha256:" + "9" * 64))
        self.reject(lambda report: report["Metadata"].update(Reference="wrong"))
        self.reject(lambda report: report["Metadata"].update(RepoDigests=[]))
        self.reject(lambda report: report["Metadata"].update(RepoDigests=[report["ArtifactName"], "other"]))
        self.reject(lambda report: report["Metadata"]["OS"].update(Family="debian"))
        self.reject(lambda report: report["Metadata"]["OS"].update(Name="latest"))
        self.reject(lambda report: report["Metadata"]["ImageConfig"].update(architecture="arm64"))
        self.reject(lambda report: report["Metadata"]["ImageConfig"].update(os="windows"))

    def test_results_coverage_rejections(self):
        self.reject(lambda report: report.pop("Results"))
        self.reject(lambda report: report.update(Results=[]))
        self.reject(lambda report: report["Results"].pop(0))
        self.reject(lambda report: report["Results"].pop(1))
        self.reject(lambda report: report["Results"].append(copy.deepcopy(report["Results"][0])))

        def unsupported_result(report):
            report["Results"].append(
                {
                    "Class": "lang-pkgs",
                    "Type": "python-pkg",
                    "Target": "usr/lib/python",
                    "Packages": [{"Name": "pip", "Version": "1", "ID": "pip@1"}],
                }
            )

        self.reject(unsupported_result)

        def filtered(report):
            report["Results"][0]["ExperimentalModifiedFindings"] = [{}]

        self.reject(filtered)

        def secret_output(report):
            report["Results"][0]["Secrets"] = []

        self.reject(secret_output)

        def wrong_os_target(report):
            report["Results"][0]["Target"] = "wrong"

        self.reject(wrong_os_target)

        def wrong_go_target(report):
            report["Results"][1]["Target"] = "usr/local/bin/migrate"

        self.reject(wrong_go_target)

        def absolute_go_target(report):
            report["Results"][1]["Target"] = "/usr/local/bin/api"

        self.reject(absolute_go_target)

    def test_os_package_rejections(self):
        self.reject(lambda report: report["Results"][0].update(Packages=[]))
        for sentinel in ("alpine-release", "busybox", "ca-certificates", "musl", "tzdata"):
            def remove(report, name=sentinel):
                packages = report["Results"][0]["Packages"]
                report["Results"][0]["Packages"] = [
                    package for package in packages if package["Name"] != name
                ]

            self.reject(remove)
        self.reject(lambda report: report["Results"][0]["Packages"][0].update(Arch="amd64"))
        self.reject(lambda report: report["Results"][0]["Packages"][0].update(ID="wrong"))
        self.reject(lambda report: report["Results"][0]["Packages"].append(copy.deepcopy(report["Results"][0]["Packages"][0])))
        self.reject(lambda report: report["Results"][0]["Packages"][0].update(Version=""))

    def test_go_runtime_package_rejections(self):
        self.reject(lambda report: report["Results"][1].update(Packages=[]))
        self.reject(lambda report: report["Results"][1]["Packages"].pop(0))
        self.reject(lambda report: report["Results"][1]["Packages"].pop(1))
        self.reject(lambda report: report["Results"][1]["Packages"][1].update(Version="1.26.10"))
        self.reject(lambda report: report["Results"][1]["Packages"][1].update(ID="wrong"))
        self.reject(lambda report: report["Results"][1]["Packages"][2].update(ID="wrong"))
        self.reject(lambda report: report["Results"][1]["Packages"].append(copy.deepcopy(report["Results"][1]["Packages"][1])))

        def two_roots(report):
            report["Results"][1]["Packages"][2]["Relationship"] = "root"

        self.reject(two_roots)

        def missing_api_module(report):
            report["Results"][1]["Packages"] = [
                package
                for package in report["Results"][1]["Packages"]
                if package["Name"] != "github.com/jackc/pgx/v5"
            ]

        self.reject(missing_api_module)

    def test_canonical_go_pseudo_version_fixture_is_accepted(self):
        for component in ("api", "migrate"):
            with self.subTest(component=component):
                image = build_image(component, f"pseudo-{component}")
                report = image["report"]
                add_go_dependency(
                    report,
                    component,
                    "github.com/jackc/pgservicefile",
                    GO_PSEUDO_VERSION,
                )
                result = validate_report_coverage(
                    report,
                    component=component,
                    artifact=f"alpha/{component}/linux-amd64",
                    image=image["subject"].split("@", 1)[0],
                    subject=image["subject"],
                    digest=image["digest"],
                    config_digest=image["config_digest"],
                )
                self.assertGreaterEqual(result["packages"], 10)

    def test_semver_go_dependency_versions_are_accepted(self):
        versions = (
            "v1.42.0-beta.1",
            "v1.42.0-rc.1+build.5",
            "v2.0.0+incompatible",
            "v2.0.0-alpha.1+incompatible",
            "v1.2.3-0.20240101000000-abcdef123456",
            "v1.2.3-beta.1.0.20240101000000-abcdef123456+incompatible",
            "v1.2",
        )
        for version in versions:
            with self.subTest(version=version):
                candidate = copy.deepcopy(self.report)
                replace_go_version(candidate, "api", "github.com/aws/smithy-go", version)
                result = validate_report_coverage(candidate, **self.kwargs)
                self.assertEqual(result["packages"], 10)

    def test_invalid_go_dependency_versions_and_ids_are_rejected(self):
        versions = (
            "1.2.3",
            "v01.2.3",
            "v1.02.3",
            "v1.2.03",
            "v1.2.3-01",
            "v1.2.3-",
            "v1.2.3+",
            "v1.2.3-alpha..1",
            "v1.2.3-alpha_1",
            "v1.2.3+incompat_ible",
            "v1.2.3+build..1",
            "v1.2.3-rc.1+",
            "v1.2-pre",
            "v-1.2.3",
        )
        for version in versions:
            with self.subTest(version=version):
                candidate = copy.deepcopy(self.report)
                replace_go_version(candidate, "api", "github.com/aws/smithy-go", version)
                with self.assertRaises((CoverageError, InputError)):
                    validate_report_coverage(candidate, **self.kwargs)

        candidate = copy.deepcopy(self.report)
        add_go_dependency(
            candidate,
            "api",
            "github.com/jackc/pgservicefile",
            GO_PSEUDO_VERSION,
        )
        package = candidate["Results"][1]["Packages"][-1]
        package["ID"] = "github.com/jackc/pgservicefile@wrong"
        with self.assertRaises((CoverageError, InputError)):
            validate_report_coverage(candidate, **self.kwargs)

    def test_stdlib_versions_remain_strict(self):
        for version in (
            "v1.26.10-rc.1",
            "v1.26.10+build.5",
            GO_PSEUDO_VERSION,
            "v1.26",
            "v01.26.10",
        ):
            with self.subTest(version=version):
                candidate = copy.deepcopy(self.report)
                replace_go_version(candidate, "api", "stdlib", version)
                with self.assertRaises((CoverageError, InputError)):
                    validate_report_coverage(candidate, **self.kwargs)

    def test_vulnerability_inventory_consistency_rejections(self):
        def add_valid(report):
            add_vulnerability(report, "api")

        add_valid(self.report)
        self.assertEqual(validate_report_coverage(self.report, **self.kwargs)["vulnerabilities"], 1)

        def wrong_version(report):
            report["Results"][1]["Vulnerabilities"][0]["InstalledVersion"] = "v9.9.9"

        self.reject(wrong_version)

        def wrong_pkg_id(report):
            report["Results"][1]["Vulnerabilities"][0]["PkgID"] = "stdlib@wrong"

        self.reject(wrong_pkg_id)

        def unknown_package(report):
            report["Results"][1]["Vulnerabilities"][0]["PkgName"] = "unknown"

        self.reject(unknown_package)

        def invalid_severity(report):
            report["Results"][1]["Vulnerabilities"][0]["Severity"] = "SEVERE"

        self.reject(invalid_severity)

        def invalid_status(report):
            report["Results"][1]["Vulnerabilities"][0]["Status"] = "ignored"

        self.reject(invalid_status)

        def fixed_without_version(report):
            report["Results"][1]["Vulnerabilities"][0].update(Status="fixed", FixedVersion="")

        self.reject(fixed_without_version)

        def duplicate_finding(report):
            report["Results"][1]["Vulnerabilities"].append(
                copy.deepcopy(report["Results"][1]["Vulnerabilities"][0])
            )

        self.reject(duplicate_finding)

    def test_artifact_scope_mismatch(self):
        kwargs = dict(self.kwargs, artifact="alpha/migrate/linux-amd64")
        with self.assertRaises(CoverageError):
            validate_report_coverage(self.report, **kwargs)


if __name__ == "__main__":
    unittest.main()
