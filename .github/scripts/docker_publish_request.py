"""Validation for trusted Docker publish request metadata."""
from __future__ import annotations

import re
from dataclasses import dataclass

import docker_publish_version as version_helper

CANONICAL_REPOSITORY = "digitalygo/fake-filesystem-for-agents"
CANONICAL_REPOSITORY_ID = 1274268511
REQUEST_WORKFLOW_ID = 337255950
REQUEST_WORKFLOW_NAME = "Docker publish"
REQUEST_WORKFLOW_PATH = ".github/workflows/docker-publish.yml"
DISPLAY_TITLE_MAX_LENGTH = 255
DISPLAY_TITLE_RE = re.compile(
    r"^(?P<event>release|workflow_dispatch) "
    r"(?P<tag>v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
    r"(?:-(?:alpha|beta|dev)\.[1-9][0-9]*)?"
    r"(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?)"
    r"(?: (?P<sha>[0-9a-f]{40}))?\Z"
)
BRANCH_RE = re.compile(r"^[A-Za-z0-9._+/-]{1,200}\Z")
SHA_RE = re.compile(r"^[0-9a-f]{40}\Z")
RUN_ID_RE = re.compile(r"^[1-9][0-9]*\Z")


@dataclass(frozen=True)
class RequestCoordinates:
    event: str
    tag: str
    sha: str | None


def parse_display_title(title: object) -> RequestCoordinates:
    if (
        not isinstance(title, str)
        or not title
        or len(title) > DISPLAY_TITLE_MAX_LENGTH
    ):
        raise ValueError(
            "upstream request display title is missing or exceeds the allowed bound"
        )
    match = DISPLAY_TITLE_RE.fullmatch(title)
    if match is None:
        raise ValueError(
            "upstream request display title is not a canonical release or workflow_dispatch coordinate"
        )
    tag = match.group("tag")
    try:
        version_helper.parse_release_tag(tag)
    except ValueError as exc:
        raise ValueError(f"upstream request display title has invalid release tag: {exc}") from exc
    event = match.group("event")
    sha = match.group("sha")
    if event == "release" and sha is None:
        raise ValueError(
            "release request display title requires the original release commit SHA"
        )
    return RequestCoordinates(event=event, tag=tag, sha=sha)


def _validate_branch(branch: object, event: str, tag: str) -> str:
    if not isinstance(branch, str) or not branch:
        raise ValueError("upstream request branch is missing")
    if event == "release":
        if branch != tag:
            raise ValueError("release request branch does not match the published release tag")
        return branch
    if BRANCH_RE.fullmatch(branch) is None:
        raise ValueError("upstream request branch is malformed")
    if (
        branch.startswith("/")
        or branch.endswith("/")
        or "//" in branch
        or ".." in branch
    ):
        raise ValueError("upstream request branch is malformed")
    return branch


def _allowed_paths(event: str, branch: str) -> set[str]:
    allowed = {
        REQUEST_WORKFLOW_PATH,
        f"{REQUEST_WORKFLOW_PATH}@{branch}",
    }
    if event == "release":
        allowed.add(f"{REQUEST_WORKFLOW_PATH}@refs/tags/{branch}")
    else:
        allowed.add(f"{REQUEST_WORKFLOW_PATH}@refs/heads/{branch}")
    return allowed


def _require_int(value: object, label: str) -> int:
    if type(value) is not int or value < 1:
        raise ValueError(f"{label} is malformed")
    return value


def verify_request_run(
    run: object,
    *,
    expected_run_id: str,
    expected_event: str,
    expected_tag: str,
    expected_event_sha: str,
    expected_upstream_sha: str,
    expected_branch: str,
) -> RequestCoordinates:
    if not isinstance(expected_run_id, str) or RUN_ID_RE.fullmatch(expected_run_id) is None:
        raise ValueError("expected upstream run id is malformed")
    parsed_run_id = int(expected_run_id)
    if expected_event not in {"release", "workflow_dispatch"}:
        raise ValueError("expected upstream request event is invalid")
    if not isinstance(expected_upstream_sha, str) or SHA_RE.fullmatch(expected_upstream_sha) is None:
        raise ValueError("expected upstream head SHA is malformed")
    if not isinstance(expected_event_sha, str):
        raise ValueError("expected display title SHA is malformed")
    if expected_event == "release":
        if expected_event_sha == "":
            raise ValueError("release request requires the original release commit SHA")
        if expected_event_sha != expected_upstream_sha:
            raise ValueError("release request display title SHA does not match upstream head commit")
    elif expected_event_sha and expected_event_sha != expected_upstream_sha:
        raise ValueError("manual request display title SHA does not match upstream head commit")
    try:
        version_helper.parse_release_tag(expected_tag)
    except ValueError as exc:
        raise ValueError(f"expected upstream release tag is invalid: {exc}") from exc
    branch = _validate_branch(expected_branch, expected_event, expected_tag)
    expected_coordinates = RequestCoordinates(
        event=expected_event,
        tag=expected_tag,
        sha=expected_event_sha or None,
    )
    if not isinstance(run, dict):
        raise ValueError("upstream workflow run metadata is not a JSON object")
    if _require_int(run.get("id"), "upstream workflow run id") != parsed_run_id:
        raise ValueError("upstream workflow run metadata id does not match")
    if _require_int(run.get("workflow_id"), "upstream workflow id") != REQUEST_WORKFLOW_ID:
        raise ValueError("upstream workflow run metadata does not belong to the canonical Docker publish workflow")
    if run.get("name") != REQUEST_WORKFLOW_NAME:
        raise ValueError("upstream workflow run metadata has an unexpected workflow name")
    if run.get("status") != "completed":
        raise ValueError("upstream workflow run metadata is not completed")
    if run.get("conclusion") != "success":
        raise ValueError("upstream workflow run metadata is not successful")
    if run.get("event") != expected_event:
        raise ValueError("upstream workflow run metadata event does not match")
    if run.get("head_sha") != expected_upstream_sha:
        raise ValueError("upstream workflow run metadata head SHA does not match")
    if run.get("head_branch") != branch:
        raise ValueError("upstream workflow run metadata head branch does not match")
    if run.get("path") not in _allowed_paths(expected_event, branch):
        raise ValueError("upstream workflow run metadata path does not match")
    coordinates = parse_display_title(run.get("display_title"))
    if coordinates != expected_coordinates:
        raise ValueError("upstream workflow run display title does not match the validated request coordinates")
    for label in ("repository", "head_repository"):
        repository = run.get(label)
        if (
            not isinstance(repository, dict)
            or repository.get("full_name") != CANONICAL_REPOSITORY
            or type(repository.get("id")) is not int
            or repository.get("id") != CANONICAL_REPOSITORY_ID
        ):
            raise ValueError(
                f"upstream workflow run metadata {label} does not belong to the canonical repository"
            )
    return coordinates
