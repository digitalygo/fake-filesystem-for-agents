#!/usr/bin/env python3
"""Docker publish gate helper for fake-filesystem-for-agents.

Complete-set publication gate for the api/migrate/converter release unit.
Builds push by digest, crane verifies the exact single-platform remote
digest and container version, Trivy scans gate promotion, and crane tags
promote verified images without rebuilding.

Stdlib only. Fail-closed: any validation, registry, or promotion anomaly
raises DockerPublishError and exits non-zero.
"""
from __future__ import annotations

import argparse
import importlib
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path

_SCRIPTS_DIR = Path(__file__).resolve().parent
if str(_SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPTS_DIR))

build_helper = importlib.import_module("docker_publish_build")
request_helper = importlib.import_module("docker_publish_request")
scan_helper = importlib.import_module("docker_publish_scan")
version_helper = importlib.import_module("docker_publish_version")

ALLOWED_CHANNELS = version_helper.ALLOWED_CHANNELS
DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}\Z")
IMAGE_RE = re.compile(r"^[a-z0-9]+(?:[._-][a-z0-9]+)*(?::[0-9]+)?/[a-z0-9]+(?:[._/-][a-z0-9]+)*$")
PLATFORM = "linux/amd64"
EXPECTED_COMPONENTS = ("api", "migrate", "converter")
SHA_RE = re.compile(r"^[0-9a-f]{40}\Z")
SHORT_SHA_RE = re.compile(r"^[0-9a-f]{12}\Z")
REPOSITORY_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")
REGISTRY_FAILURE_PATTERNS = (
    re.compile(r"\b(?:401|403|429|5\d{2})\b", re.IGNORECASE),
    re.compile(r"\b(?:unauthorized|denied|forbidden|authentication required)\b", re.IGNORECASE),
    re.compile(
        r"\b(?:connection reset(?: by peer)?|connection refused|broken pipe|unexpected eof|network is unreachable|no route to host)\b",
        re.IGNORECASE,
    ),
    re.compile(r"\b(?:i/o timeout|context deadline exceeded|timed? ?out|timeout)\b", re.IGNORECASE),
    re.compile(r"\b(?:no such host|temporary failure in name resolution|dns)\b", re.IGNORECASE),
    re.compile(r"\b(?:tls handshake(?: timeout)?|tls:|x509:|certificate)\b", re.IGNORECASE),
    re.compile(r"\b(?:bad gateway|gateway timeout|service unavailable|internal server error)\b", re.IGNORECASE),
)
CRANE_URL_RE = re.compile(r"https?://\S+?(?=:\s|\s|$)")
CRANE_MAP_TAG_RE = re.compile(r"Tag:[^\]\r\n]+")
REGISTRY_ABSENCE_BODY_PATTERNS = (
    re.compile(r"\b(?:manifest_unknown|name_unknown|manifest unknown)\b", re.IGNORECASE),
)
REGISTRY_ABSENCE_PATTERNS = (
    *REGISTRY_ABSENCE_BODY_PATTERNS,
    re.compile(r"\b404\b"),
    re.compile(r"\bnot found\b", re.IGNORECASE),
)


class DockerPublishError(Exception):
    pass


@dataclass(frozen=True)
class DigestCheck:
    image: str
    digest: str

    @property
    def reference(self) -> str:
        return f"{self.image}@{self.digest}"


@dataclass(frozen=True)
class PromotionTarget:
    name: str
    tag: str


@dataclass(frozen=True)
class BuildEvidence:
    component: str
    image: str
    digest: str
    release: str
    sha: str


def _canonical_release_tag_error(value: object) -> str:
    return version_helper.canonical_release_tag_error(value)


def normalize_digest(value: str) -> str:
    text = (value or "").strip()
    match = DIGEST_RE.match(text)
    if match is None:
        raise DockerPublishError(f"digest {value!r} is not canonical sha256")
    return match.group(0)


def parse_digest(raw: str, image: str) -> DigestCheck:
    name = (image or "").strip().lower()
    if IMAGE_RE.match(name) is None:
        raise DockerPublishError(f"image {image!r} is not a registry repository")
    return DigestCheck(name, normalize_digest(raw))


def _run_crane(args: list[str], runner=None) -> str:
    cmd = runner or subprocess.run
    try:
        result = cmd(["crane", *args], capture_output=True, text=True, check=False)
    except OSError as exc:
        raise DockerPublishError(f"crane execution failed: {exc}") from exc
    if result.returncode != 0:
        detail = (result.stderr or "").strip() or f"exit code {result.returncode}"
        raise DockerPublishError(f"crane {' '.join(args)} failed: {detail}")
    return (result.stdout or "").strip()


