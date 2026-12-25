#!/usr/bin/env python3
"""Validate Trivy image scan coverage for FFS Alpine and Go runtime packages."""

from __future__ import annotations

import re

from weekly_common import PLATFORM, TRIVY_VERSION, InputError, object_value, list_value, string_value


OS_SENTINELS = ("alpine-release", "busybox", "ca-certificates", "musl", "tzdata")
GO_SENTINELS = {
    "api": (
        "github.com/aws/aws-sdk-go-v2",
        "github.com/aws/smithy-go",
        "github.com/jackc/pgx/v5",
    ),
    "migrate": (
        "github.com/jackc/pgx/v5",
        "github.com/pressly/goose/v3",
    ),
    "converter": (),
}
OS_NAME_RE = re.compile(r"^[0-9]+\.[0-9]+(?:\.[0-9]+)?\Z")
_PRERELEASE_IDENTIFIER = r"(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
GO_VERSION_RE = re.compile(
    r"^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
    r"(?:\.(?:0|[1-9][0-9]*)"
    rf"(?:-{_PRERELEASE_IDENTIFIER}(?:\.{_PRERELEASE_IDENTIFIER})*)?"
    r"(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)?\Z"
)
GO_STDLIB_RE = re.compile(r"^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\Z")
VULN_STATUSES = {
    "affected",
    "fixed",
    "fix_deferred",
    "will_not_fix",
    "end_of_life",
    "unknown",
}
SEVERITIES = {"UNKNOWN", "LOW", "MEDIUM", "HIGH", "CRITICAL"}


class CoverageError(InputError):
    """Reported coverage did not prove the expected image inventory."""


def _require(condition, message):
    if not condition:
        raise CoverageError(message)


def _normalize_target(value):
    _require(isinstance(value, str) and not value.startswith("/"), "runtime target is invalid")
    segments = value.split("/")
    _require(
        bool(value) and all(segment not in {"", ".", ".."} for segment in segments),
        "runtime target is invalid",
    )
    return value


def _validate_package(package, location, *, expected_arch, go_binary=False):
    package = object_value(package, location)
    name = string_value(package.get("Name"), f"{location}.Name", max_length=200)
    if go_binary and package.get("Relationship") == "root":
        identifier = string_value(package.get("ID"), f"{location}.ID", max_length=300)
        version = package.get("Version")
        if version is not None:
            string_value(version, f"{location}.Version", max_length=200, allow_empty=True)
        return {"name": name, "version": None, "id": identifier, "root": True}
    version = string_value(package.get("Version"), f"{location}.Version", max_length=200)
    identifier = string_value(package.get("ID"), f"{location}.ID", max_length=400)
    _require(identifier == f"{name}@{version}", f"{location}.ID does not match name and version")
    if go_binary:
        _require(
            GO_VERSION_RE.fullmatch(version) is not None,
            f"{location}.Version is not a Go version",
        )
        if name == "stdlib":
            _require(GO_STDLIB_RE.fullmatch(version) is not None, f"{location} stdlib version is invalid")
        arch = None
    else:
        arch = package.get("Arch")
        _require(arch == expected_arch, f"{location}.Arch does not match the image architecture")
    return {"name": name, "version": version, "id": identifier, "root": False, "arch": arch}


def _validate_vulnerabilities(result, location, packages, package_type):
    vulnerabilities = result.get("Vulnerabilities")
    if vulnerabilities is None:
        return 0
    vulnerabilities = list_value(vulnerabilities, f"{location}.Vulnerabilities")
    _require(len(vulnerabilities) <= 100000, f"{location} has too many vulnerabilities")
    observed = set()
    for index, value in enumerate(vulnerabilities):
        where = f"{location}.Vulnerabilities[{index}]"
        vuln = object_value(value, where)
        name = string_value(vuln.get("PkgName"), f"{where}.PkgName", max_length=200)
        _require(name in packages and not packages[name]["root"], f"{where} references an unknown package")
        installed = string_value(vuln.get("InstalledVersion"), f"{where}.InstalledVersion", max_length=200)
        package = packages[name]
        _require(installed == package["version"], f"{where} installed version does not match the inventory")
        pkg_id = string_value(vuln.get("PkgID"), f"{where}.PkgID", max_length=400)
        _require(pkg_id == package["id"], f"{where} package id does not match the inventory")
        vulnerability_id = string_value(
            vuln.get("VulnerabilityID"), f"{where}.VulnerabilityID", max_length=200
        )
        _require(vuln.get("Severity") in SEVERITIES, f"{where}.Severity is invalid")
        if "FixedVersion" in vuln:
            string_value(vuln.get("FixedVersion"), f"{where}.FixedVersion", allow_empty=True, max_length=300)
        if "Status" in vuln:
            status = vuln.get("Status")
            _require(status in VULN_STATUSES, f"{where}.Status is invalid")
            if status == "fixed":
                _require(
                    isinstance(vuln.get("FixedVersion"), str) and bool(vuln.get("FixedVersion").strip()),
                    f"{where} fixed vulnerability has no fixed version",
                )
        key = (name, vulnerability_id)
        _require(key not in observed, f"{where} duplicates an existing finding")
        observed.add(key)
    return len(vulnerabilities)


