"""Offline issue lifecycle tests for weekly vulnerability reporting."""

import contextlib
import copy
import io
import json
import os
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import (
    AUTOMATION_END,
    AUTOMATION_START,
    BOT_ID,
    BOT_LOGIN,
    BOT_TYPE,
    IMAGE_BY_COMPONENT,
    LABEL,
    MAX_API_BYTES,
    MAX_ISSUE_BODY,
    MAX_ISSUE_PAGES,
    MAX_ISSUE_PAGE_SIZE,
    MAX_ISSUE_READ_BODY,
    MAX_ISSUES,
    REPOSITORY,
    WORKFLOW_PATH,
    GitHubClient,
    GitHubError,
    ReportError,
    decode_summary,
    marker_line,
    state_line,
)
import weekly_report
from weekly_report import parse_automation, run_report
from weekly_test_support import CURRENT_SHA, CURRENT_VERSION, SCANNED_COMMIT, ROLLBACK_SHA, ROLLBACK_VERSION

WORKFLOW_SHA = SCANNED_COMMIT
DIGEST = "sha256:" + "a" * 64


def make_leg(branch, component, *, source_id="alpha-current", outcome="actionable", findings=1, actionable=1):
    image = IMAGE_BY_COMPONENT[component]
    digest = DIGEST if outcome != "operational" else "sha256:" + "b" * 64
    leg = {
        "source_id": source_id,
        "source_kind": "channel",
        "release_tag": "v" + CURRENT_VERSION,
        "version": CURRENT_VERSION,
        "source_sha": CURRENT_SHA,
        "artifact": f"{branch}/{component}/linux-amd64",
        "component": component,
        "image": image,
        "digest": digest,
        "subject": f"{image}@{digest}",
        "outcome": outcome,
        "stage": None,
        "error": None,
        "finding_count": findings if outcome != "operational" else None,
        "actionable_count": actionable if outcome != "operational" else None,
    }
    if outcome == "operational":
        leg["stage"] = "scan"
        leg["error"] = "scan-failed"
    return leg


def make_branch(branch, *, legs=None, error=None):
    return {"branch": branch, "error": error, "legs": [] if legs is None else legs}


def make_summary(*branches):
    return {
        "schema_version": 1,
        "repository": REPOSITORY,
        "platform": "linux/amd64",
        "scanned_commit": WORKFLOW_SHA,
        "branches": list(branches) if branches else [make_branch("alpha", legs=[make_leg("alpha", "api")])],
    }


def encode(summary):
    import base64

    return base64.b64encode(
        json.dumps(summary, separators=(",", ":"), sort_keys=True).encode("utf-8")
    ).decode("ascii")


def make_existing_body(
    branch,
    *,
    run_id=1,
    run_number=1,
    run_attempt=1,
    sha="1" * 40,
    before="",
    after="",
):
    automation = (
        AUTOMATION_START
        + "\n"
        + marker_line(branch)
        + "\n"
        + state_line(run_id, run_number, run_attempt, sha)
        + "\n"
        + AUTOMATION_END
        + "\n"
    )
    return before + automation + after


class StaticHTTPResponse:
    def __init__(self, body):
        self.body = body
        self.status = 200

    def read(self, size=-1):
        if size is not None and size >= 0:
            return self.body[:size]
        return self.body

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, traceback):
        return False


class FakeReportGitHub:
    def __init__(self):
        self.issues = []
        self.labels = set()
        self.comments = []
        self.next_number = 1
        self.calls = []
        self.writes = []
        self.run_failure = False
        self.issue_list_failure = False
        self.creator_filter_disabled = False
        self.label_get_failure = None
        self.label_post_failure = None
        self.issue_post_failure = None
        self.issue_patch_failure = None
        self.corrupt_patch_response = False
        self.run_metadata = {
            "id": 100,
            "run_number": 10,
            "run_attempt": 1,
            "head_sha": WORKFLOW_SHA,
            "head_branch": "alpha",
            "event": "workflow_dispatch",
            "path": WORKFLOW_PATH,
            "repository": {"full_name": REPOSITORY},
            "head_repository": {"full_name": REPOSITORY},
        }

    def _issue_response(self, issue):
        response = {
            "number": issue["number"],
            "state": issue["state"],
            "title": issue["title"],
            "body": issue["body"],
            "labels": [{"name": name} for name in issue["labels"]],
            "user": issue["user"],
        }
        if "pull_request" in issue:
            response["pull_request"] = issue["pull_request"]
        return response

    def add_issue(
        self,
        *,
        state="open",
        body,
        number=None,
        labels=(LABEL,),
        user=None,
        pull_request=None,
    ):
        if number is None:
            number = self.next_number
        self.next_number = max(self.next_number, number + 1)
        issue = {
            "number": number,
            "state": state,
            "title": "Existing weekly issue",
            "body": body,
            "labels": list(labels),
            "user": user
            or {"id": BOT_ID, "login": BOT_LOGIN, "type": BOT_TYPE},
        }
        if pull_request is not None:
            issue["pull_request"] = pull_request
        self.issues.append(issue)
        return issue

    def get_json(self, path, query=None):
        self.calls.append((path, query))
        if path.startswith(f"repos/{REPOSITORY}/actions/runs/"):
            if self.run_failure:
                raise GitHubError("GitHub API request failed with HTTP 500", status=500)
            return copy.deepcopy(self.run_metadata)
        if path.startswith(f"repos/{REPOSITORY}/labels/"):
            name = path.rsplit("/", 1)[1]
            if self.label_get_failure:
                raise GitHubError("GitHub API request failed", status=self.label_get_failure)
            if name in self.labels:
                return {"name": name}
            raise GitHubError("GitHub API request failed with HTTP 404", status=404)
        if path == f"repos/{REPOSITORY}/issues":
            if self.issue_list_failure:
                raise GitHubError("GitHub API request failed with HTTP 500", status=500)
            wanted = query.get("labels") if query else None
            creator = query.get("creator") if query else None
            state = query.get("state", "all") if query else "all"
            page = int(query.get("page", 1)) if query else 1
            per_page = int(query.get("per_page", 100)) if query else 100
            matching = []
            for issue in self.issues:
                if wanted and wanted not in issue["labels"]:
                    continue
                if (
                    creator
                    and not self.creator_filter_disabled
                    and issue["user"].get("login") != creator
                ):
                    continue
                if state != "all" and issue["state"] != state:
                    continue
                matching.append(self._issue_response(issue))
            start = (page - 1) * per_page
            return copy.deepcopy(matching[start:start + per_page])
        raise GitHubError("GitHub API request failed with HTTP 404", status=404)

    def post_json(self, path, payload):
        self.calls.append((path, payload))
        if path == f"repos/{REPOSITORY}/labels":
            if self.label_post_failure:
                raise GitHubError("GitHub API request failed", status=self.label_post_failure)
            name = payload["name"]
            if name in self.labels:
                raise GitHubError("GitHub API request failed with HTTP 422", status=422)
            self.labels.add(name)
            self.writes.append(("label", name))
            return {"name": name}
        if path == f"repos/{REPOSITORY}/issues":
            if self.issue_post_failure:
                raise GitHubError("GitHub API request failed", status=self.issue_post_failure)
            issue = self.add_issue(
                state="open",
                body=payload["body"],
                labels=payload["labels"],
            )
            issue["title"] = payload["title"]
            self.writes.append(("create", issue["number"]))
            return self._issue_response(issue)
        raise GitHubError("GitHub API request failed with HTTP 404", status=404)

    def patch_json(self, path, payload):
        self.calls.append((path, payload))
        if not path.startswith(f"repos/{REPOSITORY}/issues/"):
            raise GitHubError("GitHub API request failed with HTTP 404", status=404)
        if self.issue_patch_failure:
            raise GitHubError("GitHub API request failed", status=self.issue_patch_failure)
        number = int(path.rsplit("/", 1)[1])
        issue = next((item for item in self.issues if item["number"] == number), None)
        if issue is None:
            raise GitHubError("GitHub API request failed with HTTP 404", status=404)
        issue["body"] = payload["body"]
        if "labels" in payload:
            issue["labels"] = list(payload["labels"])
        self.writes.append(("update", number))
        response = self._issue_response(issue)
        if self.corrupt_patch_response:
            response["body"] = "tampered"
        return response