def verify_digest(
    check: DigestCheck,
    runner=None,
    *,
    expected_version: str | None = None,
    expected_revision: str | None = None,
) -> DigestCheck:
    manifest = _run_crane(["manifest", "--platform", PLATFORM, check.reference], runner)
    try:
        parsed = json.loads(manifest)
    except ValueError as exc:
        raise DockerPublishError("registry manifest is not valid json") from exc
    if not isinstance(parsed, dict):
        raise DockerPublishError("registry manifest is not a single image manifest")
    if parsed.get("mediaType") not in (
        "application/vnd.docker.distribution.manifest.v2+json",
        "application/vnd.oci.image.manifest.v1+json",
    ):
        raise DockerPublishError("registry manifest is not a single-platform image")
    config = parsed.get("config")
    if not isinstance(config, dict) or not config.get("digest"):
        raise DockerPublishError("registry manifest has no image config")
    layers = parsed.get("layers")
    if not isinstance(layers, list) or not layers:
        raise DockerPublishError("registry manifest has no layers")
    remote = _run_crane(["digest", "--platform", PLATFORM, check.reference], runner)
    if normalize_digest(remote) != check.digest:
        raise DockerPublishError("registry digest does not match build digest")
    if expected_version is not None:
        config_raw = _run_crane(["config", "--platform", PLATFORM, check.reference], runner)
        try:
            image_config = json.loads(config_raw)
        except ValueError as exc:
            raise DockerPublishError("remote image config is not valid json") from exc
        try:
            version_helper.verify_image_config(
                image_config,
                expected_version=expected_version,
                expected_revision=expected_revision,
            )
        except ValueError as exc:
            raise DockerPublishError(f"remote image config verification failed: {exc}") from exc
    elif expected_revision is not None:
        raise DockerPublishError("expected revision requires expected container version")
    return check


def _is_immutable_pin(tag: str) -> bool:
    return version_helper.is_immutable_pin_tag(tag)


def _crane_error_classification_text(err_text: str, image: str, tag: str) -> str:
    text = CRANE_URL_RE.sub("<url>", err_text)
    text = CRANE_MAP_TAG_RE.sub("Tag:<tag>", text)
    text = text.replace(f"{image}:{tag}", "<reference>")
    return text.replace(f"/manifests/{tag}", "/manifests/<tag>")


def _existing_tag_digest(image: str, tag: str, runner=None) -> str | None:
    cmd = runner or subprocess.run
    try:
        result = cmd(["crane", "digest", f"{image}:{tag}"], capture_output=True, text=True, check=False)
    except OSError as exc:
        raise DockerPublishError(f"crane execution failed: {exc}") from exc
    if result.returncode == 0:
        raw = (result.stdout or "").strip()
        return normalize_digest(raw)
    err_text = ((result.stderr or "") + "\n" + (result.stdout or "")).strip()
    if not err_text:
        raise DockerPublishError(f"crane digest {image}:{tag} failed with empty error output")
    classification_text = _crane_error_classification_text(err_text, image, tag)
    for pattern in REGISTRY_FAILURE_PATTERNS:
        if pattern.search(classification_text):
            raise DockerPublishError(
                f"crane digest {image}:{tag} failed with registry or network error: {err_text}"
            )
    has_structured_transport = (
        "<url>" in classification_text
        or re.search(r"\b(?:HEAD|GET)\b|unexpected status code", classification_text, re.IGNORECASE)
        is not None
    )
    for pattern in REGISTRY_ABSENCE_BODY_PATTERNS:
        if pattern.search(classification_text):
            return None
    if has_structured_transport:
        raise DockerPublishError(
            f"crane digest {image}:{tag} failed with unclassified error: {err_text}"
        )
    for pattern in REGISTRY_ABSENCE_PATTERNS:
        if pattern.search(classification_text):
            return None
    raise DockerPublishError(
        f"crane digest {image}:{tag} failed with unclassified error: {err_text}"
    )


def _parse_canonical_release(release_tag: str):
    try:
        return version_helper.parse_release_tag(release_tag)
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc


def validate_coordinates(*, release_tag: str, channel: str, sha: str, short_sha: str) -> None:
    if not SHA_RE.match(sha or ""):
        raise DockerPublishError(f"sha {sha!r} must be forty lowercase hex characters")
    if not SHORT_SHA_RE.match(short_sha or ""):
        raise DockerPublishError(f"short sha {short_sha!r} must be twelve lowercase hex characters")
    if short_sha != sha[:12]:
        raise DockerPublishError(
            f"short sha {short_sha!r} does not match first twelve characters of sha {sha[:12]!r}"
        )
    if channel not in ALLOWED_CHANNELS:
        raise DockerPublishError(f"channel {channel!r} is not stable, alpha, beta or dev")
    parsed = _parse_canonical_release(release_tag)
    prerelease_channel = None if parsed.channel == "stable" else parsed.channel
    if channel == "stable":
        if prerelease_channel is not None:
            raise DockerPublishError(
                f"stable channel requires plain semver release tag, got {release_tag!r}"
            )
    else:
        if prerelease_channel != channel:
            raise DockerPublishError(
                f"{channel} channel requires matching prerelease tag, got {release_tag!r}"
            )


