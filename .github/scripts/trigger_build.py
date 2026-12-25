#!/usr/bin/env python3
"""Push one empty chore commit to a validated releasing branch."""

from __future__ import annotations

import base64
import os
import re
import subprocess
import sys
from pathlib import Path

RELEASE_BRANCHES = ("dev", "alpha", "beta", "main")
TRIGGER_MESSAGE = "chore: trigger release and build pipeline"
MAX_PUSH_ATTEMPTS = 5
BOT_NAME = "github-actions[bot]"
BOT_EMAIL = "41898282+github-actions[bot]@users.noreply.github.com"
REQUEST_COMMITTER_PREFIX = "github-actions[bot] trigger-run-"


class TriggerError(RuntimeError):
    """Trigger policy or Git failure."""


class GitError(TriggerError):
    def __init__(self, args: tuple[str, ...], detail: str, returncode: int | None):
        self.git_args = args
        self.detail = detail
        self.returncode = returncode
        super().__init__(f"git {_display_args(args)} failed: {detail}")


def resolve_target(event_name: str, ref: str, ref_name: str) -> str:
    if event_name == "repository_dispatch":
        return "main"
    if event_name != "workflow_dispatch":
        raise TriggerError(
            f"unsupported trigger event: {event_name or 'missing'}"
        )
    if ref_name not in RELEASE_BRANCHES:
        raise TriggerError(
            f"manual trigger branch {ref_name!r} is not a releasing branch "
            "(dev, alpha, beta, main)"
        )
    expected = f"refs/heads/{ref_name}"
    if ref != expected:
        raise TriggerError(
            f"manual trigger ref {ref!r} does not match branch {ref_name!r}"
        )
    return ref_name


def _resolve_request(env) -> tuple[str, str, str, str]:
    event_name = env.get("TRIGGER_EVENT_NAME", "")
    ref = env.get("TRIGGER_REF", "")
    ref_name = env.get("TRIGGER_REF_NAME", "")
    source_sha = env.get("TRIGGER_SOURCE_SHA", "")
    target_branch = env.get("TRIGGER_TARGET_BRANCH", "")
    target_ref = env.get("TRIGGER_TARGET_REF", "")
    request_run_id = env.get("TRIGGER_REQUEST_RUN_ID", "")
    branch = resolve_target(event_name, ref, ref_name)
    if re.fullmatch(r"[0-9a-f]{40}", source_sha) is None:
        raise TriggerError(
            "TRIGGER_SOURCE_SHA must identify the exact 40-character trigger commit"
        )
    if re.fullmatch(r"[1-9][0-9]{0,19}", request_run_id) is None:
        raise TriggerError(
            "TRIGGER_REQUEST_RUN_ID must identify the exact upstream workflow run"
        )
    if event_name == "repository_dispatch":
        if ref_name != "alpha" or ref != "refs/heads/alpha":
            raise TriggerError(
                "repository_dispatch trigger requires trusted default branch alpha"
            )
        expected_target_ref = "main"
    else:
        expected_target_ref = source_sha
    if target_branch != branch:
        raise TriggerError(
            f"TRIGGER_TARGET_BRANCH {target_branch!r} does not match trigger "
            f"target branch {branch!r}"
        )
    if target_ref != expected_target_ref:
        raise TriggerError(
            f"TRIGGER_TARGET_REF {target_ref!r} does not match expected target "
            f"{expected_target_ref!r}"
        )
    return event_name, branch, source_sha, request_run_id


def _display_args(args: tuple[str, ...]) -> str:
    safe = [
        "<redacted>" if "extraheader" in arg.lower() else arg for arg in args
    ]
    return " ".join(safe)


def run_git(repo: Path, *args: str) -> str:
    try:
        result = subprocess.run(
            ["git", "-C", str(repo), *args],
            check=True,
            text=True,
            capture_output=True,
        )
    except FileNotFoundError:
        raise TriggerError("required tool git was not found") from None
    except subprocess.CalledProcessError as error:
        parts = [
            part.strip()
            for part in (error.stderr, error.stdout)
            if part and part.strip()
        ]
        raise GitError(args, "\n".join(parts), error.returncode) from None
    return result.stdout


def _is_non_fast_forward(detail: str) -> bool:
    lowered = detail.lower()
    return "non-fast-forward" in lowered or "fetch first" in lowered


