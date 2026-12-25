"""Release planning and release-note contract tests."""
import importlib.util
import sys
import unittest
from pathlib import Path

HELPER_PATH = Path(__file__).resolve().parent.parent / "release.py"
HELPER_SPEC = importlib.util.spec_from_file_location("release_planning", HELPER_PATH)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
release = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = release
HELPER_SPEC.loader.exec_module(release)

HEAD = "a" * 40
BASE = "b" * 40
SECOND = "c" * 40
THIRD = "d" * 40


def sha(number: int) -> str:
    return f"{number:040x}"


def commits(*messages):
    return [release.parse_commit(sha(index + 1), message) for index, message in enumerate(messages)]


def plan_for(branch, head_message, tags, revisions, distances=None):
    distances = distances or {}
    loader = lambda revision: revisions.get(revision, [])
    distance = lambda commit: distances.get(commit, 0)
    return release.plan_release(
        branch,
        HEAD,
        tags,
        head_message,
        loader,
        distance,
    )


class TestVersionParsing(unittest.TestCase):
    def test_parses_canonical_tags_and_preserves_v_output(self):
        cases = {
            "v1.2.3": "1.2.3",
            "1.2.3": "1.2.3",
            "v1.2.3+build.42": "1.2.3+build.42",
            "1.2.3+build.42": "1.2.3+build.42",
            "v1.2.3+meta": "1.2.3+meta",
            "v1.2.3+build-1.2": "1.2.3+build-1.2",
            "v1.2.3-alpha.4": "1.2.3-alpha.4",
            "v1.2.3-alpha.4+build.42": "1.2.3-alpha.4+build.42",
            "v1.2.3-beta.2": "1.2.3-beta.2",
            "v1.2.3-dev.9": "1.2.3-dev.9",
            "v0.0.1": "0.0.1",
        }
        for raw, rendered in cases.items():
            with self.subTest(raw=raw):
                version = release.parse_version(raw)
                self.assertIsNotNone(version)
                assert version is not None
                self.assertEqual(str(version), rendered)
                self.assertEqual(version.tag, "v" + rendered)

    def test_rejects_noncanonical_tags(self):
        for raw in [
            "v",
            "",
            "v1.2",
            "v01.2.3",
            "v1.02.3",
            "v1.2.3-alpha.0",
            "v1.2.3-rc.1",
            "v1.2.3+",
            "v1.2.3+build..42",
            "v1.2.3+build_42",
            "v1.2.3+meta/evil",
            "v1.2.3-alpha.1+build..42",
            "v1.2.3-main.1",
            "v1.2.3+build.42\n",
            "v1.2.3-alpha.1/evil",
        ]:
            with self.subTest(raw=raw):
                self.assertIsNone(release.parse_version(raw))

    def test_collision_advancement_is_channel_aware(self):
        stable = release.Version(1, 2, 3)
        prerelease = release.Version(1, 2, 3, "alpha", 4)
        metadata_stable = release.Version(1, 2, 3, build="build.42")
        metadata_alpha = release.Version(
            1, 2, 3, "alpha", 4, build="build.42"
        )
        self.assertEqual(str(release.advance_version(stable)), "1.2.4")
        self.assertEqual(str(release.advance_version(prerelease)), "1.2.3-alpha.5")
        self.assertEqual(str(release.advance_version(metadata_stable)), "1.2.4")
        self.assertEqual(
            str(release.advance_version(metadata_alpha)), "1.2.3-alpha.5"
        )
        self.assertNotEqual(metadata_stable, stable)
        self.assertEqual(metadata_stable.precedence_key, stable.precedence_key)
        self.assertFalse(metadata_stable < stable)
        self.assertFalse(metadata_stable > stable)
        self.assertLess(stable, release.Version(1, 2, 4))
        self.assertLess(prerelease, stable)
        occupied = release.occupied_versions(
            [
                "v1.2.3",
                "v1.2.3+build.42",
                "1.2.4",
                "v1.2.3-alpha.4",
                "v1.2.3-alpha.4+build.42",
                "invalid",
            ]
        )
        self.assertEqual(
            occupied,
            {
                "1.2.3",
                "1.2.3+build.42",
                "1.2.4",
                "1.2.3-alpha.4",
                "1.2.3-alpha.4+build.42",
            },
        )
        logs = []
        advanced = release.advance_past_occupied(stable, occupied, logs.append)
        self.assertEqual(str(advanced), "1.2.5")
        self.assertEqual(len(logs), 2)
        self.assertIn("1.2.3", logs[0])
        self.assertIn("1.2.5", logs[-1])
        alpha = release.advance_past_occupied(prerelease, occupied, lambda _: None)
        self.assertEqual(str(alpha), "1.2.3-alpha.5")
        exact_metadata_only = release.advance_past_occupied(
            stable, {"1.2.3+build.42"}, lambda _: None
        )
        self.assertEqual(str(exact_metadata_only), "1.2.3")