def validate_report_coverage(
    report,
    *,
    component,
    artifact,
    image,
    subject,
    digest,
    config_digest,
):
    """Validate that a completed Trivy report proves the expected runtime coverage."""
    _require(component in GO_SENTINELS, "unsupported coverage component")
    _require(artifact == f"{component}/linux-amd64" or artifact.endswith(f"/{component}/linux-amd64"), "coverage artifact is invalid")
    _require(PLATFORM == "linux/amd64", "coverage platform is invalid")
    _require(
        isinstance(image, str)
        and isinstance(subject, str)
        and isinstance(digest, str)
        and subject == f"{image}@{digest}",
        "coverage subject does not match the image scope",
    )
    report = object_value(report, "Trivy report")
    _require(report.get("SchemaVersion") == 2, "unsupported Trivy report schema")
    _require(report.get("ArtifactName") == subject, "report ArtifactName does not match the subject")
    _require(report.get("ArtifactType") == "container_image", "report is not a container image scan")
    trivy_metadata = object_value(report.get("Trivy"), "Trivy report metadata")
    _require(trivy_metadata.get("Version") == TRIVY_VERSION, "report Trivy version does not match the pin")
    metadata = object_value(report.get("Metadata"), "Trivy report Metadata")
    _require(metadata.get("ImageID") == config_digest, "report image id does not match the image config digest")
    _require(metadata.get("Reference") == subject, "report reference does not match the subject")
    repo_digests = list_value(metadata.get("RepoDigests"), "Trivy report RepoDigests")
    _require(repo_digests == [subject], "report repo digests do not match the subject")
    os_info = object_value(metadata.get("OS"), "Trivy report Metadata.OS")
    _require(os_info.get("Family") == "alpine", "report operating system is not Alpine")
    os_name = string_value(os_info.get("Name"), "Trivy report Metadata.OS.Name", max_length=40)
    _require(OS_NAME_RE.fullmatch(os_name) is not None, "report Alpine version is invalid")
    image_config = object_value(metadata.get("ImageConfig"), "Trivy report Metadata.ImageConfig")
    _require(image_config.get("os") == "linux", "report image platform is not linux")
    _require(image_config.get("architecture") == "amd64", "report image architecture is not amd64")

    results = report.get("Results")
    _require(isinstance(results, list) and results, "report coverage is missing Results")
    _require(len(results) <= 16, "report contains too many results")
    seen_results = set()
    os_packages = None
    go_packages = None
    vuln_count = 0
    for index, value in enumerate(results):
        where = f"report Results[{index}]"
        result = object_value(value, where)
        _require(not result.get("ExperimentalModifiedFindings"), f"{where} contains filtered findings")
        _require("Secrets" not in result, f"{where} contains unexpected secret scan output")
        result_class = string_value(result.get("Class"), f"{where}.Class", max_length=40)
        result_type = string_value(result.get("Type"), f"{where}.Type", max_length=40)
        pair = (result_class, result_type)
        _require(pair in {("os-pkgs", "alpine"), ("lang-pkgs", "gobinary")}, f"{where} has unsupported coverage")
        _require(pair not in seen_results, f"{where} duplicates a result type")
        seen_results.add(pair)
        target_raw = string_value(result.get("Target"), f"{where}.Target", max_length=400)
        package_values = list_value(result.get("Packages"), f"{where}.Packages")
        _require(package_values, f"{where}.Packages is empty")
        packages = {}
        if pair == ("os-pkgs", "alpine"):
            expected_target = f"{subject} (alpine {os_name})"
            _require(target_raw == expected_target, f"{where}.Target does not match the Alpine image")
            for package_index, package_value in enumerate(package_values):
                package = _validate_package(
                    package_value,
                    f"{where}.Packages[{package_index}]",
                    expected_arch="x86_64",
                )
                _require(package["name"] not in packages, f"{where} contains duplicate packages")
                packages[package["name"]] = package
            _require(set(OS_SENTINELS) <= packages.keys(), f"{where} is missing expected Alpine packages")
            vuln_count += _validate_vulnerabilities(result, where, packages, "alpine")
            os_packages = packages
        else:
            expected_target = f"usr/local/bin/{component}"
            target = _normalize_target(target_raw)
            _require(target == expected_target, f"{where}.Target is not the component Go binary")
            roots = []
            for package_index, package_value in enumerate(package_values):
                package = _validate_package(
                    package_value,
                    f"{where}.Packages[{package_index}]",
                    expected_arch=None,
                    go_binary=True,
                )
                _require(package["name"] not in packages, f"{where} contains duplicate Go packages")
                packages[package["name"]] = package
                if package["root"]:
                    roots.append(package["name"])
            _require(len(roots) == 1, f"{where} must identify exactly one Go root package")
            _require("stdlib" in packages, f"{where} is missing the Go standard library package")
            _require(
                set(GO_SENTINELS[component]) <= packages.keys(),
                f"{where} is missing expected Go runtime packages",
            )
            vuln_count += _validate_vulnerabilities(result, where, packages, "gobinary")
            go_packages = packages
    _require(os_packages is not None, "report is missing Alpine OS package coverage")
    _require(go_packages is not None, "report is missing Go runtime package coverage")
    return {"packages": len(os_packages) + len(go_packages), "vulnerabilities": vuln_count}
