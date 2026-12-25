#!/usr/bin/env python3
"""Report weekly vulnerability results in one sanitized issue per scanned branch."""

from __future__ import annotations

import argparse
import os
import re
import sys
from dataclasses import dataclass
from urllib.parse import quote, urlparse

from weekly_common import (
    AUTOMATION_END,
    AUTOMATION_START,
    BOT_ID,
    BOT_LOGIN,
    BOT_TYPE,
    BRANCHES,
    BRANCH_ORDER,
    LABEL,
    LABEL_COLOR,
    LABEL_DESCRIPTION,
    MAX_ISSUE_BODY,
    MAX_ISSUE_PAGES,
    MAX_ISSUE_PAGE_SIZE,
    MAX_ISSUE_READ_BODY,
    MAX_ISSUES,
    PLATFORM,
    REPOSITORY,
    RUN_ATTEMPT_RE,
    RUN_ID_RE,
    SHA_RE,
    WORKFLOW_PATH,
    GitHubClient,
    GitHubError,
    InputError,
    ReportError,
    branch_result_components,
    branch_ref,
    decode_summary,
    marker_line,
    parse_json_text,
    state_line,
)


MARKER_LINE_RE = re.compile(
    r"^<!-- weekly-vulnerability-scan:refs/heads/([A-Za-z0-9._-]+) -->$"
)
STATE_LINE_RE = re.compile(
    r"^<!-- weekly-security-scan-state: (\{[^\n]*\}) -->$", re.MULTILINE
)
RESULT_TEXT = {
    "findings": "vulnerabilities were found",
    "operational": "the scan could not complete",
    "both": "vulnerabilities were found and the scan could not complete",
}


@dataclass(frozen=True)
class IssueState:
    run_id: int
    run_number: int
    run_attempt: int
    sha: str


@dataclass(frozen=True)
class AutomationBlock:
    start: int
    end: int
    state: IssueState


@dataclass(frozen=True)
class MatchedIssue:
    branch: str
    number: int
    issue_state: str
    body: str
    automation: AutomationBlock
    labels: tuple[str, ...] = ()


def _number(value, name, pattern):
    if type(value) is int:
        text = str(value)
    elif isinstance(value, str):
        text = value
    else:
        raise InputError(f"{name} is invalid")
    if pattern.fullmatch(text) is None:
        raise InputError(f"{name} is invalid")
    return int(text)


def _validate_repository(repository):
    if repository != REPOSITORY:
        raise ReportError("weekly reporter requires the canonical repository")


def _workflow_branch(workflow_ref):
    if not isinstance(workflow_ref, str) or not workflow_ref.startswith("refs/heads/"):
        raise ReportError("workflow ref is invalid")
    branch = workflow_ref[len("refs/heads/"):]
    if branch not in BRANCHES:
        raise ReportError("workflow ref branch is invalid")
    return branch


def _is_bot_user(user):
    return (
        isinstance(user, dict)
        and user.get("id") == BOT_ID
        and user.get("login") == BOT_LOGIN
        and user.get("type") == BOT_TYPE
    )


def _run_url(server_url, repository, run_id, run_attempt):
    if not isinstance(server_url, str) or not server_url:
        raise ReportError("server url is invalid")
    parsed = urlparse(server_url)
    if (
        parsed.scheme != "https"
        or not parsed.hostname
        or parsed.username is not None
        or parsed.password is not None
        or parsed.path not in {"", "/"}
        or parsed.params
        or parsed.query
        or parsed.fragment
    ):
        raise ReportError("server url is invalid")
    return (
        f"{server_url.rstrip('/')}/{repository}/actions/runs/"
        f"{run_id}/attempts/{run_attempt}"
    )


