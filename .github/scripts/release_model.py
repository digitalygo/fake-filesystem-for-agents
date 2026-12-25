#!/usr/bin/env python3
"""Pure release versioning, commit classification, and release-note helpers."""

from __future__ import annotations

import re
from dataclasses import dataclass, replace
from typing import Callable

RELEASE_BRANCHES = ("dev", "alpha", "beta", "main")
PRERELEASE_CHANNELS = ("dev", "alpha", "beta")
RELEASE_NOTE_TYPES = ("feat", "fix", "chore", "refactor", "build")

_NUMBER = r"(0|[1-9][0-9]*)"
_BUILD_IDENTIFIER = r"[0-9A-Za-z-]+"
TAG_RE = re.compile(
    rf"^v?(?P<major>{_NUMBER})\.(?P<minor>{_NUMBER})\.(?P<patch>{_NUMBER})"
    rf"(?:-(?P<channel>dev|alpha|beta)\.(?P<number>[1-9][0-9]*))?"
    rf"(?:\+(?P<build>{_BUILD_IDENTIFIER}(?:\.{_BUILD_IDENTIFIER})*))?$"
)
CONVENTIONAL_RE = re.compile(
    r"^(?P<type>[A-Za-z]+)(?:\((?P<scope>[^()\r\n]+)\))?"
    r"(?P<breaking>!)?: (?P<description>.+)$"
)
FOOTER_LINE_RE = re.compile(
    r"^(?:(?P<breaking_token>BREAKING CHANGE|BREAKING-CHANGE)"
    r":[ \t]+(?P<breaking_value>\S.*)|"
    r"(?!BREAKING-CHANGE(?![A-Za-z0-9-]))"
    r"(?P<token>[A-Za-z][A-Za-z0-9-]*)(?::[ \t]+|[ \t]+#)(?P<value>.*))$"
)
BREAKING_TOKENS = ("BREAKING CHANGE", "BREAKING-CHANGE")
RELEASE_COMMIT_RE = re.compile(r"^chore\(release\):", re.IGNORECASE)
SKIP_CI_RE = re.compile(r"\[skip ci\]", re.IGNORECASE)
SKIP_RELEASE_RE = re.compile(r"\[skip release\]", re.IGNORECASE)
PR_REF_RE = re.compile(r"\s*\(#([1-9][0-9]*)\)\s*$")


class ReleaseError(RuntimeError):
    """Release policy or external-operation failure."""


@dataclass(frozen=True)
class Version:
    major: int
    minor: int
    patch: int
    channel: str = ""
    number: int = 0
    build: str = ""

    @property
    def core(self) -> tuple[int, int, int]:
        return (self.major, self.minor, self.patch)

    @property
    def is_prerelease(self) -> bool:
        return bool(self.channel)

    @property
    def tag(self) -> str:
        return f"v{self}"

    @property
    def precedence_key(self) -> tuple[int, int, int, int, str, int]:
        if self.channel:
            return (
                self.major,
                self.minor,
                self.patch,
                0,
                self.channel,
                self.number,
            )
        return (self.major, self.minor, self.patch, 1, "", 0)

    def __lt__(self, other: object) -> bool:
        if not isinstance(other, Version):
            return NotImplemented
        return self.precedence_key < other.precedence_key

    def __le__(self, other: object) -> bool:
        if not isinstance(other, Version):
            return NotImplemented
        return self.precedence_key <= other.precedence_key

    def __gt__(self, other: object) -> bool:
        if not isinstance(other, Version):
            return NotImplemented
        return self.precedence_key > other.precedence_key

    def __ge__(self, other: object) -> bool:
        if not isinstance(other, Version):
            return NotImplemented
        return self.precedence_key >= other.precedence_key

    def __str__(self) -> str:
        core = f"{self.major}.{self.minor}.{self.patch}"
        rendered = (
            f"{core}-{self.channel}.{self.number}" if self.channel else core
        )
        return f"{rendered}+{self.build}" if self.build else rendered


@dataclass(frozen=True)
class Commit:
    sha: str
    message: str
    type: str
    scope: str
    description: str
    bump: int
    breaking: bool
    breaking_detail: str
    skip_ci: bool
    skip_release: bool
    is_release_commit: bool


@dataclass(frozen=True)
class ReleasePlan:
    version: Version
    previous_tag: str | None
    commits: tuple[Commit, ...]


