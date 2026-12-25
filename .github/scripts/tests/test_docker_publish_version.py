"""Semantic-version, Docker-tag, release, and container-config contract tests."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
REPO_ROOT = SCRIPTS_DIR.parent.parent
HELPER_PATH = SCRIPTS_DIR / "docker-publish.py"
VERSION_PATH = SCRIPTS_DIR / "docker_publish_version.py"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"


def load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


helper = load_module("docker_publish_version_helper", HELPER_PATH)
version = load_module("docker_publish_version_under_test", VERSION_PATH)

API_IMAGE = "ghcr.io/example/fake-filesystem-for-agents-api"
API_DIGEST = "sha256:" + "ab12" * 16
OTHER_DIGEST = "sha256:" + "ef56" * 16
MANIFEST = (
    '{"mediaType":"application/vnd.oci.image.manifest.v1+json",'
    '"config":{"digest":"sha256:' + "ee00" * 16 + '"},'
    '"layers":[{"digest":"sha256:' + "ff11" * 16 + '"}]}'
)
SHA = "8360b2b7e4178fc6b538aab5b248ed3082c169d3"
LEGACY_RELEASE_COMMITS = {
    "v1.0.0": "5bc94bfffb1f0ec0d1e467beef15433216ba309b",
    "v1.0.0-alpha.1": "5bc94bfffb1f0ec0d1e467beef15433216ba309b",
    "v1.1.0-alpha.1": "c4bd5b621f4bc6fa96bdb5ce44e2a09068131d81",
    "v1.1.0-alpha.2": "d446afa866b6ddd7754617307cdbcd351d46e25b",
    "v1.1.0-alpha.3": "688a99b722fe8825968fc0472293b602dc8a3f6f",
    "v1.1.0-alpha.4": "82f727638090c4aaa2bce874633de827b33a9385",
    "v1.1.0-alpha.5": "2704a3f5d3f829b62f91fc9393617e71ede71e2b",
    "v1.1.0-alpha.6": "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62",
    "v1.1.0-alpha.7": "96e9cfdc453f766fd4a982775000543bc6dcaa56",
}


def release_record(
    tag: str,
    release_id: int,
    published_at: str = "2026-12-01T00:00:00Z",
    *,
    draft: bool = False,
    prerelease: bool | None = None,
) -> dict:
    if prerelease is None:
        prerelease = version.parse_release_tag(tag).channel != "stable"
    return {
        "id": release_id,
        "tag_name": tag,
        "draft": draft,
        "prerelease": prerelease,
        "published_at": published_at,
    }


def image_config(version_value: str, revision: str = SHA, **kwargs) -> dict:
    payload = {
        "architecture": "amd64",
        "os": "linux",
        "config": {
            "Env": [f"DIGITALYGO_CONTAINER_VERSION={version_value}"],
            "Labels": {
                "org.opencontainers.image.version": version_value,
                "org.opencontainers.image.revision": revision,
            },
        },
    }
    payload.update(kwargs)
    return payload


class TestSemVerAndChannels(unittest.TestCase):
    def test_normalize_strips_one_optional_v_and_preserves_metadata(self):
        self.assertEqual(version.normalize_release_version("v1.2.3"), "1.2.3")
        self.assertEqual(version.normalize_release_version("1.2.3"), "1.2.3")
        self.assertEqual(
            version.normalize_release_version("v1.2.3-alpha.4+build.7"),
            "1.2.3-alpha.4+build.7",
        )
        self.assertEqual(
            version.normalize_release_version("1.2.3-beta.2+sha.abcdef"),
            "1.2.3-beta.2+sha.abcdef",
        )

    def test_rejects_missing_and_invalid_versions(self):
        for raw in (
            "",
            None,
            "v",
            "vv1.2.3",
            "1.2",
            "01.2.3",
            "1.02.3",
            "1.2.03",
            "1.2.3-01",
            "1.2.3+",
            "1.2.3+build..5",
            "1.2.3-alpha..1",
            "release-1.2.3",
            " 1.2.3",
        ):
            with self.subTest(raw=raw):
                with self.assertRaises(version.VersionError):
                    version.normalize_release_version(raw)

    def test_channel_and_branch_mapping(self):
        cases = (
            ("1.2.3", "stable", "main"),
            ("1.2.3+build.1", "stable", "main"),
            ("1.2.3-alpha.4", "alpha", "alpha"),
            ("1.2.3-beta.2", "beta", "beta"),
            ("1.2.3-dev.9", "dev", "dev"),
            ("1.2.3-alpha.4+build.7", "alpha", "alpha"),
        )
        for raw, channel, branch in cases:
            with self.subTest(raw=raw):
                parsed = version.parse_semver(raw)
                self.assertEqual(parsed.channel, channel)
                self.assertEqual(parsed.branch, branch)

    def test_unknown_or_noncanonical_prerelease_has_no_channel(self):
        for raw in ("1.2.3-rc.1", "1.2.3-alpha", "1.2.3-alpha.0", "1.2.3-alpha.1.2"):
            with self.subTest(raw=raw):
                parsed = version.parse_semver(raw)
                self.assertIsNone(parsed.channel)
                self.assertIsNone(parsed.branch)

    def test_precedence_order(self):
        ordered = [
            "1.0.0-alpha.1",
            "1.0.0-alpha.2",
            "1.0.0-alpha.10",
            "1.0.0-alpha.beta",
            "1.0.0-beta.1",
            "1.0.0-dev.1",
            "1.0.0",
            "1.0.1",
            "1.1.0",
        ]
        keys = [version.parse_semver(item).precedence_key() for item in ordered]
        self.assertEqual(keys, sorted(keys))
        self.assertEqual(
            version.parse_semver("1.0.0+build.1").precedence_key(),
            version.parse_semver("1.0.0+build.2").precedence_key(),
        )

    def test_canonical_release_tags_require_v_and_known_channel(self):
        for raw in ("v1.2.3", "v1.2.3-alpha.1", "v1.2.3-beta.2", "v1.2.3-dev.3", "v1.2.3+build.5"):
            with self.subTest(raw=raw):
                self.assertEqual(version.release_version(raw), raw[1:])
        for raw in (
            "1.2.3",
            "v1.2.3-rc.1",
            "v1.2.3-alpha.0",
            "v1.2",
            "vv1.2.3",
            "v1.2.3-alpha.1+bad+build",
        ):
            with self.subTest(raw=raw):
                with self.assertRaises(version.VersionError):
                    version.parse_release_tag(raw)
                self.assertIn("is not a canonical release tag", str(
                    _capture_version_error(lambda: version.parse_release_tag(raw))
                ))


def _capture_version_error(callable_):
    try:
        callable_()
    except Exception as exc:
        return exc
    raise AssertionError("expected VersionError")


class TestDockerTagTranslation(unittest.TestCase):
    def test_plus_is_reversibly_translated_to_underscore(self):
        version_text = "1.2.3+build.5"
        tag = version.docker_tag(version_text)
        self.assertEqual(tag, "1.2.3_build.5")
        self.assertEqual(version.version_from_docker_tag(tag), version_text)
        self.assertRegex(version_text, r"\+")

    def test_prerelease_and_build_metadata_roundtrip(self):
        version_text = "1.2.3-alpha.1+sha.abcdef"
        tag = version.docker_tag(version_text)
        self.assertEqual(tag, "1.2.3-alpha.1_sha.abcdef")
        self.assertEqual(version.version_from_docker_tag(tag), version_text)

    def test_underscore_is_not_a_semver_separator(self):
        with self.assertRaises(version.VersionError):
            version.docker_tag("1.2.3_build.5")

    def test_immutable_pin_tags_preserve_no_metadata_and_namespace_metadata(self):
        short_sha = SHA[:12]
        self.assertEqual(
            version.immutable_pin_tag("1.2.3", short_sha),
            f"1.2.3-{short_sha}",
        )
        self.assertEqual(
            version.immutable_pin_tag("1.2.3-alpha.1", short_sha),
            f"1.2.3-alpha.1-{short_sha}",
        )
        self.assertEqual(
            version.immutable_pin_tag("1.2.3+build.5", short_sha),
            f"1.2.3_build.5__{short_sha}",
        )
        self.assertEqual(
            version.immutable_pin_tag("1.2.3-alpha.1+build.5", short_sha),
            f"1.2.3-alpha.1_build.5__{short_sha}",
        )

    def test_metadata_version_tag_and_pin_do_not_collide(self):
        short_sha = "a1b2c3d4e5f6"
        version_text = "1.2.3+build-a1b2c3d4e5f6"
        version_tag = version.docker_tag(version_text)
        pin_tag = version.immutable_pin_tag("1.2.3+build", short_sha)
        self.assertEqual(version_tag, "1.2.3_build-a1b2c3d4e5f6")
        self.assertEqual(pin_tag, "1.2.3_build__a1b2c3d4e5f6")
        self.assertNotEqual(version_tag, pin_tag)
        self.assertEqual(version.version_from_docker_tag(version_tag), version_text)
        self.assertNotIn("__", version_tag)
        self.assertIn("__", pin_tag)

    def test_exact_immutable_pin_detection(self):
        short_sha = SHA[:12]
        for version_text in (
            "1.2.3",
            "1.2.3-alpha.1",
            "1.2.3-beta.2",
            "1.2.3-dev.3",
            "1.2.3+build.5",
            "1.2.3-alpha.1+build.5",
        ):
            tag = version.immutable_pin_tag(version_text, short_sha)
            with self.subTest(tag=tag):
                self.assertTrue(version.is_immutable_pin_tag(tag))
        rejected = (
            "1.2.3",
            "1.2.3-alpha.1",
            "1.2.3_build.5",
            "1.2.3_build.55",
            "1.2.3_build.5-a1b2c3d4e5f6",
            "1.2.3_build-a1b2c3d4e5f6",
            "1.2.3-rc.1-a1b2c3d4e5f6",
            "1.2.3_build_5-a1b2c3d4e5f6",
            "1.2.3__a1b2c3d4e5f6",
            "1.2.3_build__A1B2C3D4E5F6",
            "1.2.3_build__a1b2c3d4e5f",
            "1.2.3_build__a1b2c3d4e5f6extra",
            "1.2.3_build__a1b2c3d4e5f6__extra",
            "latest",
            "1.2",
            "",
            None,
        )
        for tag in rejected:
            with self.subTest(tag=tag):
                self.assertFalse(version.is_immutable_pin_tag(tag))
        overlong = "1.2.3+" + "a" * 109
        with self.assertRaises(version.VersionError):
            version.immutable_pin_tag(overlong, short_sha)
        self.assertFalse(
            version.is_immutable_pin_tag(
                "1.2.3_" + "a" * 109 + "__" + short_sha
            )
        )

    def test_length_guard_for_version_and_pin(self):
        with self.assertRaises(version.VersionError):
            version.docker_tag("1.2.3+" + "a" * 124)
        long_version = "1.2.3+" + "a" * 110
        self.assertEqual(len(version.docker_tag(long_version)), 116)
        with self.assertRaises(version.VersionError):
            version.immutable_pin_tag(long_version, SHA[:12])
        max_metadata_pin = "1.2.3+" + "a" * 108
        self.assertEqual(len(version.docker_tag(max_metadata_pin)), 114)
        self.assertEqual(
            len(version.immutable_pin_tag(max_metadata_pin, SHA[:12])),
            128,
        )
        too_long_metadata_pin = "1.2.3+" + "a" * 109
        self.assertEqual(len(version.docker_tag(too_long_metadata_pin)), 115)
        with self.assertRaises(version.VersionError):
            version.immutable_pin_tag(too_long_metadata_pin, SHA[:12])
        with self.assertRaises(version.VersionError):
            version.immutable_pin_tag("1.2.3", "ABCDEF012345")
        with self.assertRaises(version.VersionError):
            version.version_from_docker_tag("1.2.3_build_5")
        with self.assertRaises(version.VersionError):
            version.version_from_docker_tag("not-a-version")

    def test_docker_tag_validation_bounds(self):
        self.assertEqual(version.validate_docker_tag("latest"), "latest")
        self.assertEqual(len(version.validate_docker_tag("a" * 128)), 128)
        for bad in ("", "-bad", ".bad", "bad/tag", "bad tag", "a" * 129, None):
            with self.subTest(bad=bad):
                with self.assertRaises(version.VersionError):
                    version.validate_docker_tag(bad)


class TestAliasEligibility(unittest.TestCase):
    def test_newest_release_in_channel_is_eligible(self):
        releases = [
            release_record("v1.2.0", 1, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3", 2, "2026-12-02T00:00:00Z"),
            release_record("v1.1.9", 3, "2026-12-03T00:00:00Z"),
        ]
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.3",
            channel="stable",
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3")

    def test_stale_release_is_not_eligible_and_reports_newest(self):
        releases = [
            release_record("v1.2.0", 1, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3", 2, "2026-12-02T00:00:00Z"),
        ]
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.0",
            channel="stable",
        )
        self.assertFalse(eligible)
        self.assertEqual(latest, "v1.2.3")

    def test_channels_are_isolated(self):
        releases = [
            release_record("v1.2.3-alpha.1", 1),
            release_record("v1.2.3-alpha.2", 2),
            release_record("v9.9.9-beta.1", 3),
            release_record("v1.2.3", 4),
        ]
        eligible, latest = version.alias_eligibility(
            releases, release_tag="v1.2.3-alpha.2", channel="alpha"
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3-alpha.2")

    def test_stable_aliases_are_independent_across_minor_major_and_latest(self):
        releases = [
            release_record("v2.0.0", 10, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3", 11, "2026-12-02T00:00:00Z"),
            release_record("v1.2.4", 12, "2026-12-03T00:00:00Z"),
        ]
        resolutions = version.alias_eligibility_map(
            releases,
            release_tag="v1.2.4",
            channel="stable",
        )
        self.assertEqual(set(resolutions), {"1.2", "1", "latest"})
        self.assertTrue(resolutions["1.2"][0])
        self.assertTrue(resolutions["1"][0])
        self.assertFalse(resolutions["latest"][0])
        self.assertEqual(resolutions["latest"][1], "v2.0.0")
        self.assertTrue(
            version.alias_eligibility(
                releases, release_tag="v1.2.4", channel="stable", alias="minor"
            )[0]
        )
        self.assertTrue(
            version.alias_eligibility(
                releases, release_tag="v1.2.4", channel="stable", alias="major"
            )[0]
        )
        self.assertFalse(
            version.alias_eligibility(
                releases, release_tag="v1.2.4", channel="stable", alias="latest"
            )[0]
        )
        self.assertTrue(
            version.alias_eligibility(
                releases, release_tag="v2.0.0", channel="stable", alias="2"
            )[0]
        )
        eligible, latest = version.alias_eligibility(
            releases, release_tag="v2.0.0", channel="stable"
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v2.0.0")

    def test_stable_major_and_minor_aliases_use_publication_tie_inside_scope(self):
        releases = [
            release_record("v2.0.0", 10, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3+build.1", 11, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3+build.2", 12, "2026-12-01T00:00:00Z"),
            release_record("v1.1.9", 13, "2026-12-02T00:00:00Z"),
        ]
        resolutions = version.alias_eligibility_map(
            releases,
            release_tag="v1.2.3+build.2",
            channel="stable",
        )
        self.assertTrue(resolutions["1.2"][0])
        self.assertFalse(
            version.alias_eligibility(
                releases,
                release_tag="v1.2.3+build.1",
                channel="stable",
                alias="1",
            )[0]
        )
        self.assertFalse(
            version.alias_eligibility(
                releases,
                release_tag="v1.2.3+build.1",
                channel="stable",
                alias="1.2",
            )[0]
        )
        self.assertTrue(
            version.alias_eligibility(
                releases,
                release_tag="v1.2.3+build.2",
                channel="stable",
                alias="1",
            )[0]
        )
        newer_major = release_record("v1.3.0", 14, "2026-12-03T00:00:00Z")
        self.assertTrue(
            version.alias_eligibility(
                releases + [newer_major],
                release_tag="v1.3.0",
                channel="stable",
                alias="1",
            )[0]
        )
        self.assertFalse(
            version.alias_eligibility(
                releases + [newer_major],
                release_tag="v1.2.3+build.2",
                channel="stable",
                alias="1",
            )[0]
        )

    def test_prerelease_channel_alias_is_unaffected_by_stable_scopes(self):
        releases = [
            release_record("v2.0.0", 1, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3-alpha.1", 2, "2026-12-02T00:00:00Z"),
            release_record("v1.2.3-alpha.2", 3, "2026-12-03T00:00:00Z"),
        ]
        resolutions = version.alias_eligibility_map(
            releases,
            release_tag="v1.2.3-alpha.2",
            channel="alpha",
        )
        self.assertEqual(set(resolutions), {"alpha"})
        self.assertTrue(resolutions["alpha"][0])
        self.assertEqual(resolutions["alpha"][1], "v1.2.3-alpha.2")
        for alias in ("latest", "1", "1.2"):
            with self.subTest(alias=alias):
                with self.assertRaises(version.VersionError):
                    version.alias_eligibility(
                        releases,
                        release_tag="v1.2.3-alpha.2",
                        channel="alpha",
                        alias=alias,
                    )

    def test_equal_precedence_build_metadata_uses_publication_recency(self):
        releases = [
            release_record("v1.2.3+build.1", 10, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3+build.2", 11, "2026-12-02T00:00:00Z"),
        ]
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.3+build.1",
            channel="stable",
        )
        self.assertFalse(eligible)
        self.assertEqual(latest, "v1.2.3+build.2")
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.3+build.2",
            channel="stable",
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3+build.2")

    def test_recovering_old_build_metadata_release_does_not_move_aliases(self):
        releases = [
            release_record("v1.2.3+build.1", 100, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3+build.2", 101, "2026-12-01T00:00:00Z"),
            release_record("v1.2.4", 102, "2026-12-03T00:00:00Z"),
        ]
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.3+build.1",
            channel="stable",
        )
        self.assertFalse(eligible)
        self.assertEqual(latest, "v1.2.4")
        same_timestamp_releases = [
            release_record("v1.2.3+build.1", 200, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3+build.2", 201, "2026-12-01T00:00:00Z"),
        ]
        eligible, latest = version.alias_eligibility(
            same_timestamp_releases,
            release_tag="v1.2.3+build.1",
            channel="stable",
        )
        self.assertFalse(eligible)
        self.assertEqual(latest, "v1.2.3+build.2")
        eligible, latest = version.alias_eligibility(
            same_timestamp_releases,
            release_tag="v1.2.3+build.2",
            channel="stable",
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3+build.2")

    def test_draft_release_metadata_is_ignored_for_alias_selection(self):
        releases = [
            release_record("v1.2.3+build.1", 10, "2026-12-01T00:00:00Z"),
            release_record(
                "v1.2.3+build.2",
                11,
                "2026-12-02T00:00:00Z",
                draft=True,
            ),
        ]
        releases[1]["published_at"] = None
        eligible, latest = version.alias_eligibility(
            releases,
            release_tag="v1.2.3+build.1",
            channel="stable",
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3+build.1")
        noncanonical = releases + [
            release_record("v1.2.3-rc.1", 12, "2026-12-04T00:00:00Z", prerelease=True)
        ]
        eligible, latest = version.alias_eligibility(
            noncanonical,
            release_tag="v1.2.3+build.1",
            channel="stable",
        )
        self.assertTrue(eligible)
        self.assertEqual(latest, "v1.2.3+build.1")

    def test_missing_current_or_empty_release_list_fails_closed(self):
        with self.assertRaises(version.VersionError):
            version.alias_eligibility([], release_tag="v1.2.3", channel="stable")
        with self.assertRaises(version.VersionError):
            version.alias_eligibility(
                [release_record("v1.2.4", 1)],
                release_tag="v1.2.3",
                channel="stable",
            )
        with self.assertRaisesRegex(version.VersionError, "does not match channel"):
            version.alias_eligibility(
                [release_record("v1.2.3", 1)],
                release_tag="v1.2.3",
                channel="beta",
            )
        with self.assertRaisesRegex(version.VersionError, "not stable, alpha, beta or dev"):
            version.alias_eligibility(
                [release_record("v1.2.3", 1)],
                release_tag="v1.2.3",
                channel="rc",
            )
        with self.assertRaises(version.VersionError):
            version.alias_eligibility(
                [release_record("v1.2.3", 1)], release_tag="v1.2.3", channel="beta"
            )

    def test_strict_publication_metadata_validation_fails_closed(self):
        valid = release_record("v1.2.3", 1)
        invalid_cases = [
            {"not": "a list"},
            [None],
            [valid | {"tag_name": ""}],
            [valid | {"id": None}],
            [valid | {"id": True}],
            [valid | {"id": 0}],
            [valid | {"id": -5}],
            [valid | {"draft": "false"}],
            [valid | {"prerelease": "false"}],
            [valid | {"published_at": None}],
            [valid | {"published_at": "2026-12-01"}],
            [valid | {"published_at": "2026-12-01T00:00:00"}],
            [valid | {"published_at": " 2026-12-01T00:00:00Z"}],
            [valid, valid | {"tag_name": "v1.2.4"}],
            [valid, release_record("v1.2.3+build.2", 1)],
            [valid, release_record("v1.2.3", 2)],
            [release_record("v1.2.3-alpha.1", 1, prerelease=False)],
        ]
        for releases in invalid_cases:
            with self.subTest(releases=releases):
                with self.assertRaises(version.VersionError):
                    version.alias_eligibility(
                        releases,
                        release_tag="v1.2.3",
                        channel="stable",
                    )

    def test_minimal_release_metadata_with_required_authoritative_fields(self):
        releases = [
            {
                "id": 1,
                "tag_name": "v1.2.3+build.1",
                "published_at": "2026-12-01T00:00:00Z",
            },
            {
                "id": 2,
                "tag_name": "v1.2.3+build.2",
                "published_at": "2026-12-02T00:00:00Z",
            },
        ]
        eligible, latest = version.alias_eligibility(
            releases, release_tag="v1.2.3+build.1", channel="stable"
        )
        self.assertFalse(eligible)
        self.assertEqual(latest, "v1.2.3+build.2")

    def test_channel_prerelease_flag_mismatch_fails_closed(self):
        releases = [
            release_record(
                "v1.2.3-alpha.1", 1, "2026-12-01T00:00:00Z", prerelease=False
            )
        ]
        with self.assertRaisesRegex(version.VersionError, "prerelease flag"):
            version.alias_eligibility(
                releases, release_tag="v1.2.3-alpha.1", channel="alpha"
            )

    def test_release_metadata_stream_parser_is_strict(self):
        records = [release_record("v1.2.3", 1), release_record("v1.2.4", 2)]
        json_lines = "\n".join(json.dumps(item) for item in records)
        self.assertEqual(version.parse_release_metadata_stream(json_lines), records)
        paginated = json.dumps(records[:1]) + json.dumps(records[1:])
        self.assertEqual(version.parse_release_metadata_stream(paginated), records)
        with self.assertRaises(version.VersionError):
            version.parse_release_metadata_stream("{broken")
        with self.assertRaises(version.VersionError):
            version.parse_release_metadata_stream('"not-a-release"')
        with self.assertRaises(version.VersionError):
            version.parse_release_metadata_stream(None)
        with self.assertRaisesRegex(version.VersionError, "duplicate JSON key"):
            version.parse_release_metadata_stream('{"tag_name":"v1.2.3","tag_name":"v1.2.4"}')
        with self.assertRaisesRegex(version.VersionError, "valid ISO 8601 timestamp"):
            version.parse_publication_time(
                "2026-13-01T00:00:00Z", "test published_at"
            )
        self.assertEqual(
            version.parse_publication_time(
                "2026-12-01T01:00:00+01:00", "test published_at"
            ),
            version.parse_publication_time(
                "2026-12-01T00:00:00Z", "test published_at"
            ),
        )


class TestReleaseMetadata(unittest.TestCase):
    def _release(self, **overrides):
        payload = {
            "id": 12345,
            "tag_name": "v1.2.3-alpha.1",
            "draft": False,
            "published_at": "2026-12-01T00:00:00Z",
            "prerelease": True,
            "target_commitish": SHA,
        }
        payload.update(overrides)
        return payload

    def test_accepts_published_matching_channel_release(self):
        version.validate_release_metadata(
            self._release(),
            release_tag="v1.2.3-alpha.1",
            channel="alpha",
            expected_sha=SHA,
            event_name="release",
            event_release_tag="v1.2.3-alpha.1",
        )
        version.validate_release_metadata(
            self._release(tag_name="v1.2.3", prerelease=False),
            release_tag="v1.2.3",
            channel="stable",
            expected_sha=SHA,
            event_name="workflow_dispatch",
        )

    def test_exact_target_commitish_must_match_peeled_tag_commit(self):
        for event_name in ("release", "workflow_dispatch"):
            with self.subTest(event_name=event_name):
                version.validate_release_metadata(
                    self._release(),
                    release_tag="v1.2.3-alpha.1",
                    channel="alpha",
                    expected_sha=SHA,
                    event_name=event_name,
                    event_release_tag="v1.2.3-alpha.1" if event_name == "release" else "",
                )
                with self.assertRaisesRegex(version.VersionError, "does not match peeled release tag commit"):
                    version.validate_release_metadata(
                        self._release(target_commitish="f" * 40),
                        release_tag="v1.2.3-alpha.1",
                        channel="alpha",
                        expected_sha=SHA,
                        event_name=event_name,
                        event_release_tag="v1.2.3-alpha.1" if event_name == "release" else "",
                    )

    def test_reviewed_legacy_commit_inventory_preserves_historical_recovery(self):
        self.assertEqual(version.LEGACY_RELEASE_COMMITS, LEGACY_RELEASE_COMMITS)
        for tag, legacy_sha in LEGACY_RELEASE_COMMITS.items():
            channel = version.release_channel(tag)
            with self.subTest(tag=tag):
                version.validate_release_metadata(
                    self._release(
                        id=1000,
                        tag_name=tag,
                        prerelease=channel != "stable",
                        target_commitish=channel if channel != "stable" else "main",
                    ),
                    release_tag=tag,
                    channel=channel,
                    expected_sha=legacy_sha,
                    event_name="workflow_dispatch",
                )
                version.validate_release_metadata(
                    self._release(
                        id=1001,
                        tag_name=tag,
                        prerelease=channel != "stable",
                        target_commitish=channel if channel != "stable" else "main",
                    ),
                    release_tag=tag,
                    channel=channel,
                    expected_sha=legacy_sha,
                    event_name="release",
                    event_release_tag=tag,
                )
                with self.assertRaisesRegex(version.VersionError, "reviewed legacy release"):
                    version.validate_release_metadata(
                        self._release(
                            id=1002,
                            tag_name=tag,
                            prerelease=channel != "stable",
                            target_commitish=channel if channel != "stable" else "main",
                        ),
                        release_tag=tag,
                        channel=channel,
                        expected_sha="0" * 40,
                    )

    def test_unknown_branch_only_target_commitish_fails_with_precise_blocker(self):
        with self.assertRaises(version.VersionError) as raised:
            version.validate_release_metadata(
                self._release(target_commitish="alpha"),
                release_tag="v1.2.3-alpha.1",
                channel="alpha",
                expected_sha=SHA,
            )
        message = str(raised.exception)
        self.assertIn("v1.2.3-alpha.1", message)
        self.assertIn("branch-only target_commitish 'alpha'", message)
        self.assertIn("no reviewed legacy commit inventory entry", message)
        self.assertIn(SHA, message)
        with self.assertRaisesRegex(version.VersionError, "branch-only target_commitish"):
            version.validate_release_metadata(
                self._release(target_commitish="alpha"),
                release_tag="v1.2.3-alpha.1",
                channel="alpha",
            )
        with self.assertRaisesRegex(version.VersionError, "requires expected peeled"):
            version.validate_release_metadata(
                self._release(tag_name="v1.1.0-alpha.1", target_commitish="alpha"),
                release_tag="v1.1.0-alpha.1",
                channel="alpha",
            )
        with self.assertRaisesRegex(version.VersionError, "peeled release tag commit"):
            version.verify_release_commit(
                self._release(),
                release_tag="v1.2.3-alpha.1",
                expected_sha="bad",
            )
        with self.assertRaisesRegex(version.VersionError, "not a JSON object"):
            version.verify_release_commit(
                "not an object",
                release_tag="v1.2.3-alpha.1",
                expected_sha=SHA,
            )

    def test_releases_without_id_or_target_metadata_fail_closed(self):
        without_id = self._release()
        without_id.pop("id")
        version.validate_release_metadata(
            without_id,
            release_tag="v1.2.3-alpha.1",
            channel="alpha",
            expected_sha=SHA,
        )
        without_target = self._release()
        without_target.pop("target_commitish")
        with self.assertRaises(version.VersionError):
            version.validate_release_metadata(
                without_target,
                release_tag="v1.2.3-alpha.1",
                channel="alpha",
                expected_sha=SHA,
            )

    def test_rejects_draft_unpublished_wrong_tag_and_channel_mismatch(self):
        cases = (
            (self._release(draft=True), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(published_at=None), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(published_at="2026-12-01T00:00:00"), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(id=None), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(id=True), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(tag_name="v1.2.4"), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(prerelease=False), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(prerelease="true"), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(target_commitish=None), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(target_commitish=""), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(target_commitish="A" * 40), "v1.2.3-alpha.1", "alpha", "", ""),
            (self._release(), "v1.2.3-alpha.1", "alpha", "release", "v1.2.3-alpha.2"),
            ("not an object", "v1.2.3-alpha.1", "alpha", "", ""),
        )
        for release, tag, channel, event_name, event_tag in cases:
            with self.subTest(release=release):
                with self.assertRaises(version.VersionError):
                    version.validate_release_metadata(
                        release,
                        release_tag=tag,
                        channel=channel,
                        expected_sha=SHA,
                        event_name=event_name,
                        event_release_tag=event_tag,
                    )


class TestImageConfigVerification(unittest.TestCase):
    def test_matching_env_and_labels_pass_with_metadata(self):
        normalized = version.verify_image_config(
            image_config("1.2.3-alpha.1+build.5"),
            expected_version="v1.2.3-alpha.1+build.5",
            expected_revision=SHA,
        )
        self.assertEqual(normalized, "1.2.3-alpha.1+build.5")

    def test_missing_or_wrong_env_and_labels_fail_closed(self):
        cases = [
            image_config("1.2.3") | {"config": {"Labels": image_config("1.2.3")["config"]["Labels"]}},
            image_config("1.2.3") | {"config": {"Env": [], "Labels": image_config("1.2.3")["config"]["Labels"]}},
            image_config("1.2.4"),
            image_config("latest"),
            image_config("1.2.3") | {"config": {"Env": ["DIGITALYGO_CONTAINER_VERSION=1.2.3", "DIGITALYGO_CONTAINER_VERSION=1.2.3"], "Labels": image_config("1.2.3")["config"]["Labels"]}},
            image_config("1.2.3") | {"config": {"Env": ["DIGITALYGO_CONTAINER_VERSION=1.2.3"], "Labels": {}}},
            image_config("1.2.3") | {"config": {"Env": ["DIGITALYGO_CONTAINER_VERSION=1.2.3"], "Labels": {"org.opencontainers.image.version": "1.2.3", "org.opencontainers.image.revision": "00" * 20}}},
            image_config("1.2.3") | {"architecture": "arm64"},
            image_config("1.2.3") | {"config": None},
            image_config("1.2.3") | {"config": {"Env": "not-a-list", "Labels": {}}},
        ]
        for config in cases:
            with self.subTest(config=config):
                with self.assertRaises(version.VersionError):
                    version.verify_image_config(
                        config, expected_version="1.2.3", expected_revision=SHA
                    )

    def test_invalid_expected_version_or_revision_fails(self):
        with self.assertRaises(version.VersionError):
            version.verify_image_config(image_config("1.2.3"), expected_version="")
        with self.assertRaises(version.VersionError):
            version.verify_image_config(
                image_config("1.2.3"),
                expected_version="1.2.3",
                expected_revision="not-a-sha",
            )


class TestCliResolution(unittest.TestCase):
    def run_cli(self, argv):
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(argv)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_resolve_release_writes_outputs_for_all_channels(self):
        with tempfile.TemporaryDirectory() as tmp:
            for tag, channel, branch, value in (
                ("v1.2.3", "stable", "main", "1.2.3"),
                ("v1.2.3-alpha.1", "alpha", "alpha", "1.2.3-alpha.1"),
                ("v1.2.3-beta.2", "beta", "beta", "1.2.3-beta.2"),
                ("v1.2.3-dev.3", "dev", "dev", "1.2.3-dev.3"),
            ):
                with self.subTest(tag=tag):
                    output = os.path.join(tmp, f"{channel}.txt")
                    code, stdout, stderr = self.run_cli(
                        [
                            "resolve-release",
                            "--release-tag", tag,
                            "--repository", "Digitalygo/Fake-Filesystem",
                            "--github-output", output,
                        ]
                    )
                    self.assertEqual(code, 0, stderr)
                    values = Path(output).read_text(encoding="utf-8")
                    self.assertIn(f"tag={tag}\n", values)
                    self.assertIn(f"channel={channel}\n", values)
                    self.assertIn(f"branch={branch}\n", values)
                    self.assertIn(f"version={value}\n", values)
                    self.assertIn("image_base=ghcr.io/digitalygo/fake-filesystem\n", values)
                    self.assertIn(channel, stdout)

    def test_resolve_release_rejects_invalid_tag_and_repository(self):
        for args in (
            ["resolve-release", "--release-tag", "1.2.3"],
            ["resolve-release", "--release-tag", "v1.2.3-rc.1"],
            ["resolve-release", "--release-tag", "v1.2.3", "--repository", "bad"],
        ):
            with self.subTest(args=args):
                code, _, stderr = self.run_cli(args)
                self.assertEqual(code, 1)
                self.assertIn("error:", stderr)

    def test_verify_release_cli_accepts_published_release_and_rejects_draft(self):
        with tempfile.TemporaryDirectory() as tmp:
            published = Path(tmp) / "published.json"
            published.write_text(
                json.dumps(
                    {
                        "id": 100,
                        "tag_name": "v1.2.3",
                        "draft": False,
                        "published_at": "2026-12-01T00:00:00Z",
                        "prerelease": False,
                        "target_commitish": SHA,
                    }
                ),
                encoding="utf-8",
            )
            code, stdout, stderr = self.run_cli(
                [
                    "verify-release",
                    "--release-json", str(published),
                    "--release-tag", "v1.2.3",
                    "--channel", "stable",
                    "--expected-sha", SHA,
                    "--event-name", "workflow_dispatch",
                ]
            )
            self.assertEqual(code, 0, stderr)
            self.assertIn("verified published release", stdout)
            self.assertIn(SHA, stdout)
            branch_only = Path(tmp) / "branch-only.json"
            branch_only.write_text(
                json.dumps(
                    {
                        "id": 101,
                        "tag_name": "v1.2.3",
                        "draft": False,
                        "published_at": "2026-12-01T00:00:00Z",
                        "prerelease": False,
                        "target_commitish": "main",
                    }
                ),
                encoding="utf-8",
            )
            code, _, stderr = self.run_cli(
                [
                    "verify-release",
                    "--release-json", str(branch_only),
                    "--release-tag", "v1.2.3",
                    "--channel", "stable",
                    "--expected-sha", SHA,
                ]
            )
            self.assertEqual(code, 1)
            self.assertIn("branch-only target_commitish", stderr)
            draft = Path(tmp) / "draft.json"
            draft.write_text(
                json.dumps(
                    {
                        "id": 102,
                        "tag_name": "v1.2.3",
                        "draft": True,
                        "published_at": None,
                        "prerelease": False,
                        "target_commitish": SHA,
                    }
                ),
                encoding="utf-8",
            )
            code, _, stderr = self.run_cli(
                [
                    "verify-release",
                    "--release-json", str(draft),
                    "--release-tag", "v1.2.3",
                    "--channel", "stable",
                    "--expected-sha", SHA,
                ]
            )
            self.assertEqual(code, 1)
            self.assertIn("error:", stderr)

    def test_alias_eligibility_cli_writes_boolean_and_notice(self):
        with tempfile.TemporaryDirectory() as tmp:
            releases = Path(tmp) / "releases.json"
            releases.write_text(
                json.dumps(
                    [
                        release_record("v1.2.3", 100, "2026-12-01T00:00:00Z"),
                        release_record("v1.2.4", 101, "2026-12-02T00:00:00Z"),
                    ]
                ),
                encoding="utf-8",
            )
            output = Path(tmp) / "out.txt"
            code, stdout, stderr = self.run_cli(
                [
                    "alias-eligibility",
                    "--release-tag", "v1.2.3",
                    "--channel", "stable",
                    "--releases-file", str(releases),
                    "--github-output", str(output),
                ]
            )
            self.assertEqual(code, 0, stderr)
            values = output.read_text(encoding="utf-8")
            self.assertIn("eligible=false\n", values)
            self.assertIn("eligible_latest=false\n", values)
            self.assertIn("eligible_major=false\n", values)
            self.assertIn("eligible_minor=false\n", values)
            self.assertIn("not the newest published release", stdout)
            output2 = Path(tmp) / "out2.txt"
            code, _, stderr = self.run_cli(
                [
                    "alias-eligibility",
                    "--release-tag", "v1.2.4",
                    "--channel", "stable",
                    "--releases-file", str(releases),
                    "--github-output", str(output2),
                ]
            )
            self.assertEqual(code, 0, stderr)
            values2 = output2.read_text(encoding="utf-8")
            self.assertIn("eligible=true\n", values2)
            self.assertIn("eligible_latest=true\n", values2)
            self.assertIn("eligible_major=true\n", values2)
            self.assertIn("eligible_minor=true\n", values2)
            out_of_order = Path(tmp) / "out-of-order.json"
            out_of_order.write_text(
                json.dumps(
                    [
                        release_record("v2.0.0", 200, "2026-12-01T00:00:00Z"),
                        release_record("v1.2.4", 201, "2026-12-02T00:00:00Z"),
                    ]
                ),
                encoding="utf-8",
            )
            output3 = Path(tmp) / "out3.txt"
            code, stdout, stderr = self.run_cli(
                [
                    "alias-eligibility",
                    "--release-tag", "v1.2.4",
                    "--channel", "stable",
                    "--releases-file", str(out_of_order),
                    "--github-output", str(output3),
                ]
            )
            self.assertEqual(code, 0, stderr)
            values3 = output3.read_text(encoding="utf-8")
            self.assertIn("eligible=false\n", values3)
            self.assertIn("eligible_latest=false\n", values3)
            self.assertIn("eligible_major=true\n", values3)
            self.assertIn("eligible_minor=true\n", values3)
            self.assertIn("v1.2.4", stdout)
            malformed = Path(tmp) / "malformed.json"
            malformed.write_text("{broken", encoding="utf-8")
            code, _, stderr = self.run_cli(
                [
                    "alias-eligibility",
                    "--release-tag", "v1.2.4",
                    "--channel", "stable",
                    "--releases-file", str(malformed),
                ]
            )
            self.assertEqual(code, 1)
            self.assertIn("not valid JSON", stderr)


class TestDigestConfigVerification(unittest.TestCase):
    def test_verify_digest_fetches_config_and_checks_version(self):
        config = {
            "architecture": "amd64",
            "os": "linux",
            "config": {
                "Env": ["DIGITALYGO_CONTAINER_VERSION=1.2.3-alpha.1+build.5"],
                "Labels": {
                    "org.opencontainers.image.version": "1.2.3-alpha.1+build.5",
                    "org.opencontainers.image.revision": SHA,
                },
            },
        }
        calls = []

        def runner(cmd, **kwargs):
            calls.append(list(cmd))
            if cmd[1] == "manifest":
                return SimpleNamespace(returncode=0, stdout=MANIFEST, stderr="")
            if cmd[1] == "digest":
                return SimpleNamespace(returncode=0, stdout=API_DIGEST + "\n", stderr="")
            if cmd[1] == "config":
                return SimpleNamespace(returncode=0, stdout=json.dumps(config), stderr="")
            return SimpleNamespace(returncode=1, stdout="", stderr="unexpected")

        check = helper.DigestCheck(API_IMAGE, API_DIGEST)
        helper.verify_digest(
            check,
            runner,
            expected_version="v1.2.3-alpha.1+build.5",
            expected_revision=SHA,
        )
        self.assertIn(
            [
                "crane",
                "config",
                "--platform",
                "linux/amd64",
                f"{API_IMAGE}@{API_DIGEST}",
            ],
            calls,
        )

    def test_verify_digest_rejects_missing_config_or_wrong_version(self):
        check = helper.DigestCheck(API_IMAGE, API_DIGEST)
        for config_out in (
            "",
            "not json",
            json.dumps(image_config("9.9.9")),
            json.dumps(image_config("1.2.3") | {"architecture": "arm64"}),
        ):
            with self.subTest(config_out=config_out[:30]):
                def runner(cmd, **kwargs):
                    if cmd[1] == "manifest":
                        return SimpleNamespace(returncode=0, stdout=MANIFEST, stderr="")
                    if cmd[1] == "digest":
                        return SimpleNamespace(returncode=0, stdout=API_DIGEST + "\n", stderr="")
                    return SimpleNamespace(returncode=0, stdout=config_out, stderr="")

                with self.assertRaises(helper.DockerPublishError):
                    helper.verify_digest(
                        check,
                        runner,
                        expected_version="1.2.3",
                        expected_revision=SHA,
                    )

    def test_verify_digest_requires_version_when_revision_given(self):
        calls = []

        def runner(cmd, **kwargs):
            calls.append(cmd)
            if cmd[1] == "manifest":
                return SimpleNamespace(returncode=0, stdout=MANIFEST, stderr="")
            return SimpleNamespace(returncode=0, stdout=API_DIGEST + "\n", stderr="")

        with self.assertRaises(helper.DockerPublishError):
            helper.verify_digest(
                helper.DigestCheck(API_IMAGE, API_DIGEST),
                runner,
                expected_revision=SHA,
            )
        self.assertFalse(any(cmd[1] == "config" for cmd in calls))


class TestDockerfileVersionMetadata(unittest.TestCase):
    def test_every_final_stage_exposes_version_env_and_oci_labels(self):
        text = DOCKERFILE_PATH.read_text(encoding="utf-8")
        stages = re.split(r"^FROM\s+", text, flags=re.MULTILINE)[1:]
        by_name = {}
        for stage in stages:
            match = re.match(r".*?\bAS\s+([A-Za-z0-9_.-]+)\s*\n", stage, re.DOTALL)
            if match:
                by_name[match.group(1)] = stage
        for target in ("api", "migrate", "converter"):
            with self.subTest(target=target):
                stage = by_name[target]
                self.assertIn("ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local", stage)
                self.assertIn("ARG DIGITALYGO_CONTAINER_REVISION=unknown", stage)
                self.assertIn("ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}", stage)
                self.assertIn('org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}"', stage)
                self.assertIn('org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"', stage)
        self.assertEqual(version.normalize_release_version("0.0.0-local"), "0.0.0-local")


if __name__ == "__main__":
    unittest.main()
