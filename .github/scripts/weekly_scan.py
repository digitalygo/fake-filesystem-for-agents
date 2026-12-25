#!/usr/bin/env python3
"""Scan reviewed release images and evaluate vulnerabilities for weekly monitoring."""

from __future__ import annotations

import base64
import hashlib
import json
import os
import re
import signal
import subprocess
import time
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import quote

import evaluate_trivy
from weekly_common import (
    ALIAS_BY_BRANCH,
    BRANCHES,
    COMPONENTS,
    DEFAULT_SCAN_BUDGET_SECONDS,
    DIGEST_RE,
    IMAGE_BY_COMPONENT,
    MAX_CONFIG_BYTES,
    MAX_MANIFEST_BYTES,
    MAX_RELEASE_PAGE_SIZE,
    MAX_RELEASE_PAGES,
    MAX_RELEASES,
    MAX_REPORT_BYTES,
    PLATFORM,
    REPOSITORY,
    SCAN_BUDGET_EXCEEDED,
    SCAN_INCOMPLETE,
    SHA_RE,
    TRIVY_VERSION,
    GitHubError,
    InputError,
    docker_tag_for_version,
    immutable_tag_for_version,
    parse_json_text,
    parse_release_version,
    parse_timestamp,
    summary_result,
    write_json_file,
)
from weekly_coverage import CoverageError, validate_report_coverage
from weekly_inventory import InventorySource, load_inventory


CRANE_ERROR_LIMIT = 4096
GITHUB_REQUEST_TIMEOUT_SECONDS = 30
CRANE_MANIFEST_URL_RE = re.compile(
    r"https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/v2/"
    r"[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*"
    r"(?:/[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*)*"
    r"/manifests/[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}"
)
CRANE_MANIFEST_NOT_FOUND_RE = re.compile(
    r"^(?:Error: )?(?:(?:GET )?(?P<url>https?://\S+/manifests/[^\s:]+): )?"
    r"MANIFEST_UNKNOWN: manifest unknown(?:; map\[Tag:(?P<map_tag>[^\]\r\n]+)\])?\Z"
)
CRANE_HEAD_GET_MANIFEST_NOT_FOUND_RE = re.compile(
    r"^(?P<timestamp>[0-9]{4}/[0-9]{2}/[0-9]{2} "
    r"[0-9]{2}:[0-9]{2}:[0-9]{2}) "
    r"HEAD request failed, falling back on GET: HEAD "
    r"(?P<head_url>https://\S+): unexpected status code 404 Not Found "
    r"\(HEAD responses have no body, use GET for details\)\n"
    r"Error: GET (?P<get_url>https://\S+): "
    r"MANIFEST_UNKNOWN: manifest unknown\Z"
)


class LegError(Exception):
    def __init__(self, stage: str, error: str):
        self.stage = stage
        self.error = error
        super().__init__(f"{stage}: {error}")


class ScanDeadline:
    def __init__(self, clock, budget_seconds):
        self._clock = clock
        self._deadline = clock() + max(0.0, float(budget_seconds))

    def remaining(self):
        remaining = self._deadline - self._clock()
        return remaining if remaining > 0.0 else 0.0

    def expired(self):
        return self.remaining() <= 0.0

    def check(self, stage):
        if self.expired():
            raise LegError(stage, SCAN_BUDGET_EXCEEDED)

    def timeout(self, limit, stage):
        remaining = self.remaining()
        if remaining <= 0.0:
            raise LegError(stage, SCAN_BUDGET_EXCEEDED)
        return min(float(limit), remaining)


def resolve_scan_budget_seconds(environ=None, wall_clock=None):
    environ = os.environ if environ is None else environ
    raw = environ.get("WEEKLY_SCAN_DEADLINE_EPOCH")
    if raw is None or raw == "":
        return float(DEFAULT_SCAN_BUDGET_SECONDS)
    if not isinstance(raw, str) or re.fullmatch(r"[0-9]{1,12}", raw) is None:
        return 0.0
    wall_clock = time.time if wall_clock is None else wall_clock
    remaining = int(raw) - wall_clock()
    if remaining <= 0:
        return 0.0
    return min(float(DEFAULT_SCAN_BUDGET_SECONDS), float(remaining))


@dataclass(frozen=True)
class PublishedRelease:
    tag: str
    version: str
    branch: str
    source_sha: str | None
    target_commitish: str
    published_at: datetime
    release_id: int | None
    precedence: tuple[object, ...]


class CommandFailure(Exception):
    pass


class SubprocessRunner:
    """Run a local CLI with captured output and no ambient shell interpretation."""

    def _terminate(self, process):
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except OSError:
            pass
        try:
            process.kill()
        except OSError:
            pass
        try:
            process.communicate(timeout=1)
        except (subprocess.SubprocessError, OSError):
            pass
        deadline = time.monotonic() + 0.5
        while time.monotonic() < deadline:
            try:
                os.killpg(process.pid, 0)
            except OSError:
                break
            time.sleep(0.01)

    def __call__(self, args, *, cwd, env, timeout):
        process = None
        try:
            process = subprocess.Popen(
                args,
                cwd=str(cwd),
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                start_new_session=True,
            )
            stdout, stderr = process.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            if process is not None:
                self._terminate(process)
            raise CommandFailure() from None
        except (OSError, subprocess.SubprocessError, ValueError):
            if process is not None:
                self._terminate(process)
            raise CommandFailure() from None
        return subprocess.CompletedProcess(args, process.returncode, stdout, stderr)


def _clean_env(home, tmp=None, *, extra=None):
    env = {
        "HOME": str(home),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
        "NO_COLOR": "1",
        "PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
    }
    if tmp is not None:
        env["TMPDIR"] = str(tmp)
    if extra:
        env.update(extra)
    return env


def _private_dir(path: Path):
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    try:
        path.chmod(0o700)
    except OSError:
        raise LegError("config", "scratch-unavailable") from None


def _base_leg(source: InventorySource, component: str):
    return {
        "source_id": source.id,
        "source_kind": source.kind,
        "release_tag": source.release_tag,
        "version": source.version,
        "source_sha": source.source_sha,
        "artifact": f"{source.branch}/{component}/linux-amd64",
        "component": component,
        "image": IMAGE_BY_COMPONENT[component],
        "digest": None,
        "subject": None,
        "outcome": "operational",
        "stage": None,
        "error": None,
        "finding_count": None,
        "actionable_count": None,
    }


