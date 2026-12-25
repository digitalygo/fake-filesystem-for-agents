#!/usr/bin/env python3
"""Allocate and publish canonical v-prefixed releases from Git history."""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import replace
from datetime import datetime, timezone
from pathlib import Path
from typing import Callable

_SCRIPT_DIR = str(Path(__file__).resolve().parent)
if _SCRIPT_DIR not in sys.path:
    sys.path.insert(0, _SCRIPT_DIR)

from release_model import (
    CONVENTIONAL_RE,
    Commit,
    PR_REF_RE,
    PRERELEASE_CHANNELS,
    RELEASE_BRANCHES,
    RELEASE_COMMIT_RE,
    RELEASE_NOTE_TYPES,
    ReleaseError,
    ReleasePlan,
    SKIP_CI_RE,
    SKIP_RELEASE_RE,
    TAG_RE,
    Version,
    advance_past_occupied,
    advance_version,
    build_release_notes,
    occupied_versions,
    parse_commit,
    parse_version,
    plan_release,
)

MAX_COLLISION_ATTEMPTS = 100
MAX_TAG_OBJECT_READS = 4
API_VERSION = "2022-11-28"
REPOSITORY_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
RELEASE_TIMESTAMP_RE = re.compile(
    r"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}"
    r"(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:[0-9]{2})\Z"
)
REVIEWED_LEGACY_STABLE_TAG = "v1.0.0"
REVIEWED_LEGACY_STABLE_COMMIT = (
    "5bc94bfffb1f0ec0d1e467beef15433216ba309b"
)


class GitHubError(ReleaseError):
    """Sanitized GitHub API error."""

    def __init__(self, method: str, path: str, status: int, message: str, payload):
        self.method = method
        self.path = path
        self.status = status
        self.message = message
        self.payload = payload
        super().__init__(f"{method} {path} returned HTTP {status}: {message}")


def _run_git_bytes(repo: Path, *args: str) -> bytes:
    try:
        result = subprocess.run(
            ["git", "-C", str(repo), *args],
            check=True,
            capture_output=True,
        )
    except FileNotFoundError:
        raise ReleaseError("required tool git was not found") from None
    except subprocess.CalledProcessError as error:
        detail = (
            (error.stderr or error.stdout or b"")
            .decode("utf-8", errors="replace")
            .strip()
        )
        raise ReleaseError(f"git {' '.join(args)} failed: {detail}") from None
    return result.stdout


def _run_git(repo: Path, *args: str) -> str:
    output = _run_git_bytes(repo, *args)
    try:
        return output.decode("utf-8")
    except UnicodeDecodeError:
        raise ReleaseError(
            f"git {' '.join(args)} returned invalid UTF-8 output"
        ) from None


def _commit_message(repo: Path, sha: str) -> str:
    message = _run_git(
        repo, "show", "-s", "--encoding=UTF-8", "--format=%B", sha
    )
    return message.rstrip("\r\n")


def git_log(repo: Path, revision: str) -> list[Commit]:
    output = _run_git(
        repo, "log", "-z", "--format=%H", revision
    )
    if not output:
        return []
    if not output.endswith("\x00"):
        raise ReleaseError("unexpected git log record format")
    shas = output[:-1].split("\x00")
    for sha in shas:
        if re.fullmatch(r"[0-9a-f]{40}", sha) is None:
            raise ReleaseError(f"unexpected git commit identifier: {sha!r}")
    commits: list[Commit] = []
    for sha in shas:
        commits.append(parse_commit(sha, _commit_message(repo, sha)))
    return commits


def head_message(repo: Path, sha: str) -> str:
    return _run_git(
        repo, "show", "-s", "--encoding=UTF-8", "--format=%B", sha
    )


def _resolve_tag_commit(repo: Path, tag: str) -> str:
    ref = f"refs/tags/{tag}"
    current = _run_git(repo, "rev-parse", "--verify", ref).strip()
    if re.fullmatch(r"[0-9a-f]{40}", current) is None:
        raise ReleaseError(
            f"unexpected tag object identifier for {tag}: {current!r}"
        )
    reads = 0
    while True:
        object_type = _run_git(repo, "cat-file", "-t", current).strip()
        if object_type == "commit":
            resolved = _run_git(
                repo, "rev-parse", "--verify", f"{ref}^{{commit}}"
            ).strip()
            if (
                re.fullmatch(r"[0-9a-f]{40}", resolved) is None
                or resolved != current
            ):
                raise ReleaseError(
                    f"tag {tag} does not resolve to an exact commit"
                )
            return current
        if object_type != "tag":
            raise ReleaseError(
                f"tag {tag} does not resolve to an exact commit"
            )
        if reads >= MAX_TAG_OBJECT_READS:
            raise ReleaseError(
                f"tag {tag} exceeded bounded tag object resolution"
            )
        reads += 1
        raw = _run_git_bytes(repo, "cat-file", "tag", current)
        header, separator, _message = raw.partition(b"\n\n")
        if not separator or not header:
            raise ReleaseError(f"unexpected tag object format for {tag}")
        first_line = header.split(b"\n", 1)[0]
        match = re.fullmatch(rb"object ([0-9a-f]{40})", first_line)
        if match is None:
            raise ReleaseError(f"unexpected tag object format for {tag}")
        current = match.group(1).decode("ascii")


