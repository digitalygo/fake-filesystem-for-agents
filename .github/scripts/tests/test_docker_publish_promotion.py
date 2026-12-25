"""Promotion gate tests: registry classification, set promotion order, CLI."""
import contextlib
import importlib.util
import io
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

HELPER_PATH = Path(__file__).resolve().parent.parent / "docker-publish.py"
HELPER_SPEC = importlib.util.spec_from_file_location("docker_publish_promotion", HELPER_PATH)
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


def crane_manifest_url(image, tag):
    registry, repository = image.split("/", 1)
    return f"https://{registry}/v2/{repository}/manifests/{tag}"


def crane_absence_error(
    image,
    tag,
    *,
    head_status="404 Not Found",
    get_error="MANIFEST_UNKNOWN: manifest unknown",
):
    url = crane_manifest_url(image, tag)
    return (
        "2026/12/25 01:39:01 HEAD request failed, falling back on GET: HEAD "
        f"{url}: unexpected status code {head_status} "
        "(HEAD responses have no body, use GET for details)\n"
        f"Error: GET {url}: {get_error}\n"
    )


def runner_for(responses):
    def fake(cmd, **kwargs):
        key = tuple(cmd[1:])
        if key not in responses:
            return SimpleNamespace(returncode=1, stdout="", stderr="unclassified registry error: missing stub")
        outcome = responses[key]
        if isinstance(outcome, list):
            code, out = outcome.pop(0) if len(outcome) > 1 else outcome[0]
        else:
            code, out = outcome
        return SimpleNamespace(returncode=code, stdout=out, stderr="" if code == 0 else out)

    return fake


def make_evidence_set(
    base_image=BASE_IMAGE,
    release=RELEASE,
    sha=SHA,
    api_digest=API_DIGEST,
    migrate_digest=MIGRATE_DIGEST,
    converter_digest=CONVERTER_DIGEST,
):
    return {
        "api": helper.BuildEvidence("api", f"{base_image}-api", api_digest, release, sha),
        "migrate": helper.BuildEvidence("migrate", f"{base_image}-migrate", migrate_digest, release, sha),
        "converter": helper.BuildEvidence(
            "converter", f"{base_image}-converter", converter_digest, release, sha
        ),
    }


class StatefulRegistryRunner:
    def __init__(self, initial_tags=None, tag_errors=None):
        self.tags = dict(initial_tags or {})
        self.tag_errors = tag_errors or {}
        self.calls = []

    def __call__(self, cmd, **kwargs):
        self.calls.append(list(cmd))
        subcommand = cmd[1]
        if subcommand == "digest":
            ref = cmd[-1]
            if "@" in ref:
                return SimpleNamespace(returncode=0, stdout=ref.split("@", 1)[1] + "\n", stderr="")
            if ref in self.tags:
                return SimpleNamespace(returncode=0, stdout=self.tags[ref] + "\n", stderr="")
            image, tag = ref.rsplit(":", 1)
            return SimpleNamespace(
                returncode=1,
                stdout="",
                stderr=crane_absence_error(image, tag),
            )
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


