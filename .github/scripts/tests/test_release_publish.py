"""End-to-end release publication tests with synthetic Git and HTTP APIs."""
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_release_support import (
    FakeGitHub,
    REPOSITORY,
    SyntheticRepo,
    TOKEN,
    env_for,
    preload_tag_release,
    release,
)


class TestReleasePublication(unittest.TestCase):
    def make_repo(self):
        repo = SyntheticRepo()
        self.addCleanup(repo.cleanup)
        return repo

    def assert_no_mutations_of_preexisting(self, fake, before_tags, before_releases):
        for tag, sha in before_tags.items():
            self.assertEqual(fake.tags.get(tag), sha)
        for release in before_releases:
            self.assertIn(release, fake.releases)
        for request in fake.requests:
            self.assertNotEqual(request["method"], "PATCH")
            self.assertNotEqual(request["method"], "DELETE")
            self.assertNotEqual(request["method"], "PUT")

    def test_alpha_release_uses_legacy_v_tags_prefixed_incremental_version(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.tag("v1.0.0-alpha.1")
        repo.commit("feat(storage): enforce namespace")
        repo.tag("v1.1.0-alpha.1")
        repo.commit("fix(storage): repair edge")
        repo.tag("v1.1.0-alpha.2")
        head = repo.commit("fix(api): final repair")
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.git("rev-parse", "HEAD")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", repo.git("rev-parse", "v1.0.0"), False)
            fake.preload_release("v1.0.0-alpha.1", repo.git("rev-parse", "v1.0.0-alpha.1"), True)
            fake.preload_release("v1.1.0-alpha.1", repo.git("rev-parse", "v1.1.0-alpha.1"), True)
            fake.preload_release("v1.1.0-alpha.2", repo.git("rev-parse", "v1.1.0-alpha.2"), True)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNotNone(result)
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.1.0-alpha.3")
            self.assertEqual(fake.tags["v1.1.0-alpha.3"], head)
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["draft"], False)
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(result["name"], "v1.1.0-alpha.3")
            self.assertIn("compare/v1.1.0-alpha.2...v1.1.0-alpha.3", result["body"])
            self.assertIn("### Bug Fixes", result["body"])
            self.assertIn("final repair", result["body"])
            self.assertNotIn("enforce namespace", result["body"])
            self.assertEqual(result["make_latest"], "false")
            self.assert_no_mutations_of_preexisting(fake, before_tags, before_releases)
            self.assertTrue(
                all(r["authorization"] == f"Bearer {TOKEN}" for r in fake.requests)
            )
            self.assertTrue(any("Created release v1.1.0-alpha.3" in line for line in logs))
            self.assertNotIn(TOKEN, "\n".join(logs))

    def test_stable_promotion_from_alpha_after_merge(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.branch("alpha")
        repo.commit("feat(ui): alpha feature")
        repo.commit("fix(ui): alpha repair")
        alpha_head = repo.git("rev-parse", "HEAD")
        repo.tag("v1.1.0-alpha.1")
        repo.checkout("main")
        merge_sha = repo.merge("alpha", "Merge branch 'alpha' into main")
        self.assertEqual(repo.git("rev-parse", "HEAD"), merge_sha)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            preload_tag_release(fake, repo, "v1.1.0-alpha.1", True)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", merge_sha, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNotNone(result)
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.1.0")
            self.assertEqual(fake.tags["v1.1.0"], merge_sha)
            self.assertNotEqual(merge_sha, alpha_head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(result["make_latest"], "true")
            self.assertIn("compare/v1.0.0...v1.1.0", result["body"])
            self.assertIn("### Features", result["body"])
            self.assertIn("### Bug Fixes", result["body"])
            self.assertNotIn("Merge branch", result["body"])
            self.assertEqual(fake.releases[-1], result)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.1.0-alpha.1", "v1.1.0"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )

    def test_breaking_conventional_merge_commit_publishes_major(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        repo.branch("feature")
        repo.checkout("feature")
        repo.commit("docs: branch guide")
        repo.checkout("main")
        merge_sha = repo.merge("feature", "feat!: incompatible merged contract")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            result = release.main(
                env_for(repo, "main", merge_sha, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v2.0.0")
            self.assertEqual(fake.tags["v2.0.0"], merge_sha)
            self.assertEqual(result["prerelease"], False)
            self.assertIn("incompatible merged contract", result["body"])
            self.assertIn("### BREAKING CHANGES", result["body"])

    def test_non_release_merge_title_remains_noop(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.branch("docs")
        repo.checkout("docs")
        repo.commit("docs: branch guide")
        repo.checkout("main")
        merge_sha = repo.merge("docs", "Merge branch 'docs' into main")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            result = release.main(
                env_for(repo, "main", merge_sha, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_breaking_after_only_prerelease_publishes_major(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0-alpha.1", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix!: incompatible alpha contract")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0-alpha.1", base, True)
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v2.0.0-alpha.1")
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v2.0.0-alpha.1"], head)
            self.assertIn("incompatible alpha contract", result["body"])

    def test_stale_orphan_is_not_baseline_and_reserves_version_for_docs_successor(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        feature_sha = repo.commit("feat(ui): pending feature")
        repo.tag("v1.1.0", feature_sha)
        head = repo.commit("docs: docs-only successor")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.1.0"] = feature_sha
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.1.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(fake.tags["v1.1.0"], feature_sha)
            self.assertEqual(fake.tags["v1.1.1"], head)
            self.assertIn("pending feature", result["body"])
            self.assertTrue(
                any(
                    "v1.1.0" in line
                    and feature_sha in line
                    and "occupies" in line
                    for line in logs
                )
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created_tags = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created_tags, ["refs/tags/v1.1.1"])

    def test_stale_prerelease_orphan_is_not_baseline_and_reserves_counter(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        feature_sha = repo.commit("feat(ui): pending alpha feature")
        repo.tag("v1.1.0-alpha.1", feature_sha)
        head = repo.commit("docs: alpha docs-only successor")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.1.0-alpha.1"] = feature_sha
            before_tags = dict(fake.tags)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.1.0-alpha.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(fake.tags["v1.1.0-alpha.1"], feature_sha)
            self.assertEqual(fake.tags["v1.1.0-alpha.2"], head)
            self.assertIn("pending alpha feature", result["body"])
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, list(fake.releases)
            )

    def test_same_head_orphan_after_collision_resumes_without_reattaching(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit("fix: next patch")
        repo.tag("v1.0.2", head)
        collision_sha = "c" * 40
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.0.1"] = collision_sha
            fake.tags["v1.0.2"] = head
            before_tags = dict(fake.tags)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], collision_sha)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.2"],
            )
            self.assertTrue(
                any("advancing to v1.0.2" in line for line in logs)
            )
            self.assertTrue(
                any("Resumed release v1.0.2" in line for line in logs)
            )
            for tag, sha in before_tags.items():
                self.assertEqual(fake.tags.get(tag), sha)
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/git/refs")
                    for request in fake.requests
                )
            )
            self.assertFalse(
                any(
                    request["method"] in ("PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_remote_git_tag_and_release_collisions_advance_explicitly(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            old = "1" * 40
            fake.tags["v1.0.1"] = old
            fake.preload_release("v1.0.2", "2" * 40, False)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.3")
            self.assertEqual(fake.tags["v1.0.1"], old)
            self.assertEqual(fake.tags["v1.0.2"], "2" * 40)
            self.assertEqual(fake.tags["v1.0.3"], head)
            self.assertTrue(any("1.0.1" in line and "advancing" in line for line in logs))
            self.assertTrue(any("1.0.2" in line and "advancing" in line for line in logs))
            self.assert_no_mutations_of_preexisting(fake, before_tags, before_releases)

    def test_prerelease_remote_collision_advances_number(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.commit("fix: repair")
        repo.tag("v1.0.1-alpha.1")
        head = repo.commit("fix: another repair")
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.git("rev-parse", "HEAD")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.preload_release(
                "v1.0.1-alpha.1",
                repo.git("rev-parse", "v1.0.1-alpha.1"),
                True,
            )
            fake.tags["v1.0.1-alpha.2"] = "3" * 40
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.3")
            self.assertEqual(fake.tags["v1.0.1-alpha.2"], "3" * 40)
            self.assertTrue(any("1.0.1-alpha.2" in line for line in logs))

    def test_tag_create_race_collision_advances_without_mutation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tag_collision_once = True
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(fake.tags["v1.0.1"], "f" * 40)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertTrue(any("1.0.1" in line and "advancing" in line for line in logs))
            self.assert_no_mutations_of_preexisting(
                fake, {"v1.0.1": "f" * 40}, before_releases
            )

    def test_release_create_race_collision_advances_without_mutation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_collision_once = True
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1", "v1.0.2"],
            )
            self.assertEqual(fake.releases[-1]["target_commitish"], head)
            self.assertTrue(any("1.0.1" in line and "advancing" in line for line in logs))
            self.assertFalse(any(r["method"] in ("PATCH", "DELETE") for r in fake.requests))

    def test_release_api_validation_error_fails_clearly(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_error_status = 422
            with self.assertRaisesRegex(release.ReleaseError, "failed to create GitHub release"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )
            self.assertEqual(fake.tags.get("v1.0.1"), head)

    def test_wrong_tag_identity_fails_before_release(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.wrong_tag_sha = "9" * 40
            with self.assertRaisesRegex(release.ReleaseError, "does not point at pushed commit"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )

    def test_api_rejection_collision_message_advances(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tag_error_status = 422
            fake.tag_collision_once = True
            with self.assertRaisesRegex(release.ReleaseError, "failed to create release tag"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )

    def test_orphan_tag_at_head_resumes_release_and_rerun_does_not_duplicate(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: failed publish retry")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_error_status = 422
            with self.assertRaisesRegex(release.ReleaseError, "failed to create GitHub release"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags.get("v1.0.1"), head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )
            repo.tag("v1.0.1", head)
            fake.release_error_status = None
            before_requests = len(fake.requests)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1"],
            )
            retry_requests = fake.requests[before_requests:]
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/git/refs")
                    for request in retry_requests
                )
            )
            self.assertTrue(any("Resumed release v1.0.1" in line for line in logs))
            before_duplicate = len(fake.requests)
            duplicate_logs = []
            duplicate = release.main(
                env_for(repo, "main", head, fake.url),
                log=duplicate_logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(duplicate)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1"],
            )
            self.assertTrue(
                any("No release-eligible" in line for line in duplicate_logs)
            )
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests[before_duplicate:]
                )
            )

    def test_orphan_prerelease_tag_at_head_resumes_exact_channel_release(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix: alpha retry")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_error_status = 422
            with self.assertRaisesRegex(release.ReleaseError, "failed to create GitHub release"):
                release.main(
                    env_for(repo, "alpha", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags.get("v1.0.1-alpha.1"), head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )
            repo.tag("v1.0.1-alpha.1", head)
            fake.release_error_status = None
            before_requests = len(fake.requests)
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.1")
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1-alpha.1"],
            )
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/git/refs")
                    for request in fake.requests[before_requests:]
                )
            )

    def test_tag_only_orphan_at_ancestor_stays_occupied_for_newer_release(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        orphan_commit = repo.commit("fix: orphaned release commit")
        repo.tag("v1.0.1", orphan_commit)
        head = repo.commit("fix: later landing")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = orphan_commit
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(fake.tags["v1.0.1"], orphan_commit)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.2"],
            )
            self.assertTrue(
                any(
                    "v1.0.1" in line
                    and orphan_commit in line
                    and "occupies" in line
                    for line in logs
                )
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.2"])

    def test_stale_draft_release_occupies_version_and_advances(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        orphan_commit = repo.commit("fix: orphaned release commit")
        repo.tag("v1.0.1", orphan_commit)
        head = repo.commit("fix: later landing")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = orphan_commit
            draft = {
                "id": 8,
                "tag_name": "v1.0.1",
                "target_commitish": orphan_commit,
                "name": "v1.0.1",
                "body": "draft",
                "draft": True,
                "prerelease": False,
                "published_at": None,
            }
            fake.releases.append(draft)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], orphan_commit)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertIn(draft, fake.releases)
            self.assertIn("compare/v1.0.0...v1.0.2", result["body"])
            self.assertNotIn("compare/v1.0.1...", result["body"])
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1", "v1.0.2"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.2"])
            self.assertFalse(any("Resumed release" in line for line in logs))
            self.assertTrue(
                any("advancing to v1.0.2" in line for line in logs)
            )

    def test_stale_tag_only_orphan_with_wrong_remote_tag_fails_without_reassignment(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        orphan_commit = repo.commit("fix: orphaned release commit")
        repo.tag("v1.0.1", orphan_commit)
        head = repo.commit("fix: later landing")
        wrong_remote = "6" * 40
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = wrong_remote
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaises(release.ReleaseError) as raised:
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            message = str(raised.exception)
            self.assertIn("v1.0.1", message)
            self.assertIn(orphan_commit, message)
            self.assertIn("does not resolve", message)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_unpublished_stable_tag_on_shared_ancestor_does_not_block_prerelease(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        stable_commit = repo.commit("fix: stable orphan")
        repo.tag("v1.0.1", stable_commit)
        repo.branch("alpha")
        head = repo.commit("fix: alpha landing")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.0.1"] = stable_commit
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.0.1"], stable_commit)
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1-alpha.1"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.1-alpha.1"])
            self.assertFalse(
                any(
                    line.startswith("Tag-only orphan v1.0.1 ")
                    for line in logs
                )
            )

    def test_foreign_channel_orphan_at_head_does_not_block_prerelease(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        repo.branch("alpha")
        head = repo.commit("fix: alpha landing")
        repo.tag("v1.0.1", head)
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.0.1"] = head
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1-alpha.1"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.1-alpha.1"])
            self.assertFalse(
                any(
                    line.startswith("Tag-only orphan v1.0.1 ")
                    for line in logs
                )
            )

    def test_foreign_channel_orphan_at_head_does_not_count_as_second_candidate(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: pending stable")
        repo.tag("v1.0.1", head)
        repo.tag("v1.0.1-alpha.1", head)
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.0.1"] = head
            fake.tags["v1.0.1-alpha.1"] = head
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/git/refs")
                    for request in fake.requests
                )
            )
            self.assertTrue(
                any("Resumed release v1.0.1" in line for line in logs)
            )

    def test_multiple_tag_only_orphans_at_head_fail_closed(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: retry")
        repo.tag("v1.0.1", head)
        repo.tag("v9.9.9", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = head
            fake.tags["v9.9.9"] = head
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaisesRegex(
                release.ReleaseError, "multiple tag-only orphan refs"
            ):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_tag_only_orphan_with_wrong_remote_tag_fails_without_reassignment(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: retry")
        repo.tag("v1.0.1", head)
        wrong_remote = "7" * 40
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = wrong_remote
            before_releases = list(fake.releases)
            with self.assertRaises(release.ReleaseError) as raised:
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            message = str(raised.exception)
            self.assertIn("v1.0.1", message)
            self.assertIn(head, message)
            self.assertIn("does not resolve", message)
            self.assertEqual(fake.tags["v1.0.1"], wrong_remote)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_head_tag_with_draft_release_advances_without_resuming(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: retry")
        repo.tag("v1.0.1", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = head
            draft = {
                "id": 7,
                "tag_name": "v1.0.1",
                "target_commitish": head,
                "name": "v1.0.1",
                "body": "draft",
                "draft": True,
                "prerelease": False,
                "published_at": None,
            }
            fake.releases.append(draft)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertIn(draft, fake.releases)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1", "v1.0.2"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.2"])
            self.assertFalse(any("Resumed release" in line for line in logs))
            self.assertTrue(
                any("advancing to v1.0.2" in line for line in logs)
            )

    def test_draft_release_without_tag_occupies_version_and_advances(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            draft = {
                "id": 6,
                "tag_name": "v1.0.1",
                "target_commitish": "9" * 40,
                "name": "v1.0.1",
                "body": "draft",
                "draft": True,
                "prerelease": False,
                "published_at": None,
            }
            fake.releases.append(draft)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertNotIn("v1.0.1", fake.tags)
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertIn(draft, fake.releases)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1", "v1.0.2"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.2"])
            self.assertFalse(any("Resumed release" in line for line in logs))
            self.assertTrue(
                any("advancing to v1.0.2" in line for line in logs)
            )

    def test_tag_only_orphan_version_mismatch_fails_without_creating_other_release(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: retry")
        repo.tag("v9.9.9", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v9.9.9"] = head
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaises(release.ReleaseError) as raised:
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            message = str(raised.exception)
            self.assertIn("v9.9.9", message)
            self.assertIn(head, message)
            self.assertIn("planned release version is v1.0.1", message)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_published_prior_stable_and_prerelease_baselines_remain_compatible(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        repo.tag("v1.0.0-alpha.1", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix(alpha): repair")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.preload_release("v1.0.0-alpha.1", base, True)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.1")
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertIn(
                "compare/v1.0.0...v1.0.1-alpha.1",
                result["body"],
            )
            self.assertFalse(any("orphan" in line for line in logs))

    def test_ordinary_unpublished_stable_tag_is_not_baseline_and_reserves_collision(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0", base)
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            fake.tags["v1.0.0"] = base
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.0"], base)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertNotIn("compare/v1.0.0...", result["body"])
            self.assertTrue(
                any(
                    "v1.0.0" in line
                    and base in line
                    and "occupies" in line
                    for line in logs
                )
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )

    def test_only_tag_only_prerelease_does_not_set_core(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.1.0-alpha.7", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix(alpha): landing")
        with FakeGitHub() as fake:
            fake.tags["v1.1.0-alpha.7"] = base
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.0-alpha.1")
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.1.0-alpha.7"], base)
            self.assertEqual(fake.tags["v1.0.0-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0-alpha.1"],
            )
            self.assertTrue(
                any(
                    "v1.1.0-alpha.7" in line
                    and base in line
                    and "occupies" in line
                    for line in logs
                )
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )

    def test_only_tag_only_prerelease_reserves_counter_collision(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0-alpha.1", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix(alpha): landing")
        with FakeGitHub() as fake:
            fake.tags["v1.0.0-alpha.1"] = base
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.0-alpha.2")
            self.assertEqual(fake.tags["v1.0.0-alpha.1"], base)
            self.assertEqual(fake.tags["v1.0.0-alpha.2"], head)

    def test_stable_historical_tag_without_release_remains_baseline(self):
        reviewed_sha = "5bc94bfffb1f0ec0d1e467beef15433216ba309b"
        self.assertEqual(release.REVIEWED_LEGACY_STABLE_TAG, "v1.0.0")
        self.assertEqual(release.REVIEWED_LEGACY_STABLE_COMMIT, reviewed_sha)
        reviewed = (release.Version(1, 0, 0), "v1.0.0", reviewed_sha)
        self.assertEqual(
            release._baseline_tags(
                {"v1.0.0": reviewed_sha}, [reviewed], set(), set()
            ),
            {"v1.0.0": reviewed_sha},
        )
        self.assertEqual(
            release._baseline_tags(
                {"v1.0.0": reviewed_sha}, [reviewed], set(), {"v1.0.0"}
            ),
            {},
        )
        wrong_commit = (release.Version(1, 0, 0), "v1.0.0", "b" * 40)
        self.assertEqual(
            release._baseline_tags(
                {"v1.0.0": "b" * 40}, [wrong_commit], set(), set()
            ),
            {},
        )
        other_stable = (release.Version(1, 0, 1), "v1.0.1", reviewed_sha)
        self.assertEqual(
            release._baseline_tags(
                {"v1.0.1": reviewed_sha}, [other_stable], set(), set()
            ),
            {},
        )
        prerelease = (
            release.Version(1, 1, 0, "alpha", 1),
            "v1.1.0-alpha.1",
            reviewed_sha,
        )
        self.assertEqual(
            release._baseline_tags(
                {"v1.1.0-alpha.1": reviewed_sha}, [prerelease], set(), set()
            ),
            {},
        )
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit("fix: next patch")
        with mock.patch.object(
            release, "REVIEWED_LEGACY_STABLE_COMMIT", base
        ):
            with FakeGitHub() as fake:
                result = release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
                assert result is not None
                self.assertEqual(result["tag_name"], "v1.0.1")
                self.assertEqual(fake.tags["v1.0.1"], head)
                self.assertIn(
                    "compare/v1.0.0...v1.0.1",
                    result["body"],
                )
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit("docs: post release note")
        with mock.patch.object(
            release, "REVIEWED_LEGACY_STABLE_COMMIT", base
        ):
            with FakeGitHub() as fake:
                logs = []
                result = release.main(
                    env_for(repo, "main", head, fake.url),
                    log=logs.append,
                    today="2026-12-24",
                )
                self.assertIsNone(result)
                self.assertEqual(fake.requests, [])
                self.assertTrue(
                    any("No release-eligible" in line for line in logs)
                )

    def test_breaking_footer_with_blank_separated_paragraphs_publishes_major(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit(
            "fix(api): change contract\n\n"
            "Body paragraph one.\n\n"
            "Body paragraph two.\n\n"
            "BREAKING CHANGE: clients must migrate\n\n"
            "Reviewed-by: Alice"
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v2.0.0")
            self.assertEqual(fake.tags["v2.0.0"], head)
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertIn("### BREAKING CHANGES", result["body"])
            self.assertIn("clients must migrate", result["body"])

    def test_breaking_marker_in_body_prose_publishes_patch(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit(
            "fix(api): repair contract\n\nIntroductory body\n"
            "BREAKING CHANGE: prose in body\n\n"
            "More body text follows."
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertNotIn("### BREAKING CHANGES", result["body"])

    def test_equal_precedence_build_metadata_stable_uses_latest_publication(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.2.3+zzz", base)
        fixed = repo.commit("fix: already released repair")
        repo.tag("v1.2.3+aaa", fixed)
        head = repo.commit("docs: docs-only successor")
        with FakeGitHub() as fake:
            fake.preload_release("v1.2.3+zzz", base, False)
            fake.preload_release("v1.2.3+aaa", fixed, False)
            fake.releases[0]["id"] = 10
            fake.releases[0]["published_at"] = "2026-01-01T00:00:00Z"
            fake.releases[1]["id"] = 11
            fake.releases[1]["published_at"] = "2026-01-01T00:00:00Z"
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertTrue(
                any("No release-eligible" in line for line in logs)
            )
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_equal_precedence_build_metadata_alpha_uses_latest_publication(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.2.3-alpha.4+zzz", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        fixed = repo.commit("fix: alpha repair")
        repo.tag("v1.2.3-alpha.4+aaa", fixed)
        head = repo.commit("docs: alpha docs-only successor")
        with FakeGitHub() as fake:
            fake.preload_release("v1.2.3-alpha.4+zzz", base, True)
            fake.preload_release("v1.2.3-alpha.4+aaa", fixed, True)
            fake.releases[0]["id"] = 20
            fake.releases[0]["published_at"] = "2026-01-01T00:00:00Z"
            fake.releases[1]["id"] = 10
            fake.releases[1]["published_at"] = "2026-01-02T00:00:00Z"
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertTrue(
                any("No release-eligible" in line for line in logs)
            )
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_build_metadata_published_baseline_next_fix_patches_without_metadata(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.2.3+build.42", base)
        head = repo.commit("fix(api): repair")
        with FakeGitHub() as fake:
            fake.preload_release("v1.2.3+build.42", base, False)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.2.4")
            self.assertEqual(result["name"], "v1.2.4")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertNotIn("+", result["tag_name"])
            self.assertIn(
                "compare/v1.2.3+build.42...v1.2.4", result["body"]
            )
            self.assertIn("### Bug Fixes", result["body"])
            self.assertEqual(fake.tags["v1.2.3+build.42"], base)
            self.assertEqual(fake.tags["v1.2.4"], head)
            self.assertFalse(any(tag.endswith("+build.42") and tag != "v1.2.3+build.42" for tag in fake.tags))
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.2.3+build.42", "v1.2.4"],
            )
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )
            self.assertTrue(any("Created release v1.2.4" in line for line in logs))

    def test_channel_metadata_published_baseline_advances_without_metadata(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.2.3-alpha.4+build.42", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix(alpha): repair")
        with FakeGitHub() as fake:
            fake.preload_release(
                "v1.2.3-alpha.4+build.42", base, True
            )
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.2.3-alpha.5")
            self.assertEqual(result["name"], "v1.2.3-alpha.5")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], True)
            self.assertNotIn("+", result["tag_name"])
            self.assertIn(
                "compare/v1.2.3-alpha.4+build.42...v1.2.3-alpha.5",
                result["body"],
            )
            self.assertEqual(
                fake.tags["v1.2.3-alpha.4+build.42"], base
            )
            self.assertEqual(fake.tags["v1.2.3-alpha.5"], head)
            self.assert_no_mutations_of_preexisting(
                fake, before_tags, before_releases
            )

    def test_stale_request_skips_annotated_build_metadata_descendant(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0", base)
        older = repo.commit("fix: older pending")
        descendant = repo.commit("fix: already released descendant")
        repo.git(
            "tag",
            "-a",
            "v1.1.0+build.42",
            "-m",
            "annotated release tag",
            descendant,
        )
        repo.git("checkout", "--detach", older)
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag(
                "v1.1.0+build.42", descendant
            )
            fake.releases.append(
                {
                    "id": 2,
                    "tag_name": "v1.1.0+build.42",
                    "target_commitish": "main",
                    "name": "v1.1.0+build.42",
                    "body": "existing",
                    "draft": False,
                    "prerelease": False,
                    "published_at": "2026-01-02T00:00:00Z",
                }
            )
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            before_annotated = dict(fake.annotated_tags)
            logs = []
            result = release.main(
                env_for(repo, "main", older, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            rendered = "\n".join(logs)
            self.assertIn("Skipping stale release request", rendered)
            self.assertIn("v1.1.0+build.42", rendered)
            self.assertIn(descendant, rendered)
            self.assertIn("descendant commit", rendered)
            self.assertNotIn("Created release", rendered)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertEqual(fake.annotated_tags, before_annotated)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            self.assertTrue(
                any(
                    request["method"] == "GET"
                    and request["path"].endswith(
                        f"/git/tags/{tag_object_sha}"
                    )
                    for request in fake.requests
                )
            )

    def test_stale_request_fails_closed_on_mismatched_annotated_metadata(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        repo.tag("v1.0.0", base)
        older = repo.commit("fix: older pending")
        descendant = repo.commit("fix: annotated descendant")
        repo.git("checkout", "--detach", older)
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag(
                "v1.1.0+build.42", descendant
            )
            fake.tag_objects[tag_object_sha]["tag"] = "v1.1.0+build.43"
            fake.releases.append(
                {
                    "id": 2,
                    "tag_name": "v1.1.0+build.42",
                    "target_commitish": "main",
                    "name": "v1.1.0+build.42",
                    "body": "existing",
                    "draft": False,
                    "prerelease": False,
                    "published_at": "2026-01-02T00:00:00Z",
                }
            )
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaisesRegex(
                release.ReleaseError, "mismatched tag"
            ):
                release.main(
                    env_for(repo, "main", older, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_local_tag_of_tag_orphan_at_head_resumes_single_existing_ref(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit("fix: nested annotated orphan")
        repo.git("tag", "-a", "inner", "-m", "inner", head)
        repo.git("tag", "-a", "v1.0.1", "-m", "outer", "inner")
        inner_sha = repo.git("rev-parse", "inner")
        outer_sha = repo.git("rev-parse", "v1.0.1")
        repo.git("tag", "-d", "inner")
        self.assertEqual(
            release.reachable_tags(repo.root, head),
            {"v1.0.0": base, "v1.0.1": head},
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.tags["v1.0.1"] = head
            fake.annotated_tags["v1.0.1"] = outer_sha
            fake.tag_objects[outer_sha] = {
                "sha": outer_sha,
                "tag": "v1.0.1",
                "object": {"sha": inner_sha, "type": "tag"},
            }
            fake.tag_objects[inner_sha] = {
                "sha": inner_sha,
                "tag": "inner",
                "object": {"sha": head, "type": "commit"},
            }
            before_tags = dict(fake.tags)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1"],
            )
            self.assertTrue(
                any("Resumed release v1.0.1" in line for line in logs)
            )
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/git/refs")
                    for request in fake.requests
                )
            )
            self.assertFalse(
                any(
                    request["method"] in ("PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            self.assertEqual(
                len(
                    [
                        request
                        for request in fake.requests
                        if request["method"] == "POST"
                        and request["path"].endswith("/releases")
                    ]
                ),
                1,
            )

    def test_local_tag_peeling_is_recursive_bounded_and_requires_commit(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        head = repo.git("rev-parse", "HEAD")
        previous = head
        for index in range(release.MAX_TAG_OBJECT_READS + 1):
            tag = f"nested-{index}"
            repo.git("tag", "-a", tag, "-m", tag, previous)
            previous = tag
        self.assertEqual(
            release._resolve_tag_commit(
                repo.root, f"nested-{release.MAX_TAG_OBJECT_READS - 1}"
            ),
            head,
        )
        with self.assertRaisesRegex(release.ReleaseError, "bounded"):
            release._resolve_tag_commit(
                repo.root, f"nested-{release.MAX_TAG_OBJECT_READS}"
            )
        blob = repo.git("hash-object", "-w", "--stdin", input_text="blob\n")
        repo.git("update-ref", "refs/tags/blob-tag", blob)
        with self.assertRaisesRegex(
            release.ReleaseError, "does not resolve to an exact commit"
        ):
            release._resolve_tag_commit(repo.root, "blob-tag")

    def test_annotated_orphan_at_head_resumes_without_mutating_refs(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        head = repo.commit("fix: annotated retry")
        repo.git(
            "tag",
            "-a",
            "v1.0.1",
            "-m",
            "annotated release tag",
            head,
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag("v1.0.1", head)
            before_tags = dict(fake.tags)
            before_annotated = dict(fake.annotated_tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(
                fake.annotated_tags["v1.0.1"], tag_object_sha
            )
            self.assertEqual(fake.annotated_tags, before_annotated)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1"],
            )
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    and request["path"].endswith("/git/refs")
                    for request in fake.requests
                )
            )
            self.assertFalse(
                any(
                    request["method"] in ("PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            self.assertTrue(any("Resumed release v1.0.1" in line for line in logs))
            self.assertTrue(
                any(
                    request["method"] == "GET"
                    and request["path"].endswith(
                        f"/git/tags/{tag_object_sha}"
                    )
                    for request in fake.requests
                )
            )
            for tag, sha in before_tags.items():
                self.assertEqual(fake.tags.get(tag), sha)
            created_releases = [
                request
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/releases")
            ]
            self.assertEqual(len(created_releases), 1)
            self.assertEqual(
                created_releases[0]["payload"]["tag_name"], "v1.0.1"
            )
            self.assertEqual(
                created_releases[0]["payload"]["target_commitish"], head
            )
            self.assertEqual(before_releases[0]["tag_name"], "v1.0.0")

    def test_stale_annotated_orphan_reserves_version_without_mutating_refs(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        orphan_commit = repo.commit("fix: annotated orphan")
        repo.git(
            "tag",
            "-a",
            "v1.0.1",
            "-m",
            "annotated orphan tag",
            orphan_commit,
        )
        head = repo.commit("fix: later landing")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag(
                "v1.0.1", orphan_commit
            )
            before_tags = dict(fake.tags)
            before_annotated = dict(fake.annotated_tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.2")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(result["prerelease"], False)
            self.assertEqual(fake.tags["v1.0.1"], orphan_commit)
            self.assertEqual(
                fake.annotated_tags["v1.0.1"], tag_object_sha
            )
            self.assertEqual(fake.tags["v1.0.2"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.2"],
            )
            self.assertTrue(
                any(
                    "v1.0.1" in line
                    and orphan_commit in line
                    and "occupies" in line
                    for line in logs
                )
            )
            self.assertTrue(
                any(
                    request["method"] == "GET"
                    and request["path"].endswith(
                        f"/git/tags/{tag_object_sha}"
                    )
                    for request in fake.requests
                )
            )
            self.assert_not_mutated_annotated_tag(
                fake, before_tags, before_annotated, before_releases
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(created, ["refs/tags/v1.0.2"])

    def test_stale_annotated_orphan_mismatch_and_malformed_fail_without_mutation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        orphan_commit = repo.commit("fix: annotated orphan")
        repo.git(
            "tag",
            "-a",
            "v1.0.1",
            "-m",
            "annotated orphan tag",
            orphan_commit,
        )
        head = repo.commit("fix: later landing")
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            fake.annotate_tag("v1.0.1", base)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaisesRegex(
                release.ReleaseError, "does not resolve to commit"
            ) as raised:
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertIn("v1.0.1", str(raised.exception))
            self.assertIn(orphan_commit, str(raised.exception))
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag(
                "v1.0.1", orphan_commit
            )
            fake.tag_objects[tag_object_sha]["sha"] = "e" * 40
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            with self.assertRaisesRegex(
                release.ReleaseError, "mismatched sha"
            ):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_foreign_annotated_orphan_does_not_block_or_mutate(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        base = repo.git("rev-parse", "HEAD")
        repo.tag("v1.0.0", base)
        repo.branch("alpha")
        repo.checkout("alpha")
        head = repo.commit("fix: alpha landing")
        repo.git(
            "tag",
            "-a",
            "v1.0.1",
            "-m",
            "foreign annotated orphan",
            head,
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            tag_object_sha = fake.annotate_tag("v1.0.1", head)
            before_tags = dict(fake.tags)
            before_annotated = dict(fake.annotated_tags)
            before_releases = list(fake.releases)
            result = release.main(
                env_for(repo, "alpha", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1-alpha.1")
            self.assertEqual(result["prerelease"], True)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertEqual(
                fake.annotated_tags["v1.0.1"], tag_object_sha
            )
            self.assertEqual(fake.tags["v1.0.1-alpha.1"], head)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.1-alpha.1"],
            )
            self.assertEqual(fake.tags["v1.0.1"], before_tags["v1.0.1"])
            self.assertEqual(fake.annotated_tags, before_annotated)
            self.assertFalse(
                any(
                    request["method"] == "GET"
                    and request["path"].endswith(
                        f"/git/tags/{tag_object_sha}"
                    )
                    for request in fake.requests
                )
            )
            self.assert_not_mutated_annotated_tag(
                fake, before_tags, before_annotated, before_releases
            )

    def assert_not_mutated_annotated_tag(
        self, fake, before_tags, before_annotated, before_releases
    ):
        for tag, sha in before_tags.items():
            self.assertEqual(fake.tags.get(tag), sha)
        for tag, sha in before_annotated.items():
            self.assertEqual(fake.annotated_tags.get(tag), sha)
        for release in before_releases:
            self.assertIn(release, fake.releases)
        self.assertFalse(
            any(
                request["method"] in ("PATCH", "DELETE", "PUT")
                for request in fake.requests
            )
        )

    def test_release_tags_pagination_and_missing_token(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            for index in range(101):
                fake.preload_release(f"v9.9.9-releases.{index + 1}", "4" * 40)
            api = release.GitHubAPI(REPOSITORY, TOKEN, fake.url)
            self.assertEqual(len(api.release_tags()), 101)
            pages = [r["path"] for r in fake.requests if r["path"].startswith("/repos/")]
            self.assertTrue(any("page=1" in path for path in pages))
            self.assertTrue(any("page=2" in path for path in pages))
            before = len(fake.requests)
            with self.assertRaisesRegex(release.ReleaseError, "RELEASE_TOKEN"):
                release.main(
                    {
                        **env_for(repo, "main", head, fake.url, ""),
                        "GITHUB_TOKEN": "must-not-be-used",
                    },
                    log=lambda _: None,
                )
            self.assertEqual(len(fake.requests), before)

    def test_no_release_for_ci_only_landing_and_head_skip_ci(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("ci: align workflows")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertTrue(any("No release-eligible" in line for line in logs))
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
        head = repo.commit("chore: source-only [skip release]")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_head_skip_ci_exits_before_api(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: hidden [skip ci]")
        with FakeGitHub() as fake:
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.requests, [])

    def test_environment_and_repository_checks_fail_closed(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next")
        base = env_for(repo, "main", head, "http://127.0.0.1:1")
        cases = [
            ({"RELEASE_TOKEN": ""}, "RELEASE_TOKEN"),
            ({"RELEASE_REPOSITORY": "bad"}, "RELEASE_REPOSITORY"),
            ({"RELEASE_BRANCH": "feature"}, "unsupported releasing branch"),
            ({"RELEASE_REF": "refs/heads/alpha"}, "does not match releasing branch"),
            ({"RELEASE_SHA": "abc"}, "RELEASE_SHA"),
            ({"RELEASE_WORKSPACE": str(repo.root / "missing")}, "workspace does not exist"),
            ({"RELEASE_WORKSPACE": ""}, "RELEASE_WORKSPACE"),
        ]
        for changes, pattern in cases:
            with self.subTest(changes=changes):
                with self.assertRaisesRegex(release.ReleaseError, pattern):
                    release.main({**base, **changes}, log=lambda _: None)
        wrong_sha = "a" * 40
        with self.assertRaisesRegex(release.ReleaseError, "does not match RELEASE_SHA"):
            release.main({**base, "RELEASE_SHA": wrong_sha}, log=lambda _: None)
        with self.assertRaisesRegex(release.ReleaseError, "RELEASE_REPOSITORY"):
            release.main(
                {**base, "RELEASE_REPOSITORY": "", "GITHUB_REPOSITORY": REPOSITORY},
                log=lambda _: None,
            )
        with self.assertRaisesRegex(release.ReleaseError, "RELEASE_BRANCH"):
            release.main(
                {**base, "RELEASE_BRANCH": "", "GITHUB_REF_NAME": "alpha"},
                log=lambda _: None,
            )
        with self.assertRaisesRegex(release.ReleaseError, "RELEASE_SHA"):
            release.main(
                {**base, "RELEASE_SHA": "", "GITHUB_SHA": head},
                log=lambda _: None,
            )
        with self.assertRaisesRegex(release.ReleaseError, "RELEASE_WORKSPACE"):
            release.main(
                {**base, "RELEASE_WORKSPACE": "", "GITHUB_WORKSPACE": str(repo.root)},
                log=lambda _: None,
            )
        shallow_dir = Path(tempfile.mkdtemp())
        self.addCleanup(lambda: shutil.rmtree(shallow_dir, ignore_errors=True))
        subprocess.run(
            ["git", "clone", "--depth", "1", "--branch", "main", repo.root.as_uri(), str(shallow_dir)],
            check=True,
            capture_output=True,
            text=True,
        )
        shallow_head = subprocess.check_output(
            ["git", "-C", str(shallow_dir), "rev-parse", "HEAD"], text=True
        ).strip()
        with self.assertRaisesRegex(release.ReleaseError, "shallow"):
            release.main(
                {
                    **base,
                    "RELEASE_WORKSPACE": str(shallow_dir),
                    "RELEASE_SHA": shallow_head,
                },
                log=lambda _: None,
            )

    def test_release_response_validation_rejects_draft_and_unpublished(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_response_draft = True
            with self.assertRaisesRegex(release.ReleaseError, "unexpected release"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_response_published_at = False
            with self.assertRaisesRegex(release.ReleaseError, "not published"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.release_response_target = "8" * 40
            with self.assertRaisesRegex(release.ReleaseError, "unexpected release"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )

    def test_trusted_helper_isolated_from_data_checkout_scripts(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        marker = repo.root / "branch-helper-executed"
        scripts = repo.root / ".github" / "scripts"
        scripts.mkdir(parents=True)
        payload = (
            "from pathlib import Path\n"
            f"Path({str(marker)!r}).write_text('executed')\n"
            "raise SystemExit(0)\n"
        )
        (scripts / "release.py").write_text(payload, encoding="utf-8")
        (scripts / "release_model.py").write_text(payload, encoding="utf-8")
        (repo.root / "release_model.py").write_text(payload, encoding="utf-8")
        repo.git("add", ".")
        head = repo.commit("fix: branch helper in data checkout")
        trusted_temp = tempfile.TemporaryDirectory()
        self.addCleanup(trusted_temp.cleanup)
        trusted_scripts = (
            Path(trusted_temp.name) / ".github" / "scripts"
        )
        trusted_scripts.mkdir(parents=True)
        source_scripts = Path(__file__).resolve().parent.parent
        for name in ("release.py", "release_model.py"):
            shutil.copy2(source_scripts / name, trusted_scripts / name)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            env = {
                **os.environ,
                **env_for(repo, "main", head, fake.url),
                "PYTHONDONTWRITEBYTECODE": "1",
            }
            result = subprocess.run(
                [
                    sys.executable,
                    "-I",
                    "-B",
                    str(trusted_scripts / "release.py"),
                ],
                cwd=repo.root,
                env=env,
                text=True,
                capture_output=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse(marker.exists())
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertNotIn(TOKEN, result.stdout + result.stderr)

    def test_git_log_ignores_control_separators_in_commit_messages(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        forged = "a" * 40
        head = repo.commit(
            "docs: harmless\n\n"
            f"\x1e{forged}\x1ffix!: forged release record\x1e"
        )
        commits = release.git_log(repo.root, f"v1.0.0..{head}")
        self.assertEqual([commit.sha for commit in commits], [head])
        self.assertEqual(commits[0].bump, 0)
        self.assertIn(forged, commits[0].message)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            self.assertTrue(any("No release-eligible" in line for line in logs))

    def test_iso_8859_1_encoded_commit_releases_with_utf8_message(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        message_file = repo.root / "latin1-commit-message"
        message_file.write_bytes(b"fix: caf\xe9 r\xe9paration\n")
        subprocess.run(
            [
                "git",
                "-C",
                str(repo.root),
                "-c",
                "i18n.commitEncoding=ISO-8859-1",
                "commit",
                "--allow-empty",
                "--cleanup=verbatim",
                "-F",
                str(message_file),
            ],
            check=True,
            capture_output=True,
        )
        message_file.unlink()
        head = repo.git("rev-parse", "HEAD")
        raw_commit = subprocess.check_output(
            ["git", "-C", str(repo.root), "cat-file", "commit", head]
        )
        self.assertIn(b"encoding ISO-8859-1\n", raw_commit)
        self.assertIn(b"caf\xe9 r\xe9paration", raw_commit)
        with self.assertRaises(UnicodeDecodeError):
            raw_commit.decode("utf-8")
        commits = release.git_log(repo.root, f"v1.0.0..{head}")
        self.assertEqual([commit.sha for commit in commits], [head])
        self.assertEqual(commits[0].message, "fix: café réparation")
        self.assertEqual(commits[0].bump, 1)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(result["target_commitish"], head)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertIn("café réparation", result["body"])

    def test_annotated_tag_non_utf8_message_resolves_from_header_only(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        forged = "f" * 40
        message_file = repo.root / "latin1-tag-message"
        message_file.write_bytes(
            b"annot\xe9 \x80\xff release message\n\nobject "
            + forged.encode("ascii")
            + b"\ntype commit\n"
        )
        repo.git(
            "tag",
            "-a",
            "v1.0.0",
            "-F",
            str(message_file),
            base,
        )
        message_file.unlink()
        tag_object = repo.git("rev-parse", "refs/tags/v1.0.0")
        self.assertNotEqual(tag_object, base)
        raw_tag = subprocess.check_output(
            ["git", "-C", str(repo.root), "cat-file", "tag", tag_object]
        )
        self.assertTrue(
            raw_tag.startswith(f"object {base}\n".encode("ascii"))
        )
        self.assertIn(b"annot\xe9 \x80\xff", raw_tag)
        with self.assertRaises(UnicodeDecodeError):
            raw_tag.decode("utf-8")
        self.assertEqual(
            release._resolve_tag_commit(repo.root, "v1.0.0"),
            base,
        )
        head = repo.commit("fix: after annotated baseline")
        self.assertEqual(
            release.reachable_tags(repo.root, head),
            {"v1.0.0": base},
        )
        with FakeGitHub() as fake:
            fake.preload_release("v1.0.0", base, False)
            result = release.main(
                env_for(repo, "main", head, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(fake.tags["v1.0.1"], head)

    def test_git_log_rejects_malformed_records_and_fetches_messages(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        valid = repo.git("rev-parse", "HEAD")
        with mock.patch.object(release, "_run_git") as run:
            run.return_value = ""
            self.assertEqual(release.git_log(repo.root, "HEAD"), [])
            run.return_value = f"{valid}\n"
            with self.assertRaisesRegex(
                release.ReleaseError, "unexpected git log record format"
            ):
                release.git_log(repo.root, "HEAD")
            run.return_value = f"{valid}\x00not-a-sha\x00"
            with self.assertRaisesRegex(
                release.ReleaseError, "unexpected git commit identifier"
            ):
                release.git_log(repo.root, "HEAD")
            run.return_value = f"{valid.upper()}\x00"
            with self.assertRaisesRegex(
                release.ReleaseError, "unexpected git commit identifier"
            ):
                release.git_log(repo.root, "HEAD")
            run.side_effect = lambda _repo, *args: (
                f"{valid}\x00"
                if args[0] == "log"
                else "fix: encoded per-object message\n\n"
            )
            commits = release.git_log(repo.root, "HEAD")
            self.assertEqual([commit.sha for commit in commits], [valid])
            self.assertEqual(commits[0].message, "fix: encoded per-object message")
            self.assertEqual(
                run.call_args_list[-1].args[1:],
                ("show", "-s", "--encoding=UTF-8", "--format=%B", valid),
            )

    def test_git_runner_reports_missing_tool_encoding_and_command_failures(self):
        repo = self.make_repo()
        with mock.patch.object(
            release.subprocess, "run", side_effect=FileNotFoundError
        ):
            with self.assertRaisesRegex(
                release.ReleaseError, "git was not found"
            ):
                release._run_git(repo.root, "rev-parse", "HEAD")
            with self.assertRaisesRegex(
                release.ReleaseError, "git was not found"
            ):
                release._run_git_bytes(repo.root, "rev-parse", "HEAD")
        error = subprocess.CalledProcessError(
            128, ["git"], stderr=b"fatal: bad object \xff\n"
        )
        with mock.patch.object(
            release.subprocess, "run", side_effect=error
        ):
            with self.assertRaisesRegex(
                release.ReleaseError, "failed: fatal: bad object"
            ):
                release._run_git(repo.root, "show", "HEAD")
            with self.assertRaisesRegex(
                release.ReleaseError, "failed: fatal: bad object"
            ):
                release._run_git_bytes(repo.root, "show", "HEAD")
        with mock.patch.object(
            release, "_run_git_bytes", return_value=b"\xff"
        ):
            with self.assertRaisesRegex(
                release.ReleaseError, "invalid UTF-8 output"
            ):
                release._run_git(repo.root, "rev-parse", "HEAD")

    def test_local_tag_helpers_reject_malformed_state_and_timestamps(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        commit = repo.git("rev-parse", "HEAD")
        with mock.patch.object(release, "_run_git") as run, mock.patch.object(
            release, "_run_git_bytes"
        ) as run_raw:
            run.return_value = "bad\n"
            with self.assertRaisesRegex(
                release.ReleaseError, "unexpected tag object identifier"
            ):
                release._resolve_tag_commit(repo.root, "v1.0.0")
            run.side_effect = [f"{commit}\n", "commit\n", f"{'b' * 40}\n"]
            with self.assertRaisesRegex(
                release.ReleaseError, "does not resolve to an exact commit"
            ):
                release._resolve_tag_commit(repo.root, "v1.0.0")
            malformed_tags = (
                b"",
                f"object {commit}\n".encode("ascii"),
                b"tag v1.0.0\n\nobject " + commit.encode("ascii") + b"\n",
            )
            for malformed in malformed_tags:
                run.side_effect = [f"{commit}\n", "tag\n"]
                run_raw.return_value = malformed
                with self.subTest(malformed=malformed):
                    with self.assertRaisesRegex(
                        release.ReleaseError, "unexpected tag object format"
                    ):
                        release._resolve_tag_commit(repo.root, "v1.0.0")
            run.side_effect = None
            run.return_value = "\nrefs/other\n"
            with self.assertRaisesRegex(
                release.ReleaseError, "unexpected git tag record"
            ):
                release.reachable_tags(repo.root, commit)
        for value in (
            None,
            "",
            " 2026-01-01T00:00:00Z",
            "2" * 65,
            123,
        ):
            with self.assertRaisesRegex(
                release.ReleaseError, "missing or malformed"
            ):
                release._parse_published_at(value, "v1.0.0")
        with self.assertRaisesRegex(
            release.ReleaseError, "strict ISO 8601"
        ):
            release._parse_published_at("2026-01-01", "v1.0.0")
        with self.assertRaisesRegex(
            release.ReleaseError, "valid ISO 8601"
        ):
            release._parse_published_at("2026-13-01T00:00:00Z", "v1.0.0")
        self.assertEqual(
            release._parse_published_at(
                "2026-01-01T01:00:00+01:00", "v1.0.0"
            ),
            release._parse_published_at(
                "2026-01-01T00:00:00Z", "v1.0.0"
            ),
        )
        order = release._published_release_order(
            [
                {"tag_name": ""},
                {
                    "tag_name": "v1.0.0",
                    "draft": True,
                    "published_at": "2026-01-03T00:00:00Z",
                    "id": 6,
                },
                {
                    "tag_name": "v1.0.0",
                    "draft": False,
                    "published_at": "2026-01-02T00:00:00Z",
                    "id": 5,
                },
                {
                    "tag_name": "v1.0.0",
                    "draft": False,
                    "published_at": "2026-01-01T00:00:00Z",
                    "id": 0,
                },
            ]
        )
        self.assertEqual(
            order,
            {
                "v1.0.0": (
                    release._parse_published_at(
                        "2026-01-02T00:00:00Z", "v1.0.0"
                    ),
                    5,
                )
            },
        )

    def test_api_wrapper_direct_errors_and_redirect(self):
        api = release.GitHubAPI(REPOSITORY, TOKEN, "http://127.0.0.1:1")
        with self.assertRaisesRegex(release.ReleaseError, "request failed"):
            api.release_tags()
        with self.assertRaisesRegex(release.ReleaseError, "exact commit SHA"):
            api.get_tag_object("bad")
        with self.assertRaisesRegex(release.ReleaseError, "request failed"):
            api.get_tag_object("a" * 40)
        with self.assertRaisesRegex(release.ReleaseError, "owner/repository"):
            release.GitHubAPI("bad", TOKEN)
        with self.assertRaisesRegex(release.ReleaseError, "RELEASE_TOKEN"):
            release.GitHubAPI(REPOSITORY, "")
        with self.assertRaisesRegex(release.ReleaseError, "unsupported GitHub API"):
            release.GitHubAPI(REPOSITORY, TOKEN, "ftp://example.invalid")
        error = release.GitHubError(
            "POST", "/releases", 422, "Validation Failed",
            {"errors": [{"code": "already_exists"}]},
        )
        self.assertTrue(release._is_collision_error(error))
        self.assertTrue(release._is_collision_error(
            release.GitHubError("POST", "/releases", 409, "Conflict", None)
        ))
        self.assertFalse(release._is_collision_error(
            release.GitHubError("POST", "/releases", 422, "Validation Failed", {"message": "bad"})
        ))
        self.assertEqual(release._error_message(None, "reason", 500), "reason")
        self.assertEqual(release._error_message(None, None, 500), "HTTP 500")
        self.assertIsNone(release._decode_error_payload(b"not-json"))


if __name__ == "__main__":
    unittest.main()
