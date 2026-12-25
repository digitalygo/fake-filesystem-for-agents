"""Offline capacity tests for four-branch weekly inventories and transport bounds."""

import base64
import contextlib
import copy
import hashlib
import io
import json
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

import weekly_vulnerability
from weekly_common import (
    ALIAS_BY_BRANCH,
    BRANCHES,
    COMPONENTS,
    IMAGE_BY_COMPONENT,
    LABEL,
    MAX_GITHUB_OUTPUT_BYTES,
    MAX_ISSUE_BODY,
    MAX_LEGS,
    MAX_LEGS_PER_BRANCH,
    MAX_SOURCES_PER_BRANCH,
    MAX_SUMMARY_B64_CHARS,
    MAX_SUMMARY_BYTES,
    REPOSITORY,
    InputError,
    append_github_output,
    decode_summary,
    docker_tag_for_version,
    encode_summary,
    immutable_tag_for_version,
    marker_line,
    summary_result,
    validate_summary,
)
from weekly_inventory import validate_inventory
from weekly_report import run_report
from weekly_scan import Scanner
from weekly_scan_test_support import FakeRunner, ScanGitHub
from weekly_test_support import (
    FIXED_NOW,
    INVENTORY_PATH,
    SCANNED_COMMIT,
    add_vulnerability,
    build_image_set,
    config_bytes,
    digest_bytes,
    exception_for_image,
    make_report,
    manifest_bytes,
)
from test_weekly_report import FakeReportGitHub


BRANCH_VERSIONS = {
    "alpha": tuple(f"1.2.0-alpha.{index + 1}" for index in range(MAX_SOURCES_PER_BRANCH)),
    "beta": tuple(f"1.2.0-beta.{index + 1}" for index in range(MAX_SOURCES_PER_BRANCH)),
    "dev": tuple(f"1.2.0-dev.{index + 1}" for index in range(MAX_SOURCES_PER_BRANCH)),
    "main": tuple(f"1.2.{index + 1}" for index in range(MAX_SOURCES_PER_BRANCH)),
}
MAX_VERSION = {
    "alpha": "1.2.0-alpha.4+" + "a" * 100,
    "beta": "1.2.0-beta.4+" + "a" * 101,
    "dev": "1.2.0-dev.4+" + "a" * 102,
    "main": "1.2.0+" + "a" * 108,
}
ACTIONABLE_LEGS = {
    ("alpha", 0, "api"),
    ("alpha", 5, "converter"),
    ("beta", 0, "migrate"),
    ("beta", 6, "api"),
    ("main", 0, "api"),
}
OPERATIONAL_LEGS = {
    ("alpha", 1, "api"),
    ("dev", 2, "converter"),
    ("dev", 4, "migrate"),
    ("main", 3, "converter"),
}
SUPPRESSED_LEG = ("beta", 1, "converter")


def _source_sha(branch, index):
    return hashlib.sha256(f"{branch}-{index}".encode("utf-8")).hexdigest()[:40]


def _image(component, branch, index, version):
    config = config_bytes(
        component,
        f"{branch}-source-{index}",
        version=version,
    )
    config_digest = digest_bytes(config)
    manifest = manifest_bytes(config_digest)
    digest = digest_bytes(manifest)
    subject = f"{IMAGE_BY_COMPONENT[component]}@{digest}"
    return {
        "component": component,
        "config": config,
        "config_digest": config_digest,
        "manifest": manifest,
        "digest": digest,
        "subject": subject,
        "report": make_report(component, subject, config_digest),
    }