def reachable_tags(repo: Path, head_sha: str) -> dict[str, str]:
    output = _run_git(
        repo,
        "for-each-ref",
        f"--merged={head_sha}",
        "--format=%(refname)",
        "refs/tags",
    )
    tags: dict[str, str] = {}
    for line in output.splitlines():
        if not line:
            continue
        prefix = "refs/tags/"
        if not line.startswith(prefix):
            raise ReleaseError(f"unexpected git tag record: {line}")
        tag = line[len(prefix):]
        tags[tag] = _resolve_tag_commit(repo, tag)
    return tags


def local_tags(repo: Path) -> list[str]:
    return [line for line in _run_git(repo, "tag", "--list").splitlines() if line]


def commit_distance(repo: Path, base_commit: str, head_sha: str) -> int:
    output = _run_git(repo, "rev-list", "--count", f"{base_commit}..{head_sha}")
    try:
        return int(output.strip())
    except ValueError:
        raise ReleaseError(f"invalid commit distance: {output.strip()}") from None


def is_shallow(repo: Path) -> bool:
    return _run_git(repo, "rev-parse", "--is-shallow-repository").strip() != "false"


def commit_exists(repo: Path, sha: str) -> bool:
    if re.fullmatch(r"[0-9a-f]{40}", sha) is None:
        return False
    try:
        result = subprocess.run(
            ["git", "-C", str(repo), "cat-file", "-e", f"{sha}^{{commit}}"],
            text=True,
            capture_output=True,
        )
    except FileNotFoundError:
        raise ReleaseError("required tool git was not found") from None
    return result.returncode == 0


def is_ancestor_commit(repo: Path, ancestor: str, descendant: str) -> bool:
    try:
        result = subprocess.run(
            [
                "git",
                "-C",
                str(repo),
                "merge-base",
                "--is-ancestor",
                ancestor,
                descendant,
            ],
            text=True,
            capture_output=True,
        )
    except FileNotFoundError:
        raise ReleaseError("required tool git was not found") from None
    if result.returncode == 0:
        return True
    if result.returncode == 1:
        return False
    detail = (result.stderr or result.stdout or "").strip()
    raise ReleaseError(
        f"git merge-base --is-ancestor {ancestor} {descendant} failed: {detail}"
    )


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class GitHubAPI:
    def __init__(
        self,
        repository: str,
        token: str,
        api_url: str = "https://api.github.com",
    ):
        if REPOSITORY_RE.fullmatch(repository) is None:
            raise ReleaseError(
                f"GITHUB_REPOSITORY must be owner/repository: {repository!r}"
            )
        if not token:
            raise ReleaseError(
                "RELEASE_TOKEN repository secret is required for GitHub API "
                "publication; refusing to fall back to GITHUB_TOKEN"
            )
        if not re.match(r"^https?://", api_url):
            raise ReleaseError(f"unsupported GitHub API URL: {api_url!r}")
        self.base = f"{api_url.rstrip('/')}/repos/{repository}"
        self.token = token
        self.opener = urllib.request.build_opener(_NoRedirect())

    def _request(self, method: str, path: str, payload=None, allow_404=False):
        data = None if payload is None else json.dumps(payload).encode("utf-8")
        headers = {
            "Authorization": f"Bearer {self.token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": API_VERSION,
        }
        if data is not None:
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(
            self.base + path, data=data, headers=headers, method=method
        )
        try:
            with self.opener.open(request, timeout=60) as response:
                raw = response.read()
        except urllib.error.HTTPError as error:
            try:
                raw = error.read()
            finally:
                error.close()
            payload_data = _decode_error_payload(raw)
            if error.code == 404 and allow_404:
                return None
            message = _error_message(payload_data, error.reason, error.code)
            raise GitHubError(method, path, error.code, message, payload_data) from None
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            raise ReleaseError(
                f"GitHub API {method} {path} request failed: {error}"
            ) from None
        if not raw:
            return None
        try:
            return json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError):
            raise ReleaseError(
                f"GitHub API {method} {path} returned invalid JSON"
            ) from None

    def releases(self) -> list[dict]:
        releases: list[dict] = []
        for page in range(1, 1001):
            batch = self._request(
                "GET", f"/releases?per_page=100&page={page}"
            )
            if not isinstance(batch, list):
                raise ReleaseError("GitHub API releases response was not a list")
            for item in batch:
                if not isinstance(item, dict):
                    raise ReleaseError(
                        "GitHub API release entry was not an object"
                    )
                releases.append(item)
            if len(batch) < 100:
                return releases
        raise ReleaseError("GitHub API releases pagination exceeded 1000 pages")

    def release_tags(self) -> set[str]:
        return {
            item["tag_name"]
            for item in self.releases()
            if isinstance(item.get("tag_name"), str)
        }

    def get_tag_ref(self, tag: str):
        quoted = urllib.parse.quote(tag, safe="")
        return self._request("GET", f"/git/ref/tags/{quoted}", allow_404=True)

    def get_tag_object(self, sha: str):
        if re.fullmatch(r"[0-9a-fA-F]{40}", sha) is None:
            raise ReleaseError(
                f"GitHub tag object identifier is not an exact commit SHA: {sha!r}"
            )
        quoted = urllib.parse.quote(sha, safe="")
        return self._request("GET", f"/git/tags/{quoted}", allow_404=True)

    def get_branch_ref(self, branch: str):
        quoted = urllib.parse.quote(branch, safe="")
        return self._request(
            "GET", f"/git/ref/heads/{quoted}", allow_404=True
        )

    def get_release_by_tag(self, tag: str):
        quoted = urllib.parse.quote(tag, safe="")
        return self._request("GET", f"/releases/tags/{quoted}", allow_404=True)

    def create_tag(self, tag: str, sha: str):
        return self._request(
            "POST",
            "/git/refs",
            {"ref": f"refs/tags/{tag}", "sha": sha},
        )

    def create_release(
        self, tag: str, sha: str, body: str, prerelease: bool
    ):
        return self._request(
            "POST",
            "/releases",
            {
                "tag_name": tag,
                "target_commitish": sha,
                "name": tag,
                "body": body,
                "draft": False,
                "prerelease": prerelease,
                "make_latest": "false" if prerelease else "true",
            },
        )