class TestExistingTagDigest(unittest.TestCase):
    def test_tag_found_returns_digest(self):
        fake = runner_for({("digest", f"{API_IMAGE}:latest"): (0, API_DIGEST + "\n")})
        res = helper._existing_tag_digest(API_IMAGE, "latest", fake)
        self.assertEqual(res, API_DIGEST)

    def test_tag_not_found_variants(self):
        not_found_cases = [
            (1, "MANIFEST_UNKNOWN: manifest unknown"),
            (1, "NAME_UNKNOWN: repository name not known to registry"),
            (1, "manifest unknown"),
            (1, "response 404 Not Found"),
            (1, "tag not found"),
        ]
        for code, text in not_found_cases:
            with self.subTest(text=text):
                fake = runner_for({("digest", f"{API_IMAGE}:v1"): (code, text)})
                res = helper._existing_tag_digest(API_IMAGE, "v1", fake)
                self.assertIsNone(res)

    def test_auth_error_fails_closed(self):
        auth_cases = [
            "UNAUTHORIZED: authentication required",
            "DENIED: requested access to the resource is denied",
            "403 Forbidden",
            "authentication required",
        ]
        for text in auth_cases:
            with self.subTest(text=text):
                fake = runner_for({("digest", f"{API_IMAGE}:v1"): (1, text)})
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper._existing_tag_digest(API_IMAGE, "v1", fake)
                self.assertIn("registry or network error", str(ctx.exception))

    def test_network_error_fails_closed(self):
        network_cases = [
            "dial tcp: lookup ghcr.io: no such host",
            "dial tcp 140.82.121.34:443: i/o timeout",
            "connection refused",
            "context deadline exceeded",
            "502 Bad Gateway",
            "500 Internal Server Error",
            "429 Too Many Requests",
            "tls handshake timeout",
            "connection reset by peer",
        ]
        for text in network_cases:
            with self.subTest(text=text):
                fake = runner_for({("digest", f"{API_IMAGE}:v1"): (1, text)})
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper._existing_tag_digest(API_IMAGE, "v1", fake)
                self.assertIn("registry or network error", str(ctx.exception))

    def test_tag_containing_502_is_not_network_failure(self):
        fake = runner_for({("digest", f"{API_IMAGE}:1.2.3-a502bcdef123"): (1, "MANIFEST_UNKNOWN: manifest unknown")})
        res = helper._existing_tag_digest(API_IMAGE, "1.2.3-a502bcdef123", fake)
        self.assertIsNone(res)

    def test_canonical_head_get_absent_tag_with_status_numbers_in_url_returns_none(self):
        for tag in (
            "1.2.3_build.503",
            "1.2.3_build.404",
            "1.2.3_build.401",
            "1.2.3_build.403",
            "1.2.3_build.429",
            "1.2.3_build.500",
        ):
            with self.subTest(tag=tag):
                error = crane_absence_error(API_IMAGE, tag)
                fake = runner_for({("digest", f"{API_IMAGE}:{tag}"): (1, error)})
                self.assertIsNone(helper._existing_tag_digest(API_IMAGE, tag, fake))

    def test_canonical_transport_failures_fail_closed_despite_url_tag_numbers(self):
        tag = "1.2.3_build.404"
        url = crane_manifest_url(API_IMAGE, tag)
        cases = (
            ("head-401", crane_absence_error(API_IMAGE, tag, head_status="401 Unauthorized")),
            ("head-403", crane_absence_error(API_IMAGE, tag, head_status="403 Forbidden")),
            ("head-429", crane_absence_error(API_IMAGE, tag, head_status="429 Too Many Requests")),
            ("head-500", crane_absence_error(API_IMAGE, tag, head_status="500 Internal Server Error")),
            ("head-502", crane_absence_error(API_IMAGE, tag, head_status="502 Bad Gateway")),
            ("head-503", crane_absence_error(API_IMAGE, tag, head_status="503 Service Unavailable")),
            ("get-unauthorized", crane_absence_error(API_IMAGE, tag, get_error="UNAUTHORIZED: authentication required")),
            ("get-denied", crane_absence_error(API_IMAGE, tag, get_error="DENIED: requested access to the resource is denied")),
            ("network-timeout", f"Error: Get \"{url}\": dial tcp 140.82.121.34:443: i/o timeout"),
            ("network-reset", f"GET {url}: connection reset by peer"),
        )
        for name, error in cases:
            with self.subTest(case=name):
                fake = runner_for({("digest", f"{API_IMAGE}:{tag}"): (1, error)})
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper._existing_tag_digest(API_IMAGE, tag, fake)
                self.assertIn("registry or network error", str(ctx.exception))

    def test_manifest_url_numbers_do_not_classify_unclassified_or_bodyless_errors(self):
        tag = "1.2.3_build.404"
        url = crane_manifest_url(API_IMAGE, tag)
        cases = (
            (
                "unclassified",
                f"Error: GET {url}: unexpected internal registry glitch",
            ),
            (
                "bodyless-404",
                crane_absence_error(API_IMAGE, tag, get_error="unexpected registry response"),
            ),
        )
        for name, error in cases:
            with self.subTest(case=name):
                fake = runner_for({("digest", f"{API_IMAGE}:{tag}"): (1, error)})
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper._existing_tag_digest(API_IMAGE, tag, fake)
                self.assertIn("unclassified error", str(ctx.exception))

    def test_url_containing_404_and_connection_reset_is_failure(self):
        err = "GET https://ghcr.io/v2/repo/manifests/a404bcdef123: connection reset by peer"
        fake = runner_for({("digest", f"{API_IMAGE}:latest"): (1, err)})
        with self.assertRaises(helper.DockerPublishError) as ctx:
            helper._existing_tag_digest(API_IMAGE, "latest", fake)
        self.assertIn("registry or network error", str(ctx.exception))

    def test_unclassified_error_fails_closed(self):
        fake = runner_for({("digest", f"{API_IMAGE}:v1"): (1, "unexpected internal server glitch without status")})
        with self.assertRaises(helper.DockerPublishError) as ctx:
            helper._existing_tag_digest(API_IMAGE, "v1", fake)
        self.assertIn("unclassified error", str(ctx.exception))

    def test_empty_error_fails_closed(self):
        fake = runner_for({("digest", f"{API_IMAGE}:v1"): (1, "")})
        with self.assertRaises(helper.DockerPublishError):
            helper._existing_tag_digest(API_IMAGE, "v1", fake)

    def test_malformed_stdout_digest_fails_closed(self):
        fake = runner_for({("digest", f"{API_IMAGE}:v1"): (0, "not-a-sha256\n")})
        with self.assertRaises(helper.DockerPublishError):
            helper._existing_tag_digest(API_IMAGE, "v1", fake)


