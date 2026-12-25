"""Regression tests for bounded crane registry-absence classification."""

import sys
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import COMPONENTS, IMAGE_BY_COMPONENT, summary_result
from weekly_scan import _crane_probe_manifest_not_found
from weekly_scan_test_support import Result, ScanTestCase


def crane_absence_url(image, tag):
    registry, repository = image.split("/", 1)
    return f"https://{registry}/v2/{repository}/manifests/{tag}"


def crane_head_get_absence(
    image,
    tag="dev",
    *,
    timestamp="2026/12/25 01:39:01",
    head_url=None,
    get_url=None,
    head_status="404 Not Found",
    get_error="MANIFEST_UNKNOWN: manifest unknown",
    trailer="\n",
):
    expected_url = crane_absence_url(image, tag)
    head_url = expected_url if head_url is None else head_url
    get_url = expected_url if get_url is None else get_url
    return (
        f"{timestamp} HEAD request failed, falling back on GET: HEAD {head_url}: "
        f"unexpected status code {head_status} "
        "(HEAD responses have no body, use GET for details)\n"
        f"Error: GET {get_url}: {get_error}{trailer}"
    ).encode("utf-8")


class CraneAbsenceTests(ScanTestCase):
    def test_exact_real_head_get_shape_is_absence_for_requested_coordinate(self):
        image = IMAGE_BY_COMPONENT["api"]
        expected_stderr = (
            b"2026/12/25 01:39:01 HEAD request failed, falling back on GET: HEAD "
            b"https://ghcr.io/v2/digitalygo/fake-filesystem-for-agents-api/"
            b"manifests/dev: unexpected status code 404 Not Found "
            b"(HEAD responses have no body, use GET for details)\n"
            b"Error: GET https://ghcr.io/v2/digitalygo/"
            b"fake-filesystem-for-agents-api/manifests/dev: "
            b"MANIFEST_UNKNOWN: manifest unknown\n"
        )
        self.assertEqual(crane_head_get_absence(image), expected_stderr)
        result = Result(1, stderr=expected_stderr)

        self.assertTrue(_crane_probe_manifest_not_found(result, image, "dev"))
        self.assertTrue(_crane_probe_manifest_not_found(result))
        self.assertTrue(
            _crane_probe_manifest_not_found(
                Result(1, stderr=crane_head_get_absence(image, trailer="")),
                image,
                "dev",
            )
        )

    def test_head_get_shape_rejects_ambiguous_and_mismatched_output(self):
        image = IMAGE_BY_COMPONENT["api"]
        other_image = IMAGE_BY_COMPONENT["migrate"]
        url = crane_absence_url(image, "dev")
        cases = (
            (
                "get-auth",
                Result(1, stderr=crane_head_get_absence(image, get_error="UNAUTHORIZED: denied")),
                image,
                "dev",
            ),
            (
                "head-auth",
                Result(1, stderr=crane_head_get_absence(image, head_status="401 Unauthorized")),
                image,
                "dev",
            ),
            (
                "head-server-error",
                Result(1, stderr=crane_head_get_absence(image, head_status="500 Internal Server Error")),
                image,
                "dev",
            ),
            (
                "head-image-mismatch",
                Result(
                    1,
                    stderr=crane_head_get_absence(
                        image,
                        head_url=crane_absence_url(other_image, "dev"),
                    ),
                ),
                image,
                "dev",
            ),
            (
                "get-tag-mismatch",
                Result(
                    1,
                    stderr=crane_head_get_absence(
                        image,
                        get_url=crane_absence_url(image, "other"),
                    ),
                ),
                image,
                "dev",
            ),
            (
                "requested-coordinate-mismatch",
                Result(1, stderr=crane_head_get_absence(image)),
                image,
                "other",
            ),
            (
                "invalid-timestamp",
                Result(
                    1,
                    stderr=crane_head_get_absence(image, timestamp="2026/02/30 01:39:01"),
                ),
                image,
                "dev",
            ),
            (
                "noncanonical-url",
                Result(
                    1,
                    stderr=crane_head_get_absence(
                        image,
                        head_url=url + "?unexpected=true",
                        get_url=url + "?unexpected=true",
                    ),
                ),
                image,
                "dev",
            ),
            (
                "extra-line",
                Result(1, stderr=crane_head_get_absence(image, trailer="\nextra\n")),
                image,
                "dev",
            ),
            (
                "runtime-returncode",
                Result(2, stderr=crane_head_get_absence(image)),
                image,
                "dev",
            ),
            (
                "legacy-bare-ambiguous",
                Result(1, stderr=b"Error: MANIFEST_UNKNOWN: manifest unknown\n"),
                image,
                "dev",
            ),
            (
                "legacy-map-tag-mismatch",
                Result(
                    1,
                    stderr=(
                        f"Error: GET {url}: MANIFEST_UNKNOWN: manifest unknown; "
                        "map[Tag:other]\n"
                    ).encode("utf-8"),
                ),
                image,
                "dev",
            ),
        )

        for name, result, expected_image, expected_tag in cases:
            with self.subTest(case=name):
                self.assertFalse(
                    _crane_probe_manifest_not_found(
                        result,
                        expected_image,
                        expected_tag,
                    )
                )

    def test_invalid_coordinates_and_legacy_mismatch_fail_closed(self):
        image = IMAGE_BY_COMPONENT["api"]
        other_image = IMAGE_BY_COMPONENT["migrate"]
        valid = Result(1, stderr=crane_head_get_absence(image))
        for expected_image, expected_tag in (
            (None, "dev"),
            (image, None),
            ("ghcr.io", "dev"),
            ("ghcr.io/Upper/repo", "dev"),
        ):
            with self.subTest(image=expected_image, tag=expected_tag):
                self.assertFalse(
                    _crane_probe_manifest_not_found(
                        valid,
                        expected_image,
                        expected_tag,
                    )
                )

        other_url = crane_absence_url(other_image, "dev")
        legacy_mismatch = Result(
            1,
            stderr=(
                f"Error: GET {other_url}: MANIFEST_UNKNOWN: manifest unknown\n"
            ).encode("utf-8"),
        )
        self.assertFalse(
            _crane_probe_manifest_not_found(legacy_mismatch, image, "dev")
        )
        self.assertFalse(
            _crane_probe_manifest_not_found(Result(1, stderr=b"\n"), image, "dev")
        )

    def test_conditional_probe_accepts_real_shape_without_platform(self):
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            self.runner.digest_stderr[(image, "dev")] = crane_head_get_absence(image)

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 0)
        self.assertEqual(summary_result(summary), "clean")
        self.assertNotIn(
            "dev",
            {branch["branch"] for branch in summary["branches"]},
        )
        probe_calls = [
            call["args"]
            for call in self.runner.calls
            if call["name"] == "crane"
            and call["args"][1] == "digest"
            and call["args"][-1].endswith(":dev")
        ]
        self.assertEqual(len(probe_calls), len(COMPONENTS))
        for args in probe_calls:
            self.assertEqual(args[:2], ["/tools/crane", "digest"])
            self.assertEqual(len(args), 3)
            self.assertNotIn("--platform", args)

    def test_conditional_probe_rejects_requested_coordinate_mismatch(self):
        image = IMAGE_BY_COMPONENT["api"]
        self.runner.digest_stderr[(image, "dev")] = crane_head_get_absence(
            image,
            tag="other",
        )

        status, summary, _ = self.run_scan()

        self.assertEqual(status, 2)
        self.assertEqual(summary_result(summary), "operational")
        dev = next(
            branch for branch in summary["branches"] if branch["branch"] == "dev"
        )
        self.assertEqual(dev["error"], "conditional-channel-probe-failed")
        self.assertEqual(dev["legs"], [])
        self.assertEqual(
            self.leg(summary, "alpha-current", "api")["outcome"],
            "clean",
        )


if __name__ == "__main__":
    unittest.main()
