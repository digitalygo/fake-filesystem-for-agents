"""Offline active-channel published-release discovery tests for weekly monitoring."""

import io
import json
import subprocess
import sys
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import (
    COMPONENTS,
    IMAGE_BY_COMPONENT,
    LABEL,
    REPOSITORY,
    docker_tag_for_version,
    encode_summary,
    immutable_tag_for_version,
    summary_result,
)
from weekly_report import run_report
from weekly_scan_test_support import (
    RELEASES_PATH,
    ScanTestCase,
    install_index_wrapping_reviewed_child,
)
from weekly_test_support import (
    CURRENT_SHA,
    CURRENT_VERSION,
    SCANNED_COMMIT,
    add_vulnerability,
)
from test_weekly_report import FakeReportGitHub


RETIRED_ALPHA_2_SHA = "d446afa866b6ddd7754617307cdbcd351d46e25b"
RETIRED_ALPHA_4_SHA = "82f727638090c4aaa2bce874633de827b33a9385"
RETIRED_RELEASES = (
    ("1.1.0-alpha.2", RETIRED_ALPHA_2_SHA),
    ("1.1.0-alpha.4", RETIRED_ALPHA_4_SHA),
)


def release_tags(version, sha):
    return (
        docker_tag_for_version(version),
        immutable_tag_for_version(version, sha[:12]),
    )