def _failed_leg(source: InventorySource, component: str, stage: str, error: str):
    leg = _base_leg(source, component)
    leg["stage"] = stage
    leg["error"] = error
    return leg


def _reviewed_expected_digests(source: InventorySource):
    expected = source.expected_digests
    if not isinstance(expected, dict) or set(expected) != set(COMPONENTS):
        raise LegError("tag-coherence", "expected-digest-invalid")
    validated = {}
    for component in COMPONENTS:
        digest = expected[component]
        if not isinstance(digest, str) or DIGEST_RE.fullmatch(digest) is None:
            raise LegError("tag-coherence", "expected-digest-invalid")
        validated[component] = digest
    return validated


def _emit_leg(leg):
    values = [
        "Weekly vulnerability",
        f"branch={leg['artifact'].split('/', 1)[0]}",
        f"source={leg['source_id']}",
        f"artifact={leg['component']}/linux-amd64",
        f"version={leg['version']}",
        f"digest={leg['digest'] or 'unresolved'}",
        f"outcome={leg['outcome']}",
    ]
    if leg["outcome"] == "operational":
        values.extend([f"stage={leg['stage']}", f"error={leg['error']}"])
    else:
        values.extend(
            [
                f"findings={leg['finding_count']}",
                f"actionable={leg['actionable_count']}",
            ]
        )
    print(" ".join(values))


def _emit_branch_error(branch, error):
    print(f"Weekly vulnerability branch={branch} outcome=operational error={error}")


def _github_get_json(github, path, *, query=None, deadline=None, stage):
    timeout = (
        deadline.timeout(GITHUB_REQUEST_TIMEOUT_SECONDS, stage)
        if deadline is not None
        else None
    )
    if timeout is None:
        return github.get_json(path, query=query)
    return github.get_json(path, query=query, timeout=timeout)


def _github_leg_error(deadline, stage, error):
    if deadline is not None and deadline.expired():
        return LegError(stage, SCAN_BUDGET_EXCEEDED)
    return LegError(stage, error)


def _verify_release(github, repository, source, branch, *, deadline=None):
    if github is None:
        raise LegError("release", "github-client-unavailable")
    release_tag = source.release_tag
    try:
        release = _github_get_json(
            github,
            f"repos/{repository}/releases/tags/{quote(release_tag, safe='')}",
            deadline=deadline,
            stage="release",
        )
    except GitHubError:
        raise _github_leg_error(deadline, "release", "release-verification-failed") from None
    if not isinstance(release, dict):
        raise LegError("release", "release-verification-failed")
    try:
        if release.get("tag_name") != release_tag:
            raise LegError("release", "release-tag-mismatch")
        if release.get("draft") is not False:
            raise LegError("release", "release-not-published")
        expected_prerelease = branch != "main"
        if type(release.get("prerelease")) is not bool or release["prerelease"] != expected_prerelease:
            raise LegError("release", "release-channel-mismatch")
        if release.get("target_commitish") not in (branch, source.source_sha):
            raise LegError("release", "release-branch-mismatch")
        parse_timestamp(release.get("published_at"), "release published_at")
    except InputError:
        raise LegError("release", "release-verification-failed") from None
    try:
        reference = _github_get_json(
            github,
            f"repos/{repository}/git/ref/tags/{quote(release_tag, safe='')}",
            deadline=deadline,
            stage="release",
        )
    except GitHubError:
        raise _github_leg_error(deadline, "release", "release-tag-resolution-failed") from None
    if not isinstance(reference, dict) or reference.get("ref") != f"refs/tags/{release_tag}":
        raise LegError("release", "release-tag-resolution-failed")
    target = reference.get("object")
    for _ in range(5):
        if not isinstance(target, dict):
            raise LegError("release", "release-tag-resolution-failed")
        object_type = target.get("type")
        sha = target.get("sha")
        if not isinstance(sha, str) or not SHA_RE.fullmatch(sha):
            raise LegError("release", "release-tag-resolution-failed")
        if object_type == "commit":
            if sha != source.source_sha:
                raise LegError("release", "source-revision-mismatch")
            return
        if object_type != "tag":
            raise LegError("release", "release-tag-resolution-failed")
        try:
            tag_object = _github_get_json(
                github,
                f"repos/{repository}/git/tags/{sha}",
                deadline=deadline,
                stage="release",
            )
        except GitHubError:
            raise _github_leg_error(deadline, "release", "release-tag-resolution-failed") from None
        if not isinstance(tag_object, dict):
            raise LegError("release", "release-tag-resolution-failed")
        target = tag_object.get("object")
    raise LegError("release", "release-tag-resolution-failed")


def _crane_manifest_url(image, tag):
    if (
        not isinstance(image, str)
        or not isinstance(tag, str)
        or len(image) > 2048
        or len(tag) > 128
    ):
        return None
    registry, separator, repository = image.partition("/")
    if not separator:
        return None
    url = f"https://{registry}/v2/{repository}/manifests/{tag}"
    if CRANE_MANIFEST_URL_RE.fullmatch(url) is None:
        return None
    return url


def _crane_probe_manifest_not_found(result, image=None, tag=None):
    returncode = getattr(result, "returncode", None)
    if type(returncode) is not int or returncode != 1:
        return False
    stdout = getattr(result, "stdout", b"")
    stderr = getattr(result, "stderr", b"")
    if (
        not isinstance(stdout, (bytes, bytearray))
        or not isinstance(stderr, (bytes, bytearray))
        or stdout
        or not stderr
        or len(stderr) > CRANE_ERROR_LIMIT
    ):
        return False
    has_coordinate = image is not None or tag is not None
    expected_url = _crane_manifest_url(image, tag) if has_coordinate else None
    if has_coordinate and expected_url is None:
        return False
    try:
        text = bytes(stderr).decode("utf-8")
    except UnicodeError:
        return False
    if text.endswith("\n"):
        text = text[:-1]
    if not text or "\r" in text:
        return False
    head_get = CRANE_HEAD_GET_MANIFEST_NOT_FOUND_RE.fullmatch(text)
    if head_get is not None:
        try:
            datetime.strptime(head_get.group("timestamp"), "%Y/%m/%d %H:%M:%S")
        except ValueError:
            return False
        head_url = head_get.group("head_url")
        get_url = head_get.group("get_url")
        if (
            head_url != get_url
            or CRANE_MANIFEST_URL_RE.fullmatch(get_url) is None
            or (expected_url is not None and get_url != expected_url)
        ):
            return False
        return True
    legacy = CRANE_MANIFEST_NOT_FOUND_RE.fullmatch(text)
    if legacy is None:
        return False
    if expected_url is not None:
        url = legacy.group("url")
        map_tag = legacy.group("map_tag")
        if url is None:
            return False
        if url != expected_url:
            return False
        if map_tag is not None and map_tag != tag:
            return False
    return True


