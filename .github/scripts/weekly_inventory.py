#!/usr/bin/env python3
"""Load and validate the reviewed weekly vulnerability inventory."""

from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path

from weekly_common import (
    ALIAS_BY_BRANCH,
    BRANCHES,
    COMPONENTS,
    DEFAULT_BRANCH,
    DIGEST_RE,
    IMAGE_BY_COMPONENT,
    MAX_INVENTORY_BYTES,
    MAX_SOURCES_PER_BRANCH,
    PLATFORM,
    REPOSITORY,
    SHA_RE,
    SOURCE_ID_RE,
    TAG_RE,
    InputError,
    docker_tag_for_version,
    immutable_tag_for_version,
    list_value,
    object_value,
    parse_release_version,
    read_bounded_json,
    string_value,
)



@dataclass(frozen=True)
class InventorySource:
    id: str
    kind: str
    branch: str
    release_tag: str
    version: str
    source_sha: str
    alias_tag: str | None
    version_tag: str
    immutable_tag: str
    expected_digests: dict[str, str]
    legacy_missing_container_version: bool = False

    @property
    def artifact_release(self):
        return f"v{self.version}"


@dataclass(frozen=True)
class InventoryRetiredRelease:
    version: str
    release_tag: str
    source_sha: str
    reason: str


@dataclass(frozen=True)
class InventoryChannel:
    branch: str
    status: str
    sources: tuple[InventorySource, ...] = ()
    requirement: str | None = None
    retired: tuple[InventoryRetiredRelease, ...] = ()


@dataclass(frozen=True)
class Inventory:
    repository: str
    default_branch: str
    platform: str
    components: dict[str, dict[str, str]]
    channels: tuple[InventoryChannel, ...]

    @property
    def active_channels(self):
        return tuple(channel for channel in self.channels if channel.status == "active")

    @property
    def active_sources(self):
        return tuple(
            (channel.branch, source)
            for channel in self.active_channels
            for source in channel.sources
        )


def _validate_coverage(value):
    coverage = object_value(value, "inventory.coverage")
    if set(coverage) != {"supported", "limitations"}:
        raise InputError("inventory.coverage has missing or unrecognized fields")
    result = {}
    for field in ("supported", "limitations"):
        entries = list_value(coverage[field], f"inventory.coverage.{field}")
        if not entries or len(entries) > 20:
            raise InputError(f"inventory.coverage.{field} must contain bounded entries")
        result[field] = tuple(
            string_value(entry, f"inventory.coverage.{field}[{index}]", max_length=600)
            for index, entry in enumerate(entries)
        )
    return result


def _validate_components(value):
    components = object_value(value, "inventory.components")
    if set(components) != set(COMPONENTS):
        raise InputError("inventory.components must contain exactly api, migrate and converter")
    result = {}
    for component in COMPONENTS:
        entry = object_value(components[component], f"inventory.components.{component}")
        if set(entry) != {"image", "binary"}:
            raise InputError(f"inventory.components.{component} has unrecognized fields")
        image = string_value(entry["image"], f"inventory.components.{component}.image", max_length=200)
        binary = string_value(entry["binary"], f"inventory.components.{component}.binary", max_length=100)
        if image != IMAGE_BY_COMPONENT[component]:
            raise InputError(f"inventory.components.{component}.image is not the reviewed image")
        if binary != f"usr/local/bin/{component}":
            raise InputError(f"inventory.components.{component}.binary is not the reviewed binary")
        result[component] = {"image": image, "binary": binary}
    return result


def _validate_version_for_branch(branch, version):
    try:
        parsed = parse_release_version(version)
    except InputError:
        raise InputError("inventory source version is not canonical SemVer") from None
    channel = parsed.channel
    if branch == "main":
        if channel != "stable":
            raise InputError("main inventory sources require stable SemVer versions")
    elif channel != branch:
        raise InputError("inventory source version channel does not match branch")


