#!/usr/bin/env python3
"""Docker publish gate helper for fake-filesystem-for-agents.

Complete-set publication gate for the api/migrate/converter release unit.
Builds push by digest, crane verifies the exact single-platform remote
digest, Trivy scans gate promotion, and crane tags promote verified images
without rebuilding.

Stdlib only. Fail-closed: any validation, registry, or promotion anomaly
raises DockerPublishError and exits non-zero.
"""
from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from dataclasses import dataclass


DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}\Z")
IMAGE_RE = re.compile(r"^[a-z0-9]+(?:[._-][a-z0-9]+)*(?::[0-9]+)?/[a-z0-9]+(?:[._/-][a-z0-9]+)*$")
PLATFORM = "linux/amd64"
IMMUTABLE_PIN_RE = re.compile(
    r"^(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-(?:alpha)\.[1-9][0-9]*)?-[0-9a-f]{12}\Z"
)
EXPECTED_COMPONENTS = ("api", "migrate", "converter")
ALLOWED_CHANNELS = ("stable", "alpha")
SHA_RE = re.compile(r"^[0-9a-f]{40}\Z")
SHORT_SHA_RE = re.compile(r"^[0-9a-f]{12}\Z")
RELEASE_TAG_RE = re.compile(
    r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(alpha)\.([1-9][0-9]*))?\Z"
)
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
REGISTRY_ABSENCE_PATTERNS = (
    re.compile(r"\b(?:manifest_unknown|name_unknown|manifest unknown)\b", re.IGNORECASE),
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
    return f"release tag {value!r} is not a canonical release tag (vX.Y.Z or vX.Y.Z-alpha.N)"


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


def verify_digest(check: DigestCheck, runner=None) -> DigestCheck:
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
    return check


def _is_immutable_pin(tag: str) -> bool:
    return IMMUTABLE_PIN_RE.match(tag or "") is not None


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
    for pattern in REGISTRY_FAILURE_PATTERNS:
        if pattern.search(err_text):
            raise DockerPublishError(
                f"crane digest {image}:{tag} failed with registry or network error: {err_text}"
            )
    for pattern in REGISTRY_ABSENCE_PATTERNS:
        if pattern.search(err_text):
            return None
    raise DockerPublishError(
        f"crane digest {image}:{tag} failed with unclassified error: {err_text}"
    )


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
        raise DockerPublishError(f"channel {channel!r} is not stable or alpha")
    match = RELEASE_TAG_RE.match(release_tag or "")
    if match is None:
        raise DockerPublishError(_canonical_release_tag_error(release_tag))
    prerelease_channel = match.group(4)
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


def promotion_tags(
    *, image: str, release_tag: str, channel: str, short_sha: str, alias_eligible: bool
) -> list[PromotionTarget]:
    name = (image or "").strip().lower()
    if IMAGE_RE.match(name) is None:
        raise DockerPublishError(f"image {image!r} is not a registry repository")
    if not SHORT_SHA_RE.match(short_sha or ""):
        raise DockerPublishError("short sha must be twelve lowercase hex characters")
    if channel not in ALLOWED_CHANNELS:
        raise DockerPublishError(f"channel {channel!r} is not stable or alpha")
    match = RELEASE_TAG_RE.match(release_tag or "")
    if match is None:
        raise DockerPublishError(_canonical_release_tag_error(release_tag))
    prerelease_channel = match.group(4)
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
    raw = (release_tag or "").lstrip("v")
    major = int(match.group(1))
    minor = int(match.group(2))
    version = raw
    targets = [
        PromotionTarget(name, version),
        PromotionTarget(name, f"{version}-{short_sha}"),
    ]
    if alias_eligible:
        if channel == "stable":
            targets.extend(
                [
                    PromotionTarget(name, f"{major}.{minor}"),
                    PromotionTarget(name, str(major)),
                    PromotionTarget(name, "latest"),
                ]
            )
        else:
            targets.append(PromotionTarget(name, channel))
    return targets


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
    if not RELEASE_TAG_RE.match(release or ""):
        raise DockerPublishError(_canonical_release_tag_error(release))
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
    if not RELEASE_TAG_RE.match(str(release)):
        raise DockerPublishError(f"{_canonical_release_tag_error(release)} in {path!r}")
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
    if not RELEASE_TAG_RE.match(expected_release or ""):
        raise DockerPublishError(_canonical_release_tag_error(expected_release))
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
    alias_eligible: bool,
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
        )
        for comp in EXPECTED_COMPONENTS
    }
    plan: list[tuple[DigestCheck, PromotionTarget]] = []
    for comp in EXPECTED_COMPONENTS:
        plan.append((checks[comp], tag_targets[comp][0]))
        plan.append((checks[comp], tag_targets[comp][1]))
    if alias_eligible:
        alias_count = len(tag_targets[EXPECTED_COMPONENTS[0]]) - 2
        for idx in range(alias_count):
            for comp in EXPECTED_COMPONENTS:
                plan.append((checks[comp], tag_targets[comp][2 + idx]))
    return plan


def promote_tag(check: DigestCheck, target: PromotionTarget, runner=None) -> str:
    if not target.tag or "/" in target.tag or " " in target.tag:
        raise DockerPublishError(f"tag {target.tag!r} is not a valid tag name")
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
    alias_eligible: bool,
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


def _digest_command(args: argparse.Namespace) -> int:
    check = parse_digest(args.digest, args.image)
    verify_digest(check)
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
    pushed = promote_images(
        by_component,
        release_tag=args.release_tag,
        channel=args.channel,
        short_sha=args.short_sha,
        sha=args.sha,
        alias_eligible=args.alias_eligible,
        output_path=args.github_output or None,
    )
    for tag in pushed:
        print(tag)
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="docker-publish.py", description="Docker publish scan gate helper")
    subparsers = parser.add_subparsers(dest="command", required=True)

    digest = subparsers.add_parser("verify-digest", help="Validate and verify a pushed by digest build")
    digest.add_argument("--image", required=True)
    digest.add_argument("--digest", required=True)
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
    promote.add_argument("--github-output", default="")
    promote.set_defaults(handler=_promote_command)

    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return args.handler(args)
    except DockerPublishError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