def verify_workflow_run(
    client,
    *,
    repository,
    run_id,
    run_number,
    run_attempt,
    workflow_sha,
    workflow_ref,
    event_name,
):
    _validate_repository(repository)
    branch = _workflow_branch(workflow_ref)
    if event_name not in {"schedule", "workflow_dispatch"}:
        raise ReportError("weekly event is invalid")
    if not isinstance(workflow_sha, str) or SHA_RE.fullmatch(workflow_sha) is None:
        raise ReportError("workflow commit is invalid")
    try:
        metadata = client.get_json(
            f"repos/{repository}/actions/runs/{run_id}/attempts/{run_attempt}"
        )
    except GitHubError:
        raise ReportError("workflow run metadata lookup failed") from None
    if not isinstance(metadata, dict):
        raise ReportError("workflow run metadata is invalid")
    try:
        if _number(metadata.get("id"), "workflow run id", RUN_ID_RE) != run_id:
            raise ReportError("workflow run metadata does not match")
        if _number(metadata.get("run_number"), "workflow run number", RUN_ID_RE) != run_number:
            raise ReportError("workflow run metadata does not match")
        if (
            _number(metadata.get("run_attempt"), "workflow run attempt", RUN_ATTEMPT_RE)
            != run_attempt
        ):
            raise ReportError("workflow run metadata does not match")
    except InputError:
        raise ReportError("workflow run metadata is invalid") from None
    if (
        metadata.get("head_sha") != workflow_sha
        or metadata.get("head_branch") != branch
        or metadata.get("event") != event_name
        or metadata.get("path")
        not in {
            WORKFLOW_PATH,
            f"{WORKFLOW_PATH}@{branch}",
            f"{WORKFLOW_PATH}@{branch_ref(branch)}",
        }
    ):
        raise ReportError("workflow run metadata does not match")
    repository_info = metadata.get("repository")
    head_repository = metadata.get("head_repository")
    for value in (repository_info, head_repository):
        if (
            not isinstance(value, dict)
            or not isinstance(value.get("full_name"), str)
            or value["full_name"].lower() != repository.lower()
        ):
            raise ReportError("workflow run metadata does not belong to this repository")
    return branch


def _parse_marker_branch(body):
    matches = []
    for line in body.splitlines():
        match = MARKER_LINE_RE.fullmatch(line)
        if match is not None:
            matches.append(match.group(1))
    if not matches:
        return None
    if len(matches) != 1 or matches[0] not in BRANCHES:
        raise ReportError("existing issue marker is malformed or ambiguous")
    return matches[0]


def parse_automation(body, branch):
    start_matches = list(re.finditer(r"(?m)^" + re.escape(AUTOMATION_START) + r"$", body))
    end_matches = list(re.finditer(r"(?m)^" + re.escape(AUTOMATION_END) + r"$", body))
    if len(start_matches) != 1 or len(end_matches) != 1:
        raise ReportError("existing issue automation section is malformed")
    start = start_matches[0]
    end = end_matches[0]
    if end.start() < start.end():
        raise ReportError("existing issue automation section is malformed")
    managed = body[start.start():end.end()]
    marker = marker_line(branch)
    if body.splitlines().count(marker) != 1:
        raise ReportError("existing issue marker is malformed or ambiguous")
    if managed.splitlines().count(marker) != 1:
        raise ReportError("existing issue marker is outside the automation section")
    state_matches = STATE_LINE_RE.findall(managed)
    if len(state_matches) != 1:
        raise ReportError("existing issue state marker is malformed or ambiguous")
    try:
        state_data = parse_json_text(state_matches[0], "issue state")
    except InputError:
        raise ReportError("existing issue state marker is invalid") from None
    if not isinstance(state_data, dict) or set(state_data) != {
        "run_id",
        "run_number",
        "run_attempt",
        "sha",
    }:
        raise ReportError("existing issue state marker is invalid")
    try:
        run_id = _number(state_data["run_id"], "issue state run id", RUN_ID_RE)
        run_number = _number(state_data["run_number"], "issue state run number", RUN_ID_RE)
        run_attempt = _number(state_data["run_attempt"], "issue state run attempt", RUN_ATTEMPT_RE)
    except InputError:
        raise ReportError("existing issue state marker is invalid") from None
    sha = state_data["sha"]
    if not isinstance(sha, str) or SHA_RE.fullmatch(sha) is None:
        raise ReportError("existing issue state marker is invalid")
    return AutomationBlock(
        start=start.start(),
        end=end.end(),
        state=IssueState(run_id=run_id, run_number=run_number, run_attempt=run_attempt, sha=sha),
    )


def _issue_labels(issue):
    labels = issue.get("labels")
    if not isinstance(labels, list) or len(labels) > 100:
        raise ReportError("issue labels are invalid")
    names = []
    for label in labels:
        if isinstance(label, str):
            names.append(label)
        elif isinstance(label, dict) and isinstance(label.get("name"), str):
            names.append(label["name"])
        else:
            raise ReportError("issue labels are invalid")
    return names