def _selected_alias_tags(
    parsed,
    channel: str,
    alias_eligible: bool | dict[str, bool],
    alias_eligibility: dict[str, bool] | None,
) -> list[str]:
    if alias_eligibility is None and isinstance(alias_eligible, dict):
        alias_eligibility = alias_eligible
        alias_eligible = False
    if type(alias_eligible) is not bool:
        raise DockerPublishError("alias_eligible must be a boolean")
    if channel == "stable":
        aliases = [
            (f"{parsed.major}.{parsed.minor}", "minor"),
            (str(parsed.major), "major"),
            ("latest", "latest"),
        ]
        expected = {tag for tag, _ in aliases} | {"minor", "major"}
    else:
        aliases = [(channel, "channel")]
        expected = {channel, "channel"}
    if alias_eligibility is None:
        return [tag for tag, _ in aliases] if alias_eligible else []
    if not isinstance(alias_eligibility, dict):
        raise DockerPublishError(
            "alias eligibility must be a mapping of alias names to booleans"
        )
    for key, value in alias_eligibility.items():
        if not isinstance(key, str) or type(value) is not bool:
            raise DockerPublishError(
                "alias eligibility must map alias names to booleans"
            )
    unexpected = sorted(set(alias_eligibility) - expected)
    if unexpected:
        raise DockerPublishError(
            f"alias eligibility contains unexpected keys {unexpected!r}"
        )
    selected = []
    for tag, kind in aliases:
        direct = alias_eligibility.get(tag)
        friendly = alias_eligibility.get(kind)
        if (
            tag != kind
            and direct is not None
            and friendly is not None
            and direct != friendly
        ):
            raise DockerPublishError(
                f"alias eligibility has conflicting values for alias {tag!r}"
            )
        value = direct if direct is not None else friendly
        if value is True:
            selected.append(tag)
    return selected


def promotion_tags(
    *,
    image: str,
    release_tag: str,
    channel: str,
    short_sha: str,
    alias_eligible: bool = False,
    alias_eligibility: dict[str, bool] | None = None,
) -> list[PromotionTarget]:
    name = (image or "").strip().lower()
    if IMAGE_RE.match(name) is None:
        raise DockerPublishError(f"image {image!r} is not a registry repository")
    if not SHORT_SHA_RE.match(short_sha or ""):
        raise DockerPublishError("short sha must be twelve lowercase hex characters")
    if channel not in ALLOWED_CHANNELS:
        raise DockerPublishError(f"channel {channel!r} is not stable, alpha, beta or dev")
    parsed = _parse_canonical_release(release_tag)
    if channel == "stable":
        if parsed.channel != "stable":
            raise DockerPublishError(
                f"stable channel requires plain semver release tag, got {release_tag!r}"
            )
    else:
        if parsed.channel != channel:
            raise DockerPublishError(
                f"{channel} channel requires matching prerelease tag, got {release_tag!r}"
            )
    try:
        version_tag = version_helper.docker_tag(parsed.raw)
        pin_tag = version_helper.immutable_pin_tag(parsed.raw, short_sha)
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc
    targets = [
        PromotionTarget(name, version_tag),
        PromotionTarget(name, pin_tag),
    ]
    for alias_tag in _selected_alias_tags(
        parsed, channel, alias_eligible, alias_eligibility
    ):
        targets.append(PromotionTarget(name, alias_tag))
    return targets


def resolve_release_tag(release_tag: str, repository: str | None = None) -> dict[str, str]:
    parsed = _parse_canonical_release(release_tag)
    assert parsed.channel is not None
    assert parsed.branch is not None
    try:
        docker_version_tag = version_helper.docker_tag(parsed.raw)
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc
    outputs = {
        "tag": release_tag,
        "channel": parsed.channel,
        "branch": parsed.branch,
        "version": parsed.raw,
        "docker_version_tag": docker_version_tag,
        "prerelease": "true" if parsed.channel != "stable" else "false",
    }
    if repository is not None:
        if not isinstance(repository, str) or REPOSITORY_RE.fullmatch(repository) is None:
            raise DockerPublishError(f"repository {repository!r} is not a valid owner/name")
        image_base = f"ghcr.io/{repository.lower()}"
        if IMAGE_RE.match(image_base) is None:
            raise DockerPublishError(f"repository {repository!r} cannot be used as an image base")
        outputs["image_base"] = image_base
    return outputs