def _capacity_fixture():
    inventory = json.loads(INVENTORY_PATH.read_text(encoding="utf-8"))
    inventory["rationale"] = "Offline capacity inventory with every releasing branch active."
    inventory["coverage"] = {
        "supported": ["Four active branches with eight sources on every component."],
        "limitations": ["Offline fixture without live registry or scanner execution."],
    }
    channels = []
    images = {}
    sources = {}
    for branch in BRANCHES:
        channel_sources = []
        for index, version in enumerate(BRANCH_VERSIONS[branch]):
            sha = _source_sha(branch, index)
            component_images = {
                component: _image(component, branch, index, version)
                for component in COMPONENTS
            }
            for component, image in component_images.items():
                images[(branch, index, component)] = image
            source_id = f"{branch}-source-{index}"
            source = {
                "id": source_id,
                "kind": "channel" if index == 0 else "pinned",
                "release_tag": f"v{version}",
                "version": version,
                "source_sha": sha,
                "alias_tag": ALIAS_BY_BRANCH[branch] if index == 0 else None,
                "version_tag": docker_tag_for_version(version),
                "immutable_tag": immutable_tag_for_version(version, sha[:12]),
                "expected_digests": {
                    component: component_images[component]["digest"]
                    for component in COMPONENTS
                },
            }
            channel_sources.append(source)
            sources[(branch, index)] = (source, component_images)
        channels.append(
            {
                "branch": branch,
                "status": "active",
                "sources": channel_sources,
            }
        )
    inventory["channels"] = channels
    validate_inventory(inventory)
    return inventory, images, sources


def _maximal_summary():
    branches = []
    for branch_index, branch in enumerate(BRANCHES):
        legs = []
        version = MAX_VERSION[branch]
        sha = ("a" if branch_index % 2 == 0 else "b") * 40
        for source_index in range(MAX_SOURCES_PER_BRANCH):
            source_id = (
                f"b{branch_index}s{source_index}"
                + "x" * (64 - len(f"b{branch_index}s{source_index}"))
            )
            digest = "sha256:" + f"{branch_index:x}" * 64
            for component in COMPONENTS:
                image = IMAGE_BY_COMPONENT[component]
                legs.append(
                    {
                        "source_id": source_id,
                        "source_kind": "channel" if source_index == 0 else "pinned",
                        "release_tag": f"v{version}",
                        "version": version,
                        "source_sha": sha,
                        "artifact": f"{branch}/{component}/linux-amd64",
                        "component": component,
                        "image": image,
                        "digest": digest,
                        "subject": f"{image}@{digest}",
                        "outcome": "operational",
                        "stage": "s" + "a" * 63,
                        "error": "e" + "a" * 63,
                        "finding_count": 1000000,
                        "actionable_count": 1000000,
                    }
                )
        branches.append({"branch": branch, "error": None, "legs": legs})
    return {
        "schema_version": 1,
        "repository": REPOSITORY,
        "platform": "linux/amd64",
        "scanned_commit": SCANNED_COMMIT,
        "branches": branches,
    }