def _run_checked(runner, args, *, cwd, env, timeout, stage, error, deadline=None):
    if deadline is not None:
        timeout = deadline.timeout(timeout, stage)
    try:
        result = runner(args, cwd=cwd, env=env, timeout=timeout)
    except (CommandFailure, OSError, subprocess.SubprocessError, ValueError):
        if deadline is not None and deadline.expired():
            raise LegError(stage, SCAN_BUDGET_EXCEEDED) from None
        raise LegError(stage, error) from None
    if getattr(result, "returncode", None) != 0:
        if deadline is not None and deadline.expired():
            raise LegError(stage, SCAN_BUDGET_EXCEEDED)
        raise LegError(stage, error)
    return result


def _release_version_from_tag(tag):
    if not isinstance(tag, str) or not tag.startswith("v") or tag.startswith("vv"):
        raise LegError("release-metadata", "release-metadata-invalid")
    version = tag[1:]
    try:
        parsed = parse_release_version(version)
    except InputError:
        raise LegError("release-metadata", "release-metadata-invalid") from None
    if parsed.raw != version or f"v{parsed.raw}" != tag:
        raise LegError("release-metadata", "release-metadata-invalid")
    return version, parsed


def _parse_release_metadata(item, seen_ids, seen_tags):
    if not isinstance(item, dict):
        raise LegError("release-metadata", "release-metadata-invalid")
    tag = item.get("tag_name")
    if not isinstance(tag, str) or not tag or tag != tag.strip() or len(tag) > 256:
        raise LegError("release-metadata", "release-metadata-invalid")
    release_id = item.get("id")
    if release_id is not None:
        if type(release_id) is not int or release_id < 1 or release_id in seen_ids:
            raise LegError("release-metadata", "release-metadata-invalid")
        seen_ids.add(release_id)
    draft = item.get("draft", False)
    if type(draft) is not bool:
        raise LegError("release-metadata", "release-metadata-invalid")
    prerelease = item.get("prerelease")
    if prerelease is not None and type(prerelease) is not bool:
        raise LegError("release-metadata", "release-metadata-invalid")
    if draft:
        return None
    version, parsed = _release_version_from_tag(tag)
    branch = parsed.branch
    if branch is None or branch not in BRANCHES:
        raise LegError("release-metadata", "release-metadata-invalid")
    expected_prerelease = branch != "main"
    if prerelease is not None and prerelease != expected_prerelease:
        raise LegError("release-metadata", "release-metadata-invalid")
    try:
        published_at = parse_timestamp(item.get("published_at"), "release published_at")
    except InputError:
        raise LegError("release-metadata", "release-metadata-invalid") from None
    target = item.get("target_commitish")
    if (
        not isinstance(target, str)
        or not target
        or target != target.strip()
        or len(target) > 255
        or any(character.isspace() or ord(character) < 32 for character in target)
    ):
        raise LegError("release-metadata", "release-metadata-invalid")
    if tag in seen_tags:
        raise LegError("release-metadata", "release-metadata-invalid")
    seen_tags.add(tag)
    source_sha = target if SHA_RE.fullmatch(target) is not None else None
    return PublishedRelease(
        tag=tag,
        version=version,
        branch=branch,
        source_sha=source_sha,
        target_commitish=target,
        published_at=published_at,
        release_id=release_id,
        precedence=parsed.precedence_key(),
    )


def _load_published_releases(github, repository, *, deadline=None):
    if github is None:
        raise LegError("release-metadata", "github-client-unavailable")
    releases = []
    seen_ids = set()
    seen_tags = set()
    total = 0
    page = 1
    while True:
        try:
            batch = _github_get_json(
                github,
                f"repos/{repository}/releases",
                query={"per_page": MAX_RELEASE_PAGE_SIZE, "page": page},
                deadline=deadline,
                stage="release-metadata",
            )
        except (GitHubError, TimeoutError, OSError):
            raise _github_leg_error(deadline, "release-metadata", "release-metadata-unavailable") from None
        if not isinstance(batch, list) or len(batch) > MAX_RELEASE_PAGE_SIZE:
            raise LegError("release-metadata", "release-metadata-invalid")
        if page > MAX_RELEASE_PAGES:
            if batch:
                raise LegError("release-metadata", "release-metadata-exceeds-bound")
            return tuple(releases)
        total += len(batch)
        if total > MAX_RELEASES:
            raise LegError("release-metadata", "release-metadata-exceeds-bound")
        for item in batch:
            if deadline is not None:
                deadline.check("release-metadata")
            release = _parse_release_metadata(item, seen_ids, seen_tags)
            if release is not None:
                releases.append(release)
        if len(batch) < MAX_RELEASE_PAGE_SIZE:
            return tuple(releases)
        page += 1


def _resolve_release_source_sha(github, repository, release, *, deadline=None):
    try:
        reference = _github_get_json(
            github,
            f"repos/{repository}/git/ref/tags/{quote(release.tag, safe='')}",
            deadline=deadline,
            stage="release-metadata",
        )
    except (GitHubError, TimeoutError, OSError):
        raise _github_leg_error(deadline, "release-metadata", "release-tag-resolution-failed") from None
    if not isinstance(reference, dict) or reference.get("ref") != f"refs/tags/{release.tag}":
        raise LegError("release-metadata", "release-tag-resolution-failed")
    target = reference.get("object")
    for _ in range(5):
        if not isinstance(target, dict):
            raise LegError("release-metadata", "release-tag-resolution-failed")
        object_type = target.get("type")
        sha = target.get("sha")
        if not isinstance(sha, str) or SHA_RE.fullmatch(sha) is None:
            raise LegError("release-metadata", "release-tag-resolution-failed")
        if object_type == "commit":
            if release.source_sha is not None and sha != release.source_sha:
                raise LegError("release-metadata", "source-revision-mismatch")
            return sha
        if object_type != "tag":
            raise LegError("release-metadata", "release-tag-resolution-failed")
        try:
            tag_object = _github_get_json(
                github,
                f"repos/{repository}/git/tags/{sha}",
                deadline=deadline,
                stage="release-metadata",
            )
        except (GitHubError, TimeoutError, OSError):
            raise _github_leg_error(deadline, "release-metadata", "release-tag-resolution-failed") from None
        if not isinstance(tag_object, dict):
            raise LegError("release-metadata", "release-tag-resolution-failed")
        target = tag_object.get("object")
    raise LegError("release-metadata", "release-tag-resolution-failed")