def verify_release_metadata(
    release: object,
    *,
    release_tag: str,
    channel: str,
    expected_sha: str | None = None,
    event_name: str = "",
    event_release_tag: str = "",
) -> None:
    parsed = _parse_canonical_release(release_tag)
    if channel not in ALLOWED_CHANNELS:
        raise DockerPublishError(f"channel {channel!r} is not stable, alpha, beta or dev")
    if parsed.channel != channel:
        raise DockerPublishError(
            f"release tag {release_tag!r} does not match channel {channel!r}"
        )
    try:
        version_helper.validate_release_metadata(
            release,
            release_tag=release_tag,
            channel=channel,
            event_name=event_name,
            event_release_tag=event_release_tag,
            expected_sha=expected_sha,
        )
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc


def write_evidence(
    *,
    component: str,
    image: str,
    digest: str,
    release: str,
    sha: str,
    output_path: str,
) -> BuildEvidence:
    if component not in EXPECTED_COMPONENTS:
        raise DockerPublishError(f"component {component!r} is not in {EXPECTED_COMPONENTS}")
    check = parse_digest(digest, image)
    _parse_canonical_release(release)
    if not SHA_RE.match(sha or ""):
        raise DockerPublishError(f"sha {sha!r} is not a forty character lowercase hex string")
    evidence = BuildEvidence(
        component=component,
        image=check.image,
        digest=check.digest,
        release=release,
        sha=sha,
    )
    payload = {
        "component": evidence.component,
        "image": evidence.image,
        "digest": evidence.digest,
        "release": evidence.release,
        "sha": evidence.sha,
    }
    try:
        with open(output_path, "w", encoding="utf-8") as handle:
            json.dump(payload, handle, indent=2)
            handle.write("\n")
    except OSError as exc:
        raise DockerPublishError(f"failed to write evidence file {output_path!r}: {exc}") from exc
    return evidence


