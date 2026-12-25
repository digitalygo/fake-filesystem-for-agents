"""Core helper tests: digest validation, promotion tags, single-tag promotion, evidence."""
import contextlib
import importlib.util
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

HELPER_PATH = Path(__file__).resolve().parent.parent / "docker-publish.py"
HELPER_SPEC = importlib.util.spec_from_file_location("docker_publish", HELPER_PATH)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
helper = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = helper
HELPER_SPEC.loader.exec_module(helper)

BASE_IMAGE = "ghcr.io/example/fake-filesystem-for-agents"
API_IMAGE = f"{BASE_IMAGE}-api"
MIGRATE_IMAGE = f"{BASE_IMAGE}-migrate"
CONVERTER_IMAGE = f"{BASE_IMAGE}-converter"
API_DIGEST = "sha256:" + "ab12" * 16
MIGRATE_DIGEST = "sha256:" + "cd34" * 16
CONVERTER_DIGEST = "sha256:" + "12ab" * 16
OTHER_DIGEST = "sha256:" + "ef56" * 16
RELEASE = "v1.2.3"
SHA = "8360b2b7e4178fc6b538aab5b248ed3082c169d3"
SHORT_SHA = SHA[:12]
MANIFEST = (
    '{"mediaType":"application/vnd.oci.image.manifest.v1+json",'
    '"config":{"digest":"sha256:' + "ee00" * 16 + '"},'
    '"layers":[{"digest":"sha256:' + "ff11" * 16 + '"}]}'
)


def runner_for(responses):
    calls = []

    def fake(cmd, **kwargs):
        calls.append(list(cmd))
        key = tuple(cmd[1:])
        if key not in responses:
            return SimpleNamespace(returncode=1, stdout="", stderr="unclassified registry error: missing stub")
        outcome = responses[key]
        if isinstance(outcome, list):
            code, out = outcome.pop(0) if len(outcome) > 1 else outcome[0]
        else:
            code, out = outcome
        return SimpleNamespace(returncode=code, stdout=out, stderr="" if code == 0 else out)

    fake.calls = calls
    return fake


def digest_runner(image=API_IMAGE, digest=API_DIGEST, manifest=MANIFEST):
    ref = f"{image}@{digest}"
    return runner_for(
        {
            ("manifest", "--platform", "linux/amd64", ref): (0, manifest),
            ("digest", "--platform", "linux/amd64", ref): (0, digest + "\n"),
        }
    )


def make_evidence_set(
    base_image=BASE_IMAGE,
    release=RELEASE,
    sha=SHA,
    api_digest=API_DIGEST,
    migrate_digest=MIGRATE_DIGEST,
    converter_digest=CONVERTER_DIGEST,
):
    return {
        "api": helper.BuildEvidence(
            component="api",
            image=f"{base_image}-api",
            digest=api_digest,
            release=release,
            sha=sha,
        ),
        "migrate": helper.BuildEvidence(
            component="migrate",
            image=f"{base_image}-migrate",
            digest=migrate_digest,
            release=release,
            sha=sha,
        ),
        "converter": helper.BuildEvidence(
            component="converter",
            image=f"{base_image}-converter",
            digest=converter_digest,
            release=release,
            sha=sha,
        ),
    }