class TestCommitClassification(unittest.TestCase):
    def test_release_types_and_docs_ci_test_style_perf(self):
        cases = {
            "feat: add endpoint": 2,
            "feat(api): add endpoint": 2,
            "fix: repair endpoint": 1,
            "fix(api): repair endpoint": 1,
            "chore: update tooling": 1,
            "refactor: split handler": 1,
            "build: update image": 1,
            "docs: describe endpoint": 0,
            "ci: adjust workflow": 0,
            "test: add coverage": 0,
            "style: format files": 0,
            "perf: speed up query": 0,
            "unknown: ignored": 0,
            "not conventional": 0,
            "": 0,
        }
        for message, expected in cases.items():
            with self.subTest(message=message):
                self.assertEqual(release.parse_commit(HEAD, message).bump, expected)

    def test_conventional_type_casing_is_normalized_before_classification(self):
        cases = {
            "FIX: repair endpoint": (1, "fix", False),
            "FeAt: add endpoint": (2, "feat", False),
            "FeAt!: remove endpoint": (3, "feat", True),
            "FIX(api)!: change contract": (3, "fix", True),
            "ChOrE: update tooling": (1, "chore", False),
            "ReFaCtOr!: split package": (1, "refactor", True),
            "BuIlD: update runtime": (1, "build", False),
            "DoCs: describe endpoint": (0, "docs", False),
            "DoCs!: break prose": (0, "docs", True),
            "Ci: pipeline": (0, "ci", False),
            "TeSt!: rename helper": (0, "test", True),
            "StYlE!: reformat": (0, "style", True),
            "PeRf!: optimize": (0, "perf", True),
            (
                "FIX: change format\n\nBREAKING CHANGE: clients must migrate"
            ): (3, "fix", True),
        }
        for message, expected in cases.items():
            with self.subTest(message=message):
                commit = release.parse_commit(HEAD, message)
                bump, kind, breaking = expected
                self.assertEqual(commit.bump, bump)
                self.assertEqual(commit.type, kind)
                self.assertEqual(commit.breaking, breaking)

    def test_breaking_feat_and_fix_are_major_but_other_types_are_not(self):
        cases = {
            "feat!: remove old endpoint": 3,
            "feat(api)!: remove old endpoint": 3,
            "fix!: change response format": 3,
            "fix: change format\n\nBREAKING CHANGE: clients must migrate": 3,
            "feat: change contract\n\nBREAKING-CHANGE: clients must migrate": 3,
            "chore!: replace build tool": 1,
            "refactor!: split package": 1,
            "build!: change runtime": 1,
            "docs: explain change\n\nBREAKING CHANGE: prose only": 0,
            "docs!: heading only": 0,
            "ci: pipeline\n\nBREAKING CHANGE: pipeline only": 0,
            "test!: rename helper": 0,
            "style!: reformat": 0,
            "perf!: optimize": 0,
        }
        for message, expected in cases.items():
            with self.subTest(message=message):
                self.assertEqual(release.parse_commit(HEAD, message).bump, expected)

    def test_skip_markers(self):
        skipped = release.parse_commit(HEAD, "feat: hidden [skip ci]")
        self.assertTrue(skipped.skip_ci)
        self.assertEqual(skipped.bump, 0)
        self.assertEqual(
            release.parse_commit(HEAD, "fix: hidden\n\n[SKIP CI]").bump, 0
        )
        self.assertEqual(
            release.parse_commit(HEAD, "feat: mention skip ci in prose").bump,
            2,
        )
        self.assertEqual(
            release.parse_commit(HEAD, "feat: mention [skip-ci]").bump, 2
        )
        self.assertEqual(
            release.parse_commit(HEAD, "feat: mention [skip  ci]").bump, 2
        )
        source_only = release.parse_commit(HEAD, "feat: pending\n\n[skip release]")
        self.assertTrue(source_only.skip_release)
        self.assertEqual(source_only.bump, 2)
        self.assertEqual(
            release.parse_commit(HEAD, "chore(release): trigger").is_release_commit,
            True,
        )

    def test_breaking_detail_is_extracted(self):
        commit = release.parse_commit(
            HEAD, "fix: contract\n\nBREAKING CHANGE: migrate clients"
        )
        self.assertTrue(commit.breaking)
        self.assertEqual(commit.breaking_detail, "migrate clients")

    def test_breaking_footer_requires_exact_token_and_nonempty_colon_description(self):
        valid = {
            "fix: contract\n\nBREAKING CHANGE: migrate clients": (
                3,
                "migrate clients",
            ),
            "fix: contract\n\nBREAKING-CHANGE: migrate clients": (
                3,
                "migrate clients",
            ),
            "fix: contract\n\nBREAKING CHANGE:  migrate clients": (
                3,
                "migrate clients",
            ),
            "fix: contract\n\nBREAKING CHANGE: migrate clients\nand update\n\n"
            "Reviewed-by: Alice": (
                3,
                "migrate clients\nand update",
            ),
        }
        invalid = [
            "fix: contract\n\nBREAKING CHANGE #123",
            "fix: contract\n\nBREAKING-CHANGE #123",
            "fix: contract\n\nBreaking Change: migrate clients",
            "fix: contract\n\nBreaking-Change: migrate clients",
            "fix: contract\n\nbreaking-change: migrate clients",
            "fix: contract\n\nBREAKING CHANGE:migrate clients",
            "fix: contract\n\nBREAKING CHANGE:",
            "fix: contract\n\nBREAKING CHANGE:   ",
            "fix: contract\n\nBREAKING CHANGE: \ncontinuation",
            "fix: contract\n\nBREAKING-CHANGE:migrate clients",
            "fix: contract\n\nBREAKING-CHANGE:",
            "fix: contract\n\nBREAKING-CHANGE:   ",
            "fix: contract\n\nReviewed-by: Alice\nBREAKING CHANGE #123",
            "fix: contract\n\nReviewed-by: Alice\nBREAKING-CHANGE #123",
            "fix: contract\n\nRefs #123\nBREAKING CHANGE:   ",
            "fix: contract\n\nReviewed-by: Alice\nbreaking-change: migrate clients",
            "fix: contract\n\nBREAKING CHANGE: \nplain line",
        ]
        for message, (expected_bump, expected_detail) in valid.items():
            with self.subTest(message=message):
                commit = release.parse_commit(HEAD, message)
                self.assertEqual(commit.bump, expected_bump)
                self.assertTrue(commit.breaking)
                self.assertEqual(commit.breaking_detail, expected_detail)
        for message in invalid:
            with self.subTest(message=message):
                commit = release.parse_commit(HEAD, message)
                self.assertEqual(commit.bump, 1)
                self.assertFalse(commit.breaking)
                self.assertEqual(commit.breaking_detail, "")

    def test_blank_separated_footer_absorbs_plain_paragraphs_until_next_token(self):
        cases = [
            (
                "fix: contract\n\n"
                "BREAKING CHANGE: migration required\n\n"
                "More migration detail follows.",
                "migration required\n\nMore migration detail follows.",
            ),
            (
                "fix: contract\n\n"
                "BREAKING CHANGE: migration required\n\n"
                "More migration detail follows.\n\n",
                "migration required\n\nMore migration detail follows.",
            ),
            (
                "fix: contract\n\n"
                "BREAKING CHANGE: migration required\n\n"
                "More migration detail follows.\n\n"
                "Reviewed-by: Alice",
                "migration required\n\nMore migration detail follows.",
            ),
        ]
        for message, expected_detail in cases:
            with self.subTest(message=message):
                commit = release.parse_commit(HEAD, message)
                self.assertEqual(commit.bump, 3)
                self.assertTrue(commit.breaking)
                self.assertEqual(commit.breaking_detail, expected_detail)

    def test_footer_fence_tracking_rejects_tokens_and_preserves_continuation(self):
        message = (
            "fix: contract\n\n"
            "BREAKING CHANGE: first line\n"
            "second line\n\n"
            "````markdown\n"
            "```\n"
            "BREAKING CHANGE: fenced token\n"
            "```\n"
            "````\n\n"
            "fourth line"
        )
        expected_detail = (
            "first line\nsecond line\n\n"
            "````markdown\n```\nBREAKING CHANGE: fenced token\n```\n````"
            "\n\nfourth line"
        )
        commit = release.parse_commit(HEAD, message)
        self.assertEqual(commit.bump, 3)
        self.assertTrue(commit.breaking)
        self.assertEqual(commit.breaking_detail, expected_detail)
        ignored = (
            "fix: contract\n\n"
            "Reviewed-by: Alice\n\n"
            "~~~text\n"
            "BREAKING CHANGE: fenced token\n"
            "~~~"
        )
        ignored_commit = release.parse_commit(HEAD, ignored)
        self.assertEqual(ignored_commit.bump, 1)
        self.assertFalse(ignored_commit.breaking)
        self.assertEqual(ignored_commit.breaking_detail, "")
        mixed_fence = (
            "fix: contract\n\n"
            "Refs: #1\n\n"
            "```text\n"
            "~~~\n"
            "``` not-a-close\n"
            "BREAKING CHANGE: still fenced\n"
            "```"
        )
        mixed_commit = release.parse_commit(HEAD, mixed_fence)
        self.assertEqual(mixed_commit.bump, 1)
        self.assertFalse(mixed_commit.breaking)
        self.assertEqual(mixed_commit.breaking_detail, "")
        fenced_only = (
            "fix: contract\n\n"
            "````markdown\n"
            "```\n\n"
            "BREAKING CHANGE: code example only\n\n"
            "```\n"
            "````\n\n"
            "More body text follows."
        )
        fenced_commit = release.parse_commit(HEAD, fenced_only)
        self.assertEqual(fenced_commit.bump, 1)
        self.assertFalse(fenced_commit.breaking)
        self.assertEqual(fenced_commit.breaking_detail, "")
        unnoted = release.parse_commit(
            HEAD,
            "fix: contract\n\nRefs: #1\n``\n```a`b\n"
            "BREAKING CHANGE: plain continuation",
        )
        self.assertEqual(unnoted.bump, 3)
        self.assertEqual(unnoted.breaking_detail, "plain continuation")

    def test_body_prose_without_valid_footer_start_stays_patch(self):
        messages = [
            (
                "fix: contract\n\n"
                "Introductory body\n"
                "BREAKING CHANGE: prose in body\n\n"
                "More body text follows."
            ),
            (
                "fix: contract\n\n"
                "```text\n\n"
                "BREAKING CHANGE: code example only\n\n"
                "```\n\n"
                "More body text follows."
            ),
            (
                "fix: contract\n\n"
                "Explanation:\n\n"
                "    BREAKING CHANGE: indented code only\n\n"
                "More body text follows."
            ),
            (
                "fix: contract\n"
                "BREAKING CHANGE: not a blank-separated footer\n"
                "continuation"
            ),
            (
                "fix: contract\n\n"
                "Ordinary body.\n\n"
                "More body text follows."
            ),
        ]
        for message in messages:
            with self.subTest(message=message):
                commit = release.parse_commit(HEAD, message)
                self.assertEqual(commit.bump, 1)
                self.assertFalse(commit.breaking)
                self.assertEqual(commit.breaking_detail, "")

    def test_breaking_bang_and_terminal_footer_with_mixed_trailers_and_multiline(self):
        blank_separated = release.parse_commit(
            HEAD,
            "fix(api): adjust contract\n\n"
            "Body paragraph one.\n\n"
            "Body paragraph two.\n\n"
            "BREAKING CHANGE: clients must migrate\n"
            "and regenerate fixtures\n\n"
            "Reviewed-by: Alice",
        )
        self.assertEqual(blank_separated.bump, 3)
        self.assertTrue(blank_separated.breaking)
        self.assertEqual(
            blank_separated.breaking_detail,
            "clients must migrate\nand regenerate fixtures",
        )
        mixed = release.parse_commit(
            HEAD,
            "fix(api): adjust contract\n\n"
            "Body paragraph.\n\n"
            "Reviewed-by: Alice\n"
            "BREAKING CHANGE: clients must migrate\n"
            "and regenerate fixtures\n"
            "Signed-off-by: Bob\n"
            "Refs #123",
        )
        self.assertEqual(mixed.bump, 3)
        self.assertTrue(mixed.breaking)
        self.assertEqual(
            mixed.breaking_detail,
            "clients must migrate\nand regenerate fixtures",
        )
        hyphenated = release.parse_commit(
            HEAD,
            "feat: new contract\n\n"
            "BREAKING-CHANGE: first line\n"
            "second line\n"
            "Co-authored-by: Carol",
        )
        self.assertEqual(hyphenated.bump, 3)
        self.assertEqual(hyphenated.breaking_detail, "first line\nsecond line")
        bang = release.parse_commit(
            HEAD,
            "fix!: remove endpoint\n\n"
            "BREAKING CHANGE: endpoint removed",
        )
        self.assertEqual(bang.bump, 3)
        self.assertTrue(bang.breaking)
        self.assertEqual(bang.breaking_detail, "endpoint removed")

    def test_conventional_merge_commit_and_plain_merge_title(self):
        breaking_merge = release.parse_commit(
            HEAD, "feat!: incompatible merged contract"
        )
        self.assertEqual(breaking_merge.bump, 3)
        self.assertTrue(breaking_merge.breaking)
        plain_merge = release.parse_commit(
            HEAD, "Merge branch 'alpha' into main"
        )
        self.assertEqual(plain_merge.bump, 0)
        self.assertFalse(plain_merge.breaking)