def _decode_error_payload(raw: bytes):
    if not raw:
        return None
    try:
        return json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None


def _error_message(payload, reason, status: int) -> str:
    if isinstance(payload, dict) and isinstance(payload.get("message"), str):
        return payload["message"][:500]
    if isinstance(reason, str) and reason:
        return reason[:500]
    return f"HTTP {status}"


def _is_collision_error(error: GitHubError) -> bool:
    if error.status == 409:
        return True
    if error.status != 422:
        return False
    payload = error.payload
    if isinstance(payload, dict):
        errors = payload.get("errors")
        if isinstance(errors, list):
            for item in errors:
                if (
                    isinstance(item, dict)
                    and str(item.get("code", "")).lower() == "already_exists"
                ):
                    return True
        message = str(payload.get("message", "")).lower()
        if "already exists" in message or "already_exists" in message:
            return True
    return False


def _tag_entries(tags: dict[str, str]) -> list[tuple[Version, str, str]]:
    entries: list[tuple[Version, str, str]] = []
    for tag, commit in tags.items():
        version = parse_version(tag)
        if version is not None:
            entries.append((version, tag, commit))
    return entries


def _latest_tag_entry(
    entries: list[tuple[Version, str, str]], channel: str | None
) -> tuple[Version, str, str] | None:
    matching = [
        item for item in entries if item[0].channel == (channel or "")
    ]
    if not matching:
        return None
    if channel is None:
        return max(
            matching,
            key=lambda item: (
                item[0].core,
                item[1].startswith("v"),
                item[1],
            ),
        )
    return max(
        matching,
        key=lambda item: (
            item[0].core,
            item[0].number,
            item[1].startswith("v"),
            item[1],
        ),
    )


def _published_release_state(
    releases: list[dict],
) -> tuple[set[str], set[str], set[str]]:
    published: set[str] = set()
    unpublished: set[str] = set()
    names: set[str] = set()
    for item in releases:
        tag = item.get("tag_name")
        if not isinstance(tag, str) or not tag:
            raise ReleaseError(
                "GitHub API release entry is missing a valid tag_name"
            )
        names.add(tag)
        if item.get("draft") is False and item.get("published_at"):
            published.add(tag)
        else:
            unpublished.add(tag)
    return published, unpublished, names


def _parse_published_at(value, tag: str) -> datetime:
    if (
        not isinstance(value, str)
        or not value
        or value != value.strip()
        or len(value) > 64
    ):
        raise ReleaseError(
            f"GitHub release {tag} published_at is missing or malformed"
        )
    if RELEASE_TIMESTAMP_RE.fullmatch(value) is None:
        raise ReleaseError(
            f"GitHub release {tag} published_at is not a strict ISO 8601 "
            f"timestamp with timezone: {value!r}"
        )
    normalized = value[:-1] + "+00:00" if value.endswith("Z") else value
    try:
        parsed = datetime.fromisoformat(normalized)
    except ValueError:
        raise ReleaseError(
            f"GitHub release {tag} published_at is not a valid ISO 8601 "
            "timestamp"
        ) from None
    return parsed.astimezone(timezone.utc)