class ReportTestCase(unittest.TestCase):
    def setUp(self):
        self.client = FakeReportGitHub()
        self.client.labels.add(LABEL)
        self.output = io.StringIO()

    def report(self, summary, *, run_id=100, run_number=10, run_attempt=1, workflow_sha=WORKFLOW_SHA, **overrides):
        values = {
            "summary_b64": encode(summary),
            "repository": REPOSITORY,
            "server_url": "https://github.com",
            "run_id": str(run_id),
            "run_number": str(run_number),
            "run_attempt": str(run_attempt),
            "workflow_sha": workflow_sha,
            "workflow_ref": "refs/heads/alpha",
            "event_name": "workflow_dispatch",
            "client": self.client,
            "output": lambda line: self.output.write(line + "\n"),
        }
        values.update(overrides)
        return run_report(**values)

    def test_clean_scan_does_not_write_or_read_issues(self):
        summary = make_summary(make_branch("alpha", legs=[make_leg("alpha", "api", outcome="clean", findings=0, actionable=0)]))
        self.assertEqual(self.report(summary), 0)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(self.client.calls, [])
        self.assertIn("clean", self.output.getvalue())

    def test_findings_create_issue_with_marker_label_and_facts(self):
        summary = make_summary()
        self.client.labels.clear()
        self.assertEqual(self.report(summary), 0)
        self.assertEqual(self.client.writes, [("label", LABEL), ("create", 1)])
        self.assertEqual(len(self.client.issues), 1)
        issue = self.client.issues[0]
        body = issue["body"]
        self.assertEqual(issue["title"], "Weekly vulnerability monitoring: alpha")
        self.assertEqual(issue["labels"], [LABEL])
        self.assertEqual(body.splitlines().count(marker_line("alpha")), 1)
        self.assertIn(AUTOMATION_START, body)
        self.assertIn(AUTOMATION_END, body)
        self.assertIn(f"- Scanned commit: `{WORKFLOW_SHA}`", body)
        self.assertIn(f"source commit `{CURRENT_SHA}`", body)
        self.assertIn("- Result: `findings` (vulnerabilities were found)", body)
        self.assertIn("1 actionable of 1 findings", body)
        self.assertIn("Raw scanner reports and logs are not published", body)
        automation = parse_automation(body, "alpha")
        self.assertEqual(automation.state.run_id, 100)
        self.assertEqual(automation.state.run_number, 10)
        self.assertEqual(automation.state.run_attempt, 1)
        self.assertEqual(automation.state.sha, WORKFLOW_SHA)
        self.assertLessEqual(len(body), 50000)
        self.assertNotIn("CVE-", body)

    def test_metadata_release_summary_renders_full_version(self):
        summary = make_summary()
        leg = summary["branches"][0]["legs"][0]
        leg.update(
            version="1.2.0-alpha.4+build.7",
            release_tag="v1.2.0-alpha.4+build.7",
            source_sha="a" * 40,
        )
        self.assertEqual(self.report(summary), 0)
        body = self.client.issues[0]["body"]
        self.assertIn("version `1.2.0-alpha.4+build.7`", body)
        self.assertIn("source commit `" + "a" * 40 + "`", body)
        self.assertIn("digest `" + DIGEST + "`", body)

    def test_repeated_alert_updates_own_section_preserving_human_notes(self):
        prior = (
            "Human note before.\n\n"
            + AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(99, 9, 1, "1" * 40)
            + "\n"
            + AUTOMATION_END
            + "\n\nHuman note after.\n"
        )
        existing = self.client.add_issue(body=prior, number=1)
        self.client.comments.append({"id": 5, "body": "Human comment"})
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [("update", 1)])
        self.assertEqual(len(self.client.issues), 1)
        self.assertEqual(existing["number"], 1)
        new_body = existing["body"]
        self.assertTrue(new_body.startswith("Human note before.\n\n"))
        self.assertTrue(new_body.endswith("\n\nHuman note after.\n"))
        self.assertEqual(new_body.count(AUTOMATION_START), 1)
        self.assertEqual(new_body.count(AUTOMATION_END), 1)
        automation = parse_automation(new_body, "alpha")
        self.assertEqual(automation.state.run_number, 10)
        self.assertEqual(self.client.comments, [{"id": 5, "body": "Human comment"}])

    def test_label_removed_open_issue_updates_original_and_restores_label(self):
        secret = "HUMAN-NOTE-SECRET-DO-NOT-LEAK"
        prior = (
            "Human note before " + secret + ".\n\n"
            + AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(99, 9, 1, "1" * 40)
            + "\n"
            + AUTOMATION_END
            + "\n\nHuman note after.\n"
        )
        existing = self.client.add_issue(
            body=prior,
            number=1,
            labels=("needs-review", "security"),
        )
        unrelated = self.client.add_issue(
            body="Unrelated human issue " + secret,
            number=2,
            labels=("documentation",),
            user={"id": 1, "login": "human", "type": "User"},
        )
        pull_request = self.client.add_issue(
            body=make_existing_body("alpha", run_id=200, run_number=20, sha="2" * 40),
            number=3,
            labels=("human-pr-label",),
            pull_request={"url": "https://api.github.com/repos/example/pulls/3"},
        )
        self.client.comments.append({"id": 5, "body": "Human comment " + secret})
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [("update", 1)])
        self.assertEqual(len(self.client.issues), 3)
        self.assertEqual(existing["number"], 1)
        self.assertTrue(existing["body"].startswith("Human note before " + secret + ".\n\n"))
        self.assertTrue(existing["body"].endswith("\n\nHuman note after.\n"))
        automation = parse_automation(existing["body"], "alpha")
        self.assertEqual(automation.state.run_number, 10)
        self.assertEqual(existing["labels"], ["needs-review", "security", LABEL])
        self.assertEqual(self.client.comments, [{"id": 5, "body": "Human comment " + secret}])
        self.assertEqual(unrelated["body"], "Unrelated human issue " + secret)
        self.assertEqual(unrelated["labels"], ["documentation"])
        self.assertEqual(pull_request["body"], make_existing_body("alpha", run_id=200, run_number=20, sha="2" * 40))
        self.assertEqual(pull_request["labels"], ["human-pr-label"])
        issue_query = next(
            query
            for path, query in self.client.calls
            if path == f"repos/{REPOSITORY}/issues"
        )
        self.assertEqual(
            issue_query,
            {
                "state": "all",
                "creator": BOT_LOGIN,
                "per_page": MAX_ISSUE_PAGE_SIZE,
                "page": 1,
            },
        )
        output = self.output.getvalue()
        self.assertIn("branch=alpha action=updated", output)
        self.assertNotIn(secret, output)

    def test_label_restore_limit_error_is_sanitized_and_other_branch_reports(self):
        secret = "HUMAN-LABEL-LIMIT-SECRET"
        prior = make_existing_body("alpha", before="Human note " + secret + "\n")
        alpha_labels = tuple(f"human-label-{index}" for index in range(100))
        alpha_issue = self.client.add_issue(body=prior, number=1, labels=alpha_labels)
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("dev", legs=[make_leg("dev", "migrate")]),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(alpha_issue["body"], prior)
        self.assertEqual(alpha_issue["labels"], list(alpha_labels))
        self.assertEqual(len(self.client.issues), 2)
        dev_issue = next(
            issue for issue in self.client.issues if marker_line("dev") in issue["body"]
        )
        self.assertEqual(dev_issue["labels"], [LABEL])
        self.assertEqual(self.client.writes, [("create", 2)])
        output = self.output.getvalue()
        self.assertIn(
            "branch=alpha action=error error=issue labels are invalid",
            output,
        )
        self.assertIn("branch=dev action=created", output)
        self.assertIn("operational failure", output)
        self.assertNotIn(secret, output)

    def test_branch_split_creates_one_issue_per_alerting_branch(self):
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("dev", legs=[make_leg("dev", "migrate", outcome="operational")]),
            make_branch("main", legs=[make_leg("main", "converter", outcome="clean", findings=0, actionable=0)]),
        )
        self.assertEqual(self.report(summary), 0)
        self.assertEqual(len(self.client.issues), 2)
        by_marker = {}
        for issue in self.client.issues:
            for branch in ("alpha", "dev", "main"):
                if marker_line(branch) in issue["body"]:
                    by_marker[branch] = issue
        self.assertEqual(set(by_marker), {"alpha", "dev"})
        self.assertIn("- Result: `findings`", by_marker["alpha"]["body"])
        self.assertIn("- Result: `operational` (the scan could not complete)", by_marker["dev"]["body"])
        self.assertIn("stage `scan`", by_marker["dev"]["body"])
        self.assertIn("- Branch: `dev` (`refs/heads/dev`)", by_marker["dev"]["body"])

    def test_branch_error_without_legs_creates_operational_issue(self):
        summary = make_summary(make_branch("dev", legs=[], error="inventory-invalid"))
        self.assertEqual(self.report(summary), 0)
        self.assertEqual(len(self.client.issues), 1)
        issue = self.client.issues[0]
        self.assertIn(marker_line("dev"), issue["body"])
        self.assertIn("- Result: `operational`", issue["body"])
        self.assertIn("Branch inventory or orchestration error: `inventory-invalid`", issue["body"])

    def test_clean_scan_leaves_existing_open_issue_alone(self):
        prior = (
            AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(50, 5, 1, "2" * 40)
            + "\n"
            + AUTOMATION_END
            + "\n"
        )
        issue = self.client.add_issue(body=prior, number=7)
        summary = make_summary(make_branch("alpha", legs=[make_leg("alpha", "api", outcome="clean", findings=0, actionable=0)]))
        self.assertEqual(self.report(summary), 0)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(issue["body"], prior)

    def test_closed_history_orders_numeric_attempts_and_preserves_closure(self):
        prior = make_existing_body(
            "alpha",
            run_id=100,
            run_number=10,
            run_attempt=10,
            sha=WORKFLOW_SHA,
        )
        closed = self.client.add_issue(state="closed", body=prior, number=4)
        for attempt, action in ((9, "ignored-stale"), (10, "ignored-rerun")):
            with self.subTest(attempt=attempt):
                self.client.run_metadata["run_attempt"] = attempt
                self.assertEqual(
                    self.report(make_summary(), run_attempt=attempt),
                    0,
                )
                self.assertEqual(self.client.writes, [])
                self.assertEqual(len(self.client.issues), 1)
                self.assertEqual(closed["state"], "closed")
                self.assertEqual(closed["body"], prior)
                self.assertIn(
                    f"action={action}",
                    self.output.getvalue().splitlines()[-1],
                )
        self.client.run_metadata["run_attempt"] = 11
        self.assertEqual(self.report(make_summary(), run_attempt=11), 0)
        self.assertEqual(closed["state"], "closed")
        self.assertEqual(closed["body"], prior)
        self.assertEqual(self.client.writes, [("create", 5)])
        self.assertEqual(len(self.client.issues), 2)
        created = self.client.issues[1]
        self.assertEqual(created["state"], "open")
        self.assertEqual(parse_automation(created["body"], "alpha").state.run_attempt, 11)
        self.assertIn("action=created", self.output.getvalue().splitlines()[-1])

    def test_earlier_closed_history_updates_newer_open_issue_without_duplicate(self):
        closed_body = make_existing_body(
            "alpha",
            run_id=100,
            run_number=10,
            run_attempt=1,
            sha="1" * 40,
        )
        closed = self.client.add_issue(state="closed", body=closed_body, number=1)
        open_body = make_existing_body(
            "alpha",
            run_id=100,
            run_number=10,
            run_attempt=2,
            sha="2" * 40,
            before="Human note on automation issue\n",
        )
        open_issue = self.client.add_issue(body=open_body, number=2)
        self.client.run_metadata["run_attempt"] = 3
        self.assertEqual(self.report(make_summary(), run_attempt=3), 0)
        self.assertEqual(self.client.writes, [("update", 2)])
        self.assertEqual(len(self.client.issues), 2)
        self.assertEqual(closed["state"], "closed")
        self.assertEqual(closed["body"], closed_body)
        self.assertEqual(open_issue["state"], "open")
        self.assertTrue(open_issue["body"].startswith("Human note on automation issue\n"))
        self.assertEqual(parse_automation(open_issue["body"], "alpha").state.run_attempt, 3)
        open_bot_issues = [
            issue
            for issue in self.client.issues
            if issue["state"] == "open"
            and issue["user"]["id"] == BOT_ID
            and marker_line("alpha") in issue["body"]
        ]
        self.assertEqual([issue["number"] for issue in open_bot_issues], [2])

    def test_stale_completion_is_ignored(self):
        prior = (
            AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(100, 10, 1, WORKFLOW_SHA)
            + "\n"
            + AUTOMATION_END
            + "\n"
        )
        issue = self.client.add_issue(body=prior, number=3)
        self.client.run_metadata.update({"id": 90, "run_number": 9})
        self.assertEqual(self.report(make_summary(), run_id=90, run_number=9), 0)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(issue["body"], prior)
        self.assertIn("ignored-stale", self.output.getvalue())

    def test_exact_rerun_is_idempotent_and_conflicting_state_fails(self):
        prior = (
            AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(100, 10, 1, WORKFLOW_SHA)
            + "\n"
            + AUTOMATION_END
            + "\n"
        )
        issue = self.client.add_issue(body=prior, number=3)
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(issue["body"], prior)
        self.assertIn("ignored-rerun", self.output.getvalue())
        self.client.run_metadata["head_sha"] = "3" * 40
        self.assertEqual(self.report(make_summary(), workflow_sha="3" * 40), 2)
        self.assertEqual(self.client.writes, [])
        self.assertIn(
            "same run state has conflicting scanned commit metadata",
            self.output.getvalue(),
        )

    def test_malformed_existing_marker_or_state_blocks_publication(self):
        cases = [
            lambda: AUTOMATION_START + "\n" + marker_line("alpha") + "\n" + AUTOMATION_END,
            lambda: (
                AUTOMATION_START
                + "\n"
                + marker_line("alpha")
                + "\n"
                + marker_line("alpha")
                + "\n"
                + state_line(1, 1, 1, WORKFLOW_SHA)
                + "\n"
                + AUTOMATION_END
            ),
            lambda: (
                AUTOMATION_START
                + "\n"
                + marker_line("alpha")
                + "\n<!-- weekly-security-scan-state: {bad json} -->\n"
                + AUTOMATION_END
            ),
        ]
        for index, body_factory in enumerate(cases):
            with self.subTest(index=index):
                self.setUp()
                self.client.add_issue(body=body_factory(), number=1)
                with self.assertRaises(ReportError):
                    self.report(make_summary())
                self.assertEqual(self.client.writes, [])

    def test_non_automation_issue_markers_are_ignored_without_touching_human_issues(self):
        secret = "HUMAN-QUOTE-SECRET-DO-NOT-LEAK"
        quoted = make_existing_body(
            "alpha",
            run_id=999,
            run_number=99,
            run_attempt=9,
            sha="9" * 40,
            before="Human quote " + secret + "\n",
        )
        for human_labels, bot_open in ((("needs-review",), True), ((), False)):
            with self.subTest(human_labels=human_labels, bot_open=bot_open):
                self.setUp()
                self.client.creator_filter_disabled = True
                human = self.client.add_issue(
                    body=quoted,
                    number=1,
                    labels=human_labels,
                    user={"id": 1, "login": "human", "type": "User"},
                )
                if bot_open:
                    self.client.add_issue(
                        body=make_existing_body(
                            "alpha",
                            run_id=99,
                            run_number=9,
                            run_attempt=1,
                            sha="1" * 40,
                            before="Human note on automation issue\n",
                        ),
                        number=2,
                    )
                self.assertEqual(self.report(make_summary()), 0)
                action = "updated" if bot_open else "created"
                self.assertEqual(self.client.writes, [("update" if bot_open else "create", 2)])
                self.assertEqual(len(self.client.issues), 2)
                self.assertEqual(human["body"], quoted)
                self.assertEqual(human["labels"], list(human_labels))
                self.assertEqual(human["state"], "open")
                bot_issue = next(issue for issue in self.client.issues if issue is not human)
                self.assertEqual(bot_issue["user"]["id"], BOT_ID)
                self.assertEqual(bot_issue["labels"], [LABEL])
                self.assertEqual(parse_automation(bot_issue["body"], "alpha").state.run_number, 10)
                self.assertIn(f"action={action}", self.output.getvalue())
                self.assertNotIn(secret, self.output.getvalue())

    def test_issue_lookup_encodes_canonical_bot_creator_and_bounds_page_response(self):
        self.assertLessEqual(MAX_ISSUE_PAGE_SIZE * MAX_ISSUE_READ_BODY, MAX_API_BYTES)
        client = GitHubClient("test-token", base_url="https://api.example.invalid")
        seen = []

        def fake_urlopen(request, timeout):
            seen.append((request.full_url, timeout))
            return StaticHTTPResponse(b"[]")

        with patch("urllib.request.urlopen", fake_urlopen):
            self.assertEqual(
                weekly_report.list_matching_issues(client, REPOSITORY),
                [],
            )
        self.assertEqual(
            seen,
            [
                (
                    "https://api.example.invalid/repos/"
                    f"{REPOSITORY}/issues?state=all&creator=github-actions%5Bbot%5D"
                    f"&per_page={MAX_ISSUE_PAGE_SIZE}&page=1",
                    30,
                )
            ],
        )

    def test_unrelated_high_volume_history_never_reaches_bot_issue_lookup(self):
        secret = "HUMAN-HIGH-VOLUME-SECRET"
        human_user = {"id": 1, "login": "human", "type": "User"}
        human_issues = [
            self.client.add_issue(
                body=f"Human issue {index} {secret}",
                number=index + 1,
                labels=("human-label",),
                user=human_user,
            )
            for index in range(MAX_ISSUES + 25)
        ]
        prior = make_existing_body(
            "alpha",
            run_id=99,
            run_number=9,
            run_attempt=1,
            sha="1" * 40,
            before="Human note on automation issue\n",
        )
        bot_issue = self.client.add_issue(
            body=prior,
            number=len(human_issues) + 1,
            labels=("human-label",),
        )
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [("update", bot_issue["number"])])
        self.assertEqual(bot_issue["labels"], ["human-label", LABEL])
        self.assertIn("branch=alpha action=updated", self.output.getvalue())
        self.assertNotIn(secret, self.output.getvalue())
        self.assertEqual(len(self.client.issues), len(human_issues) + 1)
        for issue in (human_issues[0], human_issues[-1]):
            self.assertEqual(issue["labels"], ["human-label"])
            self.assertTrue(issue["body"].startswith("Human issue "))
        issue_calls = [
            query
            for path, query in self.client.calls
            if path == f"repos/{REPOSITORY}/issues"
        ]
        self.assertEqual(
            issue_calls,
            [
                {
                    "state": "all",
                    "creator": BOT_LOGIN,
                    "per_page": MAX_ISSUE_PAGE_SIZE,
                    "page": 1,
                }
            ],
        )

    def test_bot_history_paginates_to_completion_past_five_pages(self):
        filler_count = MAX_ISSUE_PAGE_SIZE * 6
        for index in range(filler_count):
            self.client.add_issue(
                body=f"Unrelated bot issue {index}",
                number=index + 1,
                labels=(),
            )
        prior = make_existing_body(
            "alpha",
            run_id=99,
            run_number=9,
            run_attempt=1,
            sha="1" * 40,
            before="Human note on automation issue\n",
        )
        target = self.client.add_issue(
            body=prior,
            number=filler_count + 1,
            labels=(),
        )
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [("update", target["number"])])
        self.assertEqual(target["labels"], [LABEL])
        self.assertTrue(target["body"].startswith("Human note on automation issue\n"))
        issue_queries = [
            query
            for path, query in self.client.calls
            if path == f"repos/{REPOSITORY}/issues"
        ]
        self.assertGreater(len(issue_queries), 5)
        self.assertEqual(
            [query["page"] for query in issue_queries],
            list(range(1, len(issue_queries) + 1)),
        )
        for query in issue_queries:
            self.assertEqual(query["state"], "all")
            self.assertEqual(query["creator"], BOT_LOGIN)
            self.assertEqual(query["per_page"], MAX_ISSUE_PAGE_SIZE)
            self.assertNotIn("labels", query)

    def test_closed_freshness_survives_bot_pagination_and_human_volume(self):
        human_user = {"id": 1, "login": "human", "type": "User"}
        for index in range(MAX_ISSUES + 25):
            self.client.add_issue(
                body=f"Human issue {index}",
                number=index + 1,
                labels=("human-label",),
                user=human_user,
            )
        filler_count = MAX_ISSUE_PAGE_SIZE * 6
        for index in range(filler_count):
            self.client.add_issue(
                body=f"Unrelated bot issue {index}",
                number=MAX_ISSUES + 26 + index,
                labels=(),
            )
        closed_body = make_existing_body(
            "alpha",
            run_id=100,
            run_number=10,
            run_attempt=1,
            sha=WORKFLOW_SHA,
        )
        closed = self.client.add_issue(
            state="closed",
            body=closed_body,
            number=MAX_ISSUES + 26 + filler_count,
        )
        self.client.run_metadata.update({"id": 90, "run_number": 9})
        self.assertEqual(self.report(make_summary(), run_id=90, run_number=9), 0)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(closed["state"], "closed")
        self.assertEqual(closed["body"], closed_body)
        self.assertIn("ignored-stale", self.output.getvalue())
        issue_queries = [
            query
            for path, query in self.client.calls
            if path == f"repos/{REPOSITORY}/issues"
        ]
        self.assertGreater(len(issue_queries), 5)
        self.assertTrue(
            all(
                query["state"] == "all" and query["creator"] == BOT_LOGIN
                for query in issue_queries
            )
        )

    def test_verified_bot_and_pull_request_filters_precede_body_validation(self):
        self.client.creator_filter_disabled = True
        invalid_body = ["INVALID-BODY-SECRET"]
        impostor_users = [
            {"id": 1, "login": BOT_LOGIN, "type": BOT_TYPE},
            {"id": BOT_ID, "login": "github-actions", "type": BOT_TYPE},
            {"id": BOT_ID, "login": BOT_LOGIN, "type": "User"},
        ]
        impostors = [
            self.client.add_issue(
                body=invalid_body,
                number=index + 1,
                labels=("human-label",),
                user=user,
            )
            for index, user in enumerate(impostor_users)
        ]
        pull_request = self.client.add_issue(
            body=invalid_body,
            number=4,
            labels=("human-label",),
            pull_request={"url": "https://api.example.invalid/pulls/4"},
        )
        human_body = make_existing_body(
            "alpha",
            run_id=999,
            run_number=99,
            run_attempt=9,
            sha="9" * 40,
            before="Human quoted marker\n",
        )
        human = self.client.add_issue(
            body=human_body,
            number=5,
            labels=("human-label",),
            user={"id": 2, "login": "human", "type": "User"},
        )
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(self.client.writes, [("create", 6)])
        self.assertEqual(len(self.client.issues), 6)
        for issue in impostors + [pull_request]:
            self.assertEqual(issue["body"], invalid_body)
            self.assertEqual(issue["labels"], ["human-label"])
        self.assertEqual(human["body"], human_body)
        self.assertEqual(human["labels"], ["human-label"])
        self.assertNotIn("INVALID-BODY-SECRET", self.output.getvalue())

    def test_duplicate_open_issues_are_rejected(self):
        template = (
            AUTOMATION_START
            + "\n"
            + marker_line("alpha")
            + "\n"
            + state_line(1, 1, 1, WORKFLOW_SHA)
            + "\n"
            + AUTOMATION_END
            + "\n"
        )
        self.client.add_issue(body=template, number=1)
        self.client.add_issue(body=template, number=2)
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [])
        self.assertIn(
            "multiple open issues match the scanned branch marker",
            self.output.getvalue(),
        )

    def test_malformed_or_missing_summary_creates_operational_issue_and_blocks(self):
        for value in ("", "not-base64", encode({"schema_version": 1, "secret": "do-not-leak"})):
            with self.subTest(value=value):
                self.setUp()
                result = self.report(make_summary(), summary_b64=value)
                self.assertEqual(result, 2)
                self.assertEqual(len(self.client.issues), 1)
                body = self.client.issues[0]["body"]
                self.assertIn(marker_line("alpha"), body)
                self.assertIn("- Result: `operational`", body)
                self.assertIn("error: `scan-summary-invalid`", body)
                self.assertNotIn("do-not-leak", body)
                self.assertIn("- Scanned commit: `" + WORKFLOW_SHA + "`", body)

    def test_summary_commit_mismatch_is_operational(self):
        summary = make_summary()
        summary["scanned_commit"] = "4" * 40
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(len(self.client.issues), 1)
        self.assertIn("- Result: `operational`", self.client.issues[0]["body"])

    def test_workflow_run_metadata_mismatch_or_api_failure_blocks_without_writes(self):
        mutations = [
            {"head_sha": "5" * 40},
            {"head_branch": "dev"},
            {"event": "push"},
            {"path": ".github/workflows/other.yml"},
            {"repository": {"full_name": "other/repo"}},
            {"head_repository": {"full_name": "other/repo"}},
            {"run_number": 11},
            {"run_attempt": 2},
            {"id": 101},
        ]
        for mutation in mutations:
            with self.subTest(mutation=mutation):
                self.setUp()
                self.client.run_metadata.update(mutation)
                with self.assertRaises(ReportError):
                    self.report(make_summary())
                self.assertEqual(self.client.writes, [])
                self.assertEqual(self.client.issues, [])
        self.setUp()
        self.client.run_failure = True
        with self.assertRaises(ReportError):
            self.report(make_summary())
        self.assertEqual(self.client.writes, [])

    def test_issue_publication_failures_block(self):
        self.client.label_get_failure = 500
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [])
        self.assertIn("stable issue label lookup failed", self.output.getvalue())
        self.setUp()
        self.client.issue_post_failure = 500
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [])
        self.assertIn("issue creation failed", self.output.getvalue())
        self.setUp()
        prior = make_existing_body("alpha")
        self.client.add_issue(body=prior, number=1)
        self.client.issue_patch_failure = 403
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [])
        self.assertIn("issue update failed", self.output.getvalue())

    def test_corrupt_issue_response_blocks(self):
        self.client.corrupt_patch_response = True
        prior = make_existing_body("alpha")
        self.client.add_issue(body=prior, number=1)
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [("update", 1)])
        self.assertIn("issue response state does not match", self.output.getvalue())

    def test_label_conflict_is_resolved_by_lookup(self):
        self.client.labels.clear()
        self.client.label_post_failure = 422
        self.assertEqual(self.report(make_summary()), 2)
        self.assertEqual(self.client.writes, [])
        self.assertEqual(self.client.issues, [])
        self.client.label_post_failure = None
        self.client.labels.add(LABEL)
        self.setUp()
        self.client.labels.clear()
        original_post = self.client.post_json

        def conflict_then_lookup(path, payload):
            if path.endswith("/labels"):
                self.client.labels.add(LABEL)
                raise GitHubError("GitHub API request failed with HTTP 422", status=422)
            return original_post(path, payload)

        self.client.post_json = conflict_then_lookup
        self.assertEqual(self.report(make_summary()), 0)
        self.assertEqual(len(self.client.issues), 1)

    def test_mixed_branch_update_bound_failure_reports_other_branch_without_leaking_content(self):
        hidden = "HUMAN-NOTE-SECRET-DO-NOT-LEAK"
        prior = make_existing_body(
            "alpha",
            before=hidden + "\n" + "x" * 50000 + "\n",
        )
        alpha_issue = self.client.add_issue(body=prior, number=1)
        self.assertLessEqual(len(prior), MAX_ISSUE_READ_BODY)
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("dev", legs=[make_leg("dev", "migrate")]),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(alpha_issue["body"], prior)
        self.assertEqual(len(self.client.issues), 2)
        dev_issue = next(
            issue for issue in self.client.issues if marker_line("dev") in issue["body"]
        )
        self.assertIn("- Result: `findings`", dev_issue["body"])
        self.assertEqual(self.client.writes, [("create", 2)])
        output = self.output.getvalue()
        self.assertIn("branch=alpha action=error", output)
        self.assertIn("updated issue body exceeds the allowed size", output)
        self.assertIn("branch=dev action=created", output)
        self.assertIn("operational failure", output)
        self.assertNotIn(hidden, output)
        self.assertNotIn(hidden, dev_issue["body"])
        self.assertLessEqual(len(dev_issue["body"]), MAX_ISSUE_BODY)

    def test_mixed_branch_api_failure_isolated_and_raw_log_secret_not_leaked(self):
        secret = "RAW-API-LOG-SECRET-DO-NOT-LEAK"
        prior = make_existing_body("alpha", before="Human note " + secret + "\n")
        alpha_issue = self.client.add_issue(body=prior, number=1)
        original_patch = self.client.patch_json

        def fail_alpha_patch(path, payload):
            if path.endswith("/issues/1"):
                raise GitHubError("HTTP 500 " + secret, status=500)
            return original_patch(path, payload)

        self.client.patch_json = fail_alpha_patch
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("main", legs=[make_leg("main", "converter")]),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(alpha_issue["body"], prior)
        self.assertEqual(len(self.client.issues), 2)
        main_issue = next(
            issue for issue in self.client.issues if marker_line("main") in issue["body"]
        )
        self.assertEqual(self.client.writes, [("create", 2)])
        output = self.output.getvalue()
        self.assertIn("branch=alpha action=error error=issue update failed", output)
        self.assertIn("branch=main action=created", output)
        self.assertIn("operational failure", output)
        self.assertNotIn(secret, output)
        self.assertNotIn(secret, main_issue["body"])

    def test_multiple_branch_failures_aggregate_and_unaffected_branch_reports(self):
        secret = "RAW-FAILURE-SECRET-DO-NOT-LEAK"
        prior = make_existing_body("alpha")
        alpha_issue = self.client.add_issue(body=prior, number=1)
        original_post = self.client.post_json
        original_patch = self.client.patch_json

        def fail_alpha_patch(path, payload):
            if path.endswith("/issues/1"):
                raise GitHubError("raw log " + secret, status=500)
            return original_patch(path, payload)

        def fail_beta_create(path, payload):
            if (
                path == f"repos/{REPOSITORY}/issues"
                and payload.get("title") == "Weekly vulnerability monitoring: beta"
            ):
                raise GitHubError("raw log " + secret, status=500)
            return original_post(path, payload)

        self.client.patch_json = fail_alpha_patch
        self.client.post_json = fail_beta_create
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("beta", legs=[make_leg("beta", "api")]),
            make_branch("main", legs=[make_leg("main", "migrate")]),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(alpha_issue["body"], prior)
        self.assertEqual(len(self.client.issues), 2)
        main_issue = next(
            issue for issue in self.client.issues if marker_line("main") in issue["body"]
        )
        self.assertEqual(self.client.writes, [("create", 2)])
        output = self.output.getvalue()
        self.assertIn("branch=alpha action=error error=issue update failed", output)
        self.assertIn("branch=beta action=error error=issue creation failed", output)
        self.assertIn("branch=main action=created", output)
        self.assertIn(
            "operational failure: alpha: issue update failed; beta: issue creation failed",
            output,
        )
        self.assertNotIn(secret, output)
        self.assertNotIn(secret, main_issue["body"])

    def test_mixed_branch_failure_preserves_unchanged_and_closed_lifecycle(self):
        prior_alpha = make_existing_body("alpha")
        alpha_issue = self.client.add_issue(body=prior_alpha, number=1)
        unchanged = make_existing_body(
            "beta",
            run_id=100,
            run_number=10,
            run_attempt=1,
            sha=WORKFLOW_SHA,
        )
        beta_issue = self.client.add_issue(body=unchanged, number=2)
        closed_prior = make_existing_body(
            "dev",
            run_id=50,
            run_number=5,
            sha="2" * 40,
        )
        closed_issue = self.client.add_issue(state="closed", body=closed_prior, number=3)
        clean_prior = make_existing_body("main", before="Human note on clean branch\n")
        main_issue = self.client.add_issue(body=clean_prior, number=4)
        original_patch = self.client.patch_json

        def fail_alpha_patch(path, payload):
            if path.endswith("/issues/1"):
                raise GitHubError("HTTP 500", status=500)
            return original_patch(path, payload)

        self.client.patch_json = fail_alpha_patch
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("beta", legs=[make_leg("beta", "api")]),
            make_branch("dev", legs=[make_leg("dev", "migrate")]),
            make_branch(
                "main",
                legs=[make_leg("main", "converter", outcome="clean", findings=0, actionable=0)],
            ),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(alpha_issue["body"], prior_alpha)
        self.assertEqual(beta_issue["body"], unchanged)
        self.assertEqual(closed_issue["state"], "closed")
        self.assertEqual(closed_issue["body"], closed_prior)
        self.assertEqual(main_issue["body"], clean_prior)
        self.assertEqual(self.client.writes, [("create", 5)])
        self.assertEqual(len(self.client.issues), 5)
        dev_issue = next(issue for issue in self.client.issues if issue["number"] == 5)
        self.assertIn(marker_line("dev"), dev_issue["body"])
        self.assertNotIn(marker_line("main"), dev_issue["body"])
        output = self.output.getvalue()
        self.assertIn("branch=alpha action=error error=issue update failed", output)
        self.assertIn("branch=beta action=ignored-rerun", output)
        self.assertIn("branch=dev action=created", output)
        self.assertNotIn("branch=main action=", output)

    def test_duplicate_open_branch_conflict_does_not_block_other_branch(self):
        template = make_existing_body("alpha")
        self.client.add_issue(body=template, number=1)
        self.client.add_issue(body=template, number=2)
        summary = make_summary(
            make_branch("alpha", legs=[make_leg("alpha", "api")]),
            make_branch("dev", legs=[make_leg("dev", "api")]),
        )
        self.assertEqual(self.report(summary), 2)
        self.assertEqual(self.client.writes, [("create", 3)])
        self.assertEqual(len(self.client.issues), 3)
        dev_issue = next(
            issue for issue in self.client.issues if marker_line("dev") in issue["body"]
        )
        self.assertIn("- Result: `findings`", dev_issue["body"])
        output = self.output.getvalue()
        self.assertIn(
            "branch=alpha action=error error=multiple open issues match the scanned branch marker",
            output,
        )
        self.assertIn("branch=dev action=created", output)

    def test_invalid_workflow_context_raises(self):
        with self.assertRaises(ReportError):
            self.report(make_summary(), workflow_ref="refs/heads/other")
        with self.assertRaises(ReportError):
            self.report(make_summary(), event_name="push")
        with self.assertRaises(ReportError):
            self.report(make_summary(), workflow_sha="bad")
        with self.assertRaises(ReportError):
            self.report(make_summary(), repository="other/repo")
        with self.assertRaises(ReportError):
            self.report(make_summary(), run_attempt="0")

    def test_issue_list_failure_blocks(self):
        self.client.issue_list_failure = True
        with self.assertRaises(ReportError):
            self.report(make_summary())
        self.assertEqual(self.client.writes, [])

    def test_issue_history_invalid_response_and_bounds_are_sanitized(self):
        secret = "API-RESPONSE-SECRET-DO-NOT-LEAK"
        full_page = [
            {
                "number": index + 1,
                "state": "open",
                "body": "filler",
                "labels": [],
                "user": {"id": BOT_ID, "login": BOT_LOGIN, "type": BOT_TYPE},
            }
            for index in range(MAX_ISSUE_PAGE_SIZE)
        ]
        self.client.get_json = lambda path, query=None: [
            {"body": secret}
        ] * (MAX_ISSUE_PAGE_SIZE + 1)
        with self.assertRaises(ReportError) as context:
            weekly_report.list_matching_issues(self.client, REPOSITORY)
        self.assertEqual(str(context.exception), "issue history response is invalid")
        self.assertNotIn(secret, str(context.exception))
        self.client.get_json = lambda path, query=None: [secret]
        with self.assertRaises(ReportError) as context:
            weekly_report.list_matching_issues(self.client, REPOSITORY)
        self.assertEqual(str(context.exception), "issue history response is invalid")
        self.assertNotIn(secret, str(context.exception))
        calls = []

        def full_page_response(path, query=None):
            calls.append(query)
            return copy.deepcopy(full_page)

        self.client.get_json = full_page_response
        with self.assertRaises(ReportError) as context:
            weekly_report.list_matching_issues(self.client, REPOSITORY)
        self.assertEqual(
            str(context.exception),
            "issue history exceeds the allowed page bound",
        )
        self.assertEqual(len(calls), MAX_ISSUE_PAGES)
        calls.clear()
        with patch.object(weekly_report, "MAX_ISSUES", MAX_ISSUE_PAGE_SIZE - 1):
            with self.assertRaises(ReportError) as context:
                weekly_report.list_matching_issues(self.client, REPOSITORY)
        self.assertEqual(
            str(context.exception),
            "issue history exceeds the allowed bound",
        )
        self.assertEqual(len(calls), 1)
        self.assertEqual(self.client.writes, [])

    def test_validation_helpers_roundtrip_and_reject_extra_fields(self):
        summary = make_summary()
        self.assertEqual(decode_summary(encode(summary)), summary)
        broken = copy.deepcopy(summary)
        broken["branches"][0]["legs"][0]["extra"] = "x"
        with self.assertRaises(Exception):
            decode_summary(encode(broken))

    def test_cli_issue_publication_failure_returns_operational(self):
        summary = make_summary()
        args = [
            "--summary-b64", encode(summary),
            "--repository", REPOSITORY,
            "--server-url", "https://github.com",
            "--run-id", "100",
            "--run-number", "10",
            "--run-attempt", "1",
            "--workflow-sha", WORKFLOW_SHA,
            "--workflow-ref", "refs/heads/alpha",
            "--event-name", "workflow_dispatch",
        ]
        for attribute in ("issue_post_failure", "label_get_failure"):
            with self.subTest(attribute=attribute):
                client = FakeReportGitHub()
                client.labels.add(LABEL)
                setattr(client, attribute, 500)
                with patch.object(weekly_report, "GitHubClient", return_value=client), patch.dict(
                    os.environ, {"GITHUB_TOKEN": "test-token"}, clear=False
                ), contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(weekly_report.main(args), 2)
                self.assertEqual(client.writes, [])

    def test_cli_reports_issue_and_returns_operational_on_failure(self):
        summary = make_summary()
        args = [
            "--summary-b64",
            encode(summary),
            "--repository",
            REPOSITORY,
            "--server-url",
            "https://github.com",
            "--run-id",
            "100",
            "--run-number",
            "10",
            "--run-attempt",
            "1",
            "--workflow-sha",
            WORKFLOW_SHA,
            "--workflow-ref",
            "refs/heads/alpha",
            "--event-name",
            "workflow_dispatch",
        ]
        client = FakeReportGitHub()
        client.labels.add(LABEL)
        with patch.object(weekly_report, "GitHubClient", return_value=client), patch.dict(
            os.environ, {"GITHUB_TOKEN": "test-token"}, clear=False
        ), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(weekly_report.main(args), 0)
        self.assertEqual(len(client.issues), 1)
        with patch.object(
            weekly_report, "GitHubClient", side_effect=GitHubError("missing token")
        ), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(weekly_report.main(args), 2)
        with patch.object(weekly_report, "run_report", side_effect=RuntimeError("hidden")), patch.object(
            weekly_report, "GitHubClient", return_value=client
        ), contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(weekly_report.main(args), 2)


if __name__ == "__main__":
    unittest.main()
