"""Bounded, trusted Dockerfile preparation for historical release recovery."""
from __future__ import annotations

import os
import re
import tempfile

MAX_DOCKERFILE_BYTES = 1_000_000
MAX_DOCKERFILE_LINES = 5000
TARGET_RE = re.compile(r"^[a-z0-9][a-z0-9_-]*\Z")
STAGE_RE = re.compile(
    r"^[ \t]*FROM[ \t]+(?P<image>\S+)(?:[ \t]+AS[ \t]+(?P<name>[A-Za-z0-9_.-]+))?[ \t]*\r?\n?$",
    re.IGNORECASE,
)
VERSION_ARG_RE = re.compile(
    r"^[ \t]*ARG[ \t]+DIGITALYGO_CONTAINER_VERSION(?:=|\s|$)", re.MULTILINE
)
VERSION_ENV_RE = re.compile(
    r"^[ \t]*ENV[ \t]+DIGITALYGO_CONTAINER_VERSION(?:=|\s)", re.MULTILINE
)
REVISION_ARG_RE = re.compile(
    r"^[ \t]*ARG[ \t]+DIGITALYGO_CONTAINER_REVISION(?:=|\s|$)", re.MULTILINE
)
OCI_VERSION_LABEL = "org.opencontainers.image.version"
OCI_REVISION_LABEL = "org.opencontainers.image.revision"
INJECTED_LINES = (
    "ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local",
    "ARG DIGITALYGO_CONTAINER_REVISION=unknown",
    "ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}",
    'LABEL org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}" '
    'org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"',
)


class DockerfilePreparationError(ValueError):
    pass


def _target_stage_bounds(lines: list[str], target: str) -> tuple[int, int]:
    starts: list[int] = []
    stage_starts: list[int] = []
    for index, line in enumerate(lines):
        match = STAGE_RE.match(line)
        if match is None:
            continue
        stage_starts.append(index)
        if (match.group("name") or "").lower() == target:
            starts.append(index)
    if not starts:
        raise DockerfilePreparationError(
            f"required Dockerfile target {target!r} was not found"
        )
    if len(starts) > 1:
        raise DockerfilePreparationError(
            f"Dockerfile target {target!r} is defined more than once"
        )
    start = starts[0]
    end = len(lines)
    for index in stage_starts:
        if index > start:
            end = index
            break
    return start, end


def prepare_dockerfile(source_path: str, target: str, output_path: str) -> str:
    if not isinstance(target, str) or TARGET_RE.fullmatch(target) is None:
        raise DockerfilePreparationError(f"Dockerfile target {target!r} is invalid")
    try:
        with open(source_path, "rb") as handle:
            raw = handle.read(MAX_DOCKERFILE_BYTES + 1)
    except OSError as exc:
        raise DockerfilePreparationError(
            f"failed to read source Dockerfile {source_path!r}: {exc}"
        ) from exc
    if len(raw) > MAX_DOCKERFILE_BYTES:
        raise DockerfilePreparationError(
            f"source Dockerfile {source_path!r} exceeds "
            f"{MAX_DOCKERFILE_BYTES} bytes"
        )
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise DockerfilePreparationError(
            f"source Dockerfile {source_path!r} is not valid UTF-8"
        ) from exc
    if not text.strip():
        raise DockerfilePreparationError(
            f"source Dockerfile {source_path!r} is empty"
        )
    lines = text.splitlines(keepends=True)
    if len(lines) > MAX_DOCKERFILE_LINES:
        raise DockerfilePreparationError(
            f"source Dockerfile {source_path!r} exceeds "
            f"{MAX_DOCKERFILE_LINES} lines"
        )
    start, end = _target_stage_bounds(lines, target)
    stage_text = "".join(lines[start:end])

    if "DIGITALYGO_CONTAINER_VERSION" in text:
        required = (
            VERSION_ARG_RE.search(stage_text),
            VERSION_ENV_RE.search(stage_text),
            REVISION_ARG_RE.search(stage_text),
        )
        labels_ok = (
            OCI_VERSION_LABEL in stage_text and OCI_REVISION_LABEL in stage_text
        )
        if any(item is None for item in required) or not labels_ok:
            raise DockerfilePreparationError(
                f"Dockerfile target {target!r} has partial "
                "DIGITALYGO_CONTAINER_VERSION metadata; refusing compatibility injection"
            )
        prepared = text
        mode = "native"
    else:
        if OCI_VERSION_LABEL in text or OCI_REVISION_LABEL in text:
            raise DockerfilePreparationError(
                f"Dockerfile target {target!r} has partial OCI metadata; "
                "refusing compatibility injection"
            )
        original_line = lines[start]
        newline = "\r\n" if original_line.endswith("\r\n") else "\n"
        if not original_line.endswith(("\n", "\r\n")):
            newline = "\n"
        injected = "".join(f"{line}{newline}" for line in INJECTED_LINES)
        prefix = original_line if original_line.endswith(("\n", "\r\n")) else original_line + newline
        prepared = "".join(lines[:start]) + prefix + injected + "".join(lines[start + 1 :])
        mode = "legacy-compatibility-injection"

    directory = os.path.dirname(os.path.abspath(output_path))
    try:
        os.makedirs(directory, exist_ok=True)
        descriptor, temporary = tempfile.mkstemp(
            prefix=".dockerfile.", dir=directory, text=True
        )
        try:
            with os.fdopen(descriptor, "w", encoding="utf-8", newline="") as handle:
                handle.write(prepared)
            os.replace(temporary, output_path)
        except Exception:
            try:
                os.unlink(temporary)
            except OSError:
                pass
            raise
    except OSError as exc:
        raise DockerfilePreparationError(
            f"failed to write prepared Dockerfile {output_path!r}: {exc}"
        ) from exc
    return mode
