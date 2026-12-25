"""Offline end-to-end tests for weekly releases with SemVer build metadata."""

import copy
import io
import json
import sys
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
    IMAGE_BY_COMPONENT,
    LABEL,
    REPOSITORY,
    decode_summary,
    summary_result,
    validate_summary,
)
from weekly_inventory import validate_inventory
from weekly_report import run_report
from weekly_scan_test_support import FakeRunner, ScanGitHub, ScanTestCase
from weekly_test_support import SCANNED_COMMIT, add_vulnerability, build_image
from test_weekly_report import FakeReportGitHub


METADATA_VERSION = "1.2.0-alpha.4+build.7"
METADATA_TAG = f"v{METADATA_VERSION}"
METADATA_VERSION_TAG = "1.2.0-alpha.4_build.7"
METADATA_SHA = "a" * 40
METADATA_PIN = "1.2.0-alpha.4_build.7__aaaaaaaaaaaa"


class MetadataRolloverEndToEndTests(ScanTestCase):
    def write_metadata_inventory(self, images):
        candidate = copy.deepcopy(self.inventory_template)
        alpha = next(
            channel for channel in candidate["channels"] if channel["branch"] == "alpha"
        )
        alpha["sources"] = [
            {
                "id": "alpha-metadata-current",
                "kind": "channel",
                "release_tag": METADATA_TAG,
                "version": METADATA_VERSION,
                "source_sha": METADATA_SHA,
                "alias_tag": "alpha",
                "version_tag": METADATA_VERSION_TAG,
                "immutable_tag": METADATA_PIN,
                "expected_digests": {
                    component: images[component]["digest"]
                    for component in COMPONENTS
                },
            }
        ]
        validate_inventory(candidate)
        path = Path(self.temp) / "metadata-inventory.json"
        path.write_text(json.dumps(candidate), encoding="utf-8")
        self.inventory_path = path

    def configure_metadata_inventory(self):
        images = {
            component: build_image(
                component,
                f"metadata-{component}",
                version=METADATA_VERSION,
            )
            for component in COMPONENTS
        }
        self.images = {
            ("current", component): image for component, image in images.items()
        }
        self.github = ScanGitHub(images=self.images)
        self.github.releases = []
        self.github.add_release(
            METADATA_TAG,
            METADATA_SHA,
            published_at="2026-12-20T12:00:00Z",
        )
        self.runner = FakeRunner(images=self.images)
        for component, image in images.items():
            self.runner.by_subject[image["subject"]] = image
            for tag in ("alpha", METADATA_VERSION_TAG, METADATA_PIN):
                self.runner.digests[(IMAGE_BY_COMPONENT[component], tag)] = image[
                    "digest"
                ]
        self.write_metadata_inventory(images)
        return images

    def replace_metadata_image(self, images, component, image):
        images[component] = image
        self.images[("current", component)] = image
        self.runner.by_subject[image["subject"]] = image
        for tag in ("alpha", METADATA_VERSION_TAG, METADATA_PIN):
            self.runner.digests[(IMAGE_BY_COMPONENT[component], tag)] = image["digest"]
        self.write_metadata_inventory(images)

    def test_metadata_rollover_inventory_scan_summary_and_report_end_to_end(self):
        images = self.configure_metadata_inventory()
        add_vulnerability(images["api"]["report"], "api")
        status, summary, output = self.run_scan()
        self.assertEqual(status, 1)
        self.assertEqual(summary_result(summary), "findings")
        self.assertEqual(validate_summary(summary), summary)
        self.assertEqual(len(summary["branches"]), 1)
        branch = summary["branches"][0]
        self.assertEqual(branch["branch"], "alpha")
        self.assertIsNone(branch["error"])
        self.assertEqual(len(branch["legs"]), 3)
        for leg in branch["legs"]:
            self.assertEqual(leg["version"], METADATA_VERSION)
            self.assertEqual(leg["release_tag"], METADATA_TAG)
            self.assertEqual(leg["source_sha"], METADATA_SHA)
            self.assertEqual(leg["digest"], images[leg["component"]]["digest"])
            self.assertEqual(leg["subject"], images[leg["component"]]["subject"])
            if leg["component"] == "api":
                self.assertEqual(leg["outcome"], "actionable")
                self.assertEqual(leg["finding_count"], 1)
                self.assertEqual(leg["actionable_count"], 1)
            else:
                self.assertEqual(leg["outcome"], "clean")
                self.assertEqual(leg["finding_count"], 0)
                self.assertEqual(leg["actionable_count"], 0)
        self.assertIn(f"version={METADATA_VERSION}", output)
        digest_refs = [
            call["args"][-1]
            for call in self.runner.calls
            if call["name"] == "crane" and call["args"][1] == "digest"
        ]
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:alpha", digest_refs)
            self.assertIn(f"{image}:{METADATA_VERSION_TAG}", digest_refs)
            self.assertIn(f"{image}:{METADATA_PIN}", digest_refs)
        for reference in digest_refs:
            self.assertNotIn("+", reference.rsplit(":", 1)[1])

        output_file = Path(self.temp) / "github-output"
        finalized, result = weekly_vulnerability.finalize_scan(
            self.scratch / "summary.json",
            "1",
            trusted_branch="alpha",
            scanned_commit=SCANNED_COMMIT,
            repository=REPOSITORY,
            github_output=output_file,
        )
        self.assertEqual(result, "findings")
        self.assertEqual(finalized, summary)
        values = dict(
            line.split("=", 1)
            for line in output_file.read_text(encoding="utf-8").splitlines()
        )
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
        self.assertEqual(len(client.issues), 1)
        body = client.issues[0]["body"]
        self.assertIn(f"version `{METADATA_VERSION}`", body)
        self.assertIn(f"source commit `{METADATA_SHA}`", body)
        self.assertIn(f"digest `{images['api']['digest']}`", body)
        self.assertIn("1 actionable of 1 findings", body)

    def test_runtime_version_metadata_must_match_exactly(self):
        for index, runtime_version in enumerate(
            (
                "1.2.0-alpha.4",
                "1.2.0-alpha.4+build.8",
                "1.2.0-alpha.4_build.7",
            )
        ):
            with self.subTest(runtime_version=runtime_version):
                self.setUp()
                images = self.configure_metadata_inventory()
                wrong = build_image(
                    "api",
                    f"metadata-runtime-{index}",
                    version=runtime_version,
                )
                self.replace_metadata_image(images, "api", wrong)
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                leg = self.leg(summary, "alpha-metadata-current", "api")
                self.assertEqual(leg["outcome"], "operational")
                self.assertEqual(leg["stage"], "platform")
                self.assertEqual(leg["error"], "image-version-mismatch")
                for component in ("migrate", "converter"):
                    self.assertEqual(
                        self.leg(
                            summary, "alpha-metadata-current", component
                        )["outcome"],
                        "clean",
                    )

    def test_metadata_digest_pin_mismatch_fails_closed(self):
        images = self.configure_metadata_inventory()
        candidate = json.loads(self.inventory_path.read_text(encoding="utf-8"))
        alpha = next(
            channel for channel in candidate["channels"] if channel["branch"] == "alpha"
        )
        alpha["sources"][0]["expected_digests"]["api"] = "sha256:" + "f" * 64
        validate_inventory(candidate)
        path = Path(self.temp) / "metadata-inventory-mismatch.json"
        path.write_text(json.dumps(candidate), encoding="utf-8")
        self.inventory_path = path
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        leg = self.leg(summary, "alpha-metadata-current", "api")
        self.assertEqual(leg["outcome"], "operational")
        self.assertEqual(leg["stage"], "tag-coherence")
        self.assertEqual(leg["error"], "expected-digest-mismatch")
        self.assertIsNone(leg["digest"])
        self.assertIsNone(leg["subject"])
        scanned_subjects = [
            call["args"][-1]
            for call in self.runner.calls
            if call["name"] == "trivy" and call["args"][1] == "image"
        ]
        self.assertNotIn(images["api"]["subject"], scanned_subjects)
        for component in ("migrate", "converter"):
            self.assertEqual(
                self.leg(summary, "alpha-metadata-current", component)["outcome"],
                "clean",
            )


if __name__ == "__main__":
    unittest.main()