class TestReleasePlan(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.history = commits(
            "feat(api): initial surface",
            "fix: first repair",
            "docs: guide",
            "ci: pipeline",
        )

    def alpha_tags(self):
        tags = {"v1.0.0": sha(0)}
        for number in range(1, 8):
            tags[f"v1.1.0-alpha.{number}"] = sha(number)
        return tags

    def test_existing_v_history_and_ci_only_landing_do_not_release(self):
        tags = self.alpha_tags()
        revisions = {
            f"{sha(7)}..{HEAD}": commits("ci: align release automation"),
            f"{sha(0)}..{HEAD}": self.history,
        }
        result = plan_for(
            "alpha",
            "ci: align release automation",
            tags,
            revisions,
            {sha(7): 0, sha(0): 10},
        )
        self.assertIsNone(result)

    def test_incremental_prerelease_uses_stable_core_and_channel_counter(self):
        tags = self.alpha_tags()
        revisions = {
            f"{sha(7)}..{HEAD}": commits("fix: new repair"),
            f"{sha(0)}..{HEAD}": self.history + commits("fix: new repair"),
        }
        result = plan_for(
            "alpha",
            "fix: new repair",
            tags,
            revisions,
            {sha(7): 0, sha(0): 10},
        )
        self.assertIsNotNone(result)
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0-alpha.8")
        self.assertEqual(result.previous_tag, "v1.1.0-alpha.7")
        self.assertEqual([commit.type for commit in result.commits], ["fix"])

    def test_new_feat_on_prerelease_keeps_current_prerelease_core(self):
        tags = self.alpha_tags()
        revisions = {
            f"{sha(7)}..{HEAD}": commits("feat: next surface"),
            f"{sha(0)}..{HEAD}": self.history + commits("feat: next surface"),
        }
        result = plan_for(
            "alpha",
            "feat: next surface",
            tags,
            revisions,
            {sha(7): 0, sha(0): 10},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0-alpha.8")

    def test_breaking_change_escalates_prerelease_core(self):
        tags = self.alpha_tags()
        revisions = {
            f"{sha(7)}..{HEAD}": commits("fix!: incompatible change"),
            f"{sha(0)}..{HEAD}": self.history + commits("fix!: incompatible change"),
        }
        result = plan_for(
            "alpha",
            "fix!: incompatible change",
            tags,
            revisions,
            {sha(7): 0, sha(0): 10},
        )
        assert result is not None
        self.assertEqual(str(result.version), "2.0.0-alpha.1")

    def test_breaking_footer_with_plain_continuation_paragraph_publishes_major(self):
        message = (
            "fix: change API\n\n"
            "Ordinary body.\n\n"
            "BREAKING CHANGE: old callers must migrate.\n\n"
            "The previous name no longer exists."
        )
        tags = {"v1.0.0": sha(0)}
        revisions = {f"{sha(0)}..{HEAD}": commits(message)}
        result = plan_for(
            "main",
            message,
            tags,
            revisions,
            {sha(0): 1},
        )
        assert result is not None
        self.assertEqual(str(result.version), "2.0.0")
        self.assertEqual(
            result.commits[0].breaking_detail,
            "old callers must migrate.\n\nThe previous name no longer exists.",
        )

    def test_normal_prose_without_footer_publishes_patch(self):
        message = (
            "fix: change API\n\n"
            "Ordinary body.\n\n"
            "The previous name no longer exists."
        )
        tags = {"v1.0.0": sha(0)}
        revisions = {f"{sha(0)}..{HEAD}": commits(message)}
        result = plan_for(
            "main",
            message,
            tags,
            revisions,
            {sha(0): 1},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.0.1")
        self.assertFalse(result.commits[0].breaking)

    def test_invalid_breaking_footer_spellings_and_syntax_publish_patch(self):
        tags = {"v1.0.0": sha(0)}
        messages = [
            "fix: contract\n\nBREAKING CHANGE #123",
            "fix: contract\n\nBREAKING-CHANGE #123",
            "fix: contract\n\nBreaking-Change: migrate clients",
            "fix: contract\n\nBREAKING CHANGE:   ",
            "fix: contract\n\nReviewed-by: Alice\nBREAKING CHANGE #123",
            "fix: contract\n\nRefs #123\nbreaking-change: migrate clients",
        ]
        for message in messages:
            with self.subTest(message=message):
                revisions = {f"{sha(0)}..{HEAD}": commits(message)}
                result = plan_for(
                    "main",
                    message,
                    tags,
                    revisions,
                    {sha(0): 1},
                )
                assert result is not None
                self.assertEqual(str(result.version), "1.0.1")
                self.assertFalse(result.commits[0].breaking)

    def test_breaking_change_after_only_prerelease_tags_bumps_major(self):
        tags = {"v1.1.0-alpha.7": sha(7)}
        revisions = {
            f"{sha(7)}..{HEAD}": commits("fix!: incompatible change"),
        }
        result = plan_for(
            "alpha",
            "fix!: incompatible change",
            tags,
            revisions,
            {sha(7): 0},
        )
        assert result is not None
        self.assertEqual(str(result.version), "2.0.0-alpha.1")
        self.assertEqual(result.previous_tag, "v1.1.0-alpha.7")

    def test_stable_metadata_baseline_next_fix_patches_without_metadata(self):
        tags = {"v1.2.3+build.42": sha(0)}
        revisions = {f"{sha(0)}..{HEAD}": commits("fix: repair")}
        result = plan_for(
            "main",
            "fix: repair",
            tags,
            revisions,
            {sha(0): 1},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.2.4")
        self.assertEqual(result.version.tag, "v1.2.4")
        self.assertEqual(result.version.build, "")
        self.assertEqual(result.previous_tag, "v1.2.3+build.42")

    def test_channel_metadata_baseline_advances_counter_without_metadata(self):
        tags = {"v1.2.3-alpha.4+build.42": sha(0)}
        revisions = {f"{sha(0)}..{HEAD}": commits("fix: repair")}
        result = plan_for(
            "alpha",
            "fix: repair",
            tags,
            revisions,
            {sha(0): 1},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.2.3-alpha.5")
        self.assertEqual(result.version.tag, "v1.2.3-alpha.5")
        self.assertEqual(result.version.build, "")
        self.assertEqual(
            result.previous_tag, "v1.2.3-alpha.4+build.42"
        )

    def test_only_prerelease_tags_preserve_normal_channel_counter(self):
        tags = {"v1.1.0-alpha.7": sha(7)}
        revisions = {
            f"{sha(7)}..{HEAD}": commits("fix: normal repair"),
        }
        result = plan_for(
            "alpha",
            "fix: normal repair",
            tags,
            revisions,
            {sha(7): 0},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0-alpha.8")

    def test_highest_bump_wins_across_release_range(self):
        tags = {"v1.0.0": sha(0)}
        for label, messages, expected in [
            ("major", ["fix: x", "feat: y", "fix!: z"], "2.0.0"),
            ("minor", ["fix: x", "feat: y", "chore: z"], "1.1.0"),
            ("patch", ["chore: x", "refactor: y", "build: z"], "1.0.1"),
        ]:
            with self.subTest(label=label):
                revisions = {f"{sha(0)}..{HEAD}": commits(*messages)}
                result = plan_for(
                    "main",
                    messages[-1],
                    tags,
                    revisions,
                    {sha(0): 1},
                )
                assert result is not None
                self.assertEqual(str(result.version), expected)

    def test_docs_ci_test_style_perf_never_release_even_breaking(self):
        tags = {"v1.0.0": sha(0)}
        messages = [
            "docs!: incompatible prose",
            "ci: pipeline",
            "test: coverage",
            "style: format",
            "perf: tuning",
        ]
        revisions = {f"{sha(0)}..{HEAD}": commits(*messages)}
        result = plan_for(
            "main",
            "perf: tuning",
            tags,
            revisions,
            {sha(0): 1},
        )
        self.assertIsNone(result)

    def test_skip_release_requires_another_trigger_but_is_included_with_it(self):
        tags = self.alpha_tags()
        only_skipped = {
            f"{sha(7)}..{HEAD}": commits("feat: pending [skip release]"),
            f"{sha(0)}..{HEAD}": self.history + commits("feat: pending [skip release]"),
        }
        self.assertIsNone(
            plan_for(
                "alpha",
                "feat: pending [skip release]",
                tags,
                only_skipped,
                {sha(7): 0, sha(0): 10},
            )
        )
        with_trigger = {
            f"{sha(7)}..{HEAD}": commits(
                "feat: pending [skip release]", "fix: release trigger"
            ),
            f"{sha(0)}..{HEAD}": self.history
            + commits("feat: pending [skip release]", "fix: release trigger"),
        }
        result = plan_for(
            "alpha",
            "fix: release trigger",
            tags,
            with_trigger,
            {sha(7): 0, sha(0): 10},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0-alpha.8")
        self.assertEqual(
            [commit.type for commit in result.commits], ["feat", "fix"]
        )

    def test_skip_ci_is_excluded_and_head_skip_ci_blocks_release(self):
        tags = {"v1.0.0": sha(0)}
        tags_after = {
            f"{sha(0)}..{HEAD}": commits("feat: hidden [skip ci]"),
        }
        self.assertIsNone(
            plan_for(
                "main",
                "docs: visible",
                tags,
                tags_after,
                {sha(0): 1},
            )
        )
        mixed = {
            f"{sha(0)}..{HEAD}": commits(
                "feat: hidden [skip ci]",
                "fix: visible fix",
            ),
        }
        result = plan_for("main", "fix: visible fix", tags, mixed, {sha(0): 1})
        assert result is not None
        self.assertEqual(str(result.version), "1.0.1")
        self.assertEqual([commit.type for commit in result.commits], ["fix"])
        blocked = {
            f"{sha(0)}..{HEAD}": commits("fix: visible fix", "docs: hidden"),
        }
        self.assertIsNone(
            plan_for(
                "main",
                "fix: visible fix [skip ci]",
                tags,
                blocked,
                {sha(0): 1},
            )
        )

    def test_release_commit_triggers_release_but_is_not_listed_in_notes(self):
        tags = self.alpha_tags()
        revisions = {
            f"{sha(7)}..{HEAD}": commits(
                "chore(release): publish pending fix",
                "fix: pending [skip release]",
            ),
            f"{sha(0)}..{HEAD}": self.history
            + commits(
                "chore(release): publish pending fix",
                "fix: pending [skip release]",
            ),
        }
        result = plan_for(
            "alpha",
            "chore(release): publish pending fix",
            tags,
            revisions,
            {sha(7): 0, sha(0): 10},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0-alpha.8")
        self.assertEqual([commit.type for commit in result.commits], ["fix"])

    def test_stable_promotion_from_alpha_uses_highest_bump_since_stable(self):
        tags = {
            "v1.0.0": sha(0),
            "v1.1.0-alpha.1": sha(1),
            "v1.1.0-alpha.7": sha(7),
        }
        alpha_range = self.history + [
            release.parse_commit(sha(8), "feat(ui): alpha feature"),
            release.parse_commit(sha(9), "fix(ui): alpha repair"),
        ]
        revisions = {f"{sha(0)}..{HEAD}": alpha_range}
        result = plan_for(
            "main",
            "Merge branch 'alpha' into main",
            tags,
            revisions,
            {sha(0): 12, sha(1): 4, sha(7): 0},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.1.0")
        self.assertEqual(result.previous_tag, "v1.0.0")
        self.assertEqual(result.version.is_prerelease, False)

    def test_prerelease_counters_are_channel_specific(self):
        tags = {
            "v1.0.0": sha(0),
            "v1.0.1-alpha.4": sha(1),
            "v1.0.1-beta.2": sha(2),
            "v1.0.1-dev.8": sha(3),
        }
        revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: channel fix"),
            f"{sha(1)}..{HEAD}": commits("fix: channel fix"),
            f"{sha(2)}..{HEAD}": commits("fix: channel fix"),
            f"{sha(3)}..{HEAD}": commits("fix: channel fix"),
        }
        expected = {"alpha": "1.0.1-alpha.5", "beta": "1.0.1-beta.3", "dev": "1.0.1-dev.9"}
        for branch, version in expected.items():
            with self.subTest(branch=branch):
                result = plan_for(
                    branch,
                    "fix: channel fix",
                    tags,
                    revisions,
                    {sha(0): 10, sha(1): 0, sha(2): 0, sha(3): 0},
                )
                assert result is not None
                self.assertEqual(str(result.version), version)

    def test_first_release_defaults_to_one_zero_zero(self):
        tags = {}
        revisions = {HEAD: commits("feat: initial surface")}
        result = plan_for("alpha", "feat: initial surface", tags, revisions)
        assert result is not None
        self.assertEqual(str(result.version), "1.0.0-alpha.1")
        result = plan_for("main", "feat: initial surface", tags, revisions)
        assert result is not None
        self.assertEqual(str(result.version), "1.0.0")

    def test_tag_only_prereleases_do_not_set_core_but_reserve_counters(self):
        loader = lambda revision: commits("fix: alpha landing")
        result = release.plan_release(
            "alpha",
            HEAD,
            {},
            "fix: alpha landing",
            loader,
            lambda commit: 0,
            counter_tags={"v1.1.0-alpha.7": sha(7)},
        )
        assert result is not None
        self.assertEqual(str(result.version), "1.0.0-alpha.1")
        reserved = release.plan_release(
            "alpha",
            HEAD,
            {},
            "fix: alpha landing",
            loader,
            lambda commit: 0,
            counter_tags={"v1.0.0-alpha.1": sha(7)},
        )
        assert reserved is not None
        self.assertEqual(str(reserved.version), "1.0.0-alpha.2")

    def test_equal_precedence_build_tags_use_publication_order(self):
        tags = {
            "v1.2.3+zzz": sha(0),
            "v1.2.3+aaa": sha(1),
        }
        docs = commits("docs: post release note")
        revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: already released") + docs,
            f"{sha(1)}..{HEAD}": docs,
        }

        def loader(revision):
            return revisions.get(revision, [])

        def distance(commit):
            return {sha(0): 2, sha(1): 1}[commit]

        result = release.plan_release(
            "main",
            HEAD,
            tags,
            "docs: post release note",
            loader,
            distance,
            publication_order={
                "v1.2.3+zzz": (1, 10),
                "v1.2.3+aaa": (2, 11),
            },
        )
        self.assertIsNone(result)
        tied = release.plan_release(
            "main",
            HEAD,
            tags,
            "docs: post release note",
            loader,
            distance,
            publication_order={
                "v1.2.3+zzz": (1, 10),
                "v1.2.3+aaa": (1, 11),
            },
        )
        self.assertIsNone(tied)
        swapped_tags = {
            "v1.2.3+zzz": sha(1),
            "v1.2.3+aaa": sha(0),
        }
        shared_revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: repair"),
            f"{sha(1)}..{HEAD}": commits("fix: repair"),
        }
        result = release.plan_release(
            "main",
            HEAD,
            swapped_tags,
            "fix: repair",
            lambda revision: shared_revisions.get(revision, []),
            lambda commit: {sha(0): 1, sha(1): 2}[commit],
            publication_order={
                "v1.2.3+zzz": (1, 100),
                "v1.2.3+aaa": (2, 1),
            },
        )
        assert result is not None
        self.assertEqual(result.previous_tag, "v1.2.3+aaa")
        self.assertEqual(str(result.version), "1.2.4")
        equal_revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: repair"),
            f"{sha(1)}..{HEAD}": commits("fix: repair"),
        }
        local_preferred = release.plan_release(
            "main",
            HEAD,
            tags,
            "fix: repair",
            lambda revision: equal_revisions.get(revision, []),
            lambda commit: {sha(0): 1, sha(1): 2}[commit],
            publication_order={
                "v1.2.3+zzz": (1, 1),
                "v1.2.3+aaa": (1, 1),
            },
        )
        assert local_preferred is not None
        self.assertEqual(local_preferred.previous_tag, "v1.2.3+zzz")
        legacy_tie = release.plan_release(
            "main",
            HEAD,
            tags,
            "fix: repair",
            lambda revision: equal_revisions.get(revision, []),
            lambda commit: 0,
            publication_order={
                "v1.2.3+zzz": (1, 1),
                "v1.2.3+aaa": (1, 1),
            },
        )
        assert legacy_tie is not None
        self.assertEqual(legacy_tie.previous_tag, "v1.2.3+zzz")
        ambiguous_offline = release.plan_release(
            "main",
            HEAD,
            tags,
            "fix: repair",
            lambda revision: equal_revisions.get(revision, []),
            lambda commit: 0,
        )
        assert ambiguous_offline is not None
        self.assertEqual(ambiguous_offline.previous_tag, "v1.2.3+zzz")

    def test_equal_precedence_build_tags_use_local_ancestry_offline(self):
        tags = {
            "v1.2.3+zzz": sha(0),
            "v1.2.3+aaa": sha(1),
        }
        docs = commits("docs: post release note")
        revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: already released") + docs,
            f"{sha(1)}..{HEAD}": docs,
        }

        def loader(revision):
            return revisions.get(revision, [])

        self.assertIsNone(
            release.plan_release(
                "main",
                HEAD,
                tags,
                "docs: post release note",
                loader,
                lambda commit: {sha(0): 2, sha(1): 1}[commit],
            )
        )
        self.assertIsNone(
            release.plan_release(
                "main",
                HEAD,
                tags,
                "docs: post release note",
                loader,
                lambda commit: 0,
                is_ancestor=lambda ancestor, descendant: (
                    ancestor,
                    descendant,
                )
                == (sha(0), sha(1)),
            )
        )
        legacy_tags = {"1.2.3": sha(1), "v1.2.3": sha(0)}
        legacy_revisions = {
            f"{sha(0)}..{HEAD}": commits("fix: repair"),
            f"{sha(1)}..{HEAD}": commits("fix: repair"),
        }
        legacy = release.plan_release(
            "main",
            HEAD,
            legacy_tags,
            "fix: repair",
            lambda revision: legacy_revisions.get(revision, []),
            lambda commit: 0,
        )
        assert legacy is not None
        self.assertEqual(legacy.previous_tag, "v1.2.3")

    def test_invalid_branch_is_rejected(self):
        with self.assertRaisesRegex(release.ReleaseError, "unsupported"):
            plan_for("feature", "feat: x", {}, {})


class TestReleaseNotes(unittest.TestCase):
    def test_notes_preserve_release_structure_and_links(self):
        plan = release.ReleasePlan(
            version=release.Version(1, 1, 0, "alpha", 8),
            previous_tag="v1.1.0-alpha.7",
            commits=tuple(
                commits(
                    "feat(api): add endpoint (#12)",
                    "fix(core): repair\n\nBREAKING CHANGE: migrate callers",
                    "chore: update build metadata",
                    "refactor: split module",
                    "build: update runtime",
                )
            ),
        )
        body = release.build_release_notes(
            "digitalygo/fake-filesystem-for-agents", plan, "2026-12-24"
        )
        self.assertTrue(
            body.startswith(
                "# [1.1.0-alpha.8]"
                "(https://github.com/digitalygo/fake-filesystem-for-agents/"
                "compare/v1.1.0-alpha.7...v1.1.0-alpha.8) (2026-12-24)"
            )
        )
        self.assertIn("### Features", body)
        self.assertIn("**api:** add endpoint", body)
        self.assertIn("[#12](https://github.com/digitalygo/fake-filesystem-for-agents/issues/12)", body)
        self.assertIn("### Bug Fixes", body)
        self.assertIn("**core:** repair", body)
        self.assertIn("### BREAKING CHANGES", body)
        self.assertIn("migrate callers", body)
        self.assertIn("### Miscellaneous Chores", body)
        self.assertIn("### Code Refactoring", body)
        self.assertIn("### Build System", body)
        self.assertIn("commit/0000000000000000000000000000000000000001", body)

    def test_notes_without_previous_tag_are_still_valid(self):
        plan = release.ReleasePlan(
            version=release.Version(1, 0, 0),
            previous_tag=None,
            commits=(),
        )
        body = release.build_release_notes("digitalygo/repo", plan, "2026-08-18")
        self.assertEqual(body, "# 1.0.0 (2026-08-18)\n")


if __name__ == "__main__":
    unittest.main()
