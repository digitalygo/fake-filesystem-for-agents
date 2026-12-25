"""Offline tests for bounded common I/O, summary validation, and GitHub transport."""

import io
import json
import signal
import sys
import time
import unittest
import urllib.error
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import (
    GitHubClient,
    GitHubError,
    InputError,
    REPOSITORY,
    append_github_output,
    decode_summary,
    encode_summary,
    parse_timestamp,
    read_bounded_json,
    validate_summary,
)
from weekly_test_support import SCANNED_COMMIT


class FakeHTTPResponse:
    def __init__(self, body, status=200):
        self.body = body
        self.status = status

    def read(self, size=-1):
        if size is not None and size >= 0:
            return self.body[:size]
        return self.body

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, traceback):
        return False


class SlowHTTPResponse(FakeHTTPResponse):
    def __init__(self, body, delay, status=200):
        super().__init__(body, status=status)
        self.delay = delay

    def read(self, size=-1):
        end = time.monotonic() + self.delay
        while time.monotonic() < end:
            time.sleep(0.01)
        return super().read(size)


class GitHubClientTests(unittest.TestCase):
    def test_get_post_and_patch_request_contract(self):
        client = GitHubClient("token-value", base_url="https://api.example.invalid")
        seen = []
        responses = [
            FakeHTTPResponse(json.dumps({"ok": True}).encode()),
            FakeHTTPResponse(json.dumps({"created": 1}).encode(), status=201),
            FakeHTTPResponse(json.dumps({"updated": 1}).encode()),
        ]

        def fake_urlopen(request, timeout):
            seen.append((request.get_method(), request.full_url, dict(request.header_items()), request.data, timeout))
            return responses.pop(0)

        with patch("urllib.request.urlopen", fake_urlopen):
            self.assertEqual(client.get_json("repos/o/r/issues", query={"state": "all", "page": 1}), {"ok": True})
            self.assertEqual(client.post_json("repos/o/r/issues", {"title": "x"}), {"created": 1})
            self.assertEqual(client.patch_json("repos/o/r/issues/1", {"body": "y"}), {"updated": 1})
        method, url, headers, data, timeout = seen[0]
        self.assertEqual(method, "GET")
        self.assertEqual(url, "https://api.example.invalid/repos/o/r/issues?state=all&page=1")
        self.assertEqual(headers["Authorization"], "Bearer token-value")
        self.assertEqual(headers["X-github-api-version"], "2022-11-28")
        self.assertEqual(timeout, 30)
        self.assertEqual(seen[1][0], "POST")
        self.assertEqual(json.loads(seen[1][3]), {"title": "x"})
        self.assertEqual(seen[1][2]["Content-type"], "application/json")
        self.assertEqual(seen[2][0], "PATCH")

    def test_per_call_timeout_is_clamped_to_client_timeout(self):
        client = GitHubClient("token-value")
        seen = []

        def fake_urlopen(request, timeout):
            seen.append(timeout)
            return FakeHTTPResponse(b"{}")

        with patch("urllib.request.urlopen", fake_urlopen):
            self.assertEqual(client.get_json("x", timeout=12), {})
            self.assertEqual(client.get_json("x", timeout=600), {})
        self.assertEqual(seen, [12, 30])
        for invalid in (0, -1, True, "5"):
            with self.subTest(timeout=invalid):
                with self.assertRaises(GitHubError):
                    client.get_json("x", timeout=invalid)

    def test_slow_response_read_is_bounded_and_timer_is_restored(self):
        previous_handler = signal.getsignal(signal.SIGALRM)
        previous_timer = signal.getitimer(signal.ITIMER_REAL)
        client = GitHubClient("token-value", timeout=0.2)
        started = time.monotonic()
        try:
            with patch(
                "urllib.request.urlopen",
                return_value=SlowHTTPResponse(b"{}", 2.0),
            ):
                with self.assertRaises(GitHubError) as context:
                    client.get_json("x")
            elapsed = time.monotonic() - started
            self.assertLess(elapsed, 1.0)
            self.assertIn("timed out", str(context.exception))
            self.assertIs(signal.getsignal(signal.SIGALRM), previous_handler)
            self.assertEqual(signal.getitimer(signal.ITIMER_REAL), (0.0, 0.0))
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0.0, 0.0)
            delay, interval = previous_timer
            if delay > 0 or interval > 0:
                signal.setitimer(signal.ITIMER_REAL, delay, interval)

    def test_wall_bound_restores_prior_signal_handler_and_timer(self):
        previous_handler = signal.getsignal(signal.SIGALRM)
        previous_timer = signal.getitimer(signal.ITIMER_REAL)
        received = []

        def handler(signum, frame):
            received.append(signum)

        try:
            signal.signal(signal.SIGALRM, handler)
            signal.setitimer(signal.ITIMER_REAL, 30.0, 5.0)
            client = GitHubClient("token-value", timeout=2)
            with patch(
                "urllib.request.urlopen",
                return_value=FakeHTTPResponse(b"{}"),
            ):
                self.assertEqual(client.get_json("x"), {})
            self.assertIs(signal.getsignal(signal.SIGALRM), handler)
            delay, interval = signal.getitimer(signal.ITIMER_REAL)
            self.assertGreater(delay, 29.0)
            self.assertLessEqual(delay, 30.0)
            self.assertEqual(interval, 5.0)
            with patch(
                "urllib.request.urlopen",
                side_effect=urllib.error.URLError("private"),
            ):
                with self.assertRaises(GitHubError):
                    client.get_json("x")
            self.assertIs(signal.getsignal(signal.SIGALRM), handler)
            delay, interval = signal.getitimer(signal.ITIMER_REAL)
            self.assertGreater(delay, 28.0)
            self.assertLessEqual(delay, 30.0)
            self.assertEqual(interval, 5.0)
            self.assertEqual(received, [])
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0.0, 0.0)
            signal.signal(signal.SIGALRM, previous_handler)
            delay, interval = previous_timer
            if delay > 0 or interval > 0:
                signal.setitimer(signal.ITIMER_REAL, delay, interval)

    def test_http_network_and_parse_errors_are_sanitized(self):
        client = GitHubClient("token-value")
        with self.assertRaises(GitHubError):
            GitHubClient("")
        with self.assertRaises(GitHubError):
            GitHubClient("   ")
        error = urllib.error.HTTPError(
            "https://api.github.com/x", 404, "Not Found", {}, io.BytesIO(b"private body")
        )
        with patch("urllib.request.urlopen", side_effect=error):
            with self.assertRaises(GitHubError) as context:
                client.get_json("x")
            self.assertEqual(context.exception.status, 404)
            self.assertNotIn("private body", str(context.exception))
        with patch("urllib.request.urlopen", side_effect=urllib.error.URLError("private")):
            with self.assertRaises(GitHubError):
                client.get_json("x")
        with patch("urllib.request.urlopen", return_value=FakeHTTPResponse(b"not-json")):
            with self.assertRaises(GitHubError):
                client.get_json("x")
        with patch("urllib.request.urlopen", return_value=FakeHTTPResponse(b"\xff", status=200)):
            with self.assertRaises(GitHubError):
                client.get_json("x")
        with patch("urllib.request.urlopen", return_value=FakeHTTPResponse(b"{}", status=204)):
            with self.assertRaises(GitHubError):
                client.get_json("x")
        small = GitHubClient("token", max_bytes=4)
        with patch("urllib.request.urlopen", return_value=FakeHTTPResponse(b'{"too":"large"}')):
            with self.assertRaises(GitHubError):
                small.get_json("x")