def parse_version(tag: str) -> Version | None:
    if not isinstance(tag, str):
        return None
    match = TAG_RE.fullmatch(tag)
    if match is None:
        return None
    return Version(
        int(match.group("major")),
        int(match.group("minor")),
        int(match.group("patch")),
        match.group("channel") or "",
        int(match.group("number") or 0),
        match.group("build") or "",
    )


def bump_core(core: tuple[int, int, int], bump: int) -> tuple[int, int, int]:
    major, minor, patch = core
    if bump == 3:
        return (major + 1, 0, 0)
    if bump == 2:
        return (major, minor + 1, 0)
    return (major, minor, patch + 1)


def advance_version(version: Version) -> Version:
    if version.channel:
        return replace(version, number=version.number + 1, build="")
    return replace(version, patch=version.patch + 1, build="")


def _fence_opening(line: str) -> tuple[str, int] | None:
    stripped = line.strip()
    if not stripped or stripped[0] not in "`~":
        return None
    character = stripped[0]
    length = len(stripped) - len(stripped.lstrip(character))
    if length < 3:
        return None
    if character == "`" and "`" in stripped[length:]:
        return None
    return character, length


def _fence_closes(line: str, fence: tuple[str, int]) -> bool:
    stripped = line.strip()
    character, length = fence
    if not stripped or stripped[0] != character:
        return False
    count = len(stripped) - len(stripped.lstrip(character))
    if count < length:
        return False
    return not stripped[count:].strip()


def _footer_match(line: str) -> tuple[str, str] | None:
    match = FOOTER_LINE_RE.match(line)
    if match is None:
        return None
    if match.group("breaking_token") is not None:
        return (
            match.group("breaking_token"),
            match.group("breaking_value").strip(),
        )
    return match.group("token"), match.group("value").strip()


def _footer_paragraph_entries(
    paragraph: list[str],
) -> list[tuple[str, str]]:
    first = _footer_match(paragraph[0])
    if first is None:
        return []
    entries: list[tuple[str, str]] = []
    token, value = first
    values = [value]
    fence: tuple[str, int] | None = None
    for line in paragraph[1:]:
        if fence is not None:
            if _fence_closes(line, fence):
                fence = None
            values.append(line.strip())
            continue
        opening = _fence_opening(line)
        if opening is not None:
            fence = opening
            values.append(line.strip())
            continue
        match = _footer_match(line)
        if match is not None:
            entries.append((token, "\n".join(values).strip()))
            token, value = match
            values = [value]
        else:
            values.append(line.strip())
    entries.append((token, "\n".join(values).strip()))
    return entries


def _footer_entries(message: str) -> list[tuple[str, str]]:
    lines = message.splitlines()
    while lines and not lines[-1].strip():
        lines.pop()
    if len(lines) < 3:
        return []
    fence: tuple[str, int] | None = None
    for start, line in enumerate(lines):
        if fence is not None:
            if _fence_closes(line, fence):
                fence = None
            continue
        opening = _fence_opening(line)
        if opening is not None:
            fence = opening
            continue
        if (
            start < 2
            or lines[start - 1].strip()
            or _footer_match(line) is None
        ):
            continue
        return _footer_paragraph_entries(lines[start:])
    return []


def _breaking_footer(message: str) -> str | None:
    for token, value in _footer_entries(message):
        if token in BREAKING_TOKENS:
            return value
    return None


def parse_commit(sha: str, message: str) -> Commit:
    skip_ci = bool(SKIP_CI_RE.search(message))
    skip_release = bool(SKIP_RELEASE_RE.search(message))
    first_line = message.splitlines()[0].strip() if message.strip() else ""
    match = CONVENTIONAL_RE.fullmatch(first_line)
    kind = scope = description = breaking_detail = ""
    breaking = False
    is_release_commit = bool(RELEASE_COMMIT_RE.match(first_line))
    bump = 0
    if match is not None:
        kind = match.group("type").lower()
        scope = match.group("scope") or ""
        description = match.group("description").strip()
        breaking = bool(match.group("breaking"))
        footer_detail = _breaking_footer(message)
        if footer_detail is not None:
            breaking = True
            breaking_detail = footer_detail
        if not skip_ci:
            if kind in ("feat", "fix"):
                if breaking:
                    bump = 3
                elif kind == "feat":
                    bump = 2
                else:
                    bump = 1
            elif kind in ("chore", "refactor", "build"):
                bump = 1
    return Commit(
        sha=sha,
        message=message,
        type=kind,
        scope=scope,
        description=description,
        bump=bump,
        breaking=breaking,
        breaking_detail=breaking_detail,
        skip_ci=skip_ci,
        skip_release=skip_release,
        is_release_commit=is_release_commit,
    )

