#!/usr/bin/env python3
"""Evaluate one completed, unfiltered Trivy vulnerability scan against reviewed exceptions."""

import argparse
import json
import re
import sys
from datetime import datetime, timezone
from pathlib import Path


SEVERITIES = {"UNKNOWN", "LOW", "MEDIUM", "HIGH", "CRITICAL"}
ALERT_SEVERITIES = {"HIGH", "CRITICAL"}
STATES = {"not_affected", "mitigated", "risk_accepted"}
SCOPE = ("artifact", "subject", "target", "package_type", "id", "package", "installed_version")
SCOPE_PATTERN_RE = re.compile(r"\[[^\[\]]+\]")


class InputError(ValueError):
    pass


def object_value(value, name):
    if not isinstance(value, dict):
        raise InputError(f"{name} must be an object")
    return value


def list_value(value, name):
    if not isinstance(value, list):
        raise InputError(f"{name} must be an array")
    return value


def string_value(value, name, *, allow_empty=False):
    if not isinstance(value, str) or value != value.strip() or (not value and not allow_empty):
        raise InputError(f"{name} must be {'a' if allow_empty else 'a nonempty'} trimmed string")
    return value


def scope_value(value, name):
    value = string_value(value, name)
    if "*" in value or "?" in value or SCOPE_PATTERN_RE.search(value) is not None:
        raise InputError(f"{name} must be an exact scope value")
    return value


def severity(value, name):
    if not isinstance(value, str) or value not in SEVERITIES:
        raise InputError(f"{name} is not a Trivy severity")
    return value


def date_value(value, name):
    value = string_value(value, name)
    try:
        date = datetime.strptime(value, "%Y-%m-%d").date()
    except ValueError:
        raise InputError(f"{name} must be a YYYY-MM-DD date") from None
    if date.isoformat() != value:
        raise InputError(f"{name} must be a YYYY-MM-DD date")
    return date


def read_json(path, kind):
    def unique_keys(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise InputError(f"{kind} contains a duplicate JSON key")
            result[key] = value
        return result

    try:
        return json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique_keys)
    except (OSError, UnicodeError, json.JSONDecodeError):
        raise InputError(f"cannot read {kind} as UTF-8 JSON") from None


def scope_of(record):
    return tuple(record[field] for field in SCOPE)


def exception_lookup(register):
    register = object_value(register, "register")
    if type(register.get("version")) is not int or register["version"] != 1:
        raise InputError("unsupported exception register version (expected 1)")
    if set(register) != {"version", "exceptions"}:
        raise InputError("register must contain exactly version and exceptions")
    lookup = {}
    for index, value in enumerate(list_value(register["exceptions"], "exceptions")):
        where = f"exceptions[{index}]"
        item = object_value(value, where)
        state = item.get("status")
        if not isinstance(state, str) or state not in STATES:
            raise InputError(f"{where}.status is not a suppressible disposition")
        required = {*SCOPE, "status", "reason", "evidence", "owner", "expires",
                    "fixed_version", "severity"}
        if state in {"mitigated", "risk_accepted"}:
            required.add("approval")
        if set(item) != required:
            raise InputError(f"{where} has missing or unrecognized fields for {state}")
        for field in required - {"expires", "severity"}:
            if field in SCOPE:
                scope_value(item[field], f"{where}.{field}")
            else:
                string_value(item[field], f"{where}.{field}", allow_empty=field == "fixed_version")
        severity(item["severity"], f"{where}.severity")
        expires = date_value(item["expires"], f"{where}.expires")
        key = scope_of(item)
        if key in lookup:
            raise InputError(f"{where} duplicates an existing exception scope")
        lookup[key] = item, expires
    return lookup


def observed_versions(value):
    return {entry.strip() for entry in value.split(",") if entry.strip()}