def list_matching_issues(client, repository):
    matches = []
    total = 0
    page = 1
    while page <= MAX_ISSUE_PAGES:
        try:
            batch = client.get_json(
                f"repos/{repository}/issues",
                query={
                    "state": "all",
                    "creator": BOT_LOGIN,
                    "per_page": MAX_ISSUE_PAGE_SIZE,
                    "page": page,
                },
            )
        except GitHubError:
            raise ReportError("issue history lookup failed") from None
        if not isinstance(batch, list) or len(batch) > MAX_ISSUE_PAGE_SIZE:
            raise ReportError("issue history response is invalid")
        total += len(batch)
        if total > MAX_ISSUES:
            raise ReportError("issue history exceeds the allowed bound")
        for item in batch:
            if not isinstance(item, dict):
                raise ReportError("issue history response is invalid")
            if "pull_request" in item:
                continue
            if not _is_bot_user(item.get("user")):
                continue
            number = _number(item.get("number"), "issue number", RUN_ID_RE)
            issue_state = item.get("state")
            if issue_state not in {"open", "closed"}:
                raise ReportError("issue state is invalid")
            body = item.get("body")
            if body is None:
                body = ""
            if not isinstance(body, str) or len(body) > MAX_ISSUE_READ_BODY:
                raise ReportError("issue body is invalid or too large")
            branch = _parse_marker_branch(body)
            if branch is None:
                continue
            labels = _issue_labels(item)
            automation = parse_automation(body, branch)
            matches.append(
                MatchedIssue(
                    branch=branch,
                    number=number,
                    issue_state=issue_state,
                    body=body,
                    automation=automation,
                    labels=tuple(labels),
                )
            )
        if len(batch) < MAX_ISSUE_PAGE_SIZE:
            return matches
        page += 1
    raise ReportError("issue history exceeds the allowed page bound")


def _state_key(state):
    return (state.run_number, state.run_id, state.run_attempt)


def _validate_label(data):
    if not isinstance(data, dict) or data.get("name") != LABEL:
        raise ReportError("stable issue label response is invalid")


def ensure_label(client, repository):
    path = f"repos/{repository}/labels/{quote(LABEL, safe='')}"
    try:
        data = client.get_json(path)
        _validate_label(data)
        return
    except GitHubError as exc:
        if exc.status != 404:
            raise ReportError("stable issue label lookup failed") from None
    try:
        data = client.post_json(
            f"repos/{repository}/labels",
            {"name": LABEL, "color": LABEL_COLOR, "description": LABEL_DESCRIPTION},
        )
        _validate_label(data)
        return
    except GitHubError as exc:
        if exc.status != 422:
            raise ReportError("stable issue label creation failed") from None
    try:
        data = client.get_json(path)
    except GitHubError:
        raise ReportError("stable issue label lookup failed") from None
    _validate_label(data)


def _validate_issue_response(response, *, body, require_labels=True):
    if not isinstance(response, dict):
        raise ReportError("issue response is invalid")
    _number(response.get("number"), "issue number", RUN_ID_RE)
    if response.get("state") != "open" or response.get("body") != body:
        raise ReportError("issue response state does not match")
    if not _is_bot_user(response.get("user")):
        raise ReportError("issue response author is not the automation")
    if require_labels and LABEL not in _issue_labels(response):
        raise ReportError("issue response is missing the stable label")
    return response["number"]