def _published_release_order(
    releases: list[dict],
) -> dict[str, tuple[datetime, int]]:
    order: dict[str, tuple[datetime, int]] = {}
    for item in releases:
        tag = item.get("tag_name")
        if not isinstance(tag, str) or not tag:
            continue
        if not (item.get("draft") is False and item.get("published_at")):
            continue
        timestamp = _parse_published_at(item.get("published_at"), tag)
        release_id = item.get("id")
        if type(release_id) is not int or release_id < 1:
            release_id = 0
        key = (timestamp, release_id)
        if tag not in order or key > order[tag]:
            order[tag] = key
    return order


def _exact_commit_sha(value) -> str | None:
    if isinstance(value, str) and re.fullmatch(
        r"[0-9a-fA-F]{40}", value
    ):
        return value.lower()
    return None


def _peel_tag_ref(api: GitHubAPI, tag: str, ref) -> str:
    if not isinstance(ref, dict) or not isinstance(ref.get("object"), dict):
        raise ReleaseError(f"GitHub API tag ref for {tag} was malformed")
    expected_ref = f"refs/tags/{tag}"
    if ref.get("ref") is not None and ref.get("ref") != expected_ref:
        raise ReleaseError(
            f"GitHub API tag ref returned {ref.get('ref')!r} for tag {tag}"
        )
    obj = ref["object"]
    obj_type = obj.get("type")
    commit = _exact_commit_sha(obj.get("sha"))
    if commit is None or obj_type not in ("commit", "tag"):
        raise ReleaseError(
            f"GitHub tag ref for {tag} does not resolve to an exact commit"
        )
    reads = 0
    while obj_type == "tag":
        if reads >= MAX_TAG_OBJECT_READS:
            raise ReleaseError(
                f"GitHub tag ref for {tag} exceeded bounded tag object resolution"
            )
        reads += 1
        tag_object = api.get_tag_object(commit)
        if tag_object is None:
            raise ReleaseError(
                f"GitHub API tag object for {tag} was not found"
            )
        if not isinstance(tag_object, dict):
            raise ReleaseError(f"GitHub API tag object for {tag} was malformed")
        response_sha = _exact_commit_sha(tag_object.get("sha"))
        if response_sha is None:
            raise ReleaseError(f"GitHub API tag object for {tag} was malformed")
        if response_sha != commit:
            raise ReleaseError(
                f"GitHub API tag object for {tag} returned mismatched sha"
            )
        response_tag = tag_object.get("tag")
        if not isinstance(response_tag, str) or not response_tag:
            raise ReleaseError(f"GitHub API tag object for {tag} was malformed")
        if reads == 1 and response_tag != tag:
            raise ReleaseError(
                f"GitHub API tag object for {tag} returned mismatched tag metadata"
            )
        next_object = tag_object.get("object")
        if not isinstance(next_object, dict):
            raise ReleaseError(f"GitHub API tag object for {tag} was malformed")
        next_sha = _exact_commit_sha(next_object.get("sha"))
        next_type = next_object.get("type")
        if next_sha is None:
            raise ReleaseError(f"GitHub API tag object for {tag} was malformed")
        if next_type not in ("commit", "tag"):
            raise ReleaseError(
                f"GitHub tag ref for {tag} does not resolve to an exact commit"
            )
        commit = next_sha
        obj_type = next_type
    return commit


def _published_release_commit(api: GitHubAPI, release: dict) -> str | None:
    tag = release.get("tag_name")
    if not isinstance(tag, str) or not tag:
        raise ReleaseError(
            "GitHub API release entry is missing a valid tag_name"
        )
    direct = _exact_commit_sha(release.get("target_commitish"))
    if direct is not None:
        return direct
    ref = api.get_tag_ref(tag)
    if ref is None:
        raise ReleaseError(f"published release {tag} tag ref was not found")
    return _peel_tag_ref(api, tag, ref)


def _published_same_channel_descendant(
    api: GitHubAPI,
    workspace: Path,
    branch: str,
    head_sha: str,
    releases: list[dict],
) -> tuple[str, str] | None:
    channel = "" if branch == "main" else branch
    for release in releases:
        tag = release.get("tag_name")
        version = parse_version(tag) if isinstance(tag, str) else None
        if version is None or version.channel != channel:
            continue
        if not (
            release.get("draft") is False and release.get("published_at")
        ):
            continue
        commit = _published_release_commit(api, release)
        if commit is None or commit == head_sha:
            continue
        if not commit_exists(workspace, commit):
            continue
        if is_ancestor_commit(workspace, head_sha, commit):
            return tag, commit
    return None