class Scanner:
    def __init__(
        self,
        *,
        repository,
        trusted_branch,
        scanned_commit,
        inventory_path,
        register_path,
        scratch,
        crane_bin="crane",
        trivy_bin="trivy",
        github=None,
        runner=None,
        token="",
        actor="",
        now=None,
        summary_path=None,
        clock=None,
        scan_budget_seconds=None,
    ):
        self.repository = repository
        self.trusted_branch = trusted_branch
        self.scanned_commit = scanned_commit
        self.inventory_path = Path(inventory_path)
        self.register_path = Path(register_path)
        self.scratch = Path(scratch)
        self.crane_bin = crane_bin
        self.trivy_bin = trivy_bin
        self.github = github
        self.runner = runner or SubprocessRunner()
        self.token = token
        self.actor = actor
        self.now = now or (lambda: datetime.now(timezone.utc))
        self.summary_path = Path(summary_path) if summary_path else self.scratch / "summary.json"
        self.clock = clock or time.monotonic
        self.scan_budget_seconds = scan_budget_seconds
        self._deadline = None

    def _validate_context(self):
        if self.repository != REPOSITORY:
            raise InputError("unexpected repository")
        if self.trusted_branch not in BRANCHES or self.trusted_branch != "alpha":
            raise InputError("unexpected trusted branch")
        if not isinstance(self.scanned_commit, str) or not SHA_RE.fullmatch(self.scanned_commit):
            raise InputError("scanned commit is invalid")

    def _configure_directories(self):
        try:
            if self.scratch.is_symlink():
                raise OSError("scratch is a symlink")
            for path in (
                self.scratch,
                self.scratch / "reports",
                self.scratch / "work",
                self.scratch / "cache",
                self.scratch / "docker",
                self.scratch / "home",
            ):
                _private_dir(path)
        except (OSError, LegError) as exc:
            if isinstance(exc, LegError):
                raise
            raise LegError("config", "scratch-unavailable") from None
        auth = base64.b64encode(f"{self.actor}:{self.token}".encode("utf-8")).decode("ascii")
        config_path = self.scratch / "docker" / "config.json"
        try:
            fd = os.open(
                config_path,
                os.O_WRONLY | os.O_CREAT | os.O_TRUNC,
                0o600,
            )
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                handle.write(json.dumps({"auths": {"ghcr.io": {"auth": auth}}}))
            os.chmod(config_path, 0o600)
        except OSError:
            raise LegError("config", "registry-auth-unavailable") from None
        return config_path

    def _crane_env(self):
        return _clean_env(
            self.scratch / "home",
            extra={"DOCKER_CONFIG": str(self.scratch / "docker")},
        )

    def _trivy_env(self, work_home, work_tmp, *, include_credentials):
        extra = {"TRIVY_CACHE_DIR": str(self.scratch / "cache")}
        if include_credentials:
            extra["TRIVY_USERNAME"] = self.actor
            extra["TRIVY_PASSWORD"] = self.token
        return _clean_env(work_home, work_tmp, extra=extra)

    def _crane(self, args, *, stage, error):
        return _run_checked(
            self.runner,
            [self.crane_bin, *args],
            cwd=self.scratch / "work",
            env=self._crane_env(),
            timeout=120,
            stage=stage,
            error=error,
            deadline=self._deadline,
        )

    def _tag_digest(self, image, tag):
        result = self._crane(
            ["digest", f"{image}:{tag}"],
            stage="tag-resolution",
            error="registry-digest-failed",
        )
        raw = getattr(result, "stdout", b"")
        if not isinstance(raw, (bytes, bytearray)) or len(raw) > 256:
            raise LegError("tag-resolution", "registry-digest-invalid")
        try:
            digest = bytes(raw).decode("ascii").strip()
        except UnicodeError:
            raise LegError("tag-resolution", "registry-digest-invalid") from None
        if not DIGEST_RE.fullmatch(digest):
            raise LegError("tag-resolution", "registry-digest-invalid")
        return digest

    def _verify_manifest(self, subject, digest):
        result = self._crane(
            ["manifest", subject],
            stage="manifest",
            error="manifest-resolution-failed",
        )
        raw = getattr(result, "stdout", b"")
        if not isinstance(raw, (bytes, bytearray)) or not raw or len(raw) > MAX_MANIFEST_BYTES:
            raise LegError("manifest", "manifest-invalid")
        if "sha256:" + hashlib.sha256(bytes(raw)).hexdigest() != digest:
            raise LegError("manifest", "manifest-digest-mismatch")
        try:
            manifest = parse_json_text(bytes(raw).decode("utf-8"), "manifest")
        except (UnicodeError, InputError):
            raise LegError("manifest", "manifest-invalid") from None
        if not isinstance(manifest, dict):
            raise LegError("manifest", "manifest-invalid")
        if (
            type(manifest.get("schemaVersion")) is not int
            or manifest.get("schemaVersion") != 2
            or manifest.get("mediaType")
            not in {
                "application/vnd.oci.image.manifest.v1+json",
                "application/vnd.docker.distribution.manifest.v2+json",
            }
            or "manifests" in manifest
            or "artifactType" in manifest
        ):
            raise LegError("manifest", "manifest-invalid")
        config = manifest.get("config")
        if not isinstance(config, dict):
            raise LegError("manifest", "manifest-invalid")
        config_digest = config.get("digest")
        if (
            not isinstance(config_digest, str)
            or not DIGEST_RE.fullmatch(config_digest)
            or config.get("mediaType")
            not in {
                "application/vnd.oci.image.config.v1+json",
                "application/vnd.docker.container.image.v1+json",
            }
        ):
            raise LegError("manifest", "manifest-invalid")
        layers = manifest.get("layers")
        if not isinstance(layers, list) or not layers or len(layers) > 256:
            raise LegError("manifest", "manifest-invalid")
        for layer in layers:
            if (
                not isinstance(layer, dict)
                or not isinstance(layer.get("digest"), str)
                or not DIGEST_RE.fullmatch(layer["digest"])
                or not isinstance(layer.get("mediaType"), str)
                or not layer["mediaType"]
            ):
                raise LegError("manifest", "manifest-invalid")
        return config_digest

    def _verify_config(
        self,
        subject,
        config_digest,
        expected_version,
        *,
        allow_missing_version,
        digest_pinned,
    ):
        result = self._crane(
            ["config", subject],
            stage="platform",
            error="config-resolution-failed",
        )
        raw = getattr(result, "stdout", b"")
        if not isinstance(raw, (bytes, bytearray)) or not raw or len(raw) > MAX_CONFIG_BYTES:
            raise LegError("platform", "config-invalid")
        if "sha256:" + hashlib.sha256(bytes(raw)).hexdigest() != config_digest:
            raise LegError("platform", "config-digest-mismatch")
        try:
            config = parse_json_text(bytes(raw).decode("utf-8"), "config")
        except (UnicodeError, InputError):
            raise LegError("platform", "config-invalid") from None
        if not isinstance(config, dict):
            raise LegError("platform", "config-invalid")
        if config.get("os") != "linux" or config.get("architecture") != "amd64":
            raise LegError("platform", "image-platform-mismatch")
        if config.get("variant") not in (None, ""):
            raise LegError("platform", "image-platform-mismatch")
        image_config = config.get("config")
        environment = image_config.get("Env") if isinstance(image_config, dict) else None
        if not isinstance(environment, list) or any(not isinstance(entry, str) for entry in environment):
            raise LegError("platform", "image-version-mismatch")
        version_entries = [
            entry
            for entry in environment
            if entry == "DIGITALYGO_CONTAINER_VERSION"
            or entry.startswith("DIGITALYGO_CONTAINER_VERSION=")
        ]
        expected_entry = f"DIGITALYGO_CONTAINER_VERSION={expected_version}"
        if version_entries:
            if version_entries != [expected_entry]:
                raise LegError("platform", "image-version-mismatch")
        elif not (allow_missing_version and digest_pinned):
            raise LegError("platform", "image-version-mismatch")
        return config_digest

    def _validate_scanner_database(self, work_home, work_tmp):
        env = self._trivy_env(work_home, work_tmp, include_credentials=False)
        result = _run_checked(
            self.runner,
            [
                self.trivy_bin,
                "version",
                "--format",
                "json",
                "--cache-dir",
                str(self.scratch / "cache"),
            ],
            cwd=work_home,
            env=env,
            timeout=60,
            stage="scanner-db",
            error="scanner-db-unavailable",
            deadline=self._deadline,
        )
        raw = getattr(result, "stdout", b"")
        if not isinstance(raw, (bytes, bytearray)) or not raw or len(raw) > 262144:
            raise LegError("scanner-db", "scanner-db-invalid")
        try:
            scanner = parse_json_text(bytes(raw).decode("utf-8"), "scanner version")
        except (UnicodeError, InputError):
            raise LegError("scanner-db", "scanner-db-invalid") from None
        if not isinstance(scanner, dict) or scanner.get("Version") != TRIVY_VERSION:
            raise LegError("scanner-db", "scanner-version-mismatch")
        database = scanner.get("VulnerabilityDB")
        if not isinstance(database, dict) or database.get("Version") != 2:
            raise LegError("scanner-db", "scanner-db-invalid")
        try:
            updated = parse_timestamp(database.get("UpdatedAt"), "database UpdatedAt")
            next_update = parse_timestamp(database.get("NextUpdate"), "database NextUpdate")
        except InputError:
            raise LegError("scanner-db", "scanner-db-invalid") from None
        now = self.now()
        if not isinstance(now, datetime) or now.tzinfo is None:
            raise LegError("scanner-db", "scanner-db-invalid")
        now = now.astimezone(timezone.utc)
        if not (updated <= now < next_update):
            raise LegError("scanner-db", "scanner-db-stale")

    def _scan_report(self, *, leg, source, component, work_home, work_tmp, config_digest):
        workdir = work_home.parent
        clean_config = workdir / "trivy.yaml"
        try:
            clean_config.write_text("{}\n", encoding="utf-8")
        except OSError:
            raise LegError("scan", "scanner-config-unavailable") from None
        report_index = len(list((self.scratch / "reports").glob("*.json")))
        report_path = self.scratch / "reports" / f"{source.branch}-{source.id}-{component}-{report_index}.json"
        try:
            report_path.unlink(missing_ok=True)
        except OSError:
            raise LegError("scan", "report-path-unavailable") from None
        env = self._trivy_env(work_home, work_tmp, include_credentials=True)
        args = [
            self.trivy_bin,
            "image",
            "--config",
            str(clean_config),
            "--cache-dir",
            str(self.scratch / "cache"),
            "--image-src",
            "remote",
            "--platform",
            PLATFORM,
            "--ignorefile",
            "",
            "--scanners",
            "vuln",
            "--pkg-types",
            "os,library",
            "--list-all-pkgs",
            "--severity",
            "UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL",
            "--ignore-unfixed=false",
            "--exit-code",
            "0",
            "--no-progress",
            "--disable-telemetry",
            "--skip-version-check",
            "--format",
            "json",
            "--output",
            str(report_path),
            leg["subject"],
        ]
        _run_checked(
            self.runner,
            args,
            cwd=workdir,
            env=env,
            timeout=600,
            stage="scan",
            error="scan-failed",
            deadline=self._deadline,
        )
        try:
            if report_path.is_symlink() or not report_path.is_file():
                raise LegError("report-format", "report-missing")
            size = report_path.stat().st_size
            if size <= 0:
                raise LegError("report-format", "report-missing")
            if size > MAX_REPORT_BYTES:
                raise LegError("report-format", "report-too-large")
            raw = report_path.read_bytes()
        except OSError:
            raise LegError("report-format", "report-missing") from None
        try:
            report = parse_json_text(raw.decode("utf-8"), "Trivy report")
        except (UnicodeError, InputError):
            raise LegError("report-format", "report-invalid") from None
        self._validate_scanner_database(work_home, work_tmp)
        try:
            validate_report_coverage(
                report,
                component=component,
                artifact=leg["artifact"],
                image=leg["image"],
                subject=leg["subject"],
                digest=leg["digest"],
                config_digest=config_digest,
            )
        except (CoverageError, InputError):
            raise LegError("coverage", "coverage-incomplete") from None
        return report

    def _scan_component(self, *, branch, source, component, register):
        leg = _base_leg(source, component)
        try:
            self._deadline.check("deadline")
            expected_digests = _reviewed_expected_digests(source)
            image = leg["image"]
            tags = []
            for tag in (source.alias_tag, source.version_tag, source.immutable_tag):
                if tag is not None and tag not in tags:
                    tags.append(tag)
            digests = {self._tag_digest(image, tag) for tag in tags}
            if len(digests) != 1:
                raise LegError("tag-coherence", "tag-digests-disagree")
            digest = digests.pop()
            if digest != expected_digests[component]:
                raise LegError("tag-coherence", "expected-digest-mismatch")
            leg["digest"] = digest
            leg["subject"] = f"{image}@{digest}"
            config_digest = self._verify_manifest(leg["subject"], digest)
            self._verify_config(
                leg["subject"],
                config_digest,
                source.version,
                allow_missing_version=source.legacy_missing_container_version,
                digest_pinned=True,
            )
            leg_dir = self.scratch / "work" / f"{branch}-{source.id}-{component}"
            try:
                _private_dir(leg_dir / "home")
                _private_dir(leg_dir / "tmp")
            except (OSError, LegError) as exc:
                raise LegError("config", "scan-workdir-unavailable") from None
            work_home = leg_dir / "home"
            work_tmp = leg_dir / "tmp"
            report = self._scan_report(
                leg=leg,
                source=source,
                component=component,
                work_home=work_home,
                work_tmp=work_tmp,
                config_digest=config_digest,
            )
            try:
                findings = evaluate_trivy.evaluate(
                    report,
                    register,
                    leg["artifact"],
                    leg["subject"],
                    leg["subject"],
                    self.now().astimezone(timezone.utc).date(),
                )
            except Exception:
                raise LegError("evaluation", "evaluation-failed") from None
            actionable = sum(1 for finding in findings if finding["attention"])
            leg["finding_count"] = len(findings)
            leg["actionable_count"] = actionable
            leg["outcome"] = "actionable" if actionable else "clean"
            return leg
        except LegError as exc:
            leg["outcome"] = "operational"
            leg["stage"] = exc.stage
            leg["error"] = exc.error
            leg["finding_count"] = None
            leg["actionable_count"] = None
            return leg
        except Exception:
            leg["outcome"] = "operational"
            leg["stage"] = "internal"
            leg["error"] = "unexpected-error"
            leg["finding_count"] = None
            leg["actionable_count"] = None
            return leg

    def _probe_tag_digest(self, image, tag):
        try:
            timeout = self._deadline.timeout(120, "tag-resolution")
            result = self.runner(
                [
                    self.crane_bin,
                    "digest",
                    f"{image}:{tag}",
                ],
                cwd=self.scratch / "work",
                env=self._crane_env(),
                timeout=timeout,
            )
        except LegError:
            raise
        except (CommandFailure, OSError, subprocess.SubprocessError, ValueError):
            if self._deadline.expired():
                raise LegError("tag-resolution", SCAN_BUDGET_EXCEEDED) from None
            raise LegError("tag-resolution", "registry-digest-failed") from None
        except Exception:
            if self._deadline.expired():
                raise LegError("tag-resolution", SCAN_BUDGET_EXCEEDED) from None
            raise LegError("tag-resolution", "registry-digest-failed") from None
        if self._deadline.expired():
            raise LegError("tag-resolution", SCAN_BUDGET_EXCEEDED)
        if getattr(result, "returncode", None) == 0:
            raw = getattr(result, "stdout", b"")
            if not isinstance(raw, (bytes, bytearray)) or len(raw) > 256:
                raise LegError("tag-resolution", "registry-digest-invalid")
            try:
                digest = bytes(raw).decode("ascii").strip()
            except UnicodeError:
                raise LegError("tag-resolution", "registry-digest-invalid") from None
            if DIGEST_RE.fullmatch(digest) is None:
                raise LegError("tag-resolution", "registry-digest-invalid")
            return digest
        if _crane_probe_manifest_not_found(result, image, tag):
            return None
        raise LegError("tag-resolution", "registry-digest-failed")

    def _discover_active_channel(self, channel, releases):
        branch = channel.branch
        reviewed = {source.version: source for source in channel.sources}
        retired = {
            release.version: release.source_sha for release in channel.retired
        }
        candidates = [
            release for release in releases if release.branch == branch
        ]
        candidates.sort(
            key=lambda release: (
                release.precedence,
                release.published_at,
                release.release_id or 0,
            ),
            reverse=True,
        )
        for release in candidates:
            self._deadline.check("channel-discovery")
            source = reviewed.get(release.version)
            if source is not None:
                source_sha = _resolve_release_source_sha(
                    self.github,
                    self.repository,
                    release,
                    deadline=self._deadline,
                )
                if source_sha != source.source_sha:
                    raise LegError("release-metadata", "source-revision-mismatch")
                continue
            retired_sha = retired.get(release.version)
            source_sha = _resolve_release_source_sha(
                self.github,
                self.repository,
                release,
                deadline=self._deadline,
            )
            if retired_sha is not None:
                if source_sha != retired_sha:
                    raise LegError("release-metadata", "source-revision-mismatch")
                continue
            try:
                version_tag = docker_tag_for_version(release.version)
                immutable_tag = immutable_tag_for_version(
                    release.version, source_sha[:12]
                )
            except InputError:
                raise LegError("release-metadata", "release-metadata-invalid") from None
            tags = (version_tag, immutable_tag)
            digests = {}
            any_present = False
            any_absent = False
            for component in COMPONENTS:
                image = IMAGE_BY_COMPONENT[component]
                for tag in tags:
                    digest = self._probe_tag_digest(image, tag)
                    if digest is None:
                        any_absent = True
                    else:
                        any_present = True
                    digests[(component, tag)] = digest
            if not any_present:
                continue
            if any_absent:
                return "partial-release-tags"
            for component in COMPONENTS:
                if digests[(component, version_tag)] != digests[(component, immutable_tag)]:
                    return "partial-release-tags"
            return "unreviewed-release"
        return None

    def _discover_conditional_channel(self, branch, releases, inventory):
        reviewed = {
            source.version: source
            for channel in inventory.channels
            if channel.branch == branch
            for source in channel.sources
        }
        candidates = [
            release for release in releases if release.branch == branch
        ]
        candidates.sort(
            key=lambda release: (
                release.precedence,
                release.published_at,
                release.release_id or 0,
            ),
            reverse=True,
        )
        for release in candidates:
            self._deadline.check("channel-discovery")
            source_sha = _resolve_release_source_sha(
                self.github,
                self.repository,
                release,
                deadline=self._deadline,
            )
            try:
                version_tag = docker_tag_for_version(release.version)
                immutable_tag = immutable_tag_for_version(
                    release.version, source_sha[:12]
                )
            except InputError:
                raise LegError("release-metadata", "release-metadata-invalid") from None
            source = reviewed.get(release.version)
            if source is not None:
                if source.source_sha != source_sha:
                    raise LegError("release-metadata", "source-revision-mismatch")
                version_tag = source.version_tag
                immutable_tag = source.immutable_tag
            tags = [version_tag, immutable_tag]
            digests = {}
            any_present = False
            any_absent = False
            for component in COMPONENTS:
                image = IMAGE_BY_COMPONENT[component]
                for tag in tags:
                    digest = self._probe_tag_digest(image, tag)
                    if digest is None:
                        any_absent = True
                    else:
                        any_present = True
                    digests[(component, tag)] = digest
            if not any_present:
                continue
            if any_absent:
                return "activated"
            for component in COMPONENTS:
                if digests[(component, version_tag)] != digests[(component, immutable_tag)]:
                    raise LegError("tag-coherence", "tag-digests-disagree")
            if source is not None:
                expected_digests = _reviewed_expected_digests(source)
                for component in COMPONENTS:
                    if digests[(component, version_tag)] != expected_digests[component]:
                        raise LegError("tag-coherence", "expected-digest-mismatch")
                continue
            return "activated"
        return "inactive"

    def _conditional_channel_probe(self, branch):
        alias = ALIAS_BY_BRANCH[branch]
        for component in COMPONENTS:
            image = IMAGE_BY_COMPONENT[component]
            try:
                timeout = self._deadline.timeout(120, "conditional-channel-probe")
                result = self.runner(
                    [
                        self.crane_bin,
                        "digest",
                        f"{image}:{alias}",
                    ],
                    cwd=self.scratch / "work",
                    env=self._crane_env(),
                    timeout=timeout,
                )
            except LegError:
                raise
            except (CommandFailure, OSError, subprocess.SubprocessError, ValueError):
                if self._deadline.expired():
                    raise LegError("conditional-channel-probe", SCAN_BUDGET_EXCEEDED) from None
                return "unavailable"
            except Exception:
                if self._deadline.expired():
                    raise LegError("conditional-channel-probe", SCAN_BUDGET_EXCEEDED) from None
                return "unavailable"
            if self._deadline.expired():
                raise LegError("conditional-channel-probe", SCAN_BUDGET_EXCEEDED)
            if getattr(result, "returncode", None) == 0:
                return "active"
            if not _crane_probe_manifest_not_found(result, image, alias):
                return "unavailable"
        return "inactive"

    def _checkpoint(self, summary):
        try:
            write_json_file(self.summary_path, summary)
        except InputError:
            pass

    def _finish(self, summary, status):
        self._emit_summary(summary)
        try:
            write_json_file(self.summary_path, summary)
        except InputError:
            print("Weekly vulnerability operational failure: cannot write summary")
            return 2, summary
        return status, summary

    def scan(self):
        self._validate_context()
        budget_seconds = (
            self.scan_budget_seconds
            if self.scan_budget_seconds is not None
            else resolve_scan_budget_seconds()
        )
        self._deadline = ScanDeadline(self.clock, budget_seconds)
        summary = {
            "schema_version": 1,
            "repository": self.repository,
            "platform": PLATFORM,
            "scanned_commit": self.scanned_commit,
            "branches": [],
        }
        try:
            inventory = load_inventory(self.inventory_path)
        except InputError:
            error = "inventory-invalid"
            summary["branches"] = [
                {"branch": self.trusted_branch, "error": error, "legs": []}
            ]
            return self._finish(summary, 2)
        try:
            register = evaluate_trivy.read_json(self.register_path, "exception register")
            evaluate_trivy.exception_lookup(register)
        except (evaluate_trivy.InputError, OSError):
            register = None
        try:
            self._configure_directories()
        except LegError as exc:
            summary["branches"] = [
                {
                    "branch": channel.branch,
                    "error": exc.error,
                    "legs": [],
                }
                for channel in inventory.active_channels
            ]
            return self._finish(summary, 2)
        if not self.token or not self.actor or self.github is None:
            summary["branches"] = [
                {
                    "branch": channel.branch,
                    "error": "credentials-missing",
                    "legs": [],
                }
                for channel in inventory.active_channels
            ]
            return self._finish(summary, 2)
        active_entries = {}
        conditional_entries = {}
        leg_slots = {}
        for channel in inventory.active_channels:
            branch_entry = {
                "branch": channel.branch,
                "error": SCAN_INCOMPLETE,
                "legs": [],
            }
            active_entries[channel.branch] = branch_entry
            summary["branches"].append(branch_entry)
            for source in channel.sources:
                for component in COMPONENTS:
                    leg = _failed_leg(source, component, "scan", SCAN_INCOMPLETE)
                    branch_entry["legs"].append(leg)
                    leg_slots[(channel.branch, source.id, component)] = leg
        conditional_channels = [
            channel for channel in inventory.channels if channel.status == "conditional"
        ]
        for channel in conditional_channels:
            branch_entry = {
                "branch": channel.branch,
                "error": SCAN_INCOMPLETE,
                "legs": [],
            }
            conditional_entries[channel.branch] = branch_entry
            summary["branches"].append(branch_entry)
        self._checkpoint(summary)

        def record_leg(branch, leg):
            slot = leg_slots[(branch, leg["source_id"], leg["component"])]
            slot.clear()
            slot.update(leg)
            _emit_leg(slot)
            self._checkpoint(summary)

        def set_branch_error(branch, error):
            active_entries[branch]["error"] = error
            self._checkpoint(summary)

        def set_conditional_error(branch, error):
            conditional_entries[branch]["error"] = error
            self._checkpoint(summary)

        def remove_conditional(branch):
            entry = conditional_entries.pop(branch, None)
            if entry is not None:
                summary["branches"].remove(entry)
                self._checkpoint(summary)

        for channel in inventory.active_channels:
            branch_entry = active_entries[channel.branch]
            if register is None:
                for source in channel.sources:
                    for component in COMPONENTS:
                        leg = _failed_leg(source, component, "evaluation", "register-invalid")
                        record_leg(channel.branch, leg)
                continue
            source_index = 0
            while source_index < len(channel.sources):
                source = channel.sources[source_index]
                if self._deadline.expired():
                    for remaining_source in channel.sources[source_index:]:
                        for component in COMPONENTS:
                            leg = _failed_leg(
                                remaining_source,
                                component,
                                "deadline",
                                SCAN_BUDGET_EXCEEDED,
                            )
                            record_leg(channel.branch, leg)
                    break
                try:
                    _verify_release(
                        self.github,
                        self.repository,
                        source,
                        channel.branch,
                        deadline=self._deadline,
                    )
                except LegError as exc:
                    for component in COMPONENTS:
                        leg = _failed_leg(source, component, exc.stage, exc.error)
                        record_leg(channel.branch, leg)
                    source_index += 1
                    if exc.error == SCAN_BUDGET_EXCEEDED:
                        for remaining_source in channel.sources[source_index:]:
                            for component in COMPONENTS:
                                leg = _failed_leg(
                                    remaining_source,
                                    component,
                                    "deadline",
                                    SCAN_BUDGET_EXCEEDED,
                                )
                                record_leg(channel.branch, leg)
                        break
                    continue
                except Exception:
                    for component in COMPONENTS:
                        leg = _failed_leg(source, component, "release", "release-verification-failed")
                        record_leg(channel.branch, leg)
                    source_index += 1
                    continue
                for component in COMPONENTS:
                    if self._deadline.expired():
                        leg = _failed_leg(source, component, "deadline", SCAN_BUDGET_EXCEEDED)
                    else:
                        leg = self._scan_component(
                            branch=channel.branch,
                            source=source,
                            component=component,
                            register=register,
                        )
                    record_leg(channel.branch, leg)
                source_index += 1
        releases = None
        discovery_error = None
        if self._deadline.expired():
            discovery_error = SCAN_BUDGET_EXCEEDED
        else:
            try:
                releases = _load_published_releases(
                    self.github, self.repository, deadline=self._deadline
                )
            except LegError as exc:
                discovery_error = (
                    SCAN_BUDGET_EXCEEDED
                    if exc.error == SCAN_BUDGET_EXCEEDED
                    else "release-discovery-failed"
                )
            except Exception:
                discovery_error = "release-discovery-failed"
        if releases is None:
            for channel in inventory.active_channels:
                set_branch_error(
                    channel.branch,
                    discovery_error or "release-discovery-failed",
                )
        else:
            for channel in inventory.active_channels:
                if self._deadline.expired():
                    set_branch_error(channel.branch, SCAN_BUDGET_EXCEEDED)
                    continue
                try:
                    discovery = self._discover_active_channel(channel, releases)
                except LegError as exc:
                    set_branch_error(
                        channel.branch,
                        SCAN_BUDGET_EXCEEDED
                        if exc.error == SCAN_BUDGET_EXCEEDED
                        else "release-discovery-failed",
                    )
                except Exception:
                    set_branch_error(channel.branch, "release-discovery-failed")
                else:
                    set_branch_error(channel.branch, discovery)
        if conditional_channels:
            if releases is None:
                error = (
                    SCAN_BUDGET_EXCEEDED
                    if discovery_error == SCAN_BUDGET_EXCEEDED
                    else "conditional-channel-probe-failed"
                )
                for channel in conditional_channels:
                    set_conditional_error(channel.branch, error)
            else:
                for channel in conditional_channels:
                    if self._deadline.expired():
                        set_conditional_error(channel.branch, SCAN_BUDGET_EXCEEDED)
                        continue
                    try:
                        discovery = self._discover_conditional_channel(
                            channel.branch, releases, inventory
                        )
                    except LegError as exc:
                        if exc.error == SCAN_BUDGET_EXCEEDED:
                            set_conditional_error(channel.branch, SCAN_BUDGET_EXCEEDED)
                            continue
                        discovery = "unavailable"
                    except Exception:
                        discovery = "unavailable"
                    if discovery == "activated":
                        error = "conditional-channel-activated"
                    elif discovery == "unavailable":
                        error = "conditional-channel-probe-failed"
                    else:
                        if self._deadline.expired():
                            set_conditional_error(channel.branch, SCAN_BUDGET_EXCEEDED)
                            continue
                        try:
                            probe = self._conditional_channel_probe(channel.branch)
                        except LegError as exc:
                            if exc.error == SCAN_BUDGET_EXCEEDED:
                                set_conditional_error(channel.branch, SCAN_BUDGET_EXCEEDED)
                                continue
                            probe = "unavailable"
                        except Exception:
                            probe = "unavailable"
                        if probe == "inactive":
                            remove_conditional(channel.branch)
                            continue
                        error = (
                            "conditional-channel-activated"
                            if probe == "active"
                            else "conditional-channel-probe-failed"
                        )
                    set_conditional_error(channel.branch, error)
        result = summary_result(summary)
        status = 2 if result in {"operational", "both"} else 1 if result == "findings" else 0
        return self._finish(summary, status)

    def _emit_summary(self, summary):
        for branch in summary["branches"]:
            if branch["error"] is not None:
                _emit_branch_error(branch["branch"], branch["error"])
        result = summary_result(summary)
        print(f"Weekly vulnerability result={result}")