class StatefulRegistryRunner:
    def __init__(
        self,
        manifests=None,
        initial_tags=None,
        tag_errors=None,
        digest_errors=None,
        digest_errors_after_tag=None,
        digest_override_after_tag=None,
    ):
        self.manifests = manifests or {}
        self.tags = dict(initial_tags or {})
        self.tag_errors = tag_errors or {}
        self.digest_errors = digest_errors or {}
        self.digest_errors_after_tag = digest_errors_after_tag or {}
        self.digest_override_after_tag = digest_override_after_tag or {}
        self.calls = []

    def __call__(self, cmd, **kwargs):
        self.calls.append(list(cmd))
        subcommand = cmd[1]
        if subcommand == "manifest":
            ref = cmd[-1]
            if ref in self.manifests:
                return SimpleNamespace(returncode=0, stdout=self.manifests[ref], stderr="")
            return SimpleNamespace(returncode=1, stdout="", stderr="MANIFEST_UNKNOWN: manifest unknown")
        if subcommand == "digest":
            ref = cmd[-1]
            if ref in self.digest_errors:
                code, msg = self.digest_errors[ref]
                return SimpleNamespace(returncode=code, stdout="", stderr=msg)
            if "@" in ref:
                image, digest = ref.split("@", 1)
                return SimpleNamespace(returncode=0, stdout=digest + "\n", stderr="")
            if ref in self.digest_errors_after_tag:
                code, msg = self.digest_errors_after_tag[ref]
                return SimpleNamespace(returncode=code, stdout="", stderr=msg)
            if ref in self.digest_override_after_tag:
                return SimpleNamespace(returncode=0, stdout=self.digest_override_after_tag[ref] + "\n", stderr="")
            if ref in self.tags:
                return SimpleNamespace(returncode=0, stdout=self.tags[ref] + "\n", stderr="")
            return SimpleNamespace(returncode=1, stdout="", stderr="MANIFEST_UNKNOWN: manifest unknown")
        if subcommand == "tag":
            src_ref = cmd[2]
            new_tag = cmd[3]
            image, digest = src_ref.split("@", 1)
            target_ref = f"{image}:{new_tag}"
            if target_ref in self.tag_errors:
                code, msg = self.tag_errors[target_ref]
                return SimpleNamespace(returncode=code, stdout="", stderr=msg)
            self.tags[target_ref] = digest
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        return SimpleNamespace(returncode=1, stdout="", stderr=f"unsupported command: {cmd}")


class TestFixedComponentSet(unittest.TestCase):
    def test_expected_components_are_exactly_three_in_order(self):
        self.assertEqual(helper.EXPECTED_COMPONENTS, ("api", "migrate", "converter"))

    def test_platform_is_single_amd64(self):
        self.assertEqual(helper.PLATFORM, "linux/amd64")