def _authoritative_branch_head(api: GitHubAPI, branch: str) -> str:
    ref = api.get_branch_ref(branch)
    if ref is None:
        raise ReleaseError(
            f"authoritative GitHub branch ref refs/heads/{branch} was not found"
        )
    if not isinstance(ref, dict) or not isinstance(ref.get("object"), dict):
        raise ReleaseError(
            f"GitHub API branch ref for {branch} was malformed"
        )
    expected_ref = f"refs/heads/{branch}"
    if ref.get("ref") is not None and ref.get("ref") != expected_ref:
        raise ReleaseError(
            f"GitHub API branch ref returned {ref.get('ref')!r} for branch {branch}"
        )
    head = _exact_commit_sha(ref["object"].get("sha"))
    if head is None:
        raise ReleaseError(
            f"GitHub API branch ref for {branch} does not resolve to an exact commit"
        )
    return head


def _superseded_branch_message(
    branch: str, head_sha: str, branch_head: str, created_tag: str | None
) -> str:
    if created_tag is not None:
        action = (
            f"release tag {created_tag} was created before the branch moved "
            "and no GitHub release was created for the older commit"
        )
    else:
        action = "no tag or GitHub release was created"
    return (
        f"Skipping stale release request for commit {head_sha}: "
        f"authoritative branch {branch} head is {branch_head}; request is "
        f"superseded and {action}; release publication skipped; the latest "
        f"request for {branch_head} must publish any pending eligible commits"
    )


def _require_current_branch(
    api: GitHubAPI,
    branch: str | None,
    head_sha: str,
    log: Callable[[str], None],
    created_tag: str | None = None,
) -> bool:
    if branch is None:
        return True
    branch_head = _authoritative_branch_head(api, branch)
    if branch_head == head_sha:
        return True
    log(
        _superseded_branch_message(
            branch, head_sha, branch_head, created_tag
        )
    )
    return False


def _superseded_descendant_message(
    branch: str, head_sha: str, tag: str, commit: str
) -> str:
    channel = "stable" if branch == "main" else branch
    return (
        f"Skipping stale release request for commit {head_sha}: request is "
        f"superseded by already-published {channel} release {tag} at "
        f"descendant commit {commit}; release publication skipped; no tag "
        "or GitHub release was created for the older commit"
    )


def _is_reviewed_legacy_stable_baseline(
    entry: tuple[Version, str, str],
) -> bool:
    version, tag, commit = entry
    return (
        version.channel == ""
        and tag == REVIEWED_LEGACY_STABLE_TAG
        and commit == REVIEWED_LEGACY_STABLE_COMMIT
    )


def _baseline_tags(
    tags: dict[str, str],
    entries: list[tuple[Version, str, str]],
    published_tags: set[str],
    unpublished_tags: set[str],
) -> dict[str, str]:
    baseline: dict[str, str] = {}
    for entry in entries:
        version, tag, commit = entry
        if tag in published_tags or (
            tag not in unpublished_tags
            and _is_reviewed_legacy_stable_baseline(entry)
        ):
            baseline[tag] = commit
    return {
        tag: commit
        for tag, commit in tags.items()
        if tag in baseline
    }


def _orphan_candidates(
    branch: str,
    head_sha: str,
    entries: list[tuple[Version, str, str]],
    release_names: set[str],
) -> list[tuple[Version, str, str]]:
    if not entries:
        return []
    expected_channel = "" if branch == "main" else branch
    candidates: list[tuple[Version, str, str]] = []
    considered: set[str] = set()

    def consider(entry: tuple[Version, str, str]) -> None:
        version, tag, commit = entry
        if version.channel != expected_channel:
            return
        if tag in release_names or tag in considered:
            return
        if _is_reviewed_legacy_stable_baseline(entry):
            return
        considered.add(tag)
        candidates.append(entry)

    latest = _latest_tag_entry(
        entries, None if branch == "main" else branch
    )
    if latest is not None:
        consider(latest)
    for entry in entries:
        if entry[2] == head_sha:
            consider(entry)
    return candidates


def _orphan_failure(
    tag: str, commit: str, head_sha: str, detail: str
) -> str:
    return (
        f"tag {tag} at commit {commit} has no published GitHub release and "
        f"cannot be resumed: {detail}; publish a GitHub release for tag {tag} "
        f"at commit {commit} or delete the verified tag-only ref before "
        f"rerunning release for commit {head_sha}"
    )


def _release_matches(
    release, tag: str, head_sha: str, prerelease: bool
) -> bool:
    return (
        isinstance(release, dict)
        and release.get("tag_name") == tag
        and release.get("draft") is False
        and bool(release.get("prerelease")) == prerelease
        and (
            "target_commitish" not in release
            or release.get("target_commitish") == head_sha
        )
        and (
            "name" not in release
            or release.get("name") == tag
        )
        and (
            "published_at" not in release
            or bool(release.get("published_at"))
        )
    )


