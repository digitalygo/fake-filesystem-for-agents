"""Stale request rejection and authoritative branch guards for release publication."""
import sys
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_release_support import (
    FakeGitHub,
    SyntheticRepo,
    env_for,
    preload_tag_release,
    release,
)


class TestReleaseRequestGuards(unittest.TestCase):
    def make_repo(self):
        repo = SyntheticRepo()
        self.addCleanup(repo.cleanup)
        return repo

    def test_stale_queued_request_skips_actionably_and_latest_releases_pending(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        stale = repo.commit("fix: pending repair")
        newer = repo.commit("feat: follow-up feature")
        repo.git("checkout", "--detach", stale)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            env = env_for(repo, "main", stale, fake.url)
            fake.branch_heads["main"] = newer
            logs = []
            result = release.main(
                env, log=logs.append, today="2026-12-24"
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
            rendered = "\n".join(logs)
            self.assertIn("Skipping stale release request", rendered)
            self.assertIn(stale, rendered)
            self.assertIn(newer, rendered)
            self.assertIn("superseded", rendered)
            self.assertIn("no tag or GitHub release was created", rendered)
            self.assertNotIn("Created release", rendered)
            self.assertNotIn("No release-eligible", rendered)
            repo.checkout("main")
            latest_logs = []
            latest = release.main(
                env_for(repo, "main", newer, fake.url),
                log=latest_logs.append,
                today="2026-12-24",
            )
            assert latest is not None
            self.assertEqual(latest["tag_name"], "v1.1.0")
            self.assertEqual(latest["target_commitish"], newer)
            self.assertEqual(fake.tags["v1.1.0"], newer)
            self.assertIn("pending repair", latest["body"])
            self.assertIn("follow-up feature", latest["body"])
            self.assertTrue(
                any("Created release v1.1.0" in line for line in latest_logs)
            )

    def test_delayed_older_sha_cannot_evict_current_pending_or_publish_stale(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        older = repo.commit("fix: pending repair")
        newer = repo.commit("feat: follow-up feature")
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            repo.git("checkout", "--detach", older)
            pending_env = env_for(repo, "main", older, fake.url)
            fake.branch_heads["main"] = newer
            pending_logs = []
            pending_result = release.main(
                pending_env,
                log=pending_logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(pending_result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            rendered = "\n".join(pending_logs)
            self.assertIn("Skipping stale release request", rendered)
            self.assertIn(older, rendered)
            self.assertIn(newer, rendered)
            self.assertNotIn("Created release", rendered)
            repo.checkout("main")
            newer_logs = []
            newer_result = release.main(
                env_for(repo, "main", newer, fake.url),
                log=newer_logs.append,
                today="2026-12-24",
            )
            assert newer_result is not None
            self.assertEqual(newer_result["tag_name"], "v1.1.0")
            self.assertEqual(newer_result["target_commitish"], newer)
            self.assertEqual(fake.tags["v1.1.0"], newer)
            self.assertIn("pending repair", newer_result["body"])
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            before_requests = len(fake.requests)
            repo.git("checkout", "--detach", older)
            delayed_env = env_for(repo, "main", older, fake.url)
            fake.branch_heads["main"] = newer
            delayed_logs = []
            stale_result = release.main(
                delayed_env,
                log=delayed_logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(stale_result)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests[before_requests:]
                )
            )
            rendered = "\n".join(delayed_logs)
            self.assertIn("Skipping stale release request", rendered)
            self.assertIn(older, rendered)
            self.assertIn(newer, rendered)
            self.assertNotIn("Created release", rendered)

    def test_branch_head_api_failure_fails_closed_without_mutation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: next patch")
        with FakeGitHub() as fake:
            fake.branch_error_status = 500
            with self.assertRaisesRegex(release.ReleaseError, "HTTP 500"):
                release.main(
                    env_for(repo, "main", head, fake.url),
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags, {})
            self.assertEqual(fake.releases, [])
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
        with FakeGitHub() as fake:
            env = env_for(repo, "main", head, fake.url)
            del fake.branch_heads["main"]
            with self.assertRaisesRegex(
                release.ReleaseError, "authoritative GitHub branch ref"
            ):
                release.main(
                    env,
                    log=lambda _: None,
                    today="2026-12-24",
                )
            self.assertEqual(fake.tags, {})
            self.assertEqual(fake.releases, [])

    def test_published_same_channel_descendant_rejects_older_request(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        older = repo.commit("fix: older pending")
        descendant = repo.commit("fix: already released descendant")
        repo.git("checkout", "--detach", older)
        with FakeGitHub() as fake:
            fake.preload_release("v1.1.0", descendant, False)
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            logs = []
            result = release.main(
                env_for(repo, "main", older, fake.url),
                log=logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(result)
            rendered = "\n".join(logs)
            self.assertIn("Skipping stale release request", rendered)
            self.assertIn(older, rendered)
            self.assertIn("v1.1.0", rendered)
            self.assertIn(descendant, rendered)
            self.assertIn("descendant commit", rendered)
            self.assertIn("superseded", rendered)
            self.assertNotIn("Created release", rendered)
            self.assertEqual(fake.tags, before_tags)
            self.assertEqual(fake.releases, before_releases)
            self.assertFalse(
                any(
                    request["method"] in ("POST", "PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )

    def test_published_descendant_in_other_channel_does_not_block_release(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        older = repo.commit("fix: pending stable patch")
        descendant = repo.commit("fix: alpha descendant")
        repo.git("checkout", "--detach", older)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.preload_release("v1.1.0-alpha.1", descendant, True)
            result = release.main(
                env_for(repo, "main", older, fake.url),
                log=lambda _: None,
                today="2026-12-24",
            )
            assert result is not None
            self.assertEqual(result["tag_name"], "v1.0.1")
            self.assertEqual(fake.tags["v1.0.1"], older)
            self.assertEqual(fake.tags["v1.1.0-alpha.1"], descendant)

    def test_branch_move_before_tag_mutation_skips_without_creation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: pending patch")
        newer = repo.commit("fix: branch moved")
        repo.git("checkout", "--detach", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            before_tags = dict(fake.tags)
            before_releases = list(fake.releases)
            env = env_for(repo, "main", head, fake.url)
            fake.branch_sequences["main"] = [head, newer]
            logs = []
            result = release.main(
                env, log=logs.append, today="2026-12-24"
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
            self.assertTrue(
                any("Skipping stale release request" in line for line in logs)
            )

    def test_branch_move_before_release_mutation_skips_release_creation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: pending patch")
        newer = repo.commit("fix: branch moved")
        repo.git("checkout", "--detach", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            env = env_for(repo, "main", head, fake.url)
            fake.branch_sequences["main"] = [head, head, newer]
            logs = []
            result = release.main(
                env, log=logs.append, today="2026-12-24"
            )
            self.assertIsNone(result)
            self.assertEqual(
                fake.tags,
                {"v1.0.0": repo.git("rev-parse", "v1.0.0"), "v1.0.1": head},
            )
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    and request["path"].endswith("/releases")
                    for request in fake.requests
                )
            )
            rendered = "\n".join(logs)
            self.assertIn("release tag v1.0.1 was created", rendered)
            self.assertIn(newer, rendered)

    def test_newer_request_after_tag_only_orphan_releases_next_version(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        old = repo.commit("fix: pending patch")
        newer = repo.commit("fix: newer patch")
        repo.git("checkout", "--detach", old)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.branch_sequences["main"] = [old, old, newer]
            old_logs = []
            old_result = release.main(
                env_for(repo, "main", old, fake.url),
                log=old_logs.append,
                today="2026-12-24",
            )
            self.assertIsNone(old_result)
            self.assertEqual(
                fake.tags,
                {"v1.0.0": repo.git("rev-parse", "v1.0.0"), "v1.0.1": old},
            )
            self.assertEqual(
                [item["tag_name"] for item in fake.releases], ["v1.0.0"]
            )
            self.assertTrue(
                any("release tag v1.0.1 was created" in line for line in old_logs)
            )
            repo.tag("v1.0.1", old)
            repo.checkout("main")
            before_tags = dict(fake.tags)
            new_logs = []
            new_result = release.main(
                env_for(repo, "main", newer, fake.url),
                log=new_logs.append,
                today="2026-12-24",
            )
            assert new_result is not None
            self.assertEqual(new_result["tag_name"], "v1.0.2")
            self.assertEqual(new_result["target_commitish"], newer)
            self.assertEqual(fake.tags["v1.0.1"], old)
            self.assertEqual(fake.tags["v1.0.2"], newer)
            self.assertEqual(
                [item["tag_name"] for item in fake.releases],
                ["v1.0.0", "v1.0.2"],
            )
            self.assertTrue(
                any(
                    "v1.0.1" in line
                    and old in line
                    and "occupies" in line
                    for line in new_logs
                )
            )
            self.assertFalse(
                any(
                    request["method"] in ("PATCH", "DELETE", "PUT")
                    for request in fake.requests
                )
            )
            created = [
                request["payload"]["ref"]
                for request in fake.requests
                if request["method"] == "POST"
                and request["path"].endswith("/git/refs")
            ]
            self.assertEqual(
                created, ["refs/tags/v1.0.1", "refs/tags/v1.0.2"]
            )
            self.assertEqual(before_tags["v1.0.1"], old)

    def test_orphan_resume_rechecks_branch_head_before_release_creation(self):
        repo = self.make_repo()
        repo.commit("feat: bootstrap")
        repo.tag("v1.0.0")
        head = repo.commit("fix: retry")
        repo.tag("v1.0.1", head)
        newer = repo.commit("fix: branch moved")
        repo.git("checkout", "--detach", head)
        with FakeGitHub() as fake:
            preload_tag_release(fake, repo, "v1.0.0")
            fake.tags["v1.0.1"] = head
            before_releases = list(fake.releases)
            env = env_for(repo, "main", head, fake.url)
            fake.branch_sequences["main"] = [head, newer]
            logs = []
            result = release.main(
                env, log=logs.append, today="2026-12-24"
            )
            self.assertIsNone(result)
            self.assertEqual(fake.releases, before_releases)
            self.assertEqual(fake.tags["v1.0.1"], head)
            self.assertFalse(
                any(
                    request["method"] == "POST"
                    for request in fake.requests
                )
            )
            self.assertTrue(
                any("Skipping stale release request" in line for line in logs)
            )

    def test_request_guard_helpers_reject_malformed_and_missing_state(self):
        class StubAPI:
            def __init__(self, ref):
                self.ref = ref
                self.calls = 0

            def get_branch_ref(self, branch):
                self.calls += 1
                return self.ref

            def get_tag_ref(self, tag):
                self.calls += 1
                return self.ref

        sha = "a" * 40
        logs = []
        self.assertTrue(
            release._require_current_branch(
                StubAPI(None), None, sha, logs.append
            )
        )
        with self.assertRaisesRegex(
            release.ReleaseError, "authoritative GitHub branch ref"
        ):
            release._authoritative_branch_head(StubAPI(None), "main")
        with self.assertRaisesRegex(release.ReleaseError, "malformed"):
            release._authoritative_branch_head(StubAPI([]), "main")
        with self.assertRaisesRegex(release.ReleaseError, "returned"):
            release._authoritative_branch_head(
                StubAPI(
                    {
                        "ref": "refs/heads/other",
                        "object": {"sha": sha},
                    }
                ),
                "main",
            )
        with self.assertRaisesRegex(
            release.ReleaseError, "does not resolve to an exact commit"
        ):
            release._authoritative_branch_head(
                StubAPI(
                    {
                        "ref": "refs/heads/main",
                        "object": {"sha": "bad"},
                    }
                ),
                "main",
            )
        uppercase = {
            "ref": "refs/heads/main",
            "object": {"sha": sha.upper()},
        }
        self.assertEqual(
            release._authoritative_branch_head(StubAPI(uppercase), "main"),
            sha,
        )
        self.assertTrue(
            release._require_current_branch(
                StubAPI(uppercase), "main", sha, logs.append
            )
        )
        stale = {
            "ref": "refs/heads/main",
            "object": {"sha": "b" * 40},
        }
        self.assertFalse(
            release._require_current_branch(
                StubAPI(stale), "main", sha, logs.append
            )
        )
        self.assertIn("Skipping stale release request", logs[-1])

    def test_published_release_commit_and_ancestry_helpers(self):
        repo = self.make_repo()
        base = repo.commit("feat: bootstrap")
        head = repo.commit("fix: next")
        sha = "b" * 40

        class StubAPI:
            def __init__(self, ref, tag_object=None, tag_objects=None):
                self.ref = ref
                self.tag_object = tag_object
                self.tag_objects = tag_objects or {}
                self.called = False
                self.tag_object_calls = []

            def get_tag_ref(self, tag):
                self.called = True
                return self.ref

            def get_tag_object(self, sha):
                self.tag_object_calls.append(sha)
                if sha in self.tag_objects:
                    return self.tag_objects[sha]
                return self.tag_object

        api = StubAPI(None)
        self.assertEqual(
            release._published_release_commit(
                api, {"tag_name": "v1.0.1", "target_commitish": sha.upper()}
            ),
            sha,
        )
        self.assertFalse(api.called)
        with self.assertRaisesRegex(release.ReleaseError, "valid tag_name"):
            release._published_release_commit(
                StubAPI(None), {"tag_name": ""}
            )
        with self.assertRaisesRegex(release.ReleaseError, "tag ref was not found"):
            release._published_release_commit(
                StubAPI(None),
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        with self.assertRaisesRegex(release.ReleaseError, "malformed"):
            release._published_release_commit(
                StubAPI([]),
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        with self.assertRaisesRegex(
            release.ReleaseError, "tag object.*not found"
        ):
            release._published_release_commit(
                StubAPI({"object": {"sha": sha, "type": "tag"}}),
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        with self.assertRaisesRegex(
            release.ReleaseError, "does not resolve to an exact commit"
        ):
            release._published_release_commit(
                StubAPI({"object": {"sha": "bad", "type": "commit"}}),
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        resolved = release._published_release_commit(
            StubAPI({"object": {"sha": sha, "type": "commit"}}),
            {"tag_name": "v1.0.1", "target_commitish": "main"},
        )
        self.assertEqual(resolved, sha)
        tag_object_sha = "c" * 40
        annotated_api = StubAPI(
            {
                "ref": "refs/tags/v1.0.1",
                "object": {"sha": tag_object_sha, "type": "tag"},
            },
            tag_object={
                "sha": tag_object_sha,
                "tag": "v1.0.1",
                "object": {"sha": sha, "type": "commit"},
            },
        )
        self.assertEqual(
            release._published_release_commit(
                annotated_api,
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            ),
            sha,
        )
        self.assertEqual(annotated_api.tag_object_calls, [tag_object_sha])
        malformed_tag_objects = [
            (None, "not found"),
            ([], "malformed"),
            ({"sha": "bad", "tag": "v1.0.1", "object": {"sha": sha, "type": "commit"}}, "malformed"),
            ({"sha": tag_object_sha, "tag": "", "object": {"sha": sha, "type": "commit"}}, "malformed"),
            ({"sha": tag_object_sha, "tag": "v1.0.1", "object": []}, "malformed"),
            ({"sha": "e" * 40, "tag": "v1.0.1", "object": {"sha": sha, "type": "commit"}}, "mismatched sha"),
            ({"sha": tag_object_sha, "tag": "v1.0.2", "object": {"sha": sha, "type": "commit"}}, "mismatched tag"),
            ({"sha": tag_object_sha, "tag": "v1.0.1", "object": {"sha": sha, "type": "blob"}}, "does not resolve to an exact commit"),
            ({"sha": tag_object_sha, "tag": "v1.0.1", "object": {"sha": "bad", "type": "commit"}}, "malformed"),
        ]
        for tag_object, pattern in malformed_tag_objects:
            with self.subTest(pattern=pattern, tag_object=tag_object):
                with self.assertRaisesRegex(release.ReleaseError, pattern):
                    release._published_release_commit(
                        StubAPI(
                            {
                                "ref": "refs/tags/v1.0.1",
                                "object": {
                                    "sha": tag_object_sha,
                                    "type": "tag",
                                },
                            },
                            tag_object=tag_object,
                        ),
                        {"tag_name": "v1.0.1", "target_commitish": "main"},
                    )
        with self.assertRaisesRegex(release.ReleaseError, "returned"):
            release._published_release_commit(
                StubAPI(
                    {
                        "ref": "refs/tags/other",
                        "object": {"sha": sha, "type": "commit"},
                    }
                ),
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        chain = {}
        for index in range(release.MAX_TAG_OBJECT_READS + 2):
            current = "c" * 39 + f"{index:x}"
            following = "c" * 39 + f"{index + 1:x}"
            chain[current] = {
                "sha": current,
                "tag": "v1.0.1",
                "object": {"sha": following, "type": "tag"},
            }
        bounded_api = StubAPI(
            {
                "ref": "refs/tags/v1.0.1",
                "object": {
                    "sha": "c" * 39 + "0",
                    "type": "tag",
                },
            },
            tag_objects=chain,
        )
        with self.assertRaisesRegex(release.ReleaseError, "bounded"):
            release._published_release_commit(
                bounded_api,
                {"tag_name": "v1.0.1", "target_commitish": "main"},
            )
        self.assertEqual(
            len(bounded_api.tag_object_calls),
            release.MAX_TAG_OBJECT_READS,
        )
        self.assertTrue(release.commit_exists(repo.root, base))
        self.assertFalse(release.commit_exists(repo.root, "bad"))
        self.assertFalse(release.commit_exists(repo.root, sha))
        self.assertTrue(
            release.is_ancestor_commit(repo.root, base, head)
        )
        self.assertFalse(
            release.is_ancestor_commit(repo.root, head, base)
        )
        with self.assertRaisesRegex(release.ReleaseError, "failed"):
            release.is_ancestor_commit(repo.root, sha, head)
        with mock.patch.object(
            release.subprocess, "run", side_effect=FileNotFoundError
        ):
            with self.assertRaisesRegex(release.ReleaseError, "git was not found"):
                release.commit_exists(repo.root, base)
            with self.assertRaisesRegex(release.ReleaseError, "git was not found"):
                release.is_ancestor_commit(repo.root, base, head)
        descendant = release._published_same_channel_descendant(
            StubAPI(None),
            repo.root,
            "main",
            base,
            [
                {
                    "tag_name": "v2.0.0",
                    "draft": True,
                    "published_at": "2026-01-01T00:00:00Z",
                    "target_commitish": head,
                },
                {
                    "tag_name": "v2.0.0-alpha.1",
                    "draft": False,
                    "published_at": "2026-01-01T00:00:00Z",
                    "target_commitish": head,
                },
                {
                    "tag_name": "v2.0.0",
                    "draft": False,
                    "published_at": "2026-01-01T00:00:00Z",
                    "target_commitish": head,
                },
            ],
        )
        self.assertEqual(descendant, ("v2.0.0", head))
        self.assertIsNone(
            release._published_same_channel_descendant(
                StubAPI(None),
                repo.root,
                "main",
                head,
                [
                    {
                        "tag_name": "v2.0.0",
                        "draft": False,
                        "published_at": "2026-01-01T00:00:00Z",
                        "target_commitish": head,
                    },
                    {
                        "tag_name": "v2.0.1",
                        "draft": False,
                        "published_at": "2026-01-01T00:00:00Z",
                        "target_commitish": sha,
                    },
                    {"tag_name": "not-a-version", "draft": False},
                ],
            )
        )
        self.assertEqual(
            release._superseded_descendant_message(
                "alpha", base, "v2.0.0-alpha.1", head
            ),
            release._superseded_descendant_message(
                "alpha", base, "v2.0.0-alpha.1", head
            ),
        )



if __name__ == "__main__":
    unittest.main()
