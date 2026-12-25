"""Offline conditional-channel discovery tests for weekly monitoring."""

import json
import subprocess
import sys
import unittest
from dataclasses import replace
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import (
    COMPONENTS,
    IMAGE_BY_COMPONENT,
    REPOSITORY,
    docker_tag_for_version,
    immutable_tag_for_version,
    summary_result,
)
from weekly_inventory import (
    InventoryChannel,
    InventorySource,
    load_inventory,
)
from weekly_scan import LegError, _load_published_releases
from weekly_scan_test_support import (
    RELEASES_PATH,
    ScanTestCase,
    install_index_wrapping_reviewed_child,
)
from weekly_test_support import add_vulnerability


def release_tags(version, sha):
    return (
        docker_tag_for_version(version),
        immutable_tag_for_version(version, sha[:12]),
    )


def release_record(
    tag,
    *,
    release_id,
    draft=False,
    prerelease=True,
    published_at="2026-12-20T12:00:00Z",
    target_commitish="e" * 40,
):
    return {
        "id": release_id,
        "tag_name": tag,
        "draft": draft,
        "prerelease": prerelease,
        "published_at": published_at,
        "target_commitish": target_commitish,
    }


class ConditionalDiscoveryTests(ScanTestCase):
    def add_release(
        self,
        branch,
        version,
        sha,
        *,
        published_at="2026-12-20T12:00:00Z",
        target=None,
        release_id=None,
        draft=False,
        include_list=True,
    ):
        return self.github.add_release(
            f"v{version}",
            sha,
            published_at=published_at,
            prerelease=branch != "main",
            draft=draft,
            target=sha if target is None else target,
            release_id=release_id,
            include_list=include_list,
        )

    def expose_tags(self, version, sha, *, components=COMPONENTS):
        version_tag, pin_tag = release_tags(version, sha)
        for component in components:
            image = IMAGE_BY_COMPONENT[component]
            digest = self.images[("current", component)]["digest"]
            for tag in (version_tag, pin_tag):
                self.runner.digests[(image, tag)] = digest
        return version_tag, pin_tag

    def branch_entry(self, summary, branch):
        return next(
            (entry for entry in summary["branches"] if entry["branch"] == branch),
            None,
        )

    def conditional_reviewed_inventory(
        self,
        version,
        sha,
        *,
        expected_digests="default",
        source_sha=None,
    ):
        bound = load_inventory(self.write_managed_inventory())
        version_tag, pin_tag = release_tags(version, sha)
        if expected_digests == "default":
            expected_digests = {
                component: self.images[("current", component)]["digest"]
                for component in COMPONENTS
            }
        source = InventorySource(
            id="dev-reviewed",
            kind="pinned",
            branch="dev",
            release_tag=f"v{version}",
            version=version,
            source_sha=source_sha or sha,
            alias_tag=None,
            version_tag=version_tag,
            immutable_tag=pin_tag,
            expected_digests=expected_digests,
        )
        channel = InventoryChannel(
            branch="dev",
            status="conditional",
            sources=(source,),
            requirement="Reviewed conditional source fixture.",
        )
        channels = tuple(
            channel if item.branch == "dev" else item for item in bound.channels
        )
        return replace(bound, channels=channels)

    def digest_refs(self):
        return [
            call["args"][-1]
            for call in self.runner.calls
            if call["name"] == "crane" and call["args"][1] == "digest"
        ]

    def test_alias_free_older_shipped_release_is_recovered_and_older_tags_skipped(self):
        oldest_sha = "f" * 40
        shipped_sha = "d" * 40
        newer_sha = "e" * 40
        self.add_release(
            "dev",
            "1.2.0-dev.1",
            oldest_sha,
            published_at="2026-12-01T12:00:00Z",
            target="dev",
        )
        oldest_version_tag, oldest_pin = self.expose_tags("1.2.0-dev.1", oldest_sha)
        self.add_release(
            "dev",
            "1.2.0-dev.2",
            shipped_sha,
            published_at="2026-12-10T12:00:00Z",
            target="dev",
        )
        shipped_version_tag, shipped_pin = self.expose_tags(
            "1.2.0-dev.2", shipped_sha
        )
        self.add_release(
            "dev",
            "1.2.0-dev.3",
            newer_sha,
            published_at="2026-12-20T12:00:00Z",
            target=newer_sha,
        )
        newer_version_tag, newer_pin = release_tags("1.2.0-dev.3", newer_sha)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary, "dev")
        self.assertIsNotNone(entry)
        self.assertEqual(entry["error"], "conditional-channel-activated")
        self.assertEqual(entry["legs"], [])
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{newer_version_tag}", refs)
            self.assertIn(f"{image}:{newer_pin}", refs)
            self.assertIn(f"{image}:{shipped_version_tag}", refs)
            self.assertIn(f"{image}:{shipped_pin}", refs)
            self.assertNotIn(f"{image}:{oldest_version_tag}", refs)
            self.assertNotIn(f"{image}:{oldest_pin}", refs)
            self.assertNotIn(f"{image}:dev", refs)
        self.assertIsNone(self.branch_entry(summary, "beta"))
        self.assertIsNone(self.branch_entry(summary, "main"))

    def test_genuine_release_without_artifacts_does_not_activate_conditional_channels(self):
        self.add_release("dev", "1.2.0-dev.1", "a" * 40)
        self.add_release("beta", "1.2.0-beta.1", "b" * 40)
        self.add_release("main", "1.2.0", "c" * 40)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 0)
        self.assertEqual(summary_result(summary), "clean")
        self.assertEqual([entry["branch"] for entry in summary["branches"]], ["alpha"])
        for branch in ("dev", "beta", "main"):
            self.assertIsNone(self.branch_entry(summary, branch))

    def test_latest_registry_failure_is_operational_without_falling_back(self):
        older_sha = "d" * 40
        newer_sha = "e" * 40
        self.add_release("dev", "1.2.0-dev.1", older_sha, target="dev")
        older_version_tag, older_pin = self.expose_tags("1.2.0-dev.1", older_sha)
        self.add_release("dev", "1.2.0-dev.2", newer_sha)
        newer_version_tag, _ = release_tags("1.2.0-dev.2", newer_sha)
        key = (IMAGE_BY_COMPONENT["api"], newer_version_tag)
        self.runner.digest_stderr[key] = (
            b"Error: GET https://ghcr.io/v2/digitalygo/fake-filesystem-for-agents-api/"
            b"manifests/1.2.0-dev.2: UNAUTHORIZED: denied\n"
        )

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")
        refs = self.digest_refs()
        self.assertIn(f"{IMAGE_BY_COMPONENT['api']}:{newer_version_tag}", refs)
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertNotIn(f"{image}:{older_version_tag}", refs)
            self.assertNotIn(f"{image}:{older_pin}", refs)

    def test_conditional_tag_timeout_is_operational(self):
        sha = "d" * 40
        version = "1.2.0-dev.1"
        self.add_release("dev", version, sha)
        version_tag, _ = release_tags(version, sha)
        key = (IMAGE_BY_COMPONENT["api"], version_tag)
        self.runner.digests[key] = self.images[("current", "api")]["digest"]
        self.runner.digest_overrides[key] = subprocess.TimeoutExpired("crane", 120)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")

    def test_partial_tag_sets_are_operational(self):
        variants = ("version-only", "pin-only", "component-missing")
        for variant in variants:
            with self.subTest(variant=variant):
                self.setUp()
                sha = "d" * 40
                version = "1.2.0-dev.1"
                self.add_release("dev", version, sha)
                version_tag, pin_tag = release_tags(version, sha)
                if variant == "version-only":
                    for component in COMPONENTS:
                        self.runner.digests[
                            (IMAGE_BY_COMPONENT[component], version_tag)
                        ] = self.images[("current", component)]["digest"]
                elif variant == "pin-only":
                    for component in COMPONENTS:
                        self.runner.digests[
                            (IMAGE_BY_COMPONENT[component], pin_tag)
                        ] = self.images[("current", component)]["digest"]
                else:
                    self.expose_tags(version, sha, components=("api", "migrate"))
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "operational")
                entry = self.branch_entry(summary, "dev")
                self.assertEqual(entry["error"], "conditional-channel-activated")
                trivy_calls = [
                    call
                    for call in self.runner.calls
                    if call["name"] == "trivy" and call["args"][1] == "image"
                ]
                self.assertEqual(len(trivy_calls), 6)

    def test_bad_metadata_and_listing_failures_fail_closed(self):
        cases = (
            ("api-failure", lambda github: github.failures.add(RELEASES_PATH)),
            (
                "timeout",
                lambda github: setattr(
                    github, "release_failure", subprocess.TimeoutExpired("github", 30)
                ),
            ),
            (
                "not-list",
                lambda github: github.release_pages.update({1: {"unexpected": True}}),
            ),
            (
                "bad-timestamp",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                "v1.2.0-dev.1",
                                release_id=1,
                                published_at="not-a-time",
                            )
                        ]
                    }
                ),
            ),
            (
                "bad-tag",
                lambda github: github.release_pages.update(
                    {1: [release_record("release-1", release_id=1)]}
                ),
            ),
            (
                "bad-target",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                "v1.2.0-dev.1",
                                release_id=1,
                                target_commitish=123,
                            )
                        ]
                    }
                ),
            ),
            (
                "duplicate-id",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record("v1.2.0-dev.1", release_id=1),
                            release_record("v1.2.0-beta.1", release_id=1),
                        ]
                    }
                ),
            ),
            (
                "duplicate-tag",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record("v1.2.0-dev.1", release_id=1),
                            release_record("v1.2.0-dev.1", release_id=2),
                        ]
                    }
                ),
            ),
            (
                "bad-item",
                lambda github: github.release_pages.update({1: [1]}),
            ),
            (
                "bad-draft",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                "v1.2.0-dev.1", release_id=1, draft="no"
                            )
                        ]
                    }
                ),
            ),
            (
                "bad-prerelease",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                "v1.2.0-dev.1", release_id=1, prerelease="yes"
                            )
                        ]
                    }
                ),
            ),
            (
                "prerelease-mismatch",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                "v1.2.0",
                                release_id=1,
                                prerelease=True,
                                target_commitish="c" * 40,
                            )
                        ]
                    }
                ),
            ),
            (
                "oversized-page",
                lambda github: github.release_pages.update(
                    {
                        1: [
                            release_record(
                                f"v9.0.0-alpha.{index}",
                                release_id=index,
                                draft=True,
                                published_at=None,
                            )
                            for index in range(1, 102)
                        ]
                    }
                ),
            ),
        )
        for name, mutate in cases:
            with self.subTest(case=name):
                self.setUp()
                add_vulnerability(self.images[("current", "api")]["report"], "api")
                mutate(self.github)
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "both")
                current_api = self.leg(summary, "alpha-current", "api")
                self.assertEqual(current_api["outcome"], "actionable")
                self.assertEqual(current_api["actionable_count"], 1)
                for branch in ("dev", "beta", "main"):
                    entry = self.branch_entry(summary, branch)
                    self.assertEqual(
                        entry["error"], "conditional-channel-probe-failed"
                    )
                    self.assertEqual(entry["legs"], [])

    def test_oversized_release_version_is_operational_for_its_branch(self):
        self.github.release_pages = {
            1: [
                release_record(
                    "v1.2.0-dev.1+" + "a" * 130,
                    release_id=1,
                )
            ]
        }

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")
        self.assertIsNone(self.branch_entry(summary, "beta"))
        self.assertIsNone(self.branch_entry(summary, "main"))

    def test_unresolvable_branch_target_release_tag_is_operational(self):
        self.github.release_pages = {
            1: [
                release_record(
                    "v1.2.0-dev.1",
                    release_id=1,
                    target_commitish="dev",
                )
            ]
        }

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")

    def test_malformed_release_tag_reference_is_operational(self):
        version = "1.2.0-dev.1"
        self.github.release_pages = {
            1: [
                release_record(
                    f"v{version}",
                    release_id=1,
                    target_commitish="dev",
                )
            ]
        }
        self.github.responses[
            "repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/"
            f"v{version}"
        ] = {
            "ref": f"refs/tags/v{version}",
            "object": {"type": "tree", "sha": "a" * 40},
        }

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")

    def test_published_release_loader_requires_client(self):
        with self.assertRaises(LegError):
            _load_published_releases(None, REPOSITORY)

    def test_conditional_reviewed_source_tags_and_expected_digests_are_validated(self):
        sha = "d" * 40
        version = "1.2.0-dev.1"
        cases = (
            ("valid", "default", None, 0, None),
            (
                "missing-expected",
                None,
                None,
                2,
                "conditional-channel-probe-failed",
            ),
            (
                "missing-component",
                {
                    "api": "sha256:" + "a" * 64,
                    "migrate": "sha256:" + "b" * 64,
                },
                None,
                2,
                "conditional-channel-probe-failed",
            ),
            (
                "malformed-expected-map",
                "not-a-map",
                None,
                2,
                "conditional-channel-probe-failed",
            ),
            (
                "invalid-expected",
                {
                    "api": "invalid",
                    "migrate": "sha256:" + "b" * 64,
                    "converter": "sha256:" + "c" * 64,
                },
                None,
                2,
                "conditional-channel-probe-failed",
            ),
            (
                "mismatched-expected",
                {
                    "api": "sha256:" + "f" * 64,
                    "migrate": "sha256:" + "b" * 64,
                    "converter": "sha256:" + "c" * 64,
                },
                None,
                2,
                "conditional-channel-probe-failed",
            ),
            (
                "source-sha-mismatch",
                "default",
                "e" * 40,
                2,
                "conditional-channel-probe-failed",
            ),
        )
        for name, expected, source_sha, expected_status, expected_error in cases:
            with self.subTest(case=name):
                self.setUp()
                self.add_release("dev", version, sha)
                self.expose_tags(version, sha)
                inventory = self.conditional_reviewed_inventory(
                    version,
                    sha,
                    expected_digests=expected,
                    source_sha=source_sha,
                )
                with patch("weekly_scan.load_inventory", return_value=inventory):
                    status, summary, _ = self.run_scan()
                self.assertEqual(status, expected_status)
                entry = self.branch_entry(summary, "dev")
                if expected_error is None:
                    self.assertIsNone(entry)
                else:
                    self.assertEqual(entry["error"], expected_error)

    def test_conditional_discovery_uses_top_level_tag_digests_for_reviewed_sources(self):
        sha = "d" * 40
        version = "1.2.0-dev.1"
        self.add_release("dev", version, sha)
        version_tag, pin_tag = self.expose_tags(version, sha)
        for component in COMPONENTS:
            install_index_wrapping_reviewed_child(
                self.runner,
                self.images,
                "current",
                component,
                tags=(version_tag, pin_tag),
            )
        inventory = self.conditional_reviewed_inventory(version, sha)
        with patch("weekly_scan.load_inventory", return_value=inventory):
            status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")
        self.assertEqual(entry["legs"], [])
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

    def test_conditional_alias_probe_resolves_top_level_digest_without_platform(self):
        image = IMAGE_BY_COMPONENT["api"]
        self.runner.digests[(image, "dev")] = "sha256:" + "7" * 64
        self.runner.platform_digests[(image, "dev", "linux/amd64")] = None
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-activated")
        probe_calls = [
            call["args"]
            for call in self.runner.calls
            if call["name"] == "crane"
            and call["args"][1] == "digest"
            and call["args"][-1] == f"{image}:dev"
        ]
        self.assertEqual(
            probe_calls,
            [["/tools/crane", "digest", f"{image}:dev"]],
        )

    def test_annotated_conditional_release_tag_is_resolved(self):
        sha = "d" * 40
        tag_sha = "c" * 40
        version = "1.2.0-dev.1"
        self.add_release("dev", version, sha, target="dev")
        self.expose_tags(version, sha)
        ref_path = (
            "repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/"
            f"v{version}"
        )
        self.github.responses[ref_path]["object"] = {
            "type": "tag",
            "sha": tag_sha,
        }
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/git/tags/{tag_sha}"
        ] = {"object": {"type": "commit", "sha": sha}}

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-activated")

    def test_conditional_tag_digest_disagreement_and_invalid_digest_are_operational(self):
        variants = ("disagreement", "invalid-digest")
        for variant in variants:
            with self.subTest(variant=variant):
                self.setUp()
                sha = "d" * 40
                version = "1.2.0-dev.1"
                self.add_release("dev", version, sha)
                version_tag, pin_tag = self.expose_tags(version, sha)
                image = IMAGE_BY_COMPONENT["api"]
                if variant == "disagreement":
                    self.runner.digests[(image, pin_tag)] = "sha256:" + "f" * 64
                else:
                    self.runner.digest_overrides[(image, version_tag)] = "not-a-digest"
                status, summary, _ = self.run_scan()
                self.assertEqual(status, 2)
                self.assertEqual(summary_result(summary), "operational")
                entry = self.branch_entry(summary, "dev")
                self.assertEqual(entry["error"], "conditional-channel-probe-failed")

    def test_release_metadata_pagination_recovers_later_branch_release(self):
        page_one = [
            release_record(
                f"v9.0.0-alpha.{index}",
                release_id=1000 + index,
                target_commitish="a" * 40,
            )
            for index in range(1, 101)
        ]
        sha = "d" * 40
        version = "1.2.0-dev.1"
        self.github.release_pages = {
            1: page_one,
            2: [
                release_record(
                    f"v{version}",
                    release_id=2000,
                    target_commitish=sha,
                )
            ],
        }
        version_tag, pin_tag = self.expose_tags(version, sha)
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/v{version}"
        ] = {
            "ref": f"refs/tags/v{version}",
            "object": {"type": "commit", "sha": sha},
        }
        status, summary, _ = self.run_scan()
        self.assertEqual(status, 2)
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-activated")
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)

    def test_release_metadata_page_bound_fails_closed(self):
        pages = {}
        for page in range(1, 4):
            pages[page] = [
                release_record(
                    f"v9.0.0-alpha.{(page - 1) * 100 + index}",
                    release_id=(page - 1) * 100 + index,
                    draft=True,
                    published_at=None,
                )
                for index in range(1, 101)
            ]
        self.github.release_pages = pages

        with patch("weekly_scan.MAX_RELEASE_PAGES", 2):
            status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        for branch in ("dev", "beta", "main"):
            entry = self.branch_entry(summary, branch)
            self.assertEqual(entry["error"], "conditional-channel-probe-failed")

    def test_release_metadata_exact_page_bound_requires_empty_next_page(self):
        first = [
            release_record(
                f"v9.0.0-alpha.{index}",
                release_id=index,
                draft=True,
                published_at=None,
            )
            for index in range(1, 101)
        ]
        second = [
            release_record(
                f"v9.0.0-alpha.{100 + index}",
                release_id=100 + index,
                draft=True,
                published_at=None,
            )
            for index in range(1, 101)
        ]
        self.github.release_pages = {1: first, 2: second, 3: []}
        with patch("weekly_scan.MAX_RELEASE_PAGES", 2):
            self.assertEqual(_load_published_releases(self.github, REPOSITORY), ())
        self.github.release_pages[3] = [
            release_record(
                "v9.0.0-alpha.201",
                release_id=201,
                draft=True,
                published_at=None,
            )
        ]
        with patch("weekly_scan.MAX_RELEASE_PAGES", 2):
            with self.assertRaises(LegError):
                _load_published_releases(self.github, REPOSITORY)

    def test_alias_free_build_metadata_release_uses_double_underscore_pin(self):
        sha = "a" * 40
        version = "1.2.0-dev.4+build.7"
        version_tag = "1.2.0-dev.4_build.7"
        pin_tag = "1.2.0-dev.4_build.7__aaaaaaaaaaaa"
        self.assertEqual(immutable_tag_for_version(version, sha[:12]), pin_tag)
        self.add_release("dev", version, sha)
        self.expose_tags(version, sha)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-activated")
        refs = self.digest_refs()
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.assertIn(f"{image}:{version_tag}", refs)
            self.assertIn(f"{image}:{pin_tag}", refs)
        for reference in refs:
            if "dev" in reference:
                self.assertNotIn("+", reference.rsplit(":", 1)[1])

    def test_exact_target_sha_moved_tag_fails_operationally_and_preserves_findings(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        sha = "d" * 40
        moved_sha = "9" * 40
        version = "1.2.0-dev.1"
        self.add_release("dev", version, sha)
        tag_object_sha = "c" * 40
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/v{version}"
        ]["object"] = {"type": "tag", "sha": tag_object_sha}
        self.github.responses[
            f"repos/digitalygo/fake-filesystem-for-agents/git/tags/{tag_object_sha}"
        ] = {"object": {"type": "commit", "sha": moved_sha}}
        self.expose_tags(version, sha)
        status, summary, output = self.run_scan()
        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        entry = self.branch_entry(summary, "dev")
        self.assertIsNotNone(entry)
        self.assertEqual(entry["error"], "conditional-channel-probe-failed")
        self.assertEqual(entry["legs"], [])
        current_api = self.leg(summary, "alpha-current", "api")
        self.assertEqual(current_api["outcome"], "actionable")
        self.assertEqual(current_api["actionable_count"], 1)
        self.assertIsNone(self.branch_entry(summary, "alpha")["error"])
        self.assertNotIn(moved_sha, output)
        self.assertNotIn(moved_sha, json.dumps(summary))

    def test_active_branch_findings_are_preserved_with_conditional_drift(self):
        add_vulnerability(self.images[("current", "api")]["report"], "api")
        self.add_release(
            "alpha",
            "1.1.0-alpha.7",
            "9" * 40,
            published_at="2026-12-20T12:00:00Z",
            target="alpha",
        )
        sha = "d" * 40
        version = "1.2.0-dev.1"
        self.add_release("dev", version, sha, target="dev")
        self.expose_tags(version, sha)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "both")
        current_api = self.leg(summary, "alpha-current", "api")
        self.assertEqual(current_api["outcome"], "actionable")
        self.assertEqual(current_api["finding_count"], 1)
        self.assertEqual(current_api["actionable_count"], 1)
        for leg_source in ("alpha-current", "alpha-rollback-v1.1.0-alpha.3"):
            for component in COMPONENTS:
                if leg_source == "alpha-current" and component == "api":
                    continue
                self.assertEqual(
                    self.leg(summary, leg_source, component)["outcome"], "clean"
                )
        entry = self.branch_entry(summary, "dev")
        self.assertEqual(entry["error"], "conditional-channel-activated")
        self.assertIsNone(self.branch_entry(summary, "alpha")["error"])


if __name__ == "__main__":
    unittest.main()