def _validated_release(
    release, tag: str, head_sha: str, prerelease: bool
):
    if not isinstance(release, dict):
        raise ReleaseError(
            "GitHub API create release response was not an object"
        )
    if "published_at" in release and not release.get("published_at"):
        raise ReleaseError(
            f"GitHub release {tag} was not published"
        )
    if not _release_matches(release, tag, head_sha, prerelease):
        raise ReleaseError(
            f"GitHub API returned an unexpected release for {tag}"
        )
    return release


def _advance_collision(version: Version, log: Callable[[str], None]) -> Version:
    next_version = advance_version(version)
    log(
        f"Release version {version.tag} collides with an existing tag or release; "
        f"advancing to {next_version.tag}"
    )
    return next_version


def _version_occupied(
    api: GitHubAPI, version: Version, occupied: set[str]
) -> bool:
    if str(version) in occupied:
        return True
    if api.get_tag_ref(version.tag) is not None:
        return True
    return api.get_release_by_tag(version.tag) is not None


def _resolve_orphan_plan(
    api: GitHubAPI,
    plan: ReleasePlan,
    orphan_version: Version,
    orphan_tag: str,
    occupied: set[str],
    log: Callable[[str], None],
) -> ReleasePlan:
    version = plan.version
    for _ in range(MAX_COLLISION_ATTEMPTS):
        if version == orphan_version:
            return replace(plan, version=version)
        if version > orphan_version:
            raise ReleaseError(
                f"planned release version is {plan.version.tag} and the "
                f"collision sequence passes {orphan_tag}"
            )
        if not _version_occupied(api, version, occupied):
            raise ReleaseError(
                f"planned release version is {plan.version.tag} and the "
                f"collision sequence does not reach {orphan_tag}"
            )
        version = _advance_collision(version, log)
    raise ReleaseError(
        "release version collision limit exceeded after "
        f"{MAX_COLLISION_ATTEMPTS} attempts"
    )


def publish_release(
    api: GitHubAPI,
    plan: ReleasePlan,
    head_sha: str,
    local_tag_names: list[str],
    repository: str,
    release_date: str,
    log: Callable[[str], None] = print,
    *,
    resume_tag: str | None = None,
    released_tags: set[str] | None = None,
    branch: str | None = None,
):
    release_names = (
        api.release_tags() if released_tags is None else set(released_tags)
    )
    if resume_tag is not None:
        if plan.version.tag != resume_tag:
            raise ReleaseError(
                f"cannot resume tag {resume_tag}: planned release version "
                f"is {plan.version.tag}"
            )
        tag = resume_tag
        existing = api.get_release_by_tag(tag)
        if existing is not None:
            if _release_matches(
                existing, tag, head_sha, plan.version.is_prerelease
            ):
                log(f"Release {tag} already published for {head_sha}")
                return existing
            raise ReleaseError(
                f"cannot resume release {tag} for commit {head_sha}: "
                "existing GitHub release metadata is unexpected"
            )
        ref = api.get_tag_ref(tag)
        if ref is None:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit {head_sha}"
            )
        try:
            tag_commit = _peel_tag_ref(api, tag, ref)
        except ReleaseError as error:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit "
                f"{head_sha}: {error}"
            ) from None
        if tag_commit != head_sha:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit {head_sha}"
            )
        notes = build_release_notes(repository, plan, release_date)
        if not _require_current_branch(api, branch, head_sha, log):
            return None
        try:
            release = api.create_release(
                tag, head_sha, notes, plan.version.is_prerelease
            )
        except GitHubError as error:
            if error.status in (409, 422):
                existing = api.get_release_by_tag(tag)
                if _release_matches(
                    existing, tag, head_sha, plan.version.is_prerelease
                ):
                    log(f"Release {tag} already published for {head_sha}")
                    return existing
                raise ReleaseError(
                    f"failed to resume GitHub release {tag}: "
                    f"{error.message}"
                ) from None
            raise ReleaseError(
                f"failed to resume GitHub release {tag}: {error.message}"
            ) from None
        _validated_release(release, tag, head_sha, plan.version.is_prerelease)
        log(f"Resumed release {tag} for {head_sha}")
        return release
    occupied = occupied_versions(
        set(local_tag_names) | release_names
    )
    version = advance_past_occupied(plan.version, occupied, log)
    for _ in range(MAX_COLLISION_ATTEMPTS):
        tag = version.tag
        if api.get_tag_ref(tag) is not None:
            version = _advance_collision(version, log)
            continue
        if api.get_release_by_tag(tag) is not None:
            version = _advance_collision(version, log)
            continue
        if not _require_current_branch(api, branch, head_sha, log):
            return None
        try:
            api.create_tag(tag, head_sha)
        except GitHubError as error:
            if error.status in (409, 422) and (
                _is_collision_error(error)
                or api.get_tag_ref(tag) is not None
            ):
                version = _advance_collision(version, log)
                continue
            raise ReleaseError(
                f"failed to create release tag {tag}: {error.message}"
            ) from None
        ref = api.get_tag_ref(tag)
        if ref is None:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit {head_sha}"
            )
        try:
            tag_commit = _peel_tag_ref(api, tag, ref)
        except ReleaseError as error:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit "
                f"{head_sha}: {error}"
            ) from None
        if tag_commit != head_sha:
            raise ReleaseError(
                f"release tag {tag} does not point at pushed commit {head_sha}"
            )
        notes = build_release_notes(
            repository, replace(plan, version=version), release_date
        )
        if not _require_current_branch(
            api, branch, head_sha, log, created_tag=tag
        ):
            return None
        try:
            release = api.create_release(
                tag, head_sha, notes, version.is_prerelease
            )
        except GitHubError as error:
            if error.status in (409, 422) and (
                _is_collision_error(error)
                or api.get_release_by_tag(tag) is not None
            ):
                version = _advance_collision(version, log)
                continue
            raise ReleaseError(
                f"failed to create GitHub release {tag}: {error.message}"
            ) from None
        _validated_release(release, tag, head_sha, version.is_prerelease)
        log(f"Created release {tag} for {head_sha}")
        return release
    raise ReleaseError(
        "release version collision limit exceeded after "
        f"{MAX_COLLISION_ATTEMPTS} attempts"
    )