class CapacitySchemaTests(unittest.TestCase):
    def test_schema_accepts_and_bounds_maximal_four_branch_summary(self):
        summary = _maximal_summary()
        self.assertEqual(MAX_LEGS, 96)
        self.assertEqual(MAX_LEGS_PER_BRANCH, 24)
        self.assertEqual(validate_summary(summary), summary)
        compact = json.dumps(summary, separators=(",", ":"), sort_keys=True).encode("utf-8")
        pretty = (
            json.dumps(summary, indent=2, sort_keys=True) + "\n"
        ).encode("utf-8")
        encoded = encode_summary(summary)
        self.assertLessEqual(len(compact), MAX_SUMMARY_BYTES)
        self.assertLessEqual(len(pretty), MAX_SUMMARY_BYTES)
        self.assertLessEqual(len(encoded), MAX_SUMMARY_B64_CHARS)
        self.assertEqual(decode_summary(encoded), summary)
        self.assertLessEqual(
            len(encoded.encode("utf-16-le")),
            MAX_GITHUB_OUTPUT_BYTES,
        )
        self.assertLess(
            len(
                (
                    "summary_b64="
                    + "A" * MAX_SUMMARY_B64_CHARS
                    + "\nresult=operational\n"
                ).encode("utf-16-le")
            ),
            MAX_GITHUB_OUTPUT_BYTES,
        )
        broken = copy.deepcopy(summary)
        broken["branches"][0]["legs"].append(
            copy.deepcopy(broken["branches"][0]["legs"][0])
        )
        with self.assertRaises(InputError):
            validate_summary(broken)
        extra_source = copy.deepcopy(summary)
        template = copy.deepcopy(extra_source["branches"][0]["legs"][0])
        extra_source["branches"][0]["legs"] = []
        for source_index in range(MAX_SOURCES_PER_BRANCH + 1):
            leg = copy.deepcopy(template)
            leg["source_id"] = f"extra-source-{source_index}"
            leg["component"] = "api"
            extra_source["branches"][0]["legs"].append(leg)
        with self.assertRaises(InputError):
            validate_summary(extra_source)
        long_version = copy.deepcopy(summary)
        long_version["branches"][0]["legs"][0]["version"] = "1.2.0-alpha.4+" + "a" * 102
        long_version["branches"][0]["legs"][0]["release_tag"] = (
            "v" + long_version["branches"][0]["legs"][0]["version"]
        )
        with self.assertRaises(InputError):
            validate_summary(long_version)

    def test_output_transport_rejects_oversize_without_writing(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "output"
            value = "a" * (MAX_GITHUB_OUTPUT_BYTES // 2 + 1)
            with self.assertRaises(InputError):
                append_github_output(str(path), {"summary_b64": value})
            self.assertFalse(path.exists())
            with self.assertRaises(InputError):
                decode_summary("A" * (MAX_SUMMARY_B64_CHARS + 1))
            with self.assertRaises(InputError):
                decode_summary(base64.b64encode(b"{" + b" " * MAX_SUMMARY_BYTES).decode())

    def test_maximal_summary_finalizes_and_reports_all_branch_evidence(self):
        summary = _maximal_summary()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            summary_path = root / "summary.json"
            summary_path.write_text(
                json.dumps(summary, indent=2, sort_keys=True) + "\n",
                encoding="utf-8",
            )
            output_path = root / "github-output"
            finalized, result = weekly_vulnerability.finalize_scan(
                summary_path,
                "2",
                trusted_branch="alpha",
                scanned_commit=SCANNED_COMMIT,
                repository=REPOSITORY,
                github_output=output_path,
            )
            self.assertEqual(result, "operational")
            self.assertEqual(finalized, summary)
            values = dict(
                line.split("=", 1)
                for line in output_path.read_text(encoding="utf-8").splitlines()
            )
            self.assertEqual(decode_summary(values["summary_b64"]), summary)
            self.assertLessEqual(
                len(
                    (
                        f"summary_b64={values['summary_b64']}\n"
                        f"result={values['result']}\n"
                    ).encode("utf-16-le")
                ),
                MAX_GITHUB_OUTPUT_BYTES,
            )
            client = FakeReportGitHub()
            client.labels.add(LABEL)
            report_output = io.StringIO()
            self.assertEqual(
                run_report(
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
                ),
                0,
            )
            self.assertEqual(len(client.issues), len(BRANCHES))
            for issuance in client.issues:
                body = issuance["body"]
                self.assertLessEqual(len(body), MAX_ISSUE_BODY)
                for branch in BRANCHES:
                    if marker_line(branch) in body:
                        self.assertEqual(body.count("outcome `operational`"), 24)
                        break
                else:
                    self.fail("issue marker missing")

    def test_oversized_malformed_and_transport_failures_are_sanitized(self):
        summary = _maximal_summary()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            summary_path = root / "summary.json"
            summary_path.write_text(
                json.dumps(summary, indent=2, sort_keys=True) + "\n",
                encoding="utf-8",
            )
            output_path = root / "github-output"
            original_append = weekly_vulnerability.append_github_output
            calls = []

            def fail_once(path, values):
                calls.append(values)
                if len(calls) == 1:
                    raise InputError("GitHub output exceeds the allowed size")
                return original_append(path, values)

            with patch.object(
                weekly_vulnerability,
                "append_github_output",
                side_effect=fail_once,
            ):
                fallback, result = weekly_vulnerability.finalize_scan(
                    summary_path,
                    "2",
                    trusted_branch="alpha",
                    scanned_commit=SCANNED_COMMIT,
                    repository=REPOSITORY,
                    github_output=output_path,
                )
            self.assertEqual(result, "operational")
            self.assertEqual(
                fallback["branches"][0]["error"],
                "scan-summary-transport-failed",
            )
            values = dict(
                line.split("=", 1)
                for line in output_path.read_text(encoding="utf-8").splitlines()
            )
            self.assertEqual(decode_summary(values["summary_b64"]), fallback)
            oversized_path = root / "oversized.json"
            oversized_path.write_text(
                "SECRET-RAW-CONTENT" + " " * MAX_SUMMARY_BYTES,
                encoding="utf-8",
            )
            output_path.unlink()
            stdout = io.StringIO()
            with contextlib.redirect_stdout(stdout):
                rejected, result = weekly_vulnerability.finalize_scan(
                    oversized_path,
                    "2",
                    trusted_branch="alpha",
                    scanned_commit=SCANNED_COMMIT,
                    repository=REPOSITORY,
                    github_output=output_path,
                )
            self.assertEqual(result, "operational")
            self.assertEqual(rejected["branches"][0]["error"], "scan-summary-invalid")
            self.assertNotIn("SECRET-RAW-CONTENT", stdout.getvalue())
            values = dict(
                line.split("=", 1)
                for line in output_path.read_text(encoding="utf-8").splitlines()
            )
            self.assertEqual(decode_summary(values["summary_b64"]), rejected)
            client = FakeReportGitHub()
            client.labels.add(LABEL)
            report_output = io.StringIO()
            oversized_b64 = "A" * (MAX_SUMMARY_B64_CHARS + 1)
            with contextlib.redirect_stdout(report_output):
                code = run_report(
                    summary_b64=oversized_b64,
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
            self.assertEqual(code, 2)
            self.assertEqual(len(client.issues), 1)
            issue_body = client.issues[0]["body"]
            self.assertIn("error: `scan-summary-invalid`", issue_body)
            self.assertNotIn("A" * 100, issue_body)
            self.assertNotIn("SECRET-RAW-CONTENT", issue_body)
            malformed_path = root / "malformed.json"
            malformed_path.write_text("SECRET-RAW-CONTENT", encoding="utf-8")
            output_path.unlink()
            malformed, result = weekly_vulnerability.finalize_scan(
                malformed_path,
                "2",
                trusted_branch="alpha",
                scanned_commit=SCANNED_COMMIT,
                repository=REPOSITORY,
                github_output=output_path,
            )
            self.assertEqual(result, "operational")
            self.assertEqual(
                malformed["branches"][0]["error"],
                "scan-summary-invalid",
            )
            with patch.object(
                weekly_vulnerability,
                "append_github_output",
                side_effect=InputError("GitHub output exceeds the allowed size"),
            ), contextlib.redirect_stdout(io.StringIO()) as transport_stdout:
                with self.assertRaises(InputError):
                    weekly_vulnerability.finalize_scan(
                        summary_path,
                        "2",
                        trusted_branch="alpha",
                        scanned_commit=SCANNED_COMMIT,
                        repository=REPOSITORY,
                        github_output=output_path,
                    )
            self.assertIn(
                "Weekly vulnerability operational failure:",
                transport_stdout.getvalue(),
            )
            self.assertNotIn("SECRET-RAW-CONTENT", transport_stdout.getvalue())
            original_encode = weekly_vulnerability.encode_summary
            encode_calls = []

            def fail_encode_once(value):
                encode_calls.append(value)
                if len(encode_calls) == 1:
                    raise InputError("summary exceeds the allowed size")
                return original_encode(value)

            output_path.unlink()
            with patch.object(
                weekly_vulnerability,
                "encode_summary",
                side_effect=fail_encode_once,
            ):
                encoded_fallback, result = weekly_vulnerability.finalize_scan(
                    summary_path,
                    "2",
                    trusted_branch="alpha",
                    scanned_commit=SCANNED_COMMIT,
                    repository=REPOSITORY,
                    github_output=output_path,
                )
            self.assertEqual(result, "operational")
            self.assertEqual(
                encoded_fallback["branches"][0]["error"],
                "scan-summary-invalid",
            )


class CapacityEndToEndTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.mkdtemp(prefix="weekly-capacity-test-")
        self.addCleanup(shutil.rmtree, self.temp)
        self.root = Path(self.temp)
        self.inventory, self.images, self.sources = _capacity_fixture()
        self.inventory_path = self.root / "inventory.json"
        self.inventory_path.write_text(
            json.dumps(self.inventory), encoding="utf-8"
        )
        self.register_path = self.root / "register.json"
        self.register_path.write_text(
            json.dumps({"version": 1, "exceptions": []}), encoding="utf-8"
        )
        self.scratch = self.root / "scratch"
        self.runner = FakeRunner(images=build_image_set())
        self.runner.by_subject = {
            image["subject"]: image for image in self.images.values()
        }
        self.runner.digests = {}
        self.github = ScanGitHub(images=build_image_set())
        self.github.responses = {}
        self.github.releases = []
        for branch in BRANCHES:
            for index, version in enumerate(BRANCH_VERSIONS[branch]):
                source, component_images = self.sources[(branch, index)]
                self.github.add_release(
                    f"v{version}",
                    source["source_sha"],
                    published_at="2026-12-07T17:29:47Z",
                    prerelease=branch != "main",
                    draft=False,
                    target=branch,
                )
                tags = [source["version_tag"], source["immutable_tag"]]
                if source["alias_tag"] is not None:
                    tags.append(source["alias_tag"])
                for component, image in component_images.items():
                    for tag in tags:
                        self.runner.digests[
                            (IMAGE_BY_COMPONENT[component], tag)
                        ] = image["digest"]
        for branch, index, component in ACTIONABLE_LEGS:
            image = self.images[(branch, index, component)]
            add_vulnerability(image["report"], component)
        suppressed = self.images[SUPPRESSED_LEG]
        add_vulnerability(suppressed["report"], suppressed["component"])
        self.register_path.write_text(
            json.dumps(
                {
                    "version": 1,
                    "exceptions": [
                        exception_for_image(
                            suppressed,
                            artifact=f"{SUPPRESSED_LEG[0]}/"
                            f"{suppressed['component']}/linux-amd64",
                        )
                    ],
                }
            ),
            encoding="utf-8",
        )
        for branch, index, component in OPERATIONAL_LEGS:
            self.runner.scan_failures.add(
                self.images[(branch, index, component)]["subject"]
            )

    def test_four_active_branches_scan_finalize_and_report_all_96_legs(self):
        scanner = Scanner(
            repository=REPOSITORY,
            trusted_branch="alpha",
            scanned_commit=SCANNED_COMMIT,
            inventory_path=self.inventory_path,
            register_path=self.register_path,
            scratch=self.scratch,
            crane_bin="/tools/crane",
            trivy_bin="/tools/trivy",
            github=self.github,
            runner=self.runner,
            token="test-token-value",
            actor="tester",
            now=lambda: FIXED_NOW,
            summary_path=self.scratch / "summary.json",
        )
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            status, summary = scanner.scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        self.assertEqual(validate_summary(summary), summary)
        self.assertEqual(len(summary["branches"]), len(BRANCHES))
        self.assertEqual(
            sum(len(branch["legs"]) for branch in summary["branches"]),
            MAX_LEGS,
        )
        expected_outcomes = {}
        for branch in summary["branches"]:
            branch_name = branch["branch"]
            self.assertIsNone(branch["error"])
            self.assertEqual(len(branch["legs"]), MAX_LEGS_PER_BRANCH)
            for leg in branch["legs"]:
                key = (branch_name, leg["source_id"], leg["component"])
                if (branch_name, int(leg["source_id"].rsplit("-", 1)[1]), leg["component"]) in OPERATIONAL_LEGS:
                    self.assertEqual(leg["outcome"], "operational")
                    self.assertEqual(leg["stage"], "scan")
                    self.assertEqual(leg["error"], "scan-failed")
                    self.assertIsNone(leg["finding_count"])
                    self.assertIsNone(leg["actionable_count"])
                elif (branch_name, int(leg["source_id"].rsplit("-", 1)[1]), leg["component"]) in ACTIONABLE_LEGS:
                    self.assertEqual(leg["outcome"], "actionable")
                    self.assertEqual(leg["finding_count"], 1)
                    self.assertEqual(leg["actionable_count"], 1)
                elif (branch_name, int(leg["source_id"].rsplit("-", 1)[1]), leg["component"]) == SUPPRESSED_LEG:
                    self.assertEqual(leg["outcome"], "clean")
                    self.assertEqual(leg["finding_count"], 1)
                    self.assertEqual(leg["actionable_count"], 0)
                else:
                    self.assertEqual(leg["outcome"], "clean")
                    self.assertEqual(leg["finding_count"], 0)
                    self.assertEqual(leg["actionable_count"], 0)
                expected_outcomes[key] = leg["outcome"]
        identities = {
            (branch["branch"], leg["source_id"], leg["component"])
            for branch in summary["branches"]
            for leg in branch["legs"]
        }
        expected_identities = {
            (branch, f"{branch}-source-{index}", component)
            for branch in BRANCHES
            for index in range(MAX_SOURCES_PER_BRANCH)
            for component in COMPONENTS
        }
        self.assertEqual(identities, expected_identities)
        self.assertNotIn("private scanner diagnostic", stdout.getvalue())
        self.assertNotIn("test-token-value", stdout.getvalue())
        output_path = self.root / "github-output"
        with contextlib.redirect_stdout(io.StringIO()):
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
        self.assertLessEqual(
            len(values["summary_b64"].encode("utf-16-le")),
            MAX_GITHUB_OUTPUT_BYTES,
        )
        client = FakeReportGitHub()
        client.labels.add(LABEL)
        report_stdout = io.StringIO()
        self.assertEqual(
            run_report(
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
                output=lambda line: report_stdout.write(line + "\n"),
            ),
            0,
        )
        self.assertEqual(len(client.issues), len(BRANCHES))
        seen = {}
        for issue in client.issues:
            body = issue["body"]
            self.assertLessEqual(len(body), MAX_ISSUE_BODY)
            matched_branch = next(
                branch for branch in BRANCHES if marker_line(branch) in body
            )
            self.assertNotIn("private scanner diagnostic", body)
            self.assertNotIn("test-token-value", body)
            self.assertNotIn("CVE-", body)
            lines = [
                line
                for line in body.splitlines()
                if line.startswith("- `") and "/linux-amd64`:" in line
            ]
            self.assertEqual(len(lines), MAX_LEGS_PER_BRANCH)
            for line in lines:
                parts = line.split("`")
                source_id = parts[1]
                component = parts[3].split("/", 1)[0]
                self.assertTrue(
                    line.startswith(f"- `{source_id}` / `{component}/linux-amd64`:")
                )
                seen[(matched_branch, source_id, component)] = line
            if matched_branch == "alpha":
                self.assertIn("- Result: `both`", body)
            elif matched_branch == "beta":
                self.assertIn("- Result: `findings`", body)
            elif matched_branch == "dev":
                self.assertIn("- Result: `operational`", body)
            else:
                self.assertIn("- Result: `both`", body)
        self.assertEqual(set(seen), set(expected_outcomes))
        for key, outcome in expected_outcomes.items():
            line = seen[key]
            self.assertIn(f"outcome `{outcome}`", line)
            if outcome == "operational":
                self.assertIn("stage `scan`, error `scan-failed`", line)
            elif key in {
                (branch, f"{branch}-source-{index}", component)
                for branch, index, component in ACTIONABLE_LEGS
            }:
                self.assertIn("1 actionable of 1 findings", line)
            elif key == (
                SUPPRESSED_LEG[0],
                f"{SUPPRESSED_LEG[0]}-source-{SUPPRESSED_LEG[1]}",
                SUPPRESSED_LEG[2],
            ):
                self.assertIn("0 actionable of 1 findings", line)
            else:
                self.assertIn("0 actionable of 0 findings", line)


if __name__ == "__main__":
    unittest.main()
