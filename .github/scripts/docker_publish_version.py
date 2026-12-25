"""Semantic version, release-channel, tag, and image-config helpers for Docker publishing."""
from __future__ import annotations

import json
import re
from dataclasses import dataclass
from datetime import datetime, timezone

ALLOWED_CHANNELS = ("stable", "alpha", "beta", "dev")
PRERELEASE_CHANNELS = ("alpha", "beta", "dev")
BRANCH_BY_CHANNEL = {
    "stable": "main",
    "alpha": "alpha",
    "beta": "beta",
    "dev": "dev",
}
DOCKER_TAG_MAX_LENGTH = 128
DOCKER_TAG_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
SEMVER_RE = re.compile(
    r"^(?P<major>0|[1-9][0-9]*)\.(?P<minor>0|[1-9][0-9]*)\.(?P<patch>0|[1-9][0-9]*)"
    r"(?:-(?P<prerelease>(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
    r"(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?"
    r"(?:\+(?P<build>[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$"
)
SHA_RE = re.compile(r"^[0-9a-f]{40}\Z")
SHORT_SHA_RE = re.compile(r"^[0-9a-f]{12}\Z")
CONTAINER_VERSION_NAME = "DIGITALYGO_CONTAINER_VERSION"
OCI_VERSION_LABEL = "org.opencontainers.image.version"
OCI_REVISION_LABEL = "org.opencontainers.image.revision"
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
TIMESTAMP_RE = re.compile(
    r"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}"
    r"(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:[0-9]{2})\Z"
)
HEX_SHA_RE = re.compile(r"^[0-9a-fA-F]{40}\Z")


class VersionError(ValueError):
    pass


def canonical_release_tag_error(value: object) -> str:
    return (
        f"release tag {value!r} is not a canonical release tag "
        "(vX.Y.Z with optional -alpha.N, -beta.N or -dev.N prerelease "
        "and optional +build metadata)"
    )


@dataclass(frozen=True)
class SemVer:
    major: int
    minor: int
    patch: int
    prerelease: tuple[str, ...]
    build: tuple[str, ...]
    raw: str

    @property
    def channel(self) -> str | None:
        if not self.prerelease:
            return "stable"
        if len(self.prerelease) != 2:
            return None
        name, number = self.prerelease
        if name not in PRERELEASE_CHANNELS:
            return None
        if not number.isdigit() or int(number) < 1:
            return None
        return name

    @property
    def branch(self) -> str | None:
        channel = self.channel
        return None if channel is None else BRANCH_BY_CHANNEL[channel]

    def precedence_key(self) -> tuple[object, ...]:
        identifiers = tuple(
            (0, int(identifier)) if identifier.isdigit() else (1, identifier)
            for identifier in self.prerelease
        )
        return (
            self.major,
            self.minor,
            self.patch,
            0 if self.prerelease else 1,
            identifiers,
        )


def parse_semver(version: str) -> SemVer:
    if not isinstance(version, str) or not version:
        raise VersionError("release version is missing or empty")
    match = SEMVER_RE.fullmatch(version)
    if match is None:
        raise VersionError(f"release version is not valid SemVer: {version!r}")
    prerelease = (
        tuple(match.group("prerelease").split("."))
        if match.group("prerelease")
        else ()
    )
    build = tuple(match.group("build").split(".")) if match.group("build") else ()
    return SemVer(
        int(match.group("major")),
        int(match.group("minor")),
        int(match.group("patch")),
        prerelease,
        build,
        version,
    )


def normalize_release_version(raw: str) -> str:
    if not isinstance(raw, str) or not raw:
        raise VersionError("release version is missing or empty")
    version = raw[1:] if raw.startswith("v") else raw
    if version.startswith("v"):
        raise VersionError(f"release tag has more than one leading v: {raw!r}")
    parse_semver(version)
    return version


def parse_release_tag(raw: str) -> SemVer:
    if not isinstance(raw, str) or not raw.startswith("v"):
        raise VersionError(canonical_release_tag_error(raw))
    version = raw[1:]
    if version.startswith("v"):
        raise VersionError(canonical_release_tag_error(raw))
    try:
        parsed = parse_semver(version)
    except VersionError as exc:
        raise VersionError(canonical_release_tag_error(raw)) from exc
    if parsed.channel is None:
        raise VersionError(canonical_release_tag_error(raw))
    return parsed