class TestSetPromotion(unittest.TestCase):
    def test_deterministic_promotion_order_stable_with_aliases(self):
        components = make_evidence_set()
        plan = helper.plan_promotion(
            components,
            release_tag="v1.2.3",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=True,
        )
        expected_tags = [
            (API_IMAGE, "1.2.3"),
            (API_IMAGE, "1.2.3-a1b2c3d4e5f6"),
            (MIGRATE_IMAGE, "1.2.3"),
            (MIGRATE_IMAGE, "1.2.3-a1b2c3d4e5f6"),
            (CONVERTER_IMAGE, "1.2.3"),
            (CONVERTER_IMAGE, "1.2.3-a1b2c3d4e5f6"),
            (API_IMAGE, "1.2"),
            (MIGRATE_IMAGE, "1.2"),
            (CONVERTER_IMAGE, "1.2"),
            (API_IMAGE, "1"),
            (MIGRATE_IMAGE, "1"),
            (CONVERTER_IMAGE, "1"),
            (API_IMAGE, "latest"),
            (MIGRATE_IMAGE, "latest"),
            (CONVERTER_IMAGE, "latest"),
        ]
        actual_tags = [(target.name, target.tag) for _, target in plan]
        self.assertEqual(actual_tags, expected_tags)

    def test_deterministic_promotion_order_stable_without_aliases(self):
        components = make_evidence_set()
        plan = helper.plan_promotion(
            components,
            release_tag="v1.2.3",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=False,
        )
        expected_tags = [
            (API_IMAGE, "1.2.3"),
            (API_IMAGE, "1.2.3-a1b2c3d4e5f6"),
            (MIGRATE_IMAGE, "1.2.3"),
            (MIGRATE_IMAGE, "1.2.3-a1b2c3d4e5f6"),
            (CONVERTER_IMAGE, "1.2.3"),
            (CONVERTER_IMAGE, "1.2.3-a1b2c3d4e5f6"),
        ]
        actual_tags = [(target.name, target.tag) for _, target in plan]
        self.assertEqual(actual_tags, expected_tags)

    def test_deterministic_promotion_order_stable_with_independent_aliases(self):
        components = make_evidence_set()
        plan = helper.plan_promotion(
            components,
            release_tag="v1.2.4",
            channel="stable",
            short_sha="a1b2c3d4e5f6",
            alias_eligibility={"1.2": True, "1": True, "latest": False},
        )
        expected_tags = [
            (API_IMAGE, "1.2.4"),
            (API_IMAGE, "1.2.4-a1b2c3d4e5f6"),
            (MIGRATE_IMAGE, "1.2.4"),
            (MIGRATE_IMAGE, "1.2.4-a1b2c3d4e5f6"),
            (CONVERTER_IMAGE, "1.2.4"),
            (CONVERTER_IMAGE, "1.2.4-a1b2c3d4e5f6"),
            (API_IMAGE, "1.2"),
            (MIGRATE_IMAGE, "1.2"),
            (CONVERTER_IMAGE, "1.2"),
            (API_IMAGE, "1"),
            (MIGRATE_IMAGE, "1"),
            (CONVERTER_IMAGE, "1"),
        ]
        actual_tags = [(target.name, target.tag) for _, target in plan]
        self.assertEqual(actual_tags, expected_tags)

    def test_deterministic_promotion_order_alpha_with_aliases(self):
        components = make_evidence_set()
        plan = helper.plan_promotion(
            components,
            release_tag="v1.0.0-alpha.1",
            channel="alpha",
            short_sha="a1b2c3d4e5f6",
            alias_eligible=True,
        )
        expected_tags = [
            (API_IMAGE, "1.0.0-alpha.1"),
            (API_IMAGE, "1.0.0-alpha.1-a1b2c3d4e5f6"),
            (MIGRATE_IMAGE, "1.0.0-alpha.1"),
            (MIGRATE_IMAGE, "1.0.0-alpha.1-a1b2c3d4e5f6"),
            (CONVERTER_IMAGE, "1.0.0-alpha.1"),
            (CONVERTER_IMAGE, "1.0.0-alpha.1-a1b2c3d4e5f6"),
            (API_IMAGE, "alpha"),
            (MIGRATE_IMAGE, "alpha"),
            (CONVERTER_IMAGE, "alpha"),
        ]
        actual_tags = [(target.name, target.tag) for _, target in plan]
        self.assertEqual(actual_tags, expected_tags)

    def test_regression_uppercase_or_mismatched_short_sha_causes_zero_crane_calls(self):
        components = make_evidence_set()
        cases = [
            (SHA, "A1B2C3D4E5F6"),
            (SHA, "000000000000"),
            (SHA.upper(), SHORT_SHA),
        ]
        for full_sha, short_sha in cases:
            with self.subTest(full_sha=full_sha, short_sha=short_sha):
                fake = StatefulRegistryRunner()
                with self.assertRaises(helper.DockerPublishError):
                    helper.promote_images(
                        components,
                        release_tag=RELEASE,
                        channel="stable",
                        sha=full_sha,
                        short_sha=short_sha,
                        alias_eligible=True,
                        runner=fake,
                    )
                self.assertEqual(len(fake.calls), 0)

    def test_set_preflight_collision_on_any_image_causes_zero_mutations(self):
        components = make_evidence_set()
        pin = f"1.2.3-{SHORT_SHA}"
        for colliding_image in (MIGRATE_IMAGE, CONVERTER_IMAGE):
            with self.subTest(image=colliding_image):
                fake = StatefulRegistryRunner(initial_tags={f"{colliding_image}:{pin}": OTHER_DIGEST})
                with self.assertRaises(helper.DockerPublishError) as ctx:
                    helper.promote_images(
                        components,
                        release_tag="v1.2.3",
                        channel="stable",
                        sha=SHA,
                        short_sha=SHORT_SHA,
                        alias_eligible=True,
                        runner=fake,
                    )
                self.assertIn("already exists", str(ctx.exception))
                tag_calls = [cmd for cmd in fake.calls if cmd[1] == "tag"]
                self.assertEqual(len(tag_calls), 0)

    def test_set_promotion_success_and_output(self):
        components = make_evidence_set()
        fake = StatefulRegistryRunner()
        with tempfile.TemporaryDirectory() as tmp:
            out_file = os.path.join(tmp, "out.txt")
            pushed = helper.promote_images(
                components,
                release_tag=RELEASE,
                channel="stable",
                sha=SHA,
                short_sha=SHORT_SHA,
                alias_eligible=True,
                runner=fake,
                output_path=out_file,
            )
            self.assertEqual(len(pushed), 15)
            tag_calls = [cmd for cmd in fake.calls if cmd[1] == "tag"]
            self.assertEqual(len(tag_calls), 15)
            for cmd in tag_calls:
                self.assertEqual(cmd[0], "crane")
                self.assertTrue("@" in cmd[2])
            content = Path(out_file).read_text(encoding="utf-8")
            self.assertIn(f"api_reference={API_IMAGE}@{API_DIGEST}\n", content)
            self.assertIn(f"migrate_reference={MIGRATE_IMAGE}@{MIGRATE_DIGEST}\n", content)
            self.assertIn(f"converter_reference={CONVERTER_IMAGE}@{CONVERTER_DIGEST}\n", content)
            self.assertIn(f"converter_digest={CONVERTER_DIGEST}\n", content)
            self.assertIn(f"release_tag={RELEASE}\n", content)
            self.assertIn(f"sha={SHA}\n", content)
            self.assertIn("promoted=", content)

    def test_set_promotion_with_independent_aliases_promotes_complete_set(self):
        components = make_evidence_set()
        fake = StatefulRegistryRunner()
        pushed = helper.promote_images(
            components,
            release_tag="v1.2.4",
            channel="stable",
            sha=SHA,
            short_sha=SHORT_SHA,
            alias_eligibility={"1.2": True, "1": True, "latest": False},
            runner=fake,
        )
        self.assertEqual(len(pushed), 12)
        self.assertFalse(any(ref.endswith(":latest") for ref in pushed))
        tag_calls = [cmd for cmd in fake.calls if cmd[1] == "tag"]
        self.assertEqual(len(tag_calls), 12)
        for component_image in (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE):
            self.assertIn(f"{component_image}:1.2", pushed)
            self.assertIn(f"{component_image}:1", pushed)
            self.assertNotIn(f"{component_image}:latest", pushed)

    def test_absent_build_metadata_tag_1_2_3_build_503_promotes_in_simulated_registry(self):
        release = "v1.2.3+build.503"
        components = make_evidence_set(release=release)
        fake = StatefulRegistryRunner()
        pushed = helper.promote_images(
            components,
            release_tag=release,
            channel="stable",
            sha=SHA,
            short_sha=SHORT_SHA,
            alias_eligible=False,
            runner=fake,
        )
        self.assertEqual(len(pushed), 6)
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        digests = (API_DIGEST, MIGRATE_DIGEST, CONVERTER_DIGEST)
        for image, digest in zip(images, digests):
            self.assertEqual(fake.tags[f"{image}:1.2.3_build.503"], digest)
            self.assertEqual(fake.tags[f"{image}:1.2.3_build.503__{SHORT_SHA}"], digest)
            self.assertIn(f"{image}:1.2.3_build.503", pushed)
        digest_calls = [
            cmd
            for cmd in fake.calls
            if cmd[1] == "digest" and cmd[-1].endswith(":1.2.3_build.503")
        ]
        self.assertGreaterEqual(len(digest_calls), len(images))

    def test_idempotent_retry_all_exist(self):
        components = make_evidence_set()
        pin = f"1.2.3-{SHORT_SHA}"
        existing = {
            f"{API_IMAGE}:{pin}": API_DIGEST,
            f"{MIGRATE_IMAGE}:{pin}": MIGRATE_DIGEST,
            f"{CONVERTER_IMAGE}:{pin}": CONVERTER_DIGEST,
            f"{API_IMAGE}:1.2.3": API_DIGEST,
            f"{MIGRATE_IMAGE}:1.2.3": MIGRATE_DIGEST,
            f"{CONVERTER_IMAGE}:1.2.3": CONVERTER_DIGEST,
        }
        fake = StatefulRegistryRunner(initial_tags=existing)
        pushed = helper.promote_images(
            components,
            release_tag=RELEASE,
            channel="stable",
            short_sha=SHORT_SHA,
            alias_eligible=False,
            runner=fake,
        )
        self.assertEqual(len(pushed), 6)
        tag_calls = [cmd for cmd in fake.calls if cmd[1] == "tag"]
        self.assertEqual(len(tag_calls), 0)

    def test_metadata_version_and_pin_promotion_orders_do_not_collide(self):
        short_a = "a1b2c3d4e5f6"
        sha_a = short_a + "1" * 28
        short_b = "b2c3d4e5f6a1"
        sha_b = short_b + "2" * 28
        release_a = "v1.2.3+build"
        release_b = f"v1.2.3+build-{short_a}"
        digests_a = (
            "sha256:" + "a1" * 32,
            "sha256:" + "a2" * 32,
            "sha256:" + "a3" * 32,
        )
        digests_b = (
            "sha256:" + "b1" * 32,
            "sha256:" + "b2" * 32,
            "sha256:" + "b3" * 32,
        )
        promotions = (
            (
                release_a,
                sha_a,
                make_evidence_set(
                    release=release_a,
                    sha=sha_a,
                    api_digest=digests_a[0],
                    migrate_digest=digests_a[1],
                    converter_digest=digests_a[2],
                ),
                "1.2.3_build",
                f"1.2.3_build__{short_a}",
                digests_a,
            ),
            (
                release_b,
                sha_b,
                make_evidence_set(
                    release=release_b,
                    sha=sha_b,
                    api_digest=digests_b[0],
                    migrate_digest=digests_b[1],
                    converter_digest=digests_b[2],
                ),
                f"1.2.3_build-{short_a}",
                f"1.2.3_build-{short_a}__{short_b}",
                digests_b,
            ),
        )
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        for order in ((0, 1), (1, 0)):
            with self.subTest(order=order):
                fake = StatefulRegistryRunner()
                for index in order:
                    release, sha, components, version_tag, pin_tag, digests = promotions[index]
                    pushed = helper.promote_images(
                        components,
                        release_tag=release,
                        channel="stable",
                        sha=sha,
                        short_sha=sha[:12],
                        alias_eligible=False,
                        runner=fake,
                    )
                    self.assertEqual(len(pushed), 6)
                    for image, digest in zip(images, digests):
                        self.assertEqual(fake.tags[f"{image}:{version_tag}"], digest)
                        self.assertEqual(fake.tags[f"{image}:{pin_tag}"], digest)
                for _, _, _, version_tag, pin_tag, digests in promotions:
                    for image, digest in zip(images, digests):
                        self.assertEqual(fake.tags[f"{image}:{version_tag}"], digest)
                        self.assertEqual(fake.tags[f"{image}:{pin_tag}"], digest)
                tag_calls = [cmd for cmd in fake.calls if cmd[1] == "tag"]
                self.assertEqual(len(tag_calls), 12)

    def test_metadata_promotion_preserves_existing_no_metadata_pins(self):
        short_sha = "a1b2c3d4e5f6"
        sha = short_sha + "1" * 28
        release = "v1.2.3+build"
        components = make_evidence_set(release=release, sha=sha)
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        digests = (API_DIGEST, MIGRATE_DIGEST, CONVERTER_DIGEST)
        existing_pins = {
            f"{image}:1.2.3-{short_sha}": OTHER_DIGEST for image in images
        }
        fake = StatefulRegistryRunner(initial_tags=existing_pins)
        pushed = helper.promote_images(
            components,
            release_tag=release,
            channel="stable",
            sha=sha,
            short_sha=short_sha,
            alias_eligible=False,
            runner=fake,
        )
        self.assertEqual(len(pushed), 6)
        for image, digest in zip(images, digests):
            self.assertEqual(fake.tags[f"{image}:1.2.3-{short_sha}"], OTHER_DIGEST)
            self.assertEqual(fake.tags[f"{image}:1.2.3_build"], digest)
            self.assertEqual(
                fake.tags[f"{image}:1.2.3_build__{short_sha}"],
                digest,
            )

    def test_no_metadata_existing_pin_collision_causes_zero_mutations(self):
        components = make_evidence_set()
        pin = f"1.2.3-{SHORT_SHA}"
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        initial = {f"{image}:{pin}": OTHER_DIGEST for image in images}
        fake = StatefulRegistryRunner(initial_tags=initial)
        with self.assertRaises(helper.DockerPublishError) as ctx:
            helper.promote_images(
                components,
                release_tag=RELEASE,
                channel="stable",
                sha=SHA,
                short_sha=SHORT_SHA,
                alias_eligible=False,
                runner=fake,
            )
        self.assertIn("already exists", str(ctx.exception))
        for image in images:
            self.assertEqual(fake.tags[f"{image}:{pin}"], OTHER_DIGEST)
        self.assertEqual([cmd for cmd in fake.calls if cmd[1] == "tag"], [])

    def test_metadata_existing_pin_collision_causes_zero_mutations(self):
        short_sha = "a1b2c3d4e5f6"
        sha = short_sha + "1" * 28
        release = "v1.2.3+build"
        components = make_evidence_set(release=release, sha=sha)
        pin = f"1.2.3_build__{short_sha}"
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        initial = {f"{image}:{pin}": OTHER_DIGEST for image in images}
        fake = StatefulRegistryRunner(initial_tags=initial)
        with self.assertRaises(helper.DockerPublishError) as ctx:
            helper.promote_images(
                components,
                release_tag=release,
                channel="stable",
                sha=sha,
                short_sha=short_sha,
                alias_eligible=False,
                runner=fake,
            )
        self.assertIn("already exists", str(ctx.exception))
        for image in images:
            self.assertEqual(fake.tags[f"{image}:{pin}"], OTHER_DIGEST)
        self.assertEqual([cmd for cmd in fake.calls if cmd[1] == "tag"], [])

    def test_old_metadata_pin_shape_is_mutable_version_tag(self):
        short_a = "a1b2c3d4e5f6"
        short_b = "b2c3d4e5f6a1"
        sha_b = short_b + "2" * 28
        release = f"v1.2.3+build-{short_a}"
        components = make_evidence_set(release=release, sha=sha_b)
        old_shape = f"1.2.3_build-{short_a}"
        self.assertFalse(helper._is_immutable_pin(old_shape))
        images = (API_IMAGE, MIGRATE_IMAGE, CONVERTER_IMAGE)
        digests = (API_DIGEST, MIGRATE_DIGEST, CONVERTER_DIGEST)
        fake = StatefulRegistryRunner(
            initial_tags={f"{image}:{old_shape}": OTHER_DIGEST for image in images}
        )
        pushed = helper.promote_images(
            components,
            release_tag=release,
            channel="stable",
            sha=sha_b,
            short_sha=short_b,
            alias_eligible=False,
            runner=fake,
        )
        self.assertEqual(len(pushed), 6)
        for image, digest in zip(images, digests):
            self.assertEqual(fake.tags[f"{image}:{old_shape}"], digest)
            self.assertEqual(
                fake.tags[f"{image}:{old_shape}__{short_b}"],
                digest,
            )

    def test_partial_promotion_error_visibility(self):
        components = make_evidence_set()
        fake = StatefulRegistryRunner(tag_errors={f"{MIGRATE_IMAGE}:1.2.3": (1, "permission denied")})
        with self.assertRaises(helper.DockerPublishError) as ctx:
            helper.promote_images(
                components,
                release_tag=RELEASE,
                channel="stable",
                sha=SHA,
                short_sha=SHORT_SHA,
                alias_eligible=True,
                runner=fake,
            )
        err = str(ctx.exception)
        self.assertIn(f"promotion failed on {MIGRATE_IMAGE}:1.2.3", err)
        self.assertIn("verified tags before failure:", err)
        self.assertIn(f"{API_IMAGE}:1.2.3", err)
        self.assertIn(f"{API_IMAGE}:1.2.3-{SHORT_SHA}", err)
        self.assertIn(f"{API_IMAGE}:1.2.3", fake.tags)
        self.assertIn(f"{API_IMAGE}:1.2.3-{SHORT_SHA}", fake.tags)
        self.assertNotIn(f"{MIGRATE_IMAGE}:1.2.3", fake.tags)
        self.assertNotIn(f"{CONVERTER_IMAGE}:1.2.3", fake.tags)

    def test_duplicate_promotion_tag_in_plan_rejected(self):
        from unittest import mock

        components = make_evidence_set()
        dup_plan = [
            (helper.DigestCheck(API_IMAGE, API_DIGEST), helper.PromotionTarget(API_IMAGE, "dup")),
            (helper.DigestCheck(API_IMAGE, API_DIGEST), helper.PromotionTarget(API_IMAGE, "dup")),
        ]
        with mock.patch.object(helper, "plan_promotion", return_value=dup_plan):
            with self.assertRaises(helper.DockerPublishError) as ctx:
                helper.promote_images(
                    components,
                    release_tag=RELEASE,
                    channel="stable",
                    short_sha=SHORT_SHA,
                    alias_eligible=False,
                    runner=runner_for({}),
                )
            self.assertIn("seen twice", str(ctx.exception))

    def test_promote_requires_all_three_components(self):
        components = make_evidence_set()
        del components["converter"]
        with self.assertRaises(helper.DockerPublishError):
            helper.promote_images(
                components,
                release_tag=RELEASE,
                channel="stable",
                sha=SHA,
                short_sha=SHORT_SHA,
                alias_eligible=False,
                runner=StatefulRegistryRunner(),
            )

    def test_promote_output_oserror_normalized(self):
        components = make_evidence_set()
        fake = StatefulRegistryRunner()
        with self.assertRaises(helper.DockerPublishError):
            helper.promote_images(
                components,
                release_tag=RELEASE,
                channel="stable",
                sha=SHA,
                short_sha=SHORT_SHA,
                alias_eligible=False,
                runner=fake,
                output_path="/nonexistent-dir/out.txt",
            )


