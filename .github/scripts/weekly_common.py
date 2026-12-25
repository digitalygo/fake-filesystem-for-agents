#!/usr/bin/env python3
"""Shared constants, bounded I/O and validation for weekly vulnerability monitoring."""

from __future__ import annotations

import base64
import binascii
import json
import os
import re
import signal
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

import docker_publish_version


REPOSITORY = "digitalygo/fake-filesystem-for-agents"
DEFAULT_BRANCH = "alpha"
PLATFORM = "linux/amd64"
COMPONENTS = ("api", "migrate", "converter")
IMAGE_BASE = "ghcr.io/digitalygo/fake-filesystem-for-agents"
IMAGE_BY_COMPONENT = {component: f"{IMAGE_BASE}-{component}" for component in COMPONENTS}
BRANCHES = ("alpha", "beta", "dev", "main")
BRANCH_ORDER = ("alpha", "beta", "dev", "main")
ALIAS_BY_BRANCH = {"alpha": "alpha", "beta": "beta", "dev": "dev", "main": "latest"}
TRIVY_VERSION = "0.77.0"
CRANE_VERSION = "0.22.1"
LABEL = "weekly-security-scan"
LABEL_COLOR = "b60205"
LABEL_DESCRIPTION = "Weekly vulnerability monitoring alerts"
MARKER_PREFIX = "weekly-vulnerability-scan:"
AUTOMATION_START = "<!-- weekly-security-scan:automation:start -->"
AUTOMATION_END = "<!-- weekly-security-scan:automation:end -->"
STATE_PREFIX = "weekly-security-scan-state:"
WORKFLOW_PATH = ".github/workflows/weekly-vulnerability-monitoring.yml"
BOT_ID = 41898282
BOT_LOGIN = "github-actions[bot]"
BOT_TYPE = "Bot"