def _validate_source(value, branch, seen_ids):
    where = f"inventory branch {branch} source"
    source = object_value(value, where)
    required = {
        "id",
        "kind",
        "release_tag",
        "version",
        "source_sha",
        "alias_tag",
        "version_tag",
        "immutable_tag",
        "expected_digests",
    }
    optional = {"legacy_missing_container_version"}
    if not required <= set(source) or not set(source) <= required | optional:
        raise InputError(f"{where} has missing or unrecognized fields")
    legacy_missing_container_version = source.get("legacy_missing_container_version", False)
    if type(legacy_missing_container_version) is not bool:
        raise InputError(f"{where}.legacy_missing_container_version is invalid")
    expected_raw = object_value(source["expected_digests"], f"{where}.expected_digests")
    if set(expected_raw) != set(COMPONENTS):
        raise InputError(
            f"{where}.expected_digests must contain exactly api, migrate and converter"
        )
    expected_digests = {}
    for component in COMPONENTS:
        digest = expected_raw[component]
        if not isinstance(digest, str) or DIGEST_RE.fullmatch(digest) is None:
            raise InputError(f"{where}.expected_digests.{component} is invalid")
        expected_digests[component] = digest
    source_id = source["id"]
    if not isinstance(source_id, str) or SOURCE_ID_RE.fullmatch(source_id) is None:
        raise InputError(f"{where}.id is invalid")
    if source_id in seen_ids:
        raise InputError("inventory source ids must be unique")
    seen_ids.add(source_id)
    kind = source["kind"]
    if kind not in {"channel", "pinned"}:
        raise InputError(f"{where}.kind is invalid")
    version = source["version"]
    if not isinstance(version, str):
        raise InputError(f"{where}.version is invalid")
    _validate_version_for_branch(branch, version)
    release_tag = source["release_tag"]
    if not isinstance(release_tag, str) or release_tag != f"v{version}":
        raise InputError(f"{where}.release_tag does not match version")
    source_sha = source["source_sha"]
    if not isinstance(source_sha, str) or SHA_RE.fullmatch(source_sha) is None:
        raise InputError(f"{where}.source_sha is invalid")
    alias_tag = source["alias_tag"]
    if kind == "channel":
        if alias_tag != ALIAS_BY_BRANCH[branch]:
            raise InputError(f"{where}.alias_tag does not match branch channel")
    elif alias_tag is not None:
        raise InputError(f"{where}.alias_tag must be null for a pinned source")
    if alias_tag is not None and (
        not isinstance(alias_tag, str) or TAG_RE.fullmatch(alias_tag) is None
    ):
        raise InputError(f"{where}.alias_tag is invalid")
    version_tag = source["version_tag"]
    try:
        expected_version_tag = docker_tag_for_version(version)
    except InputError:
        raise InputError(f"{where}.version_tag is invalid") from None
    if not isinstance(version_tag, str) or version_tag != expected_version_tag:
        raise InputError(f"{where}.version_tag is invalid")
    immutable_tag = source["immutable_tag"]
    try:
        expected_pin = immutable_tag_for_version(version, source_sha[:12])
    except InputError:
        raise InputError(f"{where}.immutable_tag is invalid") from None
    if not isinstance(immutable_tag, str) or immutable_tag != expected_pin:
        raise InputError(f"{where}.immutable_tag does not match the source revision")
    return InventorySource(
        id=source_id,
        kind=kind,
        branch=branch,
        release_tag=release_tag,
        version=version,
        source_sha=source_sha,
        alias_tag=alias_tag,
        version_tag=version_tag,
        immutable_tag=immutable_tag,
        expected_digests=expected_digests,
        legacy_missing_container_version=legacy_missing_container_version,
    )


def _validate_retired_release(value, branch, where):
    raw = object_value(value, where)
    if set(raw) != {"version", "release_tag", "source_sha", "reason"}:
        raise InputError(f"{where} has missing or unrecognized fields")
    version = raw["version"]
    if not isinstance(version, str):
        raise InputError(f"{where}.version is invalid")
    _validate_version_for_branch(branch, version)
    release_tag = raw["release_tag"]
    if not isinstance(release_tag, str) or release_tag != f"v{version}":
        raise InputError(f"{where}.release_tag does not match version")
    source_sha = raw["source_sha"]
    if not isinstance(source_sha, str) or SHA_RE.fullmatch(source_sha) is None:
        raise InputError(f"{where}.source_sha is invalid")
    reason = string_value(raw["reason"], f"{where}.reason", max_length=600)
    return InventoryRetiredRelease(
        version=version,
        release_tag=release_tag,
        source_sha=source_sha,
        reason=reason,
    )