class TestCli(unittest.TestCase):
    def test_verify_digest_command(self):
        from unittest import mock

        out = io.StringIO()
        with mock.patch.object(helper, "verify_digest", return_value=helper.parse_digest(API_DIGEST, API_IMAGE)):
            with contextlib.redirect_stdout(out):
                status = helper.main(["verify-digest", "--image", API_IMAGE, "--digest", API_DIGEST])
        self.assertEqual(status, 0)
        self.assertIn(API_DIGEST, out.getvalue())

    def test_verify_digest_command_failure(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            status = helper.main(["verify-digest", "--image", API_IMAGE, "--digest", "nope"])
        self.assertEqual(status, 1)
        self.assertIn("error:", err.getvalue())

    def test_write_evidence_command(self):
        with tempfile.TemporaryDirectory() as tmp:
            out_file = os.path.join(tmp, "evidence.json")
            status = helper.main(
                [
                    "write-evidence",
                    "--component", "api",
                    "--image", API_IMAGE,
                    "--digest", API_DIGEST,
                    "--release", RELEASE,
                    "--sha", SHA,
                    "--output", out_file,
                ]
            )
            self.assertEqual(status, 0)
            self.assertTrue(os.path.exists(out_file))

    def test_write_evidence_command_failure(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            status = helper.main(
                [
                    "write-evidence",
                    "--component", "api",
                    "--image", API_IMAGE,
                    "--digest", "bad-digest",
                    "--release", RELEASE,
                    "--sha", SHA,
                    "--output", "/tmp/out.json",
                ]
            )
        self.assertEqual(status, 1)
        self.assertIn("error:", err.getvalue())

    def test_promote_command_independent_alias_flags(self):
        from unittest import mock

        with tempfile.TemporaryDirectory() as tmp:
            api_file = os.path.join(tmp, "api.json")
            mig_file = os.path.join(tmp, "mig.json")
            conv_file = os.path.join(tmp, "conv.json")
            helper.write_evidence(
                component="api", image=API_IMAGE, digest=API_DIGEST,
                release="v1.2.4", sha=SHA, output_path=api_file,
            )
            helper.write_evidence(
                component="migrate", image=MIGRATE_IMAGE, digest=MIGRATE_DIGEST,
                release="v1.2.4", sha=SHA, output_path=mig_file,
            )
            helper.write_evidence(
                component="converter", image=CONVERTER_IMAGE, digest=CONVERTER_DIGEST,
                release="v1.2.4", sha=SHA, output_path=conv_file,
            )
            with mock.patch.object(helper, "promote_images", return_value=[]) as promote:
                status = helper.main(
                    [
                        "promote",
                        "--evidence", api_file, mig_file, conv_file,
                        "--expected-image-base", BASE_IMAGE,
                        "--release-tag", "v1.2.4",
                        "--channel", "stable",
                        "--sha", SHA,
                        "--short-sha", SHORT_SHA,
                        "--no-alias-eligible",
                        "--alias-minor-eligible",
                        "--alias-major-eligible",
                        "--no-alias-latest-eligible",
                    ]
                )
            self.assertEqual(status, 0)
            self.assertEqual(
                promote.call_args.kwargs["alias_eligibility"],
                {"1.2": True, "1": True, "latest": False},
            )

    def test_promote_command_success(self):
        from unittest import mock

        with tempfile.TemporaryDirectory() as tmp:
            api_file = os.path.join(tmp, "api.json")
            mig_file = os.path.join(tmp, "mig.json")
            conv_file = os.path.join(tmp, "conv.json")
            out_file = os.path.join(tmp, "gh_out.txt")
            helper.write_evidence(
                component="api", image=API_IMAGE, digest=API_DIGEST,
                release=RELEASE, sha=SHA, output_path=api_file,
            )
            helper.write_evidence(
                component="migrate", image=MIGRATE_IMAGE, digest=MIGRATE_DIGEST,
                release=RELEASE, sha=SHA, output_path=mig_file,
            )
            helper.write_evidence(
                component="converter", image=CONVERTER_IMAGE, digest=CONVERTER_DIGEST,
                release=RELEASE, sha=SHA, output_path=conv_file,
            )

            out = io.StringIO()
            with mock.patch.object(
                helper,
                "promote_images",
                return_value=[f"{API_IMAGE}:1.2.3", f"{MIGRATE_IMAGE}:1.2.3", f"{CONVERTER_IMAGE}:1.2.3"],
            ):
                with contextlib.redirect_stdout(out):
                    status = helper.main(
                        [
                            "promote",
                            "--evidence", api_file, mig_file, conv_file,
                            "--expected-image-base", BASE_IMAGE,
                            "--release-tag", RELEASE,
                            "--channel", "stable",
                            "--sha", SHA,
                            "--short-sha", SHORT_SHA,
                            "--alias-eligible",
                            "--github-output", out_file,
                        ]
                    )
            self.assertEqual(status, 0)
            self.assertIn(f"{API_IMAGE}:1.2.3", out.getvalue())
            self.assertIn(f"{MIGRATE_IMAGE}:1.2.3", out.getvalue())
            self.assertIn(f"{CONVERTER_IMAGE}:1.2.3", out.getvalue())

    def test_promote_command_failure(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            status = helper.main(
                [
                    "promote",
                    "--evidence", "missing1.json", "missing2.json",
                    "--expected-image-base", BASE_IMAGE,
                    "--release-tag", RELEASE,
                    "--channel", "stable",
                    "--sha", SHA,
                    "--short-sha", SHORT_SHA,
                ]
            )
        self.assertEqual(status, 1)
        self.assertIn("error:", err.getvalue())

    def test_promote_command_flat_evidence_list(self):
        from types import SimpleNamespace as NS

        ns = NS(
            evidence=["missing1.json", "missing2.json"],
            expected_image_base=BASE_IMAGE,
            release_tag=RELEASE,
            channel="stable",
            sha=SHA,
            short_sha=SHORT_SHA,
            alias_eligible=False,
            github_output="",
        )
        with self.assertRaises(helper.DockerPublishError):
            helper._promote_command(ns)

    def test_promote_rejects_unknown_channel(self):
        with self.assertRaises(SystemExit):
            helper.main(
                [
                    "promote",
                    "--evidence", "a.json", "b.json",
                    "--expected-image-base", BASE_IMAGE,
                    "--release-tag", RELEASE,
                    "--channel", "rc",
                    "--sha", SHA,
                    "--short-sha", SHORT_SHA,
                ]
            )

    def test_promotion_plan_accepts_beta_channel(self):
        components = make_evidence_set()
        plan = helper.plan_promotion(
            components,
            release_tag="v1.2.3-beta.2",
            channel="beta",
            short_sha=SHORT_SHA,
            alias_eligible=True,
        )
        tags = [(target.name, target.tag) for _, target in plan]
        self.assertEqual(tags[0], (API_IMAGE, "1.2.3-beta.2"))
        self.assertEqual(tags[1], (API_IMAGE, f"1.2.3-beta.2-{SHORT_SHA}"))
        self.assertEqual(tags[-3:], [(API_IMAGE, "beta"), (MIGRATE_IMAGE, "beta"), (CONVERTER_IMAGE, "beta")])


if __name__ == "__main__":
    unittest.main()