class TestDigestValidation(unittest.TestCase):
    def test_accepts_canonical_digest(self):
        check = helper.parse_digest("  " + API_DIGEST + "\n", API_IMAGE)
        self.assertEqual(check.reference, f"{API_IMAGE}@{API_DIGEST}")

    def test_rejects_malformed_digests(self):
        bad_digests = [
            "",
            "sha256:xyz",
            "sha256:" + "AB12" * 16,
            "sha256:" + "ab12" * 15,
            "latest",
            "sha256:" + "ab12" * 16 + "00",
        ]
        for bad in bad_digests:
            with self.subTest(bad=bad):
                with self.assertRaises(helper.DockerPublishError):
                    helper.parse_digest(bad, API_IMAGE)

    def test_rejects_bad_image(self):
        bad_images = ["", "ghcr.io/", "image:tag", "ghcr.io//repo", "ghcr.io/owner/repo extra", "-bad/image"]
        for bad in bad_images:
            with self.subTest(bad=bad):
                with self.assertRaises(helper.DockerPublishError):
                    helper.parse_digest(API_DIGEST, bad)

    def test_verify_digest_success(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        self.assertEqual(helper.verify_digest(check, digest_runner()), check)

    def test_verify_digest_mismatch(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        ref = f"{API_IMAGE}@{API_DIGEST}"
        fake = runner_for(
            {
                ("manifest", "--platform", "linux/amd64", ref): (0, MANIFEST),
                ("digest", "--platform", "linux/amd64", ref): (0, OTHER_DIGEST + "\n"),
            }
        )
        with self.assertRaises(helper.DockerPublishError):
            helper.verify_digest(check, fake)

    def test_verify_digest_rejects_index_and_garbage(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        ref = f"{API_IMAGE}@{API_DIGEST}"
        index = '{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}'
        no_layers = MANIFEST.replace('"layers"', '"fsLayers"')
        bare = '{"mediaType":"application/vnd.oci.image.manifest.v1+json"}'
        cases = ["not json", "[1,2]", index, bare, no_layers]
        for manifest in cases:
            with self.subTest(manifest=manifest[:20]):
                fake = runner_for(
                    {
                        ("manifest", "--platform", "linux/amd64", ref): (0, manifest),
                        ("digest", "--platform", "linux/amd64", ref): (0, API_DIGEST),
                    }
                )
                with self.assertRaises(helper.DockerPublishError):
                    helper.verify_digest(check, fake)

    def test_verify_digest_crane_failure(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        with self.assertRaises(helper.DockerPublishError):
            helper.verify_digest(check, runner_for({}))

    def test_crane_os_error(self):
        def boom(cmd, **kwargs):
            raise OSError("no crane binary")

        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        with self.assertRaises(helper.DockerPublishError):
            helper.verify_digest(check, boom)
        with self.assertRaises(helper.DockerPublishError):
            helper.promote_tag(check, helper.PromotionTarget(API_IMAGE, "latest"), runner=boom)


class TestValidateCoordinates(unittest.TestCase):
    def test_stable_coordinates(self):
        helper.validate_coordinates(release_tag="v1.2.3", channel="stable", sha=SHA, short_sha=SHORT_SHA)

    def test_alpha_coordinates(self):
        helper.validate_coordinates(
            release_tag="v1.2.3-alpha.1", channel="alpha", sha=SHA, short_sha=SHORT_SHA
        )

    def test_accepts_canonical_prerelease_channels(self):
        for channel in ("alpha", "beta", "dev"):
            with self.subTest(channel=channel):
                helper.validate_coordinates(
                    release_tag=f"v1.2.3-{channel}.1",
                    channel=channel,
                    sha=SHA,
                    short_sha=SHORT_SHA,
                )

    def test_accepts_stable_full_semver_with_build_metadata(self):
        helper.validate_coordinates(
            release_tag="v1.2.3+build.5", channel="stable", sha=SHA, short_sha=SHORT_SHA
        )
        helper.validate_coordinates(
            release_tag="v1.2.3-alpha.1+build.5",
            channel="alpha",
            sha=SHA,
            short_sha=SHORT_SHA,
        )

    def test_rejects_unknown_channel(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag="v1.2.3", channel="rc", sha=SHA, short_sha=SHORT_SHA)

    def test_rejects_mismatched_prerelease_tag(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag="v1.2.3-beta.1", channel="alpha", sha=SHA, short_sha=SHORT_SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag="v1.2.3-dev.1", channel="beta", sha=SHA, short_sha=SHORT_SHA)

    def test_rejects_mismatched_channel(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag="v1.2.3", channel="alpha", sha=SHA, short_sha=SHORT_SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(
                release_tag="v1.2.3-alpha.1", channel="stable", sha=SHA, short_sha=SHORT_SHA
            )

    def test_rejects_bad_sha(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag=RELEASE, channel="stable", sha="bad", short_sha=SHORT_SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(release_tag=RELEASE, channel="stable", sha=SHA, short_sha="badbadbadbad")
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_coordinates(
                release_tag=RELEASE, channel="stable", sha=SHA, short_sha="000000000000"
            )


class TestPromotionTags(unittest.TestCase):
    def test_stable_with_aliases(self):
        tags = helper.promotion_tags(
            image=API_IMAGE, release_tag="v1.2.3", channel="stable", short_sha="a1b2c3d4e5f6", alias_eligible=True
        )
        self.assertEqual([t.tag for t in tags], ["1.2.3", "1.2.3-a1b2c3d4e5f6", "1.2", "1", "latest"])

    def test_stable_without_aliases(self):
        tags = helper.promotion_tags(
            image=API_IMAGE, release_tag="v1.2.3", channel="stable", short_sha="a1b2c3d4e5f6", alias_eligible=False
        )
        self.assertEqual([t.tag for t in tags], ["1.2.3", "1.2.3-a1b2c3d4e5f6"])

    def test_stable_aliases_are_independent(self):
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.4",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"1.2": True, "1": True, "latest": False},
        )
        self.assertEqual(
            [t.tag for t in tags],
            ["1.2.4", "1.2.4-a1b2c3d4e5f6", "1.2", "1"],
        )
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.4",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"minor": False, "major": True, "latest": False},
        )
        self.assertEqual(
            [t.tag for t in tags],
            ["1.2.4", "1.2.4-a1b2c3d4e5f6", "1"],
        )
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.4",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"1.2": False, "1": False, "latest": True},
        )
        self.assertEqual(
            [t.tag for t in tags],
            ["1.2.4", "1.2.4-a1b2c3d4e5f6", "latest"],
        )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.4",
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligibility={"1.2": True, "1": True, "beta": True},
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.4",
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligibility={"1.2": True, "minor": False},
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.4",
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligibility={"latest": "false"},
            )

    def test_prerelease_channel_alias_mapping_only_covers_channel(self):
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.4-alpha.1",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"alpha": True},
        )
        self.assertEqual(
            [t.tag for t in tags],
            ["1.2.4-alpha.1", "1.2.4-alpha.1-a1b2c3d4e5f6", "alpha"],
        )
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.4-alpha.1",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"alpha": False},
        )
        self.assertEqual(
            [t.tag for t in tags],
            ["1.2.4-alpha.1", "1.2.4-alpha.1-a1b2c3d4e5f6"],
        )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.4-alpha.1",
                channel="alpha",
                short_sha="a1b2c3d4e5f6",
                alias_eligibility={"alpha": True, "latest": True},
            )

    def test_alpha_channel(self):
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v2.0.0-alpha.1",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=True,
        )
        self.assertEqual([t.tag for t in tags], ["2.0.0-alpha.1", "2.0.0-alpha.1-a1b2c3d4e5f6", "alpha"])

    def test_alpha_without_alias(self):
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v2.0.0-alpha.1",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=False,
        )
        self.assertEqual([t.tag for t in tags], ["2.0.0-alpha.1", "2.0.0-alpha.1-a1b2c3d4e5f6"])

    def test_beta_and_dev_channel_aliases(self):
        for channel in ("beta", "dev"):
            with self.subTest(channel=channel):
                tags = helper.promotion_tags(
                    image=API_IMAGE,
                    release_tag=f"v2.0.0-{channel}.1",
                    channel=channel,
                    short_sha="a1b2c3d4e5f6",
                    alias_eligible=True,
                )
                self.assertEqual(
                    [t.tag for t in tags],
                    [f"2.0.0-{channel}.1", f"2.0.0-{channel}.1-a1b2c3d4e5f6", channel],
                )

    def test_build_metadata_uses_reversible_docker_tag_translation(self):
        tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.3-alpha.1+build.5",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=True,
        )
        self.assertEqual(
            [t.tag for t in tags],
            [
                "1.2.3-alpha.1_build.5",
                "1.2.3-alpha.1_build.5__a1b2c3d4e5f6",
                "alpha",
            ],
        )

    def test_resolve_release_preserves_raw_metadata_version(self):
        outputs = helper.resolve_release_tag(
            "v1.2.3+build-a1b2c3d4e5f6",
            "digitalygo/fake-filesystem-for-agents",
        )
        self.assertEqual(outputs["version"], "1.2.3+build-a1b2c3d4e5f6")
        self.assertEqual(outputs["tag"], "v1.2.3+build-a1b2c3d4e5f6")
        self.assertEqual(
            outputs["docker_version_tag"],
            "1.2.3_build-a1b2c3d4e5f6",
        )

    def test_metadata_version_and_pin_tags_do_not_collide(self):
        version_tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.3+build-a1b2c3d4e5f6",
            channel="stable",
            short_sha="b2c3d4e5f6a1",
            alias_eligible=False,
        )
        pin_tags = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.3+build",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=False,
        )
        self.assertEqual(
            [t.tag for t in version_tags],
            [
                "1.2.3_build-a1b2c3d4e5f6",
                "1.2.3_build-a1b2c3d4e5f6__b2c3d4e5f6a1",
            ],
        )
        self.assertEqual(
            [t.tag for t in pin_tags],
            ["1.2.3_build", "1.2.3_build__a1b2c3d4e5f6"],
        )
        self.assertNotEqual(version_tags[0].tag, pin_tags[1].tag)

    def test_docker_tag_length_guard_rejects_overlong_tag(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.3+" + "a" * 124,
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligible=False,
            )
        boundary = helper.promotion_tags(
            image=API_IMAGE,
            release_tag="v1.2.3+" + "a" * 108,
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=False,
        )
        self.assertEqual(len(boundary[1].tag), 128)
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image=API_IMAGE,
                release_tag="v1.2.3+" + "a" * 109,
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligible=False,
            )

    def test_channel_release_agreement(self):
        cases = [
            ("v1.2.3-alpha.1", "stable"),
            ("v1.2.3", "alpha"),
            ("v1.2.3-beta.1", "alpha"),
            ("v1.2.3-alpha.1", "stable"),
        ]
        for release_tag, channel in cases:
            with self.subTest(release_tag=release_tag, channel=channel):
                with self.assertRaises(helper.DockerPublishError):
                    helper.promotion_tags(
                        image=API_IMAGE,
                        release_tag=release_tag,
                        channel=channel,
                        short_sha="a1b2c3d4e5f6",
                        alias_eligible=True,
                    )

    def test_rejects_bad_inputs(self):
        cases = [
            ("v1.2", "stable", "a1b2c3d4e5f6"),
            ("v01.2.3", "stable", "a1b2c3d4e5f6"),
            ("v1.2.3-gamma.1", "stable", "a1b2c3d4e5f6"),
            ("v1.2.3-beta.1", "stable", "a1b2c3d4e5f6"),
            ("v1.2.3", "stable", "xyz"),
            ("v1.2.3", "stable", "a1b2c3d4e5f"),
            ("v1.2.3", "nope", "a1b2c3d4e5f6"),
            ("v1.2.3", "beta", "a1b2c3d4e5f6"),
        ]
        for release_tag, channel, short_sha in cases:
            with self.subTest(release_tag=release_tag, channel=channel):
                with self.assertRaises(helper.DockerPublishError):
                    helper.promotion_tags(
                        image=API_IMAGE,
                        release_tag=release_tag,
                        channel=channel,
                        short_sha=short_sha,
                        alias_eligible=True,
                    )
        with self.assertRaises(helper.DockerPublishError):
            helper.promotion_tags(
                image="bad image",
                release_tag="v1.2.3",
                channel="stable",
                short_sha="a1b2c3d4e5f6",
                alias_eligible=False,
            )