class ActiveDiscoveryTests(ScanTestCase):
    def add_release(
        self,
        version,
        sha,
        *,
        published_at="2026-12-20T12:00:00Z",
        target="alpha",
    ):
        return self.github.add_release(
            f"v{version}",
            sha,
            published_at=published_at,
            prerelease=True,
            target=target,
        )

    def expose_release(
        self,
        version,
        sha,
        *,
        components=COMPONENTS,
        tags="both",
        digest="sha256:" + "7" * 64,
        overrides=None,
    ):
        version_tag, pin_tag = release_tags(version, sha)
        selected = {
            "both": (version_tag, pin_tag),
            "version": (version_tag,),
            "pin": (pin_tag,),
        }[tags]
        for component in components:
            image = IMAGE_BY_COMPONENT[component]
            for tag in selected:
                digest_value = digest
                if overrides and (component, tag) in overrides:
                    digest_value = overrides[(component, tag)]
                self.runner.digests[(image, tag)] = digest_value
        return version_tag, pin_tag

    def digest_refs(self):
        return [
            call["args"][-1]
            for call in self.runner.calls
            if call["name"] == "crane" and call["args"][1] == "digest"
        ]

    def branch_entry(self, summary, branch="alpha"):
        return next(
            (entry for entry in summary["branches"] if entry["branch"] == branch),
            None,
        )

    def assert_retired_tags_not_probed(self, version, *shas):
        refs = set(self.digest_refs())
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertNotIn(f"{image}:{docker_tag_for_version(version)}", refs)
            for sha in shas:
                self.assertNotIn(
                    f"{image}:{immutable_tag_for_version(version, sha[:12])}",
                    refs,
                )

    def assert_reviewed_legs_clean(self, summary):
        for source_id in ("alpha-current", "alpha-rollback-v1.1.0-alpha.3"):
            for component in COMPONENTS:
                leg = self.leg(summary, source_id, component)
                self.assertEqual(leg["outcome"], "clean")
                self.assertEqual(leg["finding_count"], 0)

    def test_unpublished_and_retired_releases_do_not_flag_clean_scan(self):
        self.add_release("1.1.0-alpha.5", "5" * 40)
        self.add_release("1.1.0-alpha.7", "7" * 40)
        self.add_release("1.1.0-alpha.2", RETIRED_ALPHA_2_SHA)
        self.add_release("1.1.0-alpha.4", RETIRED_ALPHA_4_SHA)
        retired_refs = []
        for version, sha in (
            ("1.1.0-alpha.2", RETIRED_ALPHA_2_SHA),
            ("1.1.0-alpha.4", RETIRED_ALPHA_4_SHA),
        ):
            version_tag, pin_tag = self.expose_release(version, sha)
            retired_refs.extend([version_tag, pin_tag])

        status, summary, output = self.run_scan()

        self.assertEqual(status, 0)
        self.assertEqual(summary_result(summary), "clean")
        entry = self.branch_entry(summary)
        self.assertIsNone(entry["error"])
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary)
        current = self.leg(summary, "alpha-current", "api")
        rollback = self.leg(summary, "alpha-rollback-v1.1.0-alpha.3", "api")
        self.assertEqual(current["version"], "1.1.0-alpha.6")
        self.assertEqual(rollback["version"], "1.1.0-alpha.3")
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            for retired_reference in retired_refs:
                self.assertNotIn(f"{image}:{retired_reference}", refs)
        self.assertNotIn("outcome=operational", output)

    def test_alias_unchanged_unreviewed_promotion_retains_existing_findings(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        self.add_release("1.1.0-alpha.7", "7" * 40)
        status_before, summary_before, _ = self.run_scan()
        self.assertEqual(status_before, 1)
        self.assertEqual(summary_result(summary_before), "findings")
        self.assertIsNone(self.branch_entry(summary_before)["error"])
        self.assertEqual(
            self.leg(summary_before, "alpha-current", "api")["outcome"],
            "actionable",
        )

        version_tag, pin_tag = self.expose_release(
            "1.1.0-alpha.7",
            "7" * 40,
            digest="sha256:" + "8" * 64,
        )
        status_after, summary_after, output = self.run_scan()

        self.assertEqual(status_after, 2)
        self.assertEqual(summary_result(summary_after), "both")
        entry = self.branch_entry(summary_after)
        self.assertEqual(entry["error"], "unreviewed-release")
        self.assertEqual(len(entry["legs"]), 6)
        current_api = self.leg(summary_after, "alpha-current", "api")
        self.assertEqual(current_api["outcome"], "actionable")
        self.assertEqual(current_api["actionable_count"], 1)
        self.assertEqual(current_api["digest"], self.images[("current", "api")]["digest"])
        for component in COMPONENTS:
            if component != "api":
                self.assertEqual(
                    self.leg(summary_after, "alpha-current", component)["outcome"],
                    "clean",
                )
            self.assertEqual(
                self.leg(summary_after, "alpha-rollback-v1.1.0-alpha.3", component)[
                    "outcome"
                ],
                "clean",
            )
            image = IMAGE_BY_COMPONENT[component]
            self.assertEqual(
                self.runner.digests[(image, "alpha")],
                self.images[("current", component)]["digest"],
            )
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)
        self.assertIn("branch=alpha outcome=operational error=unreviewed-release", output)

    def test_partial_release_promotion_is_operational_before_and_after_completion(self):
        self.add_release("1.1.0-alpha.7", "7" * 40)
        status_before, summary_before, _ = self.run_scan()
        self.assertEqual(status_before, 0)
        self.assertIsNone(self.branch_entry(summary_before)["error"])

        version_tag, pin_tag = self.expose_release(
            "1.1.0-alpha.7", "7" * 40, tags="version"
        )
        status_partial, summary_partial, output = self.run_scan()
        self.assertEqual(status_partial, 2)
        self.assertEqual(summary_result(summary_partial), "operational")
        entry = self.branch_entry(summary_partial)
        self.assertEqual(entry["error"], "partial-release-tags")
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary_partial)
        self.assertIn(
            "branch=alpha outcome=operational error=partial-release-tags",
            output,
        )
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)

        for component in COMPONENTS:
            self.runner.digests[
                (IMAGE_BY_COMPONENT[component], pin_tag)
            ] = "sha256:" + "7" * 64
        status_complete, summary_complete, _ = self.run_scan()
        self.assertEqual(status_complete, 2)
        self.assertEqual(
            self.branch_entry(summary_complete)["error"], "unreviewed-release"
        )
        self.assertEqual(len(self.branch_entry(summary_complete)["legs"]), 6)
        self.assert_reviewed_legs_clean(summary_complete)

    def test_partial_tag_variants_are_operational(self):
        variants = (
            "version-only",
            "pin-only",
            "component-missing",
            "digest-disagreement",
        )
        for variant in variants:
            with self.subTest(variant=variant):
                self.setUp()
                self.add_release("1.1.0-alpha.7", "7" * 40)
                if variant == "version-only":
                    self.expose_release(
                        "1.1.0-alpha.7", "7" * 40, tags="version"
                    )
                elif variant == "pin-only":
                    self.expose_release(
                        "1.1.0-alpha.7", "7" * 40, tags="pin"
                    )
                elif variant == "component-missing":
                    self.expose_release(
                        "1.1.0-alpha.7",
                        "7" * 40,
                        components=("api", "migrate"),
                    )
                else:
                    version_tag, _ = release_tags("1.1.0-alpha.7", "7" * 40)
                    self.expose_release(
                        "1.1.0-alpha.7",
                        "7" * 40,
                        overrides={
                            ("api", version_tag): "sha256:" + "9" * 64
                        },
                    )
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "operational")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "partial-release-tags")
                self.assertEqual(len(entry["legs"]), 6)
                self.assert_reviewed_legs_clean(summary)

    def test_active_release_discovery_resolves_top_level_tag_digests_without_platform(self):
        sha = "7" * 40
        version = "1.1.0-alpha.7"
        self.add_release(version, sha)
        version_tag, pin_tag = release_tags(version, sha)
        for component in COMPONENTS:
            install_index_wrapping_reviewed_child(
                self.runner,
                self.images,
                "current",
                component,
                tags=(version_tag,),
                extra_architecture="arm64",
            )
            install_index_wrapping_reviewed_child(
                self.runner,
                self.images,
                "current",
                component,
                tags=(pin_tag,),
                extra_architecture="s390x",
            )
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary)
        self.assertEqual(entry["error"], "partial-release-tags")
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary)
        digest_calls = [
            call["args"]
            for call in self.runner.calls
            if call["name"] == "crane" and call["args"][1] == "digest"
        ]
        for args in digest_calls:
            self.assertEqual(args[:2], ["/tools/crane", "digest"])
            self.assertEqual(len(args), 3)
            self.assertNotIn("--platform", args)
        refs = [args[-1] for args in digest_calls]
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)

    def test_alias_free_older_recovery_is_detected_below_unpublished_newer_release(self):
        self.add_release("1.1.0-alpha.7", "7" * 40)
        self.add_release("1.1.0-alpha.8", "8" * 40)
        version_tag, pin_tag = self.expose_release(
            "1.1.0-alpha.7",
            "7" * 40,
            digest="sha256:" + "8" * 64,
        )
        status, summary, output = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary)
        self.assertEqual(entry["error"], "unreviewed-release")
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary)
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)
            self.assertEqual(
                self.runner.digests[(image, "alpha")],
                self.images[("current", component)]["digest"],
            )
        self.assertIn("error=unreviewed-release", output)

    def test_unreviewed_release_and_existing_findings_are_reported_together(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        self.add_release("1.1.0-alpha.7", "7" * 40)
        self.expose_release("1.1.0-alpha.7", "7" * 40)
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        client = FakeReportGitHub()
        client.labels.add(LABEL)
        output = io.StringIO()
        result = run_report(
            summary_b64=encode_summary(summary),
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
        self.assertEqual(result, 0)
        self.assertEqual(len(client.issues), 1)
        body = client.issues[0]["body"]
        self.assertIn("orchestration error: `unreviewed-release`", body)
        self.assertIn("Result: `both`", body)
        self.assertIn("outcome `actionable`", body)
        self.assertIn("1 actionable of 1 findings", body)

    def test_release_discovery_auth_and_timeout_fail_operationally_with_findings(self):
        cases = (
            (
                "auth",
                b"Error: GET https://ghcr.io/v2/digitalygo/fake-filesystem-for-agents-api/"
                b"manifests/1.1.0-alpha.7: UNAUTHORIZED: authentication required\n",
            ),
            ("timeout", subprocess.TimeoutExpired("crane", 120)),
        )
        for name, failure in cases:
            with self.subTest(case=name):
                self.setUp()
                add_vulnerability(self.images[("current", "api")]["report"], "api")
                self.add_release("1.1.0-alpha.7", "7" * 40)
                version_tag, _ = release_tags("1.1.0-alpha.7", "7" * 40)
                key = (IMAGE_BY_COMPONENT["api"], version_tag)
                if isinstance(failure, Exception):
                    self.runner.digests[key] = "sha256:" + "7" * 64
                    self.runner.digest_overrides[key] = failure
                else:
                    self.runner.digest_stderr[key] = failure
                status, summary, output = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "both")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "release-discovery-failed")
                self.assertEqual(len(entry["legs"]), 6)
                self.assertEqual(
                    self.leg(summary, "alpha-current", "api")["outcome"],
                    "actionable",
                )
                self.assertNotIn("private", output)
                self.assertNotIn("test-token-value", output)

    def test_release_listing_failure_is_operational_and_preserves_findings(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        self.github.failures.add(RELEASES_PATH)
        status, summary, output = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        entry = self.branch_entry(summary)
        self.assertEqual(entry["error"], "release-discovery-failed")
        self.assertEqual(len(entry["legs"]), 6)
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["actionable_count"], 1
        )
        self.assertNotIn("private", output)

    def test_retired_release_replacement_tags_are_not_probed_after_revision_mismatch(self):
        moved_sha = "9" * 40
        for version, retired_sha in RETIRED_RELEASES:
            with self.subTest(version=version):
                self.setUp()
                self.add_release(version, moved_sha)
                self.expose_release(version, moved_sha)
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "operational")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "release-discovery-failed")
                self.assertEqual(len(entry["legs"]), 6)
                self.assert_reviewed_legs_clean(summary)
                self.assert_retired_tags_not_probed(version, moved_sha, retired_sha)

    def test_retired_branch_target_revision_mismatch_is_operational_before_registry_probes(self):
        moved_sha = "9" * 40
        for version, retired_sha in RETIRED_RELEASES:
            with self.subTest(version=version):
                self.setUp()
                self.add_release(version, moved_sha)
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "operational")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "release-discovery-failed")
                self.assertEqual(len(entry["legs"]), 6)
                self.assert_reviewed_legs_clean(summary)
                self.assert_retired_tags_not_probed(version, moved_sha, retired_sha)

    def test_retired_branch_target_mismatch_preserves_findings_without_replacement_tags(self):
        moved_sha = "9" * 40
        for version, retired_sha in RETIRED_RELEASES:
            with self.subTest(version=version):
                self.setUp()
                add_vulnerability(self.images[("current", "api")]["report"], "api")
                self.add_release(version, moved_sha)
                status, summary, output = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "both")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "release-discovery-failed")
                self.assertEqual(len(entry["legs"]), 6)
                current_api = self.leg(summary, "alpha-current", "api")
                self.assertEqual(current_api["outcome"], "actionable")
                self.assertEqual(current_api["actionable_count"], 1)
                self.assertNotIn(moved_sha, output)
                self.assertNotIn(moved_sha, json.dumps(summary))
                self.assert_retired_tags_not_probed(version, moved_sha, retired_sha)

    def test_exact_target_sha_moved_tag_fails_operationally_and_preserves_findings(self):
        for version, retired_sha in RETIRED_RELEASES:
            with self.subTest(version=version):
                self.setUp()
                add_vulnerability(self.images[("current", "api")]["report"], "api")
                moved_sha = "9" * 40
                self.add_release(version, retired_sha, target=retired_sha)
                tag_object_sha = "c" * 40
                self.github.responses[
                    f"repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/v{version}"
                ]["object"] = {"type": "tag", "sha": tag_object_sha}
                self.github.responses[
                    f"repos/digitalygo/fake-filesystem-for-agents/git/tags/{tag_object_sha}"
                ] = {"object": {"type": "commit", "sha": moved_sha}}
                status, summary, output = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "both")
                entry = self.branch_entry(summary)
                self.assertEqual(entry["error"], "release-discovery-failed")
                self.assertEqual(len(entry["legs"]), 6)
                current_api = self.leg(summary, "alpha-current", "api")
                self.assertEqual(current_api["outcome"], "actionable")
                self.assertEqual(current_api["actionable_count"], 1)
                self.assertNotIn(moved_sha, output)
                self.assertNotIn(moved_sha, json.dumps(summary))
                self.assert_retired_tags_not_probed(version, moved_sha, retired_sha)

    def test_reviewed_exact_target_sha_moved_tag_fails_discovery_operationally(self):
        tag = f"v{CURRENT_VERSION}"
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/releases/tags/{tag}"
        ]["target_commitish"] = CURRENT_SHA
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/{tag}"
        ]["object"]["sha"] = "f" * 40
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        entry = self.branch_entry(summary)
        self.assertEqual(entry["error"], "release-discovery-failed")
        for component in COMPONENTS:
            leg = self.leg(summary, "alpha-current", component)
            self.assertEqual(leg["outcome"], "operational")
            self.assertEqual(leg["stage"], "release")
            self.assertEqual(leg["error"], "source-revision-mismatch")
            self.assertEqual(
                self.leg(
                    summary, "alpha-rollback-v1.1.0-alpha.3", component
                )["outcome"],
                "clean",
            )

    def test_genuine_retired_release_with_exact_target_and_annotated_tag_is_filtered(self):
        for version, sha in RETIRED_RELEASES:
            with self.subTest(version=version):
                self.setUp()
                self.add_release(version, sha, target=sha)
                tag_object_sha = "c" * 40
                ref_path = (
                    "repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/"
                    f"v{version}"
                )
                self.github.responses[ref_path]["object"] = {
                    "type": "tag",
                    "sha": tag_object_sha,
                }
                self.github.responses[
                    f"repos/digitalygo/fake-filesystem-for-agents/git/tags/{tag_object_sha}"
                ] = {"object": {"type": "commit", "sha": sha}}
                version_tag, pin_tag = self.expose_release(version, sha)
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 0)
                self.assertEqual(summary_result(summary), "clean")
                entry = self.branch_entry(summary)
                self.assertIsNone(entry["error"])
                self.assert_reviewed_legs_clean(summary)
                refs = self.digest_refs()
                for component in COMPONENTS:
                    image = IMAGE_BY_COMPONENT[component]
                    self.assertNotIn(f"{image}:{version_tag}", refs)
                    self.assertNotIn(f"{image}:{pin_tag}", refs)
                paths = [path for path, _ in self.github.calls]
                self.assertIn(ref_path, paths)
                self.assertNotIn(
                    "repos/digitalygo/fake-filesystem-for-agents/releases/tags/"
                    f"v{version}",
                    paths,
                )

    def test_active_discovery_covers_more_than_thirty_two_published_candidates(self):
        for index in range(1, 32):
            self.add_release(f"1.1.0-alpha.{100 + index}", f"{index:040x}")
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 0)
        entry = self.branch_entry(summary)
        self.assertIsNone(entry["error"])
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary)

    def test_long_retired_history_pagination_and_old_unreviewed_coverage(self):
        alpha = next(
            channel
            for channel in self.inventory_template["channels"]
            if channel["branch"] == "alpha"
        )
        retired = []
        for index in range(17):
            version = f"1.1.0-alpha.{20 + index}"
            sha = f"{index + 1:040x}"
            retired.append((version, sha))
        alpha["retired"] = [
            {
                "version": version,
                "release_tag": f"v{version}",
                "source_sha": sha,
                "reason": "Reviewed retired alpha history outside supported coverage.",
            }
            for version, sha in retired
        ]
        for index in range(70):
            self.github.add_release(
                f"v9.0.0-alpha.{index + 1}",
                f"{index + 1:040x}",
                published_at=None,
                prerelease=True,
                draft=True,
                target="alpha",
            )
        for version, sha in retired:
            self.add_release(version, sha, target=sha)
            self.expose_release(version, sha)
        for index in range(14):
            self.add_release(
                f"1.1.0-alpha.{40 + index}",
                f"{index + 101:040x}",
                target=f"{index + 101:040x}",
            )
        old_version = "1.1.0-alpha.1"
        old_sha = "d" * 40
        self.add_release(old_version, old_sha, target=old_sha)
        self.expose_release(old_version, old_sha)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary)
        self.assertEqual(entry["error"], "unreviewed-release")
        self.assertEqual(len(entry["legs"]), 6)
        self.assert_reviewed_legs_clean(summary)
        refs = self.digest_refs()
        for version, sha in retired:
            version_tag, pin_tag = release_tags(version, sha)
            for component in COMPONENTS:
                image = IMAGE_BY_COMPONENT[component]
                self.assertNotIn(f"{image}:{version_tag}", refs)
                self.assertNotIn(f"{image}:{pin_tag}", refs)
        github_paths = [path for path, _ in self.github.calls]
        for version, _ in retired:
            self.assertIn(
                "repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/"
                f"v{version}",
                github_paths,
                version,
            )
            self.assertNotIn(
                "repos/digitalygo/fake-filesystem-for-agents/releases/tags/"
                f"v{version}",
                github_paths,
                version,
            )


if __name__ == "__main__":
    unittest.main()