def release_channel(release_tag: str) -> str:
    parsed = parse_release_tag(release_tag)
    assert parsed.channel is not None
    return parsed.channel


def release_branch(release_tag: str) -> str:
    parsed = parse_release_tag(release_tag)
    assert parsed.branch is not None
    return parsed.branch


def release_version(release_tag: str) -> str:
    return parse_release_tag(release_tag).raw


def validate_docker_tag(tag: object) -> str:
    if not isinstance(tag, str) or not tag:
        raise VersionError("Docker tag is missing or empty")
    if len(tag) > DOCKER_TAG_MAX_LENGTH:
        raise VersionError(
            f"Docker tag {tag!r} exceeds {DOCKER_TAG_MAX_LENGTH} characters"
        )
    if DOCKER_TAG_RE.fullmatch(tag) is None:
        raise VersionError(f"Docker tag {tag!r} is not a valid tag name")
    return tag


def docker_tag(version: str) -> str:
    try:
        normalized = normalize_release_version(version)
    except VersionError as exc:
        raise VersionError(f"cannot derive Docker tag: {exc}") from exc
    tag = normalized.replace("+", "_")
    if len(tag) > DOCKER_TAG_MAX_LENGTH:
        raise VersionError(
            f"Docker tag for release version {version!r} exceeds "
            f"{DOCKER_TAG_MAX_LENGTH} characters"
        )
    if DOCKER_TAG_RE.fullmatch(tag) is None:
        raise VersionError(
            f"release version {version!r} cannot be represented as a Docker tag"
        )
    return tag


def version_from_docker_tag(tag: str) -> str:
    if not isinstance(tag, str) or not tag:
        raise VersionError("Docker tag is missing or empty")
    version = tag.replace("_", "+")
    parse_semver(version)
    if docker_tag(version) != tag:
        raise VersionError(
            f"Docker tag {tag!r} is not a reversible release version tag"
        )
    return version


def immutable_pin_tag(version: str, short_sha: str) -> str:
    if not SHORT_SHA_RE.fullmatch(short_sha or ""):
        raise VersionError("short sha must be twelve lowercase hex characters")
    base = docker_tag(version)
    parsed = parse_semver(normalize_release_version(version))
    separator = "__" if parsed.build else "-"
    tag = f"{base}{separator}{short_sha}"
    if len(tag) > DOCKER_TAG_MAX_LENGTH:
        raise VersionError(
            f"Docker tag for release version {version!r} with short sha "
            f"exceeds {DOCKER_TAG_MAX_LENGTH} characters"
        )
    if DOCKER_TAG_RE.fullmatch(tag) is None:
        raise VersionError(
            f"Docker tag for release version {version!r} is not a valid tag name"
        )
    return tag


def is_immutable_pin_tag(tag: str) -> bool:
    try:
        validate_docker_tag(tag)
    except VersionError:
        return False
    if "__" in tag:
        base, _, short_sha = tag.rpartition("__")
    else:
        if len(tag) <= 13 or tag[-13] != "-":
            return False
        base, short_sha = tag[:-13], tag[-12:]
    if not base or SHORT_SHA_RE.fullmatch(short_sha) is None:
        return False
    try:
        version_text = version_from_docker_tag(base)
        parsed = parse_semver(version_text)
        if parsed.channel not in ALLOWED_CHANNELS:
            return False
        return immutable_pin_tag(version_text, short_sha) == tag
    except VersionError:
        return False


def parse_publication_time(value: object, label: str) -> datetime:
    if not isinstance(value, str) or not value or value != value.strip() or len(value) > 64:
        raise VersionError(f"{label} is missing or malformed")
    if TIMESTAMP_RE.fullmatch(value) is None:
        raise VersionError(
            f"{label} is not a strict ISO 8601 timestamp with timezone: {value!r}"
        )
    normalized = value[:-1] + "+00:00" if value.endswith("Z") else value
    try:
        parsed = datetime.fromisoformat(normalized)
    except ValueError as exc:
        raise VersionError(f"{label} is not a valid ISO 8601 timestamp") from exc
    return parsed.astimezone(timezone.utc)