class LocalInputTests(unittest.TestCase):
    def test_bounded_json_and_timestamp_helpers(self):
        import tempfile

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path = root / "data.json"
            path.write_text('{"a":1}', encoding="utf-8")
            self.assertEqual(read_bounded_json(path, "data", 100), {"a": 1})
            with self.assertRaises(InputError):
                read_bounded_json(path, "data", 3)
            with self.assertRaises(InputError):
                read_bounded_json(root / "missing.json", "data", 100)
            symlink = root / "link.json"
            symlink.symlink_to(path)
            with self.assertRaises(InputError):
                read_bounded_json(symlink, "data", 100)
            path.write_bytes(b"\xff")
            with self.assertRaises(InputError):
                read_bounded_json(path, "data", 100)
        with self.assertRaises(InputError):
            parse_timestamp("2026-12-24T12:00:00", "time")
        with self.assertRaises(InputError):
            parse_timestamp("not-a-time", "time")
        self.assertIsNotNone(parse_timestamp("2026-12-24T12:00:00Z", "time").tzinfo)

    def test_summary_transport_accepts_canonical_build_metadata(self):
        import copy

        summary = {
            "schema_version": 1,
            "repository": REPOSITORY,
            "platform": "linux/amd64",
            "scanned_commit": SCANNED_COMMIT,
            "branches": [
                {
                    "branch": "alpha",
                    "error": None,
                    "legs": [
                        {
                            "source_id": "alpha-metadata",
                            "source_kind": "channel",
                            "release_tag": "v1.2.0-alpha.4+build.7",
                            "version": "1.2.0-alpha.4+build.7",
                            "source_sha": "a" * 40,
                            "artifact": "alpha/api/linux-amd64",
                            "component": "api",
                            "image": "ghcr.io/digitalygo/fake-filesystem-for-agents-api",
                            "digest": "sha256:" + "c" * 64,
                            "subject": "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:" + "c" * 64,
                            "outcome": "clean",
                            "stage": None,
                            "error": None,
                            "finding_count": 0,
                            "actionable_count": 0,
                        }
                    ],
                }
            ],
        }
        self.assertEqual(validate_summary(summary), summary)
        self.assertEqual(decode_summary(encode_summary(summary)), summary)
        cases = (
            {"release_tag": "v1.2.0-alpha.4"},
            {"release_tag": "v1.2.0-alpha.4_build.7"},
            {"version": "1.2.0-alpha.4_build.7"},
            {"version": "1.2.0-rc.1+build.7"},
            {"version": "v1.2.0-alpha.4+build.7"},
            {"version": "1.2.0-alpha.4+build..7"},
            {"version": 123},
        )
        for mutation in cases:
            with self.subTest(mutation=mutation):
                broken = copy.deepcopy(summary)
                broken["branches"][0]["legs"][0].update(mutation)
                with self.assertRaises(InputError):
                    validate_summary(broken)
        stable = copy.deepcopy(summary)
        leg = stable["branches"][0]["legs"][0]
        leg.update(
            release_tag="v1.2.0+build.5",
            version="1.2.0+build.5",
        )
        self.assertEqual(validate_summary(stable), stable)

    def test_output_helpers_and_summary_transport(self):
        import tempfile

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "output"
            append_github_output(str(path), {"summary_b64": "abc", "result": "clean"})
            self.assertEqual(path.read_text(encoding="utf-8"), "summary_b64=abc\nresult=clean\n")
            append_github_output("", {"result": "ignored"})
            with self.assertRaises(InputError):
                append_github_output(str(path), {"bad key": "x"})
            with self.assertRaises(InputError):
                append_github_output(str(path), {"key": "line1\nline2"})
        summary = {
            "schema_version": 1,
            "repository": REPOSITORY,
            "platform": "linux/amd64",
            "scanned_commit": SCANNED_COMMIT,
            "branches": [
                {
                    "branch": "alpha",
                    "error": None,
                    "legs": [
                        {
                            "source_id": "alpha-current",
                            "source_kind": "channel",
                            "release_tag": "v1.1.0-alpha.6",
                            "version": "1.1.0-alpha.6",
                            "source_sha": "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62",
                            "artifact": "alpha/api/linux-amd64",
                            "component": "api",
                            "image": "ghcr.io/digitalygo/fake-filesystem-for-agents-api",
                            "digest": "sha256:" + "a" * 64,
                            "subject": "ghcr.io/digitalygo/fake-filesystem-for-agents-api@sha256:" + "a" * 64,
                            "outcome": "clean",
                            "stage": None,
                            "error": None,
                            "finding_count": 2,
                            "actionable_count": 0,
                        }
                    ],
                }
            ],
        }
        encoded = encode_summary(summary)
        self.assertEqual(decode_summary(encoded), summary)
        self.assertEqual(validate_summary(summary), summary)
        for invalid in ("", "!!!", "e30=", encoded[:-1]):
            with self.assertRaises(InputError):
                decode_summary(invalid)
        broken = json.loads(json.dumps(summary))
        broken["branches"][0]["legs"][0]["actionable_count"] = 1
        with self.assertRaises(InputError):
            validate_summary(broken)
        broken = json.loads(json.dumps(summary))
        broken["branches"][0]["legs"][0]["outcome"] = "actionable"
        broken["branches"][0]["legs"][0]["actionable_count"] = 0
        with self.assertRaises(InputError):
            validate_summary(broken)
        broken = json.loads(json.dumps(summary))
        broken["branches"][0]["legs"][0]["outcome"] = "operational"
        with self.assertRaises(InputError):
            validate_summary(broken)


if __name__ == "__main__":
    unittest.main()