def _render_section(
    branch_entry,
    *,
    repository,
    server_url,
    run_id,
    run_number,
    run_attempt,
    workflow_sha,
    workflow_ref,
):
    branch = branch_entry["branch"]
    findings, operational = branch_result_components(branch_entry)
    if operational and findings:
        result = "both"
    elif operational:
        result = "operational"
    else:
        result = "findings"
    run_url = _run_url(server_url, repository, run_id, run_attempt)
    lines = [
        AUTOMATION_START,
        marker_line(branch),
        f"## Weekly vulnerability monitoring: {branch}",
        "",
        f"- Branch: `{branch}` (`{branch_ref(branch)}`)",
        f"- Scanned commit: `{workflow_sha}`",
        f"- Workflow ref: `{workflow_ref}`",
        f"- Result: `{result}` ({RESULT_TEXT[result]})",
        f"- Workflow run: [{repository} run {run_id}]({run_url}) (attempt {run_attempt}, run number {run_number})",
        "",
        "### Inventory results",
        "",
    ]
    if branch_entry["error"] is not None:
        lines.append(f"- Branch inventory or orchestration error: `{branch_entry['error']}`")
    if not branch_entry["legs"]:
        lines.append("- No per-artifact scan result was produced.")
    for leg in branch_entry["legs"]:
        digest = leg["digest"] or "unresolved"
        line = (
            f"- `{leg['source_id']}` / `{leg['component']}/linux-amd64`: "
            f"version `{leg['version']}`, source commit `{leg['source_sha']}`, "
            f"digest `{digest}`, outcome `{leg['outcome']}`"
        )
        if leg["outcome"] == "operational":
            line += f", stage `{leg['stage']}`, error `{leg['error']}`"
        else:
            line += (
                f", {leg['actionable_count']} actionable of "
                f"{leg['finding_count']} findings"
            )
        lines.append(line)
    lines.extend(
        [
            "",
            "Raw scanner reports and logs are not published; the external consumer runs its own full scan.",
            "",
            state_line(run_id, run_number, run_attempt, workflow_sha),
            AUTOMATION_END,
        ]
    )
    body = "\n".join(lines)
    if len(body) > MAX_ISSUE_BODY:
        raise ReportError("rendered issue section exceeds the allowed size")
    return body


def _fallback_summary(branch, workflow_sha):
    return {
        "schema_version": 1,
        "repository": REPOSITORY,
        "platform": PLATFORM,
        "scanned_commit": workflow_sha,
        "branches": [{"branch": branch, "error": "scan-summary-invalid", "legs": []}],
    }


def _report_branch(
    client,
    *,
    branch_entry,
    matches,
    repository,
    server_url,
    run_id,
    run_number,
    run_attempt,
    workflow_sha,
    workflow_ref,
):
    branch = branch_entry["branch"]
    branch_matches = [item for item in matches if item.branch == branch]
    open_matches = [item for item in branch_matches if item.issue_state == "open"]
    if len(open_matches) > 1:
        raise ReportError("multiple open issues match the scanned branch marker")
    current_key = (run_number, run_id, run_attempt)
    if branch_matches:
        latest = max(branch_matches, key=lambda item: _state_key(item.automation.state))
        latest_key = _state_key(latest.automation.state)
        if current_key < latest_key:
            return "ignored-stale"
        if current_key == latest_key:
            if latest.automation.state.sha != workflow_sha:
                raise ReportError("same run state has conflicting scanned commit metadata")
            return "ignored-rerun"
    open_match = open_matches[0] if open_matches else None
    if open_match is not None:
        for item in branch_matches:
            if (
                item.issue_state == "closed"
                and _state_key(item.automation.state) > _state_key(open_match.automation.state)
            ):
                raise ReportError("open issue conflicts with a newer closed issue record")
    section = _render_section(
        branch_entry,
        repository=repository,
        server_url=server_url,
        run_id=run_id,
        run_number=run_number,
        run_attempt=run_attempt,
        workflow_sha=workflow_sha,
        workflow_ref=workflow_ref,
    )
    if open_match is not None:
        updated_body = (
            open_match.body[:open_match.automation.start]
            + section
            + open_match.body[open_match.automation.end:]
        )
        if len(updated_body) > MAX_ISSUE_BODY:
            raise ReportError("updated issue body exceeds the allowed size")
        payload = {"body": updated_body}
        if LABEL not in open_match.labels:
            if len(open_match.labels) >= 100:
                raise ReportError("issue labels are invalid")
            ensure_label(client, repository)
            payload["labels"] = [*open_match.labels, LABEL]
        try:
            response = client.patch_json(
                f"repos/{repository}/issues/{open_match.number}",
                payload,
            )
        except GitHubError:
            raise ReportError("issue update failed") from None
        _validate_issue_response(response, body=updated_body, require_labels=True)
        return "updated"
    ensure_label(client, repository)
    title = f"Weekly vulnerability monitoring: {branch}"
    try:
        response = client.post_json(
            f"repos/{repository}/issues",
            {"title": title, "body": section, "labels": [LABEL]},
        )
    except GitHubError:
        raise ReportError("issue creation failed") from None
    _validate_issue_response(response, body=section, require_labels=True)
    return "created"