MAX_INVENTORY_BYTES = 256 * 1024
MAX_SUMMARY_BYTES = 128 * 1024
MAX_REPORT_BYTES = 64 * 1024 * 1024
MAX_MANIFEST_BYTES = 4 * 1024 * 1024
MAX_CONFIG_BYTES = 4 * 1024 * 1024
MAX_API_BYTES = 1024 * 1024
MAX_ISSUE_BODY = 50000
MAX_ISSUE_READ_BODY = 100000
MAX_ISSUE_PAGE_SIZE = max(1, MAX_API_BYTES // (MAX_ISSUE_READ_BODY * 2))
MAX_ISSUE_PAGES = 200
MAX_ISSUES = MAX_ISSUE_PAGE_SIZE * MAX_ISSUE_PAGES
MAX_RELEASE_PAGES = 100
MAX_RELEASE_PAGE_SIZE = 100
MAX_RELEASES = MAX_RELEASE_PAGE_SIZE * MAX_RELEASE_PAGES
DEFAULT_SCAN_BUDGET_SECONDS = 35 * 60
SCAN_FINALIZATION_RESERVE_SECONDS = 10 * 60
SCAN_BUDGET_EXCEEDED = "scan-budget-exceeded"
SCAN_INCOMPLETE = "scan-incomplete"
MAX_SOURCES_PER_BRANCH = 8
MAX_LEGS_PER_BRANCH = MAX_SOURCES_PER_BRANCH * len(COMPONENTS)
MAX_LEGS = len(BRANCHES) * MAX_LEGS_PER_BRANCH
MAX_SUMMARY_B64_CHARS = ((MAX_SUMMARY_BYTES + 2) // 3) * 4
MAX_GITHUB_OUTPUT_BYTES = 1024 * 1024

DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}\Z")
SHA_RE = re.compile(r"^[0-9a-f]{40}\Z")
TAG_RE = re.compile(r"^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}\Z")
BRANCH_RE = re.compile(r"^[A-Za-z0-9._-]{1,64}\Z")
SOURCE_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{0,63}\Z")
SAFE_TOKEN_RE = re.compile(r"^[a-z][a-z0-9-]{0,63}\Z")
RUN_ID_RE = re.compile(r"^[1-9][0-9]{0,19}\Z")
RUN_ATTEMPT_RE = re.compile(r"^[1-9][0-9]{0,4}\Z")
LEG_OUTCOMES = {"clean", "actionable", "operational"}


class WeeklyError(Exception):
    """Base error with a sanitized message."""


class InputError(WeeklyError):
    """Malformed or invalid local input."""


class ReportError(WeeklyError):
    """Issue publication or reporting failure."""


class GitHubError(WeeklyError):
    """GitHub API failure without response body disclosure."""

    def __init__(self, message: str, status: int | None = None):
        self.status = status
        super().__init__(message)


def object_value(value, name):
    if not isinstance(value, dict):
        raise InputError(f"{name} must be an object")
    return value


def list_value(value, name):
    if not isinstance(value, list):
        raise InputError(f"{name} must be an array")
    return value


def string_value(value, name, *, allow_empty=False, max_length=2000):
    if (
        not isinstance(value, str)
        or value != value.strip()
        or (not value and not allow_empty)
        or len(value) > max_length
    ):
        raise InputError(f"{name} must be a bounded trimmed string")
    return value


def parse_release_version(value):
    if not isinstance(value, str):
        raise InputError("version is not canonical SemVer")
    try:
        return docker_publish_version.parse_release_tag(f"v{value}")
    except docker_publish_version.VersionError:
        raise InputError("version is not canonical SemVer") from None


def docker_tag_for_version(version):
    try:
        return docker_publish_version.docker_tag(version)
    except docker_publish_version.VersionError:
        raise InputError("version cannot be represented as a Docker tag") from None


def immutable_tag_for_version(version, short_sha):
    try:
        return docker_publish_version.immutable_pin_tag(version, short_sha)
    except docker_publish_version.VersionError:
        raise InputError("version cannot be represented as an immutable Docker pin tag") from None


def parse_json_text(text, name):
    def unique_keys(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise InputError(f"{name} contains a duplicate JSON key")
            result[key] = value
        return result

    try:
        return json.loads(text, object_pairs_hook=unique_keys)
    except (ValueError, TypeError, RecursionError):
        raise InputError(f"{name} is not valid JSON") from None


def read_bounded_json(path, name, max_bytes):
    path = Path(path)
    try:
        if path.is_symlink() or not path.is_file():
            raise InputError(f"{name} must be a regular file")
        if path.stat().st_size > max_bytes:
            raise InputError(f"{name} exceeds the allowed size")
        data = path.read_bytes()
    except OSError:
        raise InputError(f"cannot read {name}") from None
    if len(data) > max_bytes:
        raise InputError(f"{name} exceeds the allowed size")
    try:
        text = data.decode("utf-8")
    except UnicodeError:
        raise InputError(f"{name} must be UTF-8 JSON") from None
    return parse_json_text(text, name)


def write_json_file(path, value):
    path = Path(path)
    data = json.dumps(value, indent=2, sort_keys=True) + "\n"
    temp_path = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, temp_name = tempfile.mkstemp(prefix=f".{path.name}.", dir=path.parent)
        temp_path = Path(temp_name)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(data)
        os.chmod(temp_path, 0o600)
        os.replace(temp_path, path)
        temp_path = None
    except OSError:
        raise InputError(f"cannot write {path.name}") from None
    finally:
        if temp_path is not None:
            try:
                temp_path.unlink(missing_ok=True)
            except OSError:
                pass


def append_github_output(path, values):
    if not path:
        return
    lines = []
    total_bytes = 0
    for key, value in values.items():
        if (
            not isinstance(key, str)
            or re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key) is None
            or not isinstance(value, str)
            or "\n" in value
            or "\r" in value
        ):
            raise InputError("GitHub output value is invalid")
        line = f"{key}={value}\n"
        total_bytes += len(line.encode("utf-16-le"))
        if total_bytes > MAX_GITHUB_OUTPUT_BYTES:
            raise InputError("GitHub output exceeds the allowed size")
        lines.append(line)
    try:
        with open(path, "a", encoding="utf-8") as handle:
            handle.writelines(lines)
    except OSError:
        raise InputError("cannot write GitHub output") from None


def branch_ref(branch):
    return f"refs/heads/{branch}"


def marker_line(branch):
    return f"<!-- {MARKER_PREFIX}{branch_ref(branch)} -->"


def state_line(run_id, run_number, run_attempt, sha):
    payload = json.dumps(
        {
            "run_attempt": run_attempt,
            "run_id": run_id,
            "run_number": run_number,
            "sha": sha,
        },
        separators=(",", ":"),
        sort_keys=True,
    )
    return f"<!-- {STATE_PREFIX} {payload} -->"


def parse_timestamp(value, name):
    text = string_value(value, name, max_length=64)
    try:
        parsed = datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        raise InputError(f"{name} is not an ISO timestamp") from None
    if parsed.tzinfo is None:
        raise InputError(f"{name} must include a timezone")
    return parsed.astimezone(timezone.utc)


def _valid_counts(leg):
    outcome = leg["outcome"]
    finding_count = leg["finding_count"]
    actionable_count = leg["actionable_count"]
    if outcome == "operational":
        for value in (finding_count, actionable_count):
            if value is not None and (type(value) is not int or not 0 <= value <= 1000000):
                raise InputError("summary operational counts are invalid")
        if actionable_count is not None and finding_count is not None and actionable_count > finding_count:
            raise InputError("summary actionable count exceeds finding count")
        return
    for value in (finding_count, actionable_count):
        if type(value) is not int or not 0 <= value <= 1000000:
            raise InputError("summary counts are invalid")
    if actionable_count > finding_count:
        raise InputError("summary actionable count exceeds finding count")
    if outcome == "clean" and actionable_count != 0:
        raise InputError("clean summary leg has actionable findings")
    if outcome == "actionable" and actionable_count < 1:
        raise InputError("actionable summary leg has no actionable findings")


def validate_summary(summary):
    summary = object_value(summary, "summary")
    if set(summary) != {"schema_version", "repository", "platform", "scanned_commit", "branches"}:
        raise InputError("summary has missing or unrecognized fields")
    if type(summary["schema_version"]) is not int or summary["schema_version"] != 1:
        raise InputError("summary schema version is unsupported")
    if summary["repository"] != REPOSITORY:
        raise InputError("summary repository is invalid")
    if summary["platform"] != PLATFORM:
        raise InputError("summary platform is invalid")
    if not isinstance(summary["scanned_commit"], str) or SHA_RE.fullmatch(summary["scanned_commit"]) is None:
        raise InputError("summary scanned commit is invalid")
    branches = list_value(summary["branches"], "summary branches")
    if not branches or len(branches) > len(BRANCHES):
        raise InputError("summary branches are invalid")
    seen_branches = set()
    seen_legs = set()
    seen_sources = {}
    total_legs = 0
    for index, value in enumerate(branches):
        where = f"summary branches[{index}]"
        branch = object_value(value, where)
        if set(branch) != {"branch", "error", "legs"}:
            raise InputError(f"{where} has missing or unrecognized fields")
        name = branch["branch"]
        if not isinstance(name, str) or name not in BRANCHES or name in seen_branches:
            raise InputError(f"{where}.branch is invalid")
        seen_branches.add(name)
        if branch["error"] is not None and (
            not isinstance(branch["error"], str) or SAFE_TOKEN_RE.fullmatch(branch["error"]) is None
        ):
            raise InputError(f"{where}.error is invalid")
        legs = list_value(branch["legs"], f"{where}.legs")
        if branch["error"] is None and not legs:
            raise InputError(f"{where} has no legs or branch error")
        if len(legs) > MAX_LEGS_PER_BRANCH:
            raise InputError(f"{where} has too many legs")
        total_legs += len(legs)
        if total_legs > MAX_LEGS:
            raise InputError("summary has too many legs")
        branch_sources = set()
        for leg_index, leg_value in enumerate(legs):
            location = f"{where}.legs[{leg_index}]"
            leg = object_value(leg_value, location)
            expected = {
                "source_id",
                "source_kind",
                "release_tag",
                "version",
                "source_sha",
                "artifact",
                "component",
                "image",
                "digest",
                "subject",
                "outcome",
                "stage",
                "error",
                "finding_count",
                "actionable_count",
            }
            if set(leg) != expected:
                raise InputError(f"{location} has missing or unrecognized fields")
            if (
                not isinstance(leg["source_id"], str)
                or SOURCE_ID_RE.fullmatch(leg["source_id"]) is None
            ):
                raise InputError(f"{location}.source_id is invalid")
            if leg["source_id"] not in branch_sources:
                if len(branch_sources) >= MAX_SOURCES_PER_BRANCH:
                    raise InputError(f"{where} has too many sources")
                branch_sources.add(leg["source_id"])
            if leg["source_kind"] not in {"channel", "pinned"}:
                raise InputError(f"{location}.source_kind is invalid")
            version = leg["version"]
            try:
                parse_release_version(version)
            except InputError:
                raise InputError(f"{location}.version is invalid") from None
            if leg["release_tag"] != f"v{version}":
                raise InputError(f"{location}.release_tag is invalid")
            if (
                not isinstance(leg["source_sha"], str)
                or SHA_RE.fullmatch(leg["source_sha"]) is None
            ):
                raise InputError(f"{location}.source_sha is invalid")
            try:
                immutable_tag_for_version(version, leg["source_sha"][:12])
            except InputError:
                raise InputError(f"{location}.version is invalid") from None
            component = leg["component"]
            if component not in COMPONENTS:
                raise InputError(f"{location}.component is invalid")
            if leg["artifact"] != f"{name}/{component}/linux-amd64":
                raise InputError(f"{location}.artifact is invalid")
            if leg["image"] != IMAGE_BY_COMPONENT[component]:
                raise InputError(f"{location}.image is invalid")
            digest = leg["digest"]
            if digest is not None and (
                not isinstance(digest, str) or DIGEST_RE.fullmatch(digest) is None
            ):
                raise InputError(f"{location}.digest is invalid")
            subject = leg["subject"]
            expected_subject = None if digest is None else f"{leg['image']}@{digest}"
            if subject != expected_subject:
                raise InputError(f"{location}.subject is invalid")
            if leg["outcome"] not in LEG_OUTCOMES:
                raise InputError(f"{location}.outcome is invalid")
            if leg["stage"] is not None and (
                not isinstance(leg["stage"], str)
                or SAFE_TOKEN_RE.fullmatch(leg["stage"]) is None
            ):
                raise InputError(f"{location}.stage is invalid")
            if leg["error"] is not None and (
                not isinstance(leg["error"], str)
                or SAFE_TOKEN_RE.fullmatch(leg["error"]) is None
            ):
                raise InputError(f"{location}.error is invalid")
            if leg["outcome"] == "operational":
                if leg["stage"] is None or leg["error"] is None:
                    raise InputError(f"{location} operational leg lacks stage or error")
            elif leg["stage"] is not None or leg["error"] is not None:
                raise InputError(f"{location} non-operational leg has stage or error")
            _valid_counts(leg)
            key = (name, leg["source_id"], component)
            if key in seen_legs:
                raise InputError(f"{location} duplicates an existing leg")
            seen_legs.add(key)
            source_key = (name, leg["source_id"])
            identity = (
                leg["source_kind"],
                leg["release_tag"],
                leg["version"],
                leg["source_sha"],
            )
            previous = seen_sources.get(source_key)
            if previous is not None and previous != identity:
                raise InputError(f"{location} conflicts with another source leg")
            seen_sources[source_key] = identity
    return summary


def branch_result_components(branch):
    branch = object_value(branch, "summary branch")
    findings = any(leg["outcome"] == "actionable" for leg in branch["legs"])
    operational = branch["error"] is not None or any(
        leg["outcome"] == "operational" for leg in branch["legs"]
    )
    return findings, operational


def summary_result(summary):
    findings = False
    operational = False
    for branch in summary["branches"]:
        branch_findings, branch_operational = branch_result_components(branch)
        findings = findings or branch_findings
        operational = operational or branch_operational
    if operational and findings:
        return "both"
    if operational:
        return "operational"
    if findings:
        return "findings"
    return "clean"


def encode_summary(summary):
    validate_summary(summary)
    data = json.dumps(summary, separators=(",", ":"), sort_keys=True).encode("utf-8")
    if len(data) > MAX_SUMMARY_BYTES:
        raise InputError("summary exceeds the allowed size")
    return base64.b64encode(data).decode("ascii")


def decode_summary(value):
    if (
        not isinstance(value, str)
        or not value
        or len(value) > MAX_SUMMARY_B64_CHARS
    ):
        raise InputError("summary transport is invalid")
    try:
        raw = base64.b64decode(value.encode("ascii"), validate=True)
    except (UnicodeError, binascii.Error):
        raise InputError("summary transport is not valid base64") from None
    if not raw or len(raw) > MAX_SUMMARY_BYTES:
        raise InputError("summary transport exceeds the allowed size")
    try:
        text = raw.decode("utf-8")
    except UnicodeError:
        raise InputError("summary transport must be UTF-8 JSON") from None
    return validate_summary(parse_json_text(text, "summary"))


class _GitHubWallTimeout(Exception):
    pass


class _GitHubWallBound:
    def __init__(self, seconds):
        self._seconds = seconds
        self._previous_handler = None
        self._previous_timer = (0.0, 0.0)
        self._started = 0.0
        self._armed = False

    def __enter__(self):
        if not hasattr(signal, "SIGALRM") or not hasattr(signal, "setitimer"):
            raise GitHubError("GitHub API wall timeout is unavailable")
        if threading.current_thread() is not threading.main_thread():
            raise GitHubError("GitHub API wall timeout requires the main thread")
        self._previous_handler = signal.getsignal(signal.SIGALRM)
        self._previous_timer = signal.getitimer(signal.ITIMER_REAL)
        self._started = time.monotonic()
        signal.signal(signal.SIGALRM, self._alarm)
        signal.setitimer(signal.ITIMER_REAL, self._seconds)
        self._armed = True
        return self

    def _alarm(self, signum, frame):
        raise _GitHubWallTimeout()

    def __exit__(self, exc_type, exc, traceback):
        if not self._armed:
            return False
        self._armed = False
        signal.setitimer(signal.ITIMER_REAL, 0.0)
        signal.signal(signal.SIGALRM, self._previous_handler)
        delay, interval = self._previous_timer
        if delay > 0:
            elapsed = time.monotonic() - self._started
            remaining = delay - elapsed
            if remaining <= 0:
                remaining = 1e-6
            signal.setitimer(signal.ITIMER_REAL, remaining, interval)
        elif interval > 0:
            signal.setitimer(signal.ITIMER_REAL, 0.0, interval)
        return False


class GitHubClient:
    """Small stdlib GitHub REST client with bounded responses."""

    def __init__(self, token, *, base_url="https://api.github.com", timeout=30, max_bytes=MAX_API_BYTES):
        if not isinstance(token, str) or not token.strip():
            raise GitHubError("GitHub token is missing")
        self._token = token
        self._base_url = base_url.rstrip("/")
        self._timeout = timeout
        self._max_bytes = max_bytes

    def request(self, method, path, *, query=None, payload=None, expected=(200,), timeout=None):
        effective_timeout = self._timeout
        if timeout is not None:
            if (
                isinstance(timeout, bool)
                or not isinstance(timeout, (int, float))
                or timeout <= 0
            ):
                raise GitHubError("GitHub API timeout is invalid")
            effective_timeout = min(self._timeout, timeout)
        url = f"{self._base_url}/{path.lstrip('/')}"
        if query:
            url += "?" + urllib.parse.urlencode(query)
        data = None
        headers = {
            "Authorization": f"Bearer {self._token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "fake-filesystem-for-agents-weekly-monitor",
        }
        if payload is not None:
            data = json.dumps(payload).encode("utf-8")
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with _GitHubWallBound(effective_timeout):
                with urllib.request.urlopen(request, timeout=effective_timeout) as response:
                    status = response.status
                    raw = response.read(self._max_bytes + 1)
        except _GitHubWallTimeout:
            raise GitHubError("GitHub API request timed out") from None
        except urllib.error.HTTPError as exc:
            status = exc.code
            try:
                exc.close()
            except Exception:
                pass
            raise GitHubError(f"GitHub API request failed with HTTP {status}", status=status) from None
        except (OSError, ValueError, urllib.error.URLError):
            raise GitHubError("GitHub API request failed") from None
        if status not in expected:
            raise GitHubError(f"GitHub API request failed with HTTP {status}", status=status)
        if len(raw) > self._max_bytes:
            raise GitHubError("GitHub API response exceeds the allowed size")
        try:
            text = raw.decode("utf-8")
        except UnicodeError:
            raise GitHubError("GitHub API response must be UTF-8 JSON") from None
        try:
            return parse_json_text(text, "GitHub API response")
        except InputError:
            raise GitHubError("GitHub API response is not valid JSON") from None

    def get_json(self, path, query=None, *, timeout=None):
        return self.request("GET", path, query=query, timeout=timeout)

    def post_json(self, path, payload):
        return self.request("POST", path, payload=payload, expected=(200, 201))

    def patch_json(self, path, payload):
        return self.request("PATCH", path, payload=payload, expected=(200,))