def main(
    environ=None,
    *,
    log: Callable[[str], None] = print,
    today: str | None = None,
):
    env = os.environ if environ is None else environ
    token = (env.get("RELEASE_TOKEN") or "").strip()
    if not token:
        raise ReleaseError(
            "RELEASE_TOKEN repository secret is required for release publication; "
            "refusing to fall back to GITHUB_TOKEN"
        )
    repository = env.get("RELEASE_REPOSITORY", "")
    if REPOSITORY_RE.fullmatch(repository) is None:
        raise ReleaseError(
            f"RELEASE_REPOSITORY must be owner/repository: {repository!r}"
        )
    branch = env.get("RELEASE_BRANCH", "")
    if branch not in RELEASE_BRANCHES:
        raise ReleaseError(
            f"RELEASE_BRANCH has unsupported releasing branch: {branch!r}"
        )
    ref = env.get("RELEASE_REF", "")
    if ref != f"refs/heads/{branch}":
        raise ReleaseError(
            f"RELEASE_REF {ref!r} does not match releasing branch {branch!r}"
        )
    sha = env.get("RELEASE_SHA", "")
    if re.fullmatch(r"[0-9a-fA-F]{40}", sha) is None:
        raise ReleaseError(
            "RELEASE_SHA must identify the exact 40-character release commit"
        )
    sha = sha.lower()
    workspace_value = env.get("RELEASE_WORKSPACE", "")
    if not workspace_value:
        raise ReleaseError(
            "RELEASE_WORKSPACE must identify the repository workspace"
        )
    workspace = Path(workspace_value).resolve()
    if not workspace.is_dir():
        raise ReleaseError(f"repository workspace does not exist: {workspace}")
    if is_shallow(workspace):
        raise ReleaseError(
            "repository checkout is shallow; complete history and tags are required"
        )
    checked_out = _run_git(workspace, "rev-parse", "HEAD").strip()
    if checked_out != sha:
        raise ReleaseError(
            f"checked-out commit {checked_out} does not match RELEASE_SHA {sha}"
        )
    message = head_message(workspace, sha)
    if parse_commit(sha, message).skip_ci:
        log("No release-eligible unreleased commits; no release created")
        return None
    tags = reachable_tags(workspace, sha)
    all_tags = local_tags(workspace)
    entries = _tag_entries(tags)

    def load_commits(revision: str) -> list[Commit]:
        return git_log(workspace, revision)

    def distance(commit: str) -> int:
        return commit_distance(workspace, commit, sha)

    def ancestry(ancestor: str, descendant: str) -> bool:
        return is_ancestor_commit(workspace, ancestor, descendant)

    plan = plan_release(
        branch,
        sha,
        tags,
        message,
        load_commits,
        distance,
        is_ancestor=ancestry,
    )
    single_legacy_stable = (
        len(entries) == 1
        and _is_reviewed_legacy_stable_baseline(entries[0])
        and entries[0][2] != sha
    )
    needs_metadata = plan is not None or (
        bool(entries) and not single_legacy_stable
    )
    if not needs_metadata:
        log("No release-eligible unreleased commits; no release created")
        return None
    api = GitHubAPI(
        repository,
        token,
        env.get("RELEASE_API_URL") or "https://api.github.com",
    )
    if not _require_current_branch(api, branch, sha, log):
        return None
    releases = api.releases()
    published_tags, unpublished_tags, release_names = _published_release_state(
        releases
    )
    publication_order = _published_release_order(releases)
    descendant = _published_same_channel_descendant(
        api, workspace, branch, sha, releases
    )
    if descendant is not None:
        descendant_tag, descendant_commit = descendant
        log(
            _superseded_descendant_message(
                branch, sha, descendant_tag, descendant_commit
            )
        )
        return None
    orphans = _orphan_candidates(branch, sha, entries, release_names)
    baseline_tags = _baseline_tags(
        tags, entries, published_tags, unpublished_tags
    )
    resumable_orphans = [entry for entry in orphans if entry[2] == sha]
    stale_orphans = [entry for entry in orphans if entry[2] != sha]
    counter_tags = dict(tags)
    if len(resumable_orphans) == 1:
        counter_tags.pop(resumable_orphans[0][1], None)
    plan = plan_release(
        branch,
        sha,
        baseline_tags,
        message,
        load_commits,
        distance,
        counter_tags=counter_tags,
        publication_order=publication_order,
        is_ancestor=ancestry,
    )
    expected_channel = "" if branch == "main" else branch
    release_date = today or datetime.now(timezone.utc).date().isoformat()
    for orphan_version, orphan_tag, orphan_commit in stale_orphans:
        blockers: list[str] = []
        if orphan_version.channel != expected_channel:
            blockers.append(
                f"tag channel does not match releasing branch {branch}"
            )
        tag_ref = api.get_tag_ref(orphan_tag)
        if tag_ref is None:
            blockers.append(
                f"GitHub tag ref does not resolve to commit {orphan_commit}"
            )
        else:
            try:
                resolved_commit = _peel_tag_ref(api, orphan_tag, tag_ref)
            except ReleaseError as error:
                blockers.append(
                    f"GitHub tag ref does not resolve to commit "
                    f"{orphan_commit}: {error}"
                )
            else:
                if resolved_commit != orphan_commit:
                    blockers.append(
                        f"GitHub tag ref does not resolve to commit "
                        f"{orphan_commit}"
                    )
        if blockers:
            raise ReleaseError(
                _orphan_failure(
                    orphan_tag,
                    orphan_commit,
                    sha,
                    "; ".join(blockers),
                )
            )
        log(
            f"Tag-only orphan {orphan_tag} at commit {orphan_commit} remains "
            f"unpublished and occupies its version; newer commit {sha} may "
            "release the next version without reassigning it"
        )
    if resumable_orphans:
        if len(resumable_orphans) > 1:
            details = ", ".join(
                f"{tag} at commit {commit}"
                for _, tag, commit in resumable_orphans
            )
            raise ReleaseError(
                "multiple tag-only orphan refs have no published GitHub "
                f"releases: {details}; publish each matching release or "
                "delete the verified tag-only refs before rerunning"
            )
        orphan_version, orphan_tag, orphan_commit = resumable_orphans[0]
        orphan_plan = plan
        blockers = []
        if orphan_version.channel != expected_channel:
            blockers.append(
                f"tag channel does not match releasing branch {branch}"
            )
        if orphan_plan is None:
            blockers.append(
                "no release-eligible commits would produce this tag"
            )
        elif not blockers:
            try:
                orphan_plan = _resolve_orphan_plan(
                    api,
                    orphan_plan,
                    orphan_version,
                    orphan_tag,
                    occupied_versions(set(all_tags) | release_names),
                    log,
                )
            except ReleaseError as error:
                blockers.append(str(error))
        tag_ref = api.get_tag_ref(orphan_tag)
        if tag_ref is None:
            blockers.append(
                f"GitHub tag ref does not resolve to commit {orphan_commit}"
            )
        else:
            try:
                resolved_commit = _peel_tag_ref(api, orphan_tag, tag_ref)
            except ReleaseError as error:
                blockers.append(
                    f"GitHub tag ref does not resolve to commit "
                    f"{orphan_commit}: {error}"
                )
            else:
                if resolved_commit != orphan_commit:
                    blockers.append(
                        f"GitHub tag ref does not resolve to commit "
                        f"{orphan_commit}"
                    )
        if blockers:
            raise ReleaseError(
                _orphan_failure(
                    orphan_tag,
                    orphan_commit,
                    sha,
                    "; ".join(blockers),
                )
            )
        log(f"Resuming orphaned release {orphan_tag} for {orphan_commit}")
        return publish_release(
            api,
            orphan_plan,
            sha,
            all_tags,
            repository,
            release_date,
            log=log,
            resume_tag=orphan_tag,
            released_tags=release_names,
            branch=branch,
        )
    if plan is None:
        log("No release-eligible unreleased commits; no release created")
        return None
    return publish_release(
        api,
        plan,
        sha,
        all_tags,
        repository,
        release_date,
        log=log,
        released_tags=release_names,
        branch=branch,
    )


if __name__ == "__main__":
    try:
        main()
    except ReleaseError as error:
        print(f"::error::{error}", file=sys.stderr)
        sys.exit(1)