class TestSingleTagPromotion(unittest.TestCase):
    def test_tags_and_verifies(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        target = helper.PromotionTarget(API_IMAGE, "1.2.3")
        fake = StatefulRegistryRunner()
        ref = helper.promote_tag(check, target, runner=fake)
        self.assertEqual(ref, f"{API_IMAGE}:1.2.3")
        self.assertEqual(fake.tags[f"{API_IMAGE}:1.2.3"], API_DIGEST)
        self.assertIn(["crane", "tag", check.reference, "1.2.3"], fake.calls)

    def test_idempotent_same_digest(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        target = helper.PromotionTarget(API_IMAGE, "latest")
        fake = StatefulRegistryRunner(initial_tags={f"{API_IMAGE}:latest": API_DIGEST})
        ref = helper.promote_tag(check, target, runner=fake)
        self.assertEqual(ref, f"{API_IMAGE}:latest")
        self.assertEqual(fake.calls, [["crane", "digest", f"{API_IMAGE}:latest"]])

    def test_rejects_pin_overwrite(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        for pin in (
            "1.2.3-a1b2c3d4e5f6",
            "1.0.0-alpha.1-a1b2c3d4e5f6",
            "1.2.3_build__a1b2c3d4e5f6",
            "1.0.0-alpha.1_build.5__a1b2c3d4e5f6",
        ):
            with self.subTest(pin=pin):
                target = helper.PromotionTarget(API_IMAGE, pin)
                fake = StatefulRegistryRunner(initial_tags={f"{API_IMAGE}:{pin}": OTHER_DIGEST})
                with self.assertRaises(helper.DockerPublishError):
                    helper.promote_tag(check, target, runner=fake)

    def test_immutable_pin_classification(self):
        pins = (
            "1.2.3-a1b2c3d4e5f6",
            "1.0.0-alpha.1-a1b2c3d4e5f6",
            "2.0.0-alpha.10-abcdef012345",
            "1.2.3_build__a1b2c3d4e5f6",
            "1.0.0-alpha.1_build.5__a1b2c3d4e5f6",
        )
        for pin in pins:
            with self.subTest(pin=pin):
                self.assertTrue(helper._is_immutable_pin(pin))
        mutable = (
            "1.2.3",
            "1.0.0-alpha.1",
            "1.2",
            "1",
            "latest",
            "alpha",
            "1.2.3-a1b2c3d4e5f",
            "1.2.3_build.5",
            "1.2.3_build.5-a1b2c3d4e5f6",
            "1.2.3_build-a1b2c3d4e5f6",
            "1.2.3__a1b2c3d4e5f6",
            "1.2.3_build__A1B2C3D4E5F6",
            "1.2.3_" + "a" * 109 + "__a1b2c3d4e5f6",
            "",
        )
        for tag in mutable:
            with self.subTest(tag=tag):
                self.assertFalse(helper._is_immutable_pin(tag))

    def test_beta_and_dev_pins_are_immutable(self):
        self.assertTrue(helper._is_immutable_pin("1.2.3-beta.1-a1b2c3d4e5f6"))
        self.assertTrue(helper._is_immutable_pin("1.2.3-dev.1-a1b2c3d4e5f6"))
        self.assertTrue(helper._is_immutable_pin("1.2.3_build.5__a1b2c3d4e5f6"))
        self.assertFalse(helper._is_immutable_pin("1.2.3_build.5-a1b2c3d4e5f6"))

    def test_moves_alpha_version_tag(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        target = helper.PromotionTarget(API_IMAGE, "1.0.0-alpha.1")
        fake = StatefulRegistryRunner(initial_tags={f"{API_IMAGE}:1.0.0-alpha.1": OTHER_DIGEST})
        ref = helper.promote_tag(check, target, runner=fake)
        self.assertEqual(ref, f"{API_IMAGE}:1.0.0-alpha.1")
        self.assertEqual(fake.tags[f"{API_IMAGE}:1.0.0-alpha.1"], API_DIGEST)

    def test_tag_and_verify_failures(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        cases = [
            (
                "tag denied",
                {
                    ("digest", f"{API_IMAGE}:latest"): (1, "not found"),
                    ("tag", check.reference, "latest"): (1, "denied"),
                },
                "denied",
            ),
            (
                "probe fails after tag",
                {
                    ("digest", f"{API_IMAGE}:latest"): [
                        (1, "not found"),
                        (1, "unclassified error after tag"),
                    ],
                    ("tag", check.reference, "latest"): (0, ""),
                },
                "unclassified",
            ),
            (
                "mismatch",
                {
                    ("digest", f"{API_IMAGE}:latest"): [
                        (1, "not found"),
                        (0, OTHER_DIGEST),
                    ],
                    ("tag", check.reference, "latest"): (0, ""),
                },
                "resolved elsewhere",
            ),
        ]
        for name, responses, fragment in cases:
            with self.subTest(name=name):
                fake = runner_for(responses)
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper.promote_tag(check, helper.PromotionTarget(API_IMAGE, "latest"), runner=fake)
                self.assertIn(fragment, str(ctx.exception))

    def test_rejects_bad_tag_names(self):
        check = helper.parse_digest(API_DIGEST, API_IMAGE)
        for bad in ("bad/tag", "bad tag", "", "-bad", ".bad", "a" * 129):
            with self.subTest(bad=bad):
                fake = runner_for({})
                with self.assertRaises(helper.DockerPublishError):
                    helper.promote_tag(check, helper.PromotionTarget(API_IMAGE, bad), runner=fake)
                self.assertEqual(fake.calls, [])


class TestEvidenceHandling(unittest.TestCase):
    def test_write_and_load_roundtrip(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "evidence.json")
            written = helper.write_evidence(
                component="api",
                image=API_IMAGE,
                digest=API_DIGEST,
                release=RELEASE,
                sha=SHA,
                output_path=path,
            )
            loaded = helper.load_evidence(path)
            self.assertEqual(written, loaded)
            self.assertEqual(loaded.component, "api")
            self.assertEqual(loaded.image, API_IMAGE)
            self.assertEqual(loaded.digest, API_DIGEST)
            self.assertEqual(loaded.release, RELEASE)
            self.assertEqual(loaded.sha, SHA)

    def test_write_evidence_rejects_invalid_inputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "evidence.json")
            with self.assertRaises(helper.DockerPublishError):
                helper.write_evidence(
                    component="unknown",
                    image=API_IMAGE,
                    digest=API_DIGEST,
                    release=RELEASE,
                    sha=SHA,
                    output_path=path,
                )
            with self.assertRaises(helper.DockerPublishError):
                helper.write_evidence(
                    component="api",
                    image=API_IMAGE,
                    digest=API_DIGEST,
                    release="bad-release",
                    sha=SHA,
                    output_path=path,
                )
            with self.assertRaises(helper.DockerPublishError):
                helper.write_evidence(
                    component="api",
                    image=API_IMAGE,
                    digest=API_DIGEST,
                    release=RELEASE,
                    sha="not-a-40-hex-sha",
                    output_path=path,
                )
            with self.assertRaises(helper.DockerPublishError):
                helper.write_evidence(
                    component="api",
                    image=API_IMAGE,
                    digest="not-a-digest",
                    release=RELEASE,
                    sha=SHA,
                    output_path=path,
                )
            with self.assertRaises(helper.DockerPublishError):
                helper.write_evidence(
                    component="api",
                    image=API_IMAGE,
                    digest=API_DIGEST,
                    release="v1.2.3-rc.1",
                    sha=SHA,
                    output_path=path,
                )

    def test_load_evidence_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            missing_path = os.path.join(tmp, "missing.json")
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(missing_path)

            invalid_json_path = os.path.join(tmp, "invalid.json")
            Path(invalid_json_path).write_text("{broken", encoding="utf-8")
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(invalid_json_path)

            non_dict_path = os.path.join(tmp, "list.json")
            Path(non_dict_path).write_text("[1, 2, 3]", encoding="utf-8")
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(non_dict_path)

            missing_field_path = os.path.join(tmp, "partial.json")
            Path(missing_field_path).write_text(json.dumps({"component": "api"}), encoding="utf-8")
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(missing_field_path)

            bad_component_path = os.path.join(tmp, "bad_comp.json")
            Path(bad_component_path).write_text(
                json.dumps(
                    {
                        "component": "other",
                        "image": API_IMAGE,
                        "digest": API_DIGEST,
                        "release": RELEASE,
                        "sha": SHA,
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(bad_component_path)

            bad_release_path = os.path.join(tmp, "bad_rel.json")
            Path(bad_release_path).write_text(
                json.dumps(
                    {
                        "component": "api",
                        "image": API_IMAGE,
                        "digest": API_DIGEST,
                        "release": "invalid-rel",
                        "sha": SHA,
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(bad_release_path)

            bad_sha_path = os.path.join(tmp, "bad_sha.json")
            Path(bad_sha_path).write_text(
                json.dumps(
                    {
                        "component": "api",
                        "image": API_IMAGE,
                        "digest": API_DIGEST,
                        "release": RELEASE,
                        "sha": "badsha",
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(bad_sha_path)

            release_tag_key_path = os.path.join(tmp, "release_tag_key.json")
            Path(release_tag_key_path).write_text(
                json.dumps(
                    {
                        "component": "api",
                        "image": API_IMAGE,
                        "digest": API_DIGEST,
                        "release_tag": RELEASE,
                        "sha": SHA,
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaises(helper.DockerPublishError):
                helper.load_evidence(release_tag_key_path)

    def test_write_evidence_oserror_normalized(self):
        with self.assertRaises(helper.DockerPublishError):
            helper.write_evidence(
                component="api",
                image=API_IMAGE,
                digest=API_DIGEST,
                release=RELEASE,
                sha=SHA,
                output_path="/nonexistent-dir/cannot-write.json",
            )

    def test_validate_set_success(self):
        components = make_evidence_set()
        validated = helper.validate_evidence_set(
            list(components.values()),
            expected_image_base=BASE_IMAGE,
            expected_release=RELEASE,
            expected_sha=SHA,
        )
        self.assertEqual(validated["api"], components["api"])
        self.assertEqual(validated["migrate"], components["migrate"])
        self.assertEqual(validated["converter"], components["converter"])

    def test_validate_set_wrong_count(self):
        components = make_evidence_set()
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], components["migrate"], components["converter"], components["api"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )

    def test_validate_set_duplicate_component(self):
        components = make_evidence_set()
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], components["api"], components["converter"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )

    def test_validate_set_unexpected_component(self):
        components = make_evidence_set()
        rogue = helper.BuildEvidence("router", API_IMAGE, API_DIGEST, RELEASE, SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], components["migrate"], rogue],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )

    def test_validate_set_mismatch(self):
        components = make_evidence_set()
        wrong_image = helper.BuildEvidence("migrate", API_IMAGE, MIGRATE_DIGEST, RELEASE, SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], wrong_image, components["converter"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )
        wrong_release = helper.BuildEvidence("migrate", MIGRATE_IMAGE, MIGRATE_DIGEST, "v2.0.0", SHA)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], wrong_release, components["converter"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )
        wrong_sha = helper.BuildEvidence("migrate", MIGRATE_IMAGE, MIGRATE_DIGEST, RELEASE, "00" * 20)
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                [components["api"], wrong_sha, components["converter"]],
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha=SHA,
            )

    def test_validate_set_invalid_expected_parameters(self):
        components = make_evidence_set()
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                list(components.values()),
                expected_image_base="bad image base",
                expected_release=RELEASE,
                expected_sha=SHA,
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                list(components.values()),
                expected_image_base=BASE_IMAGE,
                expected_release="bad-release",
                expected_sha=SHA,
            )
        with self.assertRaises(helper.DockerPublishError):
            helper.validate_evidence_set(
                list(components.values()),
                expected_image_base=BASE_IMAGE,
                expected_release=RELEASE,
                expected_sha="bad-sha",
            )


if __name__ == "__main__":
    unittest.main()