def _validate_channels(value):
    channels = list_value(value, "inventory.channels")
    if len(channels) != len(BRANCHES):
        raise InputError("inventory.channels must cover the reviewed branch set")
    seen_branches = set()
    seen_ids = set()
    result = []
    for index, entry_value in enumerate(channels):
        where = f"inventory.channels[{index}]"
        raw = object_value(entry_value, where)
        branch = raw.get("branch")
        if not isinstance(branch, str) or branch not in BRANCHES or branch in seen_branches:
            raise InputError(f"{where}.branch is invalid")
        seen_branches.add(branch)
        status = raw.get("status")
        if status == "conditional":
            if set(raw) != {"branch", "status", "requirement"}:
                raise InputError(f"{where} conditional channel has unrecognized fields")
            requirement = string_value(raw["requirement"], f"{where}.requirement", max_length=600)
            result.append(InventoryChannel(branch=branch, status="conditional", requirement=requirement))
            continue
        if status != "active":
            raise InputError(f"{where}.status is invalid")
        required = {"branch", "status", "sources"}
        if not required <= set(raw) or not set(raw) <= required | {"retired"}:
            raise InputError(f"{where} active channel has missing or unrecognized fields")
        sources_value = list_value(raw["sources"], f"{where}.sources")
        if not sources_value or len(sources_value) > MAX_SOURCES_PER_BRANCH:
            raise InputError(f"{where}.sources is empty or too large")
        sources = []
        seen_versions = set()
        for source_value in sources_value:
            source = _validate_source(source_value, branch, seen_ids)
            if source.version in seen_versions:
                raise InputError(f"{where} contains duplicate source versions")
            seen_versions.add(source.version)
            sources.append(source)
        if sum(source.kind == "channel" for source in sources) != 1:
            raise InputError(f"{where} must contain exactly one current channel source")
        retired_value = raw.get("retired", [])
        retired_list = list_value(retired_value, f"{where}.retired")
        retired = []
        seen_retired_versions = set()
        for retired_index, retired_entry_value in enumerate(retired_list):
            release = _validate_retired_release(
                retired_entry_value,
                branch,
                f"{where}.retired[{retired_index}]",
            )
            if release.version in seen_versions or release.version in seen_retired_versions:
                raise InputError(f"{where} contains duplicate retired versions")
            seen_retired_versions.add(release.version)
            retired.append(release)
        result.append(
            InventoryChannel(
                branch=branch,
                status="active",
                sources=tuple(sources),
                retired=tuple(retired),
            )
        )
    if seen_branches != set(BRANCHES):
        raise InputError("inventory.channels must cover the reviewed branch set")
    if not any(channel.status == "active" for channel in result):
        raise InputError("inventory has no active channels")
    alpha = next(channel for channel in result if channel.branch == DEFAULT_BRANCH)
    if alpha.status != "active":
        raise InputError("inventory default alpha channel must be active")
    return tuple(result)


def validate_inventory(data):
    inventory = object_value(data, "inventory")
    expected = {
        "version",
        "repository",
        "default_branch",
        "platform",
        "rationale",
        "coverage",
        "components",
        "channels",
    }
    if set(inventory) != expected:
        raise InputError("inventory has missing or unrecognized fields")
    if type(inventory["version"]) is not int or inventory["version"] != 1:
        raise InputError("inventory version is unsupported")
    if inventory["repository"] != REPOSITORY:
        raise InputError("inventory repository is invalid")
    if inventory["default_branch"] != DEFAULT_BRANCH:
        raise InputError("inventory default branch is invalid")
    if inventory["platform"] != PLATFORM:
        raise InputError("inventory platform is invalid")
    string_value(inventory["rationale"], "inventory.rationale", max_length=2000)
    coverage = _validate_coverage(inventory["coverage"])
    components = _validate_components(inventory["components"])
    channels = _validate_channels(inventory["channels"])
    return Inventory(
        repository=inventory["repository"],
        default_branch=inventory["default_branch"],
        platform=inventory["platform"],
        components=components,
        channels=channels,
    )


def load_inventory(path):
    return validate_inventory(read_bounded_json(Path(path), "inventory", MAX_INVENTORY_BYTES))