def _unique_json_pairs(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise VersionError(
                f"published release metadata contains duplicate JSON key {key!r}"
            )
        result[key] = value
    return result


def parse_release_metadata_stream(text: str) -> list:
    if not isinstance(text, str):
        raise VersionError("published release metadata must be JSON text")
    decoder = json.JSONDecoder(object_pairs_hook=_unique_json_pairs)
    values = []
    index = 0
    length = len(text)
    while True:
        while index < length and text[index].isspace():
            index += 1
        if index >= length:
            break
        try:
            value, index = decoder.raw_decode(text, index)
        except json.JSONDecodeError as exc:
            raise VersionError("published release metadata is not valid JSON") from exc
        values.append(value)
    records = []
    for value in values:
        if isinstance(value, list):
            records.extend(value)
        elif isinstance(value, dict):
            records.append(value)
        else:
            raise VersionError(
                "published release metadata must contain release objects"
            )
    return records


def _published_release_records(published_releases: object):
    if not isinstance(published_releases, list):
        raise VersionError(
            "published release metadata must be a JSON array of release objects"
        )
    seen_ids = set()
    seen_published_tags = set()
    records = []
    for index, release in enumerate(published_releases):
        if not isinstance(release, dict):
            raise VersionError(
                f"published release metadata entry {index} is not an object"
            )
        tag = release.get("tag_name")
        if (
            not isinstance(tag, str)
            or not tag
            or tag != tag.strip()
            or len(tag) > 256
        ):
            raise VersionError(
                f"published release metadata entry {index} has a malformed tag_name"
            )
        release_id = release.get("id")
        if type(release_id) is not int or release_id < 1:
            raise VersionError(
                f"published release metadata for {tag!r} has a malformed id"
            )
        if release_id in seen_ids:
            raise VersionError(
                f"duplicate GitHub release id {release_id} in publication metadata"
            )
        seen_ids.add(release_id)
        draft = release.get("draft", False)
        if type(draft) is not bool:
            raise VersionError(
                f"published release metadata for {tag!r} has a malformed draft flag"
            )
        prerelease = release.get("prerelease")
        if "prerelease" in release and type(prerelease) is not bool:
            raise VersionError(
                f"published release metadata for {tag!r} has a malformed prerelease flag"
            )
        if draft:
            continue
        if tag in seen_published_tags:
            raise VersionError(
                f"duplicate published release metadata for tag {tag!r}"
            )
        seen_published_tags.add(tag)
        published_at = parse_publication_time(
            release.get("published_at"),
            f"GitHub release {tag!r} published_at",
        )
        records.append((tag, release_id, prerelease, published_at))
    return records


def _alias_scopes(parsed: SemVer, channel: str) -> dict[str, object]:
    if channel == "stable":
        return {
            f"{parsed.major}.{parsed.minor}": lambda candidate: (
                candidate.major == parsed.major and candidate.minor == parsed.minor
            ),
            str(parsed.major): lambda candidate: candidate.major == parsed.major,
            "latest": lambda candidate: True,
        }
    return {channel: lambda candidate: True}


def alias_eligibility_map(
    published_releases: list,
    *,
    release_tag: str,
    channel: str,
) -> dict[str, tuple[bool, str]]:
    if channel not in ALLOWED_CHANNELS:
        raise VersionError(
            f"channel {channel!r} is not stable, alpha, beta or dev"
        )
    parsed = parse_release_tag(release_tag)
    if parsed.channel != channel:
        raise VersionError(
            f"release tag {release_tag!r} does not match channel {channel!r}"
        )

    candidates: list[tuple[str, int, datetime, SemVer]] = []
    for tag, release_id, prerelease, published_at in _published_release_records(
        published_releases
    ):
        try:
            candidate = parse_release_tag(tag)
        except VersionError:
            continue
        if candidate.channel != channel:
            continue
        expected_prerelease = channel != "stable"
        if prerelease is not None and prerelease != expected_prerelease:
            raise VersionError(
                f"GitHub release {tag!r} prerelease flag {prerelease!r} "
                f"does not match channel {channel!r}"
            )
        candidates.append((tag, release_id, published_at, candidate))

    if not candidates:
        raise VersionError(
            f"no published releases were found in channel {channel!r}"
        )
    if not any(tag == release_tag for tag, _, _, _ in candidates):
        raise VersionError(
            f"release tag {release_tag!r} was not found among published "
            f"{channel} releases"
        )

    resolutions: dict[str, tuple[bool, str]] = {}
    for alias, in_scope in _alias_scopes(parsed, channel).items():
        scoped = [item for item in candidates if in_scope(item[3])]
        newest_tag, _, _, _ = max(
            scoped,
            key=lambda item: (item[3].precedence_key(), item[2], item[1]),
        )
        resolutions[alias] = (newest_tag == release_tag, newest_tag)
    return resolutions


def alias_eligibility(
    published_releases: list,
    *,
    release_tag: str,
    channel: str,
    alias: str | None = None,
) -> tuple[bool, str]:
    parsed = parse_release_tag(release_tag)
    resolutions = alias_eligibility_map(
        published_releases,
        release_tag=release_tag,
        channel=channel,
    )
    if alias is None:
        alias = "latest" if channel == "stable" else channel
    elif channel != "stable" and alias == "channel":
        alias = channel
    elif alias == "minor":
        alias = f"{parsed.major}.{parsed.minor}"
    elif alias == "major":
        alias = str(parsed.major)
    if alias not in resolutions:
        raise VersionError(
            f"alias {alias!r} is not valid for channel {channel!r}"
        )
    return resolutions[alias]


def _validate_target_commitish_value(target: object, release_tag: str) -> str:
    if (
        not isinstance(target, str)
        or not target
        or target != target.strip()
        or len(target) > 255
        or any(character.isspace() or ord(character) < 32 for character in target)
    ):
        raise VersionError(
            f"GitHub release {release_tag!r} has missing or malformed "
            f"target_commitish {target!r}"
        )
    if HEX_SHA_RE.fullmatch(target) is not None and SHA_RE.fullmatch(target) is None:
        raise VersionError(
            f"GitHub release {release_tag!r} target_commitish {target!r} "
            "must be a lowercase forty-character commit SHA"
        )
    return target


def verify_release_commit(
    release: object,
    *,
    release_tag: str,
    expected_sha: str,
) -> str:
    if not isinstance(release, dict):
        raise VersionError("GitHub release metadata is not a JSON object")
    if not isinstance(expected_sha, str) or SHA_RE.fullmatch(expected_sha) is None:
        raise VersionError(
            "peeled release tag commit must be forty lowercase hex characters"
        )
    target = _validate_target_commitish_value(
        release.get("target_commitish"), release_tag
    )
    legacy_sha = LEGACY_RELEASE_COMMITS.get(release_tag)
    if legacy_sha is not None and expected_sha != legacy_sha:
        raise VersionError(
            f"reviewed legacy release {release_tag!r} requires peeled tag commit "
            f"{legacy_sha}, got {expected_sha}"
        )
    if SHA_RE.fullmatch(target) is not None:
        if target != expected_sha:
            raise VersionError(
                f"GitHub release {release_tag!r} target_commitish {target!r} "
                f"does not match peeled release tag commit {expected_sha!r}"
            )
        return target
    if legacy_sha is None:
        raise VersionError(
            f"GitHub release {release_tag!r} has branch-only target_commitish "
            f"{target!r} with no reviewed legacy commit inventory entry; expected "
            f"target_commitish to be exact commit SHA {expected_sha!r} matching "
            "the peeled release tag commit"
        )
    return legacy_sha


def validate_release_metadata(
    release: object,
    *,
    release_tag: str,
    channel: str,
    event_name: str = "",
    event_release_tag: str = "",
    expected_sha: str | None = None,
) -> None:
    if not isinstance(release, dict):
        raise VersionError("GitHub release metadata is not a JSON object")
    if release.get("tag_name") != release_tag:
        raise VersionError(
            f"GitHub release tag {release.get('tag_name')!r} does not match "
            f"expected tag {release_tag!r}"
        )
    if "id" in release:
        release_id = release.get("id")
        if type(release_id) is not int or release_id < 1:
            raise VersionError(f"GitHub release {release_tag!r} has a malformed id")
    if release.get("draft") is not False:
        raise VersionError(f"GitHub release {release_tag!r} is not published")
    published_at = release.get("published_at")
    if not isinstance(published_at, str) or not published_at.strip():
        raise VersionError(f"GitHub release {release_tag!r} has no publication time")
    parse_publication_time(
        published_at, f"GitHub release {release_tag!r} published_at"
    )
    prerelease = release.get("prerelease")
    if not isinstance(prerelease, bool):
        raise VersionError(
            f"GitHub release {release_tag!r} has a malformed prerelease flag"
        )
    expected_prerelease = channel != "stable"
    if prerelease != expected_prerelease:
        raise VersionError(
            f"GitHub release {release_tag!r} prerelease flag {prerelease!r} "
            f"does not match channel {channel!r}"
        )
    target_commitish = _validate_target_commitish_value(
        release.get("target_commitish"), release_tag
    )
    if expected_sha is not None:
        verify_release_commit(
            release,
            release_tag=release_tag,
            expected_sha=expected_sha,
        )
    elif SHA_RE.fullmatch(target_commitish) is None:
        legacy_sha = LEGACY_RELEASE_COMMITS.get(release_tag)
        if legacy_sha is None:
            raise VersionError(
                f"GitHub release {release_tag!r} has branch-only target_commitish "
                f"{target_commitish!r} with no reviewed legacy commit inventory "
                "entry; expected target_commitish to be exact commit SHA matching "
                "the peeled release tag commit"
            )
        raise VersionError(
            f"reviewed legacy release {release_tag!r} requires expected peeled "
            "release tag commit to verify its branch-only target_commitish"
        )
    if event_name == "release" and event_release_tag != release_tag:
        raise VersionError(
            f"release event tag {event_release_tag!r} does not match "
            f"resolved tag {release_tag!r}"
        )


def verify_image_config(
    config: object,
    *,
    expected_version: str,
    expected_revision: str | None = None,
) -> str:
    try:
        normalized = normalize_release_version(expected_version)
    except VersionError as exc:
        raise VersionError(f"expected container version is invalid: {exc}") from exc
    if not isinstance(config, dict):
        raise VersionError("remote image config is not a JSON object")
    operating_system = config.get("os")
    architecture = config.get("architecture")
    if operating_system != "linux" or architecture != "amd64":
        raise VersionError(
            f"remote image config platform is {operating_system}/{architecture}, "
            "expected linux/amd64"
        )
    inner = config.get("config")
    if not isinstance(inner, dict):
        raise VersionError("remote image config has no config object")
    env = inner.get("Env")
    if not isinstance(env, list) or any(not isinstance(entry, str) for entry in env):
        raise VersionError("remote image config has no valid Env list")
    entries = [
        entry.split("=", 1)[1]
        for entry in env
        if entry.startswith(f"{CONTAINER_VERSION_NAME}=")
    ]
    if len(entries) != 1:
        raise VersionError(
            f"remote image config must carry exactly one {CONTAINER_VERSION_NAME} "
            f"entry, found {len(entries)}"
        )
    observed = entries[0]
    try:
        parse_semver(observed)
    except VersionError as exc:
        raise VersionError(
            f"remote image config {CONTAINER_VERSION_NAME} is not valid SemVer: "
            f"{observed!r}"
        ) from exc
    if observed != normalized:
        raise VersionError(
            f"remote image config retains {CONTAINER_VERSION_NAME}={observed!r}, "
            f"expected {normalized!r}"
        )
    labels = inner.get("Labels")
    if labels is None:
        labels = {}
    if not isinstance(labels, dict):
        raise VersionError("remote image config Labels must be an object")
    if labels.get(OCI_VERSION_LABEL) != normalized:
        raise VersionError(
            f"remote image config {OCI_VERSION_LABEL} is "
            f"{labels.get(OCI_VERSION_LABEL)!r}, expected {normalized!r}"
        )
    if expected_revision is not None:
        if not isinstance(expected_revision, str) or SHA_RE.fullmatch(expected_revision) is None:
            raise VersionError(
                "expected revision must be forty lowercase hex characters"
            )
        if labels.get(OCI_REVISION_LABEL) != expected_revision:
            raise VersionError(
                f"remote image config {OCI_REVISION_LABEL} is "
                f"{labels.get(OCI_REVISION_LABEL)!r}, expected {expected_revision!r}"
            )
    return normalized