def _is_stale_lease(detail: str) -> bool:
    return "stale info" in detail.lower()


def _committer_name(request_run_id: str) -> str:
    return f"{REQUEST_COMMITTER_PREFIX}{request_run_id}"


def _candidate_request_commits(
    workspace: Path, runner, revision: str
) -> list[str]:
    output = runner(
        workspace,
        "log",
        "-z",
        "--format=%H",
        "--fixed-strings",
        f"--grep={TRIGGER_MESSAGE}",
        revision,
    )
    if not output:
        return []
    if not output.endswith("\x00"):
        raise TriggerError("unexpected git log record format")
    commits = output[:-1].split("\x00")
    for commit in commits:
        if re.fullmatch(r"[0-9a-f]{40}", commit) is None:
            raise TriggerError(
                f"unexpected git commit identifier: {commit!r}"
            )
    return commits


def _commit_matches_request(
    workspace: Path,
    runner,
    commit_sha: str,
    request_run_id: str,
    expected_parent: str | None = None,
) -> bool:
    output = runner(
        workspace,
        "show",
        "-z",
        "-s",
        "--format=%H%x00%T%x00%P%x00%an%x00%ae%x00%cn%x00%ce%x00%s",
        commit_sha,
    )
    if not output.endswith("\x00"):
        return False
    fields = output[:-1].split("\x00")
    if len(fields) != 8:
        return False
    (
        actual_sha,
        tree_sha,
        parent_sha,
        author_name,
        author_email,
        committer_name,
        committer_email,
        subject,
    ) = fields
    if actual_sha != commit_sha:
        return False
    if re.fullmatch(r"[0-9a-f]{40}", tree_sha) is None:
        return False
    if re.fullmatch(r"[0-9a-f]{40}", parent_sha) is None:
        return False
    if expected_parent is not None and parent_sha != expected_parent:
        return False
    if author_name != BOT_NAME or author_email != BOT_EMAIL:
        return False
    if committer_name != _committer_name(request_run_id):
        return False
    if committer_email != BOT_EMAIL:
        return False
    if subject != TRIGGER_MESSAGE:
        return False
    parent_tree = runner(
        workspace, "rev-parse", "--verify", f"{parent_sha}^{{tree}}"
    ).strip()
    return parent_tree == tree_sha


def _history_matches_request(
    workspace: Path,
    runner,
    revision: str,
    request_run_id: str,
) -> bool:
    return any(
        _commit_matches_request(workspace, runner, commit_sha, request_run_id)
        for commit_sha in _candidate_request_commits(
            workspace, runner, revision
        )
    )


def _push_was_up_to_date(output: str) -> bool:
    return any(
        line.startswith("=\t") or "[up to date]" in line
        for line in output.splitlines()
    )


def _fetch_target_branch(
    workspace: Path,
    runner,
    auth_config: str,
    branch: str,
) -> str:
    try:
        runner(
            workspace,
            "-c",
            auth_config,
            "fetch",
            "--no-tags",
            "origin",
            f"refs/heads/{branch}",
        )
    except TriggerError as error:
        raise TriggerError(
            f"failed to fetch target branch {branch}: {error}"
        ) from None
    fetched = runner(
        workspace, "rev-parse", "--verify", "FETCH_HEAD^{commit}"
    ).strip()
    if re.fullmatch(r"[0-9a-f]{40}", fetched) is None:
        raise TriggerError(
            f"target branch {branch} did not resolve to an exact commit"
        )
    return fetched


def _verify_target_ancestry(
    workspace: Path,
    runner,
    branch: str,
    base_sha: str,
    fetched: str,
) -> None:
    try:
        runner(workspace, "merge-base", "--is-ancestor", base_sha, fetched)
    except TriggerError as error:
        if getattr(error, "returncode", None) == 1:
            raise TriggerError(
                f"target branch {branch} moved incompatibly: {base_sha} "
                f"is not an ancestor of {fetched}"
            ) from None
        raise