def evaluate(report, register, artifact, subject, expected_scan_name, today):
    report = object_value(report, "Trivy report")
    if type(report.get("SchemaVersion")) is not int or report["SchemaVersion"] != 2:
        raise InputError("unsupported or missing Trivy report SchemaVersion (expected 2)")
    if report.get("ArtifactName") != expected_scan_name:
        raise InputError("report ArtifactName does not match the scan input")
    string_value(report.get("ArtifactType"), "report ArtifactType")
    lookup = exception_lookup(register)
    findings = []
    for index, value in enumerate(list_value(report.get("Results", []), "report Results")):
        where = f"report Results[{index}]"
        result = object_value(value, where)
        if result.get("ExperimentalModifiedFindings"):
            raise InputError(f"{where} contains filtered or modified findings")
        vulnerabilities = list_value(result.get("Vulnerabilities", []), f"{where}.Vulnerabilities")
        if not vulnerabilities:
            continue
        target = string_value(result.get("Target"), f"{where}.Target")
        package_type = string_value(result.get("Type"), f"{where}.Type")
        for index, value in enumerate(vulnerabilities):
            location = f"{where}.Vulnerabilities[{index}]"
            vuln = object_value(value, location)
            finding = {
                "artifact": artifact,
                "subject": subject,
                "target": target,
                "package_type": package_type,
                "id": string_value(vuln.get("VulnerabilityID"), f"{location}.VulnerabilityID"),
                "package": string_value(vuln.get("PkgName"), f"{location}.PkgName"),
                "installed_version": string_value(vuln.get("InstalledVersion"), f"{location}.InstalledVersion"),
                "severity": severity(vuln.get("Severity"), f"{location}.Severity"),
                "fixed_version": string_value(vuln.get("FixedVersion", ""), f"{location}.FixedVersion",
                                               allow_empty=True),
            }
            matched = lookup.get(scope_of(finding))
            if matched is None:
                disposition = "unreviewed"
            else:
                exception, expires = matched
                if today >= expires:
                    disposition = "exception_expired"
                elif observed_versions(finding["fixed_version"]) != observed_versions(exception["fixed_version"]):
                    disposition = "fixed_version_changed"
                elif finding["severity"] != exception["severity"]:
                    disposition = "severity_changed"
                else:
                    disposition = exception["status"]
            finding["disposition"] = disposition
            finding["attention"] = finding["severity"] in ALERT_SEVERITIES and disposition not in STATES
            findings.append(finding)
    return findings


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--report", type=Path, required=True, help="successful raw Trivy JSON report")
    parser.add_argument("--register", type=Path, required=True, help="reviewed exception register JSON")
    parser.add_argument("--artifact", required=True, help="stable artifact/platform name from release inventory")
    parser.add_argument("--subject", required=True, help="immutable image reference or exact package release/hash")
    parser.add_argument("--scan-name", help="expected Trivy ArtifactName; defaults to subject")
    parser.add_argument("--output", type=Path, required=True, help="write normalized JSON triage results")
    args = parser.parse_args()
    try:
        scan_name = args.subject if args.scan_name is None else args.scan_name
        for field, value in (("artifact", args.artifact), ("subject", args.subject), ("scan-name", scan_name)):
            string_value(value, field)
        if args.output.resolve() in (args.report.resolve(), args.register.resolve()):
            raise InputError("output must not overwrite the report or register")
        findings = evaluate(read_json(args.report, "Trivy report"), read_json(args.register, "exception register"),
                            args.artifact, args.subject, scan_name, datetime.now(timezone.utc).date())
        args.output.write_text(json.dumps(findings, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    except (InputError, OSError) as exc:
        detail = str(exc) if isinstance(exc, InputError) else "cannot read or write policy files"
        print(f"Trivy policy operational failure: {detail}", file=sys.stderr)
        return 2
    blocking = [finding for finding in findings if finding["attention"]]
    print(f"Trivy policy: {len(findings)} finding(s), {len(blocking)} actionable HIGH/CRITICAL")
    for item in blocking:
        print("Action required: " + json.dumps(item, sort_keys=True))
    return 1 if blocking else 0


def entry_point():
    try:
        return main()
    except Exception as exc:
        print(f"Trivy policy operational failure: unexpected {type(exc).__name__}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(entry_point())