def _legacy_tag_order(item: tuple[Version, str, str]) -> tuple[bool, str]:
    return (item[1].startswith("v"), item[1])


def _authoritative_equal_precedence_tag(
    candidates: list[tuple[Version, str, str]],
    publication_order: dict[str, tuple[object, int]] | None,
    distance: Callable[[str], int] | None,
    is_ancestor: Callable[[str, str], bool] | None,
) -> tuple[Version, str, str] | None:
    def local_authority(
        items: list[tuple[Version, str, str]],
    ) -> tuple[Version, str, str] | None:
        if is_ancestor is not None:
            commits = {item[2] for item in items}
            descendants = [
                item
                for item in items
                if all(
                    other == item[2] or is_ancestor(other, item[2])
                    for other in commits
                )
            ]
            if len(descendants) == 1:
                return descendants[0]
        if distance is not None:
            ranked = [(distance(item[2]), item) for item in items]
            minimum = min(score for score, _ in ranked)
            closest = [item for score, item in ranked if score == minimum]
            if len(closest) == 1:
                return closest[0]
        return None

    if publication_order:
        published = [
            item
            for item in candidates
            if item[1] in publication_order
        ]
        if published:
            top_key = max(
                publication_order[item[1]] for item in published
            )
            top = [
                item
                for item in published
                if publication_order[item[1]] == top_key
            ]
            if len(top) == 1:
                return top[0]
            local = local_authority(top)
            if local is not None:
                return local
            return max(top, key=_legacy_tag_order)
    local = local_authority(candidates)
    if local is not None:
        return local
    return None


def _latest_tag(
    tags: list[tuple[Version, str, str]],
    channel: str | None,
    *,
    publication_order: dict[str, tuple[object, int]] | None = None,
    distance: Callable[[str], int] | None = None,
    is_ancestor: Callable[[str, str], bool] | None = None,
) -> tuple[Version, str, str] | None:
    matching = [item for item in tags if item[0].channel == (channel or "")]
    if not matching:
        return None
    if channel is None:
        precedence = lambda item: item[0].core
    else:
        precedence = lambda item: (item[0].core, item[0].number)
    top = max(precedence(item) for item in matching)
    candidates = [
        item for item in matching if precedence(item) == top
    ]
    if len(candidates) == 1:
        return candidates[0]
    if any(item[0].build for item in candidates):
        authoritative = _authoritative_equal_precedence_tag(
            candidates, publication_order, distance, is_ancestor
        )
        if authoritative is not None:
            return authoritative
    return max(candidates, key=_legacy_tag_order)