def main(environ=None, *, runner=run_git, log=print):
    env = os.environ if environ is None else environ
    token = (env.get("RELEASE_TOKEN") or "").strip()
    if not token:
        raise TriggerError(
            "RELEASE_TOKEN repository secret is required to push through "
            "branch protection"
        )
    event_name, branch, source_sha, request_run_id = _resolve_request(env)
    workspace_value = env.get("TRIGGER_WORKSPACE", "")
    if not workspace_value:
        raise TriggerError(
            "TRIGGER_WORKSPACE must identify the repository workspace"
        )
    workspace = Path(workspace_value).resolve()
    if not workspace.is_dir():
        raise TriggerError(f"repository workspace does not exist: {workspace}")
    checked_out = runner(workspace, "rev-parse", "HEAD").strip()
    if re.fullmatch(r"[0-9a-f]{40}", checked_out) is None:
        raise TriggerError("checked-out HEAD did not resolve to an exact commit")
    if event_name == "workflow_dispatch" and checked_out != source_sha:
        raise TriggerError(
            f"checked-out commit {checked_out} does not match "
            f"TRIGGER_SOURCE_SHA {source_sha}"
        )
    base_sha = checked_out
    encoded = base64.b64encode(
        f"x-access-token:{token}".encode("utf-8")
    ).decode("ascii")
    header = f"AUTHORIZATION: basic {encoded}"
    auth_config = f"http.https://github.com/.extraheader={header}"
    committer_name = _committer_name(request_run_id)
    author = f"{BOT_NAME} <{BOT_EMAIL}>"
    last_error: TriggerError | None = None
    verified_tip: str | None = None
    for attempt in range(1, MAX_PUSH_ATTEMPTS + 1):
        target_tip = _fetch_target_branch(
            workspace, runner, auth_config, branch
        )
        _verify_target_ancestry(
            workspace, runner, branch, base_sha, target_tip
        )
        if verified_tip is not None and verified_tip != target_tip:
            _verify_target_ancestry(
                workspace, runner, branch, verified_tip, target_tip
            )
        verified_tip = target_tip
        runner(workspace, "reset", "--hard", target_tip)
        verified_base = runner(
            workspace, "rev-parse", "--verify", "HEAD^{commit}"
        ).strip()
        if verified_base != target_tip:
            raise TriggerError(
                f"workspace HEAD did not reset to verified target tip "
                f"{target_tip} on {branch}"
            )
        if _history_matches_request(
            workspace, runner, target_tip, request_run_id
        ):
            log(
                f"Trigger commit for request run {request_run_id} is already "
                f"present on {branch}"
            )
            return branch
        runner(
            workspace,
            "-c",
            f"user.name={committer_name}",
            "-c",
            f"user.email={BOT_EMAIL}",
            "commit",
            "--allow-empty",
            f"--author={author}",
            "-m",
            TRIGGER_MESSAGE,
        )
        commit_sha = runner(
            workspace, "rev-parse", "--verify", "HEAD^{commit}"
        ).strip()
        if re.fullmatch(r"[0-9a-f]{40}", commit_sha) is None:
            raise TriggerError(
                "created trigger commit did not resolve to an exact commit"
            )
        if not _commit_matches_request(
            workspace,
            runner,
            commit_sha,
            request_run_id,
            expected_parent=verified_base,
        ):
            raise TriggerError(
                f"created trigger commit {commit_sha} is not an empty child "
                f"of verified base {verified_base}"
            )
        try:
            push_output = runner(
                workspace,
                "-c",
                auth_config,
                "push",
                "--porcelain",
                f"--force-with-lease=refs/heads/{branch}:{verified_base}",
                "origin",
                f"HEAD:refs/heads/{branch}",
            )
        except TriggerError as error:
            detail = getattr(error, "detail", str(error))
            if not _is_non_fast_forward(detail) and not _is_stale_lease(detail):
                raise
            last_error = error
            if attempt == MAX_PUSH_ATTEMPTS:
                break
            log(
                f"Retrying trigger push to {branch} after non-fast-forward "
                "or stale lease rejection"
            )
            continue
        if _push_was_up_to_date(push_output):
            log(
                f"Trigger commit for request run {request_run_id} is already "
                f"present on {branch}"
            )
            return branch
        log(f"Pushed one empty trigger commit to {branch}")
        return branch
    detail = getattr(last_error, "detail", str(last_error))
    raise TriggerError(
        f"failed to push trigger commit to {branch} after "
        f"{MAX_PUSH_ATTEMPTS} attempts: {detail}"
    )


if __name__ == "__main__":
    try:
        main()
    except TriggerError as error:
        print(f"::error::{error}", file=sys.stderr)
        sys.exit(1)