def run_report(
    *,
    summary_b64,
    repository,
    server_url,
    run_id,
    run_number,
    run_attempt,
    workflow_sha,
    workflow_ref,
    event_name,
    client,
    output=print,
):
    _validate_repository(repository)
    branch = _workflow_branch(workflow_ref)
    if not isinstance(workflow_sha, str) or SHA_RE.fullmatch(workflow_sha) is None:
        raise ReportError("workflow commit is invalid")
    if event_name not in {"schedule", "workflow_dispatch"}:
        raise ReportError("weekly event is invalid")
    try:
        parsed_run_id = _number(run_id, "workflow run id", RUN_ID_RE)
        parsed_run_number = _number(run_number, "workflow run number", RUN_ID_RE)
        parsed_run_attempt = _number(run_attempt, "workflow run attempt", RUN_ATTEMPT_RE)
    except InputError:
        raise ReportError("workflow run identity is invalid") from None
    summary_error = False
    try:
        summary = decode_summary(summary_b64)
        if summary["repository"] != repository or summary["scanned_commit"] != workflow_sha:
            raise InputError("summary identity does not match the workflow run")
    except InputError:
        summary = _fallback_summary(branch, workflow_sha)
        summary_error = True
    alert_branches = [
        entry
        for entry in summary["branches"]
        if branch_result_components(entry) != (False, False)
    ]
    if not alert_branches:
        output("Weekly vulnerability reporter: clean")
        return 0
    verify_workflow_run(
        client,
        repository=repository,
        run_id=parsed_run_id,
        run_number=parsed_run_number,
        run_attempt=parsed_run_attempt,
        workflow_sha=workflow_sha,
        workflow_ref=workflow_ref,
        event_name=event_name,
    )
    matches = list_matching_issues(client, repository)
    ordered = sorted(
        alert_branches,
        key=lambda entry: BRANCH_ORDER.index(entry["branch"]),
    )
    branch_errors = []
    for branch_entry in ordered:
        branch = branch_entry["branch"]
        try:
            action = _report_branch(
                client,
                branch_entry=branch_entry,
                matches=matches,
                repository=repository,
                server_url=server_url,
                run_id=parsed_run_id,
                run_number=parsed_run_number,
                run_attempt=parsed_run_attempt,
                workflow_sha=workflow_sha,
                workflow_ref=workflow_ref,
            )
        except ReportError as exc:
            error = str(exc)
            branch_errors.append((branch, error))
            output(f"Weekly vulnerability reporter: branch={branch} action=error error={error}")
            continue
        output(f"Weekly vulnerability reporter: branch={branch} action={action}")
    if summary_error:
        output("Weekly vulnerability reporter: sanitized summary was invalid or missing")
    if branch_errors:
        details = "; ".join(f"{branch}: {error}" for branch, error in branch_errors)
        output(f"Weekly vulnerability reporter: operational failure: {details}")
        return 2
    if summary_error:
        return 2
    return 0


def _build_parser():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--summary-b64", required=True)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--server-url", default="https://github.com")
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--run-number", required=True)
    parser.add_argument("--run-attempt", required=True)
    parser.add_argument("--workflow-sha", required=True)
    parser.add_argument("--workflow-ref", required=True)
    parser.add_argument("--event-name", required=True)
    return parser


def main(argv=None):
    args = _build_parser().parse_args(argv)
    try:
        client = GitHubClient(os.environ.get("GITHUB_TOKEN", ""))
        return run_report(
            summary_b64=args.summary_b64,
            repository=args.repository,
            server_url=args.server_url,
            run_id=args.run_id,
            run_number=args.run_number,
            run_attempt=args.run_attempt,
            workflow_sha=args.workflow_sha,
            workflow_ref=args.workflow_ref,
            event_name=args.event_name,
            client=client,
        )
    except (ReportError, GitHubError, InputError):
        print("Weekly vulnerability reporter: operational failure")
        return 2
    except Exception:
        print("Weekly vulnerability reporter: unexpected failure")
        return 2


if __name__ == "__main__":
    sys.exit(main())