def plan_release(
    branch: str,
    head_sha: str,
    reachable: dict[str, str],
    head_commit_message: str,
    load_commits: Callable[[str], list[Commit]],
    distance: Callable[[str], int],
    *,
    counter_tags: dict[str, str] | None = None,
    publication_order: dict[str, tuple[object, int]] | None = None,
    is_ancestor: Callable[[str, str], bool] | None = None,
) -> ReleasePlan | None:
    if branch not in RELEASE_BRANCHES:
        raise ReleaseError(f"unsupported releasing branch: {branch}")
    if parse_commit(head_sha, head_commit_message).skip_ci:
        return None
    tags: list[tuple[Version, str, str]] = []
    for tag, commit in reachable.items():
        version = parse_version(tag)
        if version is not None:
            tags.append((version, tag, commit))
    counter_entries: list[tuple[Version, str, str]] = []
    if counter_tags is None:
        counter_entries = tags
    else:
        for tag, commit in counter_tags.items():
            version_entry = parse_version(tag)
            if version_entry is not None:
                counter_entries.append((version_entry, tag, commit))
    stable = _latest_tag(
        tags,
        None,
        publication_order=publication_order,
        distance=distance,
        is_ancestor=is_ancestor,
    )
    channel = (
        _latest_tag(
            tags,
            branch,
            publication_order=publication_order,
            distance=distance,
            is_ancestor=is_ancestor,
        )
        if branch != "main"
        else None
    )

    bases: list[tuple[int, int, tuple[Version, str, str]]] = []
    if stable is not None:
        bases.append((distance(stable[2]), 0, stable))
    if channel is not None:
        bases.append((distance(channel[2]), 1, channel))
    previous = min(bases, key=lambda item: (item[0], item[1], item[2][1]))[2] if bases else None

    revision = (
        f"{previous[2]}..{head_sha}" if previous is not None else head_sha
    )
    commits = load_commits(revision)
    if not any(
        commit.bump > 0 and not commit.skip_release and not commit.skip_ci
        for commit in commits
    ):
        return None

    if stable is not None:
        stable_revision = (
            f"{stable[2]}..{head_sha}" if stable[2] != head_sha else ""
        )
        stable_commits = load_commits(stable_revision) if stable_revision else []
        highest = max((commit.bump for commit in stable_commits), default=0)
        if highest == 0:
            return None
        core = bump_core(stable[0].core, highest)
    else:
        prerelease_entries = [item for item in tags if item[0].channel]
        prerelease_cores = [item[0].core for item in prerelease_entries]
        core = max((1, 0, 0), max(prerelease_cores, default=(0, 0, 0)))
        if prerelease_entries:
            highest = max((commit.bump for commit in commits), default=0)
            if highest:
                core = max(core, bump_core((1, 0, 0), highest))

    if branch == "main":
        version = Version(*core)
    else:
        counter = max(
            (
                item[0].number
                for item in counter_entries
                if item[0].channel == branch and item[0].core == core
            ),
            default=0,
        )
        version = Version(*core, branch, counter + 1)

    notes_commits = tuple(
        commit
        for commit in commits
        if commit.bump > 0
        and commit.type in RELEASE_NOTE_TYPES
        and not commit.skip_ci
        and not commit.is_release_commit
    )
    return ReleasePlan(
        version=version,
        previous_tag=previous[1] if previous is not None else None,
        commits=notes_commits,
    )


def _commit_link(repository: str, commit: Commit) -> str:
    return f"([{commit.sha[:7]}](https://github.com/{repository}/commit/{commit.sha}))"


def _description(commit: Commit, repository: str) -> str:
    description = commit.description
    pr_link = ""
    match = PR_REF_RE.search(description)
    if match is not None:
        number = match.group(1)
        description = description[: match.start()].rstrip()
        pr_link = f" ([#{number}](https://github.com/{repository}/issues/{number}))"
    scope = f"**{commit.scope}:** " if commit.scope else ""
    return f"{scope}{description}{pr_link}"


def build_release_notes(
    repository: str, plan: ReleasePlan, release_date: str
) -> str:
    tag = plan.version.tag
    if plan.previous_tag:
        compare = (
            f"https://github.com/{repository}/compare/"
            f"{plan.previous_tag}...{tag}"
        )
        lines = [f"# [{plan.version}]({compare}) ({release_date})"]
    else:
        lines = [f"# {plan.version} ({release_date})"]
    sections = (
        ("feat", "Features"),
        ("fix", "Bug Fixes"),
        ("chore", "Miscellaneous Chores"),
        ("refactor", "Code Refactoring"),
        ("build", "Build System"),
    )
    for kind, title in sections:
        entries = [commit for commit in plan.commits if commit.type == kind]
        if not entries:
            continue
        lines.extend(["", f"### {title}", ""])
        for commit in entries:
            lines.append(
                f"* {_description(commit, repository)} {_commit_link(repository, commit)}"
            )
    breaking = [
        commit
        for commit in plan.commits
        if commit.type in ("feat", "fix") and commit.breaking
    ]
    if breaking:
        lines.extend(["", "### BREAKING CHANGES", ""])
        for commit in breaking:
            detail = commit.breaking_detail or commit.description
            scope = f"**{commit.scope}:** " if commit.scope else ""
            lines.append(
                f"* {scope}{detail} {_commit_link(repository, commit)}"
            )
    return "\n".join(lines) + "\n"


def occupied_versions(names: set[str] | list[str]) -> set[str]:
    occupied: set[str] = set()
    for name in names:
        version = parse_version(name)
        if version is not None:
            occupied.add(str(version))
    return occupied


def advance_past_occupied(
    version: Version, occupied: set[str], log: Callable[[str], None]
) -> Version:
    while str(version) in occupied:
        next_version = advance_version(version)
        log(
            f"Release version {version.tag} already exists as a tag or release; "
            f"advancing to {next_version.tag}"
        )
        version = next_version
    return version