def load_evidence(path: str) -> BuildEvidence:
    try:
        with open(path, "r", encoding="utf-8") as handle:
            raw = json.load(handle)
    except OSError as exc:
        raise DockerPublishError(f"failed to read evidence file {path!r}: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise DockerPublishError(f"evidence file {path!r} is not valid json") from exc
    if not isinstance(raw, dict):
        raise DockerPublishError(f"evidence file {path!r} must be a json object")
    component = raw.get("component")
    image = raw.get("image")
    digest = raw.get("digest")
    release = raw.get("release")
    sha = raw.get("sha")
    if not component or not image or not digest or not release or not sha:
        raise DockerPublishError(f"evidence file {path!r} is missing required fields")
    if component not in EXPECTED_COMPONENTS:
        raise DockerPublishError(f"component {component!r} in {path!r} is unexpected")
    check = parse_digest(str(digest), str(image))
    try:
        version_helper.parse_release_tag(str(release))
    except ValueError:
        raise DockerPublishError(f"{_canonical_release_tag_error(release)} in {path!r}") from None
    if not SHA_RE.match(str(sha)):
        raise DockerPublishError(f"sha {sha!r} in {path!r} is not forty lowercase hex characters")
    return BuildEvidence(
        component=str(component),
        image=check.image,
        digest=check.digest,
        release=str(release),
        sha=str(sha),
    )


def validate_evidence_set(
    evidence_items: list[BuildEvidence],
    *,
    expected_image_base: str,
    expected_release: str,
    expected_sha: str,
) -> dict[str, BuildEvidence]:
    if len(evidence_items) != len(EXPECTED_COMPONENTS):
        raise DockerPublishError(
            f"expected exactly {len(EXPECTED_COMPONENTS)} evidence items, got {len(evidence_items)}"
        )
    base = (expected_image_base or "").strip().lower()
    if IMAGE_RE.match(base) is None:
        raise DockerPublishError(f"expected image base {expected_image_base!r} is not a valid registry repository")
    _parse_canonical_release(expected_release)
    if not SHA_RE.match(expected_sha or ""):
        raise DockerPublishError(f"expected sha {expected_sha!r} is not forty lowercase hex characters")

    by_component: dict[str, BuildEvidence] = {}
    for item in evidence_items:
        if item.component in by_component:
            raise DockerPublishError(f"duplicate evidence for component {item.component!r}")
        if item.component not in EXPECTED_COMPONENTS:
            raise DockerPublishError(f"unexpected component {item.component!r}")
        by_component[item.component] = item

    for component in EXPECTED_COMPONENTS:
        item = by_component[component]
        expected_image = f"{base}-{component}"
        if item.image != expected_image:
            raise DockerPublishError(
                f"component {component!r} image {item.image!r} does not match expected {expected_image!r}"
            )
        if item.release != expected_release:
            raise DockerPublishError(
                f"component {component!r} release {item.release!r} does not match expected {expected_release!r}"
            )
        if item.sha != expected_sha:
            raise DockerPublishError(
                f"component {component!r} sha {item.sha!r} does not match expected {expected_sha!r}"
            )
    return by_component


def preflight_immutable_pins(
    pins: list[tuple[DigestCheck, PromotionTarget]],
    runner=None,
) -> None:
    for check, target in pins:
        existing = _existing_tag_digest(check.image, target.tag, runner)
        if existing is not None:
            current = normalize_digest(existing)
            if current != check.digest:
                raise DockerPublishError(
                    f"immutable pin {target.tag!r} already exists on {check.image} with digest {current} != {check.digest}"
                )


def plan_promotion(
    by_component: dict[str, BuildEvidence],
    *,
    release_tag: str,
    channel: str,
    short_sha: str,
    alias_eligible: bool = False,
    alias_eligibility: dict[str, bool] | None = None,
) -> list[tuple[DigestCheck, PromotionTarget]]:
    checks = {
        comp: DigestCheck(by_component[comp].image, by_component[comp].digest)
        for comp in EXPECTED_COMPONENTS
    }
    tag_targets = {
        comp: promotion_tags(
            image=checks[comp].image,
            release_tag=release_tag,
            channel=channel,
            short_sha=short_sha,
            alias_eligible=alias_eligible,
            alias_eligibility=alias_eligibility,
        )
        for comp in EXPECTED_COMPONENTS
    }
    plan: list[tuple[DigestCheck, PromotionTarget]] = []
    for comp in EXPECTED_COMPONENTS:
        plan.append((checks[comp], tag_targets[comp][0]))
        plan.append((checks[comp], tag_targets[comp][1]))
    alias_count = len(tag_targets[EXPECTED_COMPONENTS[0]]) - 2
    for idx in range(alias_count):
        for comp in EXPECTED_COMPONENTS:
            plan.append((checks[comp], tag_targets[comp][2 + idx]))
    return plan


def promote_tag(check: DigestCheck, target: PromotionTarget, runner=None) -> str:
    try:
        version_helper.validate_docker_tag(target.tag)
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc
    ref = f"{target.name}:{target.tag}"
    existing = _existing_tag_digest(check.image, target.tag, runner)
    if existing is not None:
        current = normalize_digest(existing)
        if current != check.digest and _is_immutable_pin(target.tag):
            raise DockerPublishError(
                f"immutable pin {target.tag!r} already points elsewhere on {check.image}"
            )
        if current == check.digest:
            return ref
    _run_crane(["tag", check.reference, target.tag], runner)
    resolved = _run_crane(["digest", ref], runner)
    if normalize_digest(resolved) != check.digest:
        raise DockerPublishError(
            f"tag {target.tag!r} on {check.image} resolved elsewhere"
        )
    return ref


def promote_images(
    by_component: dict[str, BuildEvidence],
    *,
    release_tag: str,
    channel: str,
    short_sha: str,
    sha: str | None = None,
    alias_eligible: bool = False,
    alias_eligibility: dict[str, bool] | None = None,
    runner=None,
    output_path: str | None = None,
) -> list[str]:
    target_sha = sha or (by_component.get("api").sha if "api" in by_component else None)
    if not target_sha:
        raise DockerPublishError("sha is required for promotion")
    validate_coordinates(
        release_tag=release_tag,
        channel=channel,
        sha=target_sha,
        short_sha=short_sha,
    )
    if len(by_component) != len(EXPECTED_COMPONENTS):
        raise DockerPublishError(
            f"expected exactly {len(EXPECTED_COMPONENTS)} components, got {len(by_component)}"
        )
    for comp in EXPECTED_COMPONENTS:
        if comp not in by_component:
            raise DockerPublishError(f"missing evidence for component {comp!r}")
        if by_component[comp].sha != target_sha:
            raise DockerPublishError(
                f"component {comp!r} sha {by_component[comp].sha!r} does not match expected sha {target_sha!r}"
            )

    plan = plan_promotion(
        by_component,
        release_tag=release_tag,
        channel=channel,
        short_sha=short_sha,
        alias_eligible=alias_eligible,
        alias_eligibility=alias_eligibility,
    )

    seen_tags: set[tuple[str, str]] = set()
    for check, target in plan:
        key = (check.image, target.tag)
        if key in seen_tags:
            raise DockerPublishError(f"duplicate promotion tag {target.tag!r} seen twice for {check.image}")
        seen_tags.add(key)

    immutable_pins = [(check, target) for check, target in plan if _is_immutable_pin(target.tag)]
    preflight_immutable_pins(immutable_pins, runner=runner)

    pushed: list[str] = []
    for check, target in plan:
        ref = f"{target.name}:{target.tag}"
        try:
            promoted_ref = promote_tag(check, target, runner=runner)
            pushed.append(promoted_ref)
        except Exception as exc:
            raise DockerPublishError(
                f"promotion failed on {ref}: {exc}; verified tags before failure: {pushed}"
            ) from exc

    if output_path:
        outputs = {
            "api_reference": by_component["api"].image + "@" + by_component["api"].digest,
            "api_digest": by_component["api"].digest,
            "migrate_reference": by_component["migrate"].image + "@" + by_component["migrate"].digest,
            "migrate_digest": by_component["migrate"].digest,
            "converter_reference": by_component["converter"].image + "@" + by_component["converter"].digest,
            "converter_digest": by_component["converter"].digest,
            "release_tag": release_tag,
            "sha": by_component["api"].sha,
            "promoted": ",".join(pushed),
        }
        try:
            with open(output_path, "a", encoding="utf-8") as handle:
                for key, value in outputs.items():
                    handle.write(f"{key}={value}\n")
        except OSError as exc:
            raise DockerPublishError(f"failed to write output file {output_path!r}: {exc}") from exc

    return pushed


def _write_github_outputs(path: str, outputs: dict[str, str]) -> None:
    if not path:
        return
    try:
        with open(path, "a", encoding="utf-8") as handle:
            for key, value in outputs.items():
                if "\n" in value:
                    raise DockerPublishError(f"github output value for {key!r} contains a newline")
                handle.write(f"{key}={value}\n")
    except OSError as exc:
        raise DockerPublishError(f"failed to write output file {path!r}: {exc}") from exc


def _digest_command(args: argparse.Namespace) -> int:
    check = parse_digest(args.digest, args.image)
    verify_digest(
        check,
        expected_version=args.expected_version,
        expected_revision=args.expected_revision,
    )
    print(check.reference)
    return 0


def _write_evidence_command(args: argparse.Namespace) -> int:
    write_evidence(
        component=args.component,
        image=args.image,
        digest=args.digest,
        release=args.release,
        sha=args.sha,
        output_path=args.output,
    )
    return 0


def _promote_command(args: argparse.Namespace) -> int:
    evidence_paths = []
    for entry in args.evidence:
        if isinstance(entry, list):
            evidence_paths.extend(entry)
        else:
            evidence_paths.append(entry)
    evidence_items = [load_evidence(path) for path in evidence_paths]
    by_component = validate_evidence_set(
        evidence_items,
        expected_image_base=args.expected_image_base,
        expected_release=args.release_tag,
        expected_sha=args.sha,
    )
    alias_eligibility = None
    if args.channel == "stable":
        latest_flag = getattr(args, "alias_latest_eligible", None)
        major_flag = getattr(args, "alias_major_eligible", None)
        minor_flag = getattr(args, "alias_minor_eligible", None)
        if any(flag is not None for flag in (latest_flag, major_flag, minor_flag)):
            parsed = _parse_canonical_release(args.release_tag)
            alias_eligibility = {
                "latest": bool(latest_flag),
                str(parsed.major): bool(major_flag),
                f"{parsed.major}.{parsed.minor}": bool(minor_flag),
            }
    pushed = promote_images(
        by_component,
        release_tag=args.release_tag,
        channel=args.channel,
        short_sha=args.short_sha,
        sha=args.sha,
        alias_eligible=args.alias_eligible,
        alias_eligibility=alias_eligibility,
        output_path=args.github_output or None,
    )
    for tag in pushed:
        print(tag)
    return 0


def _resolve_release_command(args: argparse.Namespace) -> int:
    outputs = resolve_release_tag(args.release_tag, args.repository)
    _write_github_outputs(args.github_output, outputs)
    print(
        f"resolved {outputs['tag']} channel={outputs['channel']} "
        f"branch={outputs['branch']} version={outputs['version']}"
    )
    return 0


def _verify_release_command(args: argparse.Namespace) -> int:
    try:
        with open(args.release_json, "r", encoding="utf-8") as handle:
            release = json.load(handle)
    except OSError as exc:
        raise DockerPublishError(f"failed to read GitHub release metadata: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise DockerPublishError("GitHub release metadata is not valid JSON") from exc
    verify_release_metadata(
        release,
        release_tag=args.release_tag,
        channel=args.channel,
        expected_sha=args.expected_sha,
        event_name=args.event_name or "",
        event_release_tag=args.event_release_tag or "",
    )
    print(
        f"verified published release {args.release_tag} for channel {args.channel} "
        f"at commit {args.expected_sha}"
    )
    return 0


def _verify_request_run_command(args: argparse.Namespace) -> int:
    try:
        with open(args.run_json, "r", encoding="utf-8") as handle:
            run = json.load(handle)
    except OSError as exc:
        raise DockerPublishError(f"failed to read upstream workflow run metadata: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise DockerPublishError("upstream workflow run metadata is not valid JSON") from exc
    try:
        coordinates = request_helper.verify_request_run(
            run,
            expected_run_id=args.expected_run_id,
            expected_event=args.expected_event,
            expected_tag=args.expected_tag,
            expected_event_sha=args.expected_event_sha,
            expected_upstream_sha=args.expected_upstream_sha,
            expected_branch=args.expected_branch,
        )
    except ValueError as exc:
        raise DockerPublishError(f"upstream request verification failed: {exc}") from exc
    print(
        f"verified upstream request {coordinates.event} {coordinates.tag} "
        f"from workflow run {args.expected_run_id}"
    )
    return 0


def _prepare_dockerfile_command(args: argparse.Namespace) -> int:
    try:
        mode = build_helper.prepare_dockerfile(
            args.source, args.target, args.output
        )
    except build_helper.DockerfilePreparationError as exc:
        raise DockerPublishError(str(exc)) from exc
    print(f"prepared Dockerfile target={args.target} mode={mode}")
    return 0


def _evaluate_scans_command(args: argparse.Namespace) -> int:
    try:
        result = scan_helper.evaluate_scan_gate(
            reference=args.reference,
            vuln_report_path=args.vuln_report,
            secret_report_path=args.secret_report,
            vuln_exit_code=args.vuln_exit,
            secret_exit_code=args.secret_exit,
            component=args.component,
            platform=args.platform,
            vuln_log_path=getattr(args, "vuln_log", None),
            secret_log_path=getattr(args, "secret_log", None),
        )
    except (scan_helper.ScanValidationError, ValueError) as exc:
        raise DockerPublishError(str(exc)) from exc
    for line in scan_helper.format_diagnostics(result):
        if result.failed:
            print(f"::error::{line}", file=sys.stderr)
        else:
            print(line)
    return 1 if result.failed else 0


def _alias_eligibility_command(args: argparse.Namespace) -> int:
    try:
        with open(args.releases_file, "r", encoding="utf-8") as handle:
            raw_releases = handle.read()
    except (OSError, UnicodeDecodeError) as exc:
        raise DockerPublishError(f"failed to read published releases file: {exc}") from exc
    try:
        releases = version_helper.parse_release_metadata_stream(raw_releases)
        parsed = version_helper.parse_release_tag(args.release_tag)
        resolutions = version_helper.alias_eligibility_map(
            releases,
            release_tag=args.release_tag,
            channel=args.channel,
        )
    except ValueError as exc:
        raise DockerPublishError(str(exc)) from exc

    def render(value: bool) -> str:
        return "true" if value else "false"

    if args.channel == "stable":
        minor_key = f"{parsed.major}.{parsed.minor}"
        major_key = str(parsed.major)
        alias_values = {
            minor_key: resolutions[minor_key][0],
            major_key: resolutions[major_key][0],
            "latest": resolutions["latest"][0],
        }
        outputs = {
            "eligible": render(alias_values["latest"]),
            "eligible_channel": "false",
            "eligible_minor": render(alias_values[minor_key]),
            "eligible_major": render(alias_values[major_key]),
            "eligible_latest": render(alias_values["latest"]),
        }
        eligible_aliases = [
            alias for alias in (minor_key, major_key, "latest") if alias_values[alias]
        ]
        ineligible_aliases = [
            alias for alias in (minor_key, major_key, "latest") if not alias_values[alias]
        ]
        if eligible_aliases:
            print(
                f"aliases {eligible_aliases!r} are eligible for {args.release_tag}"
            )
        if ineligible_aliases:
            newest = {
                alias: resolutions[alias][1]
                for alias in ineligible_aliases
            }
            print(
                f"aliases {ineligible_aliases!r} will not be moved: release "
                f"{args.release_tag} is not the newest published release in "
                f"their scope (newest {newest})"
            )
        _write_github_outputs(args.github_output, outputs)
        return 0

    channel_result = resolutions[args.channel]
    eligible, latest = channel_result
    outputs = {
        "eligible": render(eligible),
        "eligible_channel": render(eligible),
        "eligible_minor": "false",
        "eligible_major": "false",
        "eligible_latest": "false",
    }
    _write_github_outputs(args.github_output, outputs)
    if eligible:
        print(f"channel alias '{args.channel}' is eligible for {args.release_tag}")
    else:
        print(
            f"channel alias '{args.channel}' will not be moved: release "
            f"{args.release_tag} is not the newest published release in its "
            f"channel (newest {latest})"
        )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="docker-publish.py", description="Docker publish scan gate helper")
    subparsers = parser.add_subparsers(dest="command", required=True)

    digest = subparsers.add_parser("verify-digest", help="Validate and verify a pushed by digest build")
    digest.add_argument("--image", required=True)
    digest.add_argument("--digest", required=True)
    digest.add_argument("--expected-version", default=None)
    digest.add_argument("--expected-revision", default=None)
    digest.set_defaults(handler=_digest_command)

    evidence = subparsers.add_parser("write-evidence", help="Write build evidence artifact")
    evidence.add_argument("--component", required=True, choices=list(EXPECTED_COMPONENTS))
    evidence.add_argument("--image", required=True)
    evidence.add_argument("--digest", required=True)
    evidence.add_argument("--release", required=True)
    evidence.add_argument("--sha", required=True)
    evidence.add_argument("--output", required=True)
    evidence.set_defaults(handler=_write_evidence_command)

    promote = subparsers.add_parser("promote", help="Tag approved images without rebuilding")
    promote.add_argument("--evidence", nargs="+", action="append", required=True)
    promote.add_argument("--expected-image-base", required=True)
    promote.add_argument("--release-tag", required=True)
    promote.add_argument("--channel", required=True, choices=list(ALLOWED_CHANNELS))
    promote.add_argument("--short-sha", required=True)
    promote.add_argument("--sha", required=True)
    promote.add_argument("--alias-eligible", action=argparse.BooleanOptionalAction, default=False)
    promote.add_argument("--alias-minor-eligible", action=argparse.BooleanOptionalAction, default=None)
    promote.add_argument("--alias-major-eligible", action=argparse.BooleanOptionalAction, default=None)
    promote.add_argument("--alias-latest-eligible", action=argparse.BooleanOptionalAction, default=None)
    promote.add_argument("--github-output", default="")
    promote.set_defaults(handler=_promote_command)

    resolve = subparsers.add_parser("resolve-release", help="Validate a canonical release tag")
    resolve.add_argument("--release-tag", required=True)
    resolve.add_argument("--repository", default=None)
    resolve.add_argument("--github-output", default="")
    resolve.set_defaults(handler=_resolve_release_command)

    verify_request_run = subparsers.add_parser("verify-request-run", help="Verify upstream Docker publish request run metadata")
    verify_request_run.add_argument("--run-json", required=True)
    verify_request_run.add_argument("--expected-run-id", required=True)
    verify_request_run.add_argument("--expected-event", required=True)
    verify_request_run.add_argument("--expected-tag", required=True)
    verify_request_run.add_argument("--expected-event-sha", default="")
    verify_request_run.add_argument("--expected-upstream-sha", required=True)
    verify_request_run.add_argument("--expected-branch", required=True)
    verify_request_run.set_defaults(handler=_verify_request_run_command)

    verify_release = subparsers.add_parser("verify-release", help="Verify published GitHub release metadata")
    verify_release.add_argument("--release-json", required=True)
    verify_release.add_argument("--release-tag", required=True)
    verify_release.add_argument("--channel", required=True, choices=list(ALLOWED_CHANNELS))
    verify_release.add_argument("--expected-sha", required=True)
    verify_release.add_argument("--event-name", default="")
    verify_release.add_argument("--event-release-tag", default="")
    verify_release.set_defaults(handler=_verify_release_command)

    prepare = subparsers.add_parser("prepare-dockerfile", help="Prepare a trusted build Dockerfile")
    prepare.add_argument("--source", required=True)
    prepare.add_argument("--target", required=True)
    prepare.add_argument("--output", required=True)
    prepare.set_defaults(handler=_prepare_dockerfile_command)

    scans = subparsers.add_parser("evaluate-scans", help="Evaluate exact-digest vulnerability and secret scans")
    scans.add_argument("--reference", required=True)
    scans.add_argument("--component", default=None)
    scans.add_argument("--platform", default=PLATFORM)
    scans.add_argument("--vuln-report", required=True)
    scans.add_argument("--vuln-exit", required=True, type=int)
    scans.add_argument("--vuln-log", default=None)
    scans.add_argument("--secret-report", required=True)
    scans.add_argument("--secret-exit", required=True, type=int)
    scans.add_argument("--secret-log", default=None)
    scans.set_defaults(handler=_evaluate_scans_command)

    alias = subparsers.add_parser("alias-eligibility", help="Decide whether a release may move its channel alias")
    alias.add_argument("--release-tag", required=True)
    alias.add_argument("--channel", required=True, choices=list(ALLOWED_CHANNELS))
    alias.add_argument("--releases-file", required=True)
    alias.add_argument("--github-output", default="")
    alias.set_defaults(handler=_alias_eligibility_command)

    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return args.handler(args)
    except (DockerPublishError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
