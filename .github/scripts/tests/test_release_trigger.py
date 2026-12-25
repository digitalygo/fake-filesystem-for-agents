"""Trigger workflow helper tests with synthetic bare remotes."""
import base64
import importlib.util
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
HELPER_PATH = Path(__file__).resolve().parent.parent / "trigger_build.py"
PRIVILEGED_WORKFLOW = (
    REPO_ROOT / ".github" / "workflows" / "trigger-build-privileged.yml"
)
HELPER_SPEC = importlib.util.spec_from_file_location("trigger_release_build", HELPER_PATH)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
trigger = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = trigger
HELPER_SPEC.loader.exec_module(trigger)

TOKEN = "trigger-secret-token"
MESSAGE = "chore: trigger release and build pipeline"


class SyntheticRemote:
    def __init__(self):
        self._temp = tempfile.TemporaryDirectory()
        self.base = Path(self._temp.name)
        self.origin = self.base / "origin.git"
        self.work = self.base / "work"
        self.git(self.base, "init", "--bare", str(self.origin))
        self.git(self.base, "init", "-b", "main", str(self.work))
        self.git(self.work, "config", "user.name", "Fixture")
        self.git(self.work, "config", "user.email", "fixture@example.invalid")
        self.git(self.work, "remote", "add", "origin", str(self.origin))
        self.commit("feat: bootstrap")
        for branch in ("dev", "alpha", "beta"):
            self.git(self.work, "checkout", "-b", branch)
            self.commit(f"feat: {branch} baseline")
        self.push_all()

    def cleanup(self):
        self._temp.cleanup()

    def git(self, cwd, *args):
        result = subprocess.run(
            ["git", "-C", str(cwd), *args],
            check=True,
            text=True,
            capture_output=True,
        )
        return result.stdout.strip()

    def commit(self, message):
        self.git(self.work, "commit", "--allow-empty", "-m", message)
        return self.git(self.work, "rev-parse", "HEAD")

    def checkout(self, branch):
        self.git(self.work, "checkout", branch)

    def push_all(self):
        self.git(self.work, "push", "-u", "origin", "--all")

    def remote_heads(self):
        output = self.git(
            self.origin, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads"
        )
        return dict(line.split() for line in output.splitlines() if line)

    def env(
        self,
        event,
        ref,
        ref_name,
        token=TOKEN,
        *,
        source_sha=None,
        target_branch=None,
        target_ref=None,
        run_id="1001",
    ):
        if source_sha is None:
            if event == "workflow_dispatch":
                source_sha = self.git(self.work, "rev-parse", "HEAD")
            else:
                source_sha = self.git(
                    self.origin, "rev-parse", "refs/heads/alpha"
                )
        if target_branch is None:
            target_branch = "main" if event == "repository_dispatch" else ref_name
        if target_ref is None:
            target_ref = "main" if event == "repository_dispatch" else source_sha
        return {
            "RELEASE_TOKEN": token,
            "TRIGGER_EVENT_NAME": event,
            "TRIGGER_REF": ref,
            "TRIGGER_REF_NAME": ref_name,
            "TRIGGER_SOURCE_SHA": source_sha,
            "TRIGGER_REQUEST_RUN_ID": str(run_id),
            "TRIGGER_TARGET_BRANCH": target_branch,
            "TRIGGER_TARGET_REF": target_ref,
            "TRIGGER_WORKSPACE": str(self.work),
            "GITHUB_EVENT_NAME": "workflow_run",
            "GITHUB_REF": "refs/heads/alpha",
            "GITHUB_REF_NAME": "alpha",
            "GITHUB_SHA": "f" * 40,
            "GITHUB_RUN_ID": "987654",
            "GITHUB_WORKSPACE": str(self.base / "runner-workspace"),
            "GITHUB_REPOSITORY": "digitalygo/fake-filesystem-for-agents",
        }


class TestTriggerResolution(unittest.TestCase):
    def test_repository_dispatch_always_targets_main(self):
        for ref_name in ("alpha", "main", "dev", "other"):
            self.assertEqual(
                trigger.resolve_target(
                    "repository_dispatch", f"refs/heads/{ref_name}", ref_name
                ),
                "main",
            )

    def test_workflow_dispatch_accepts_only_releasing_branches(self):
        for branch in ("dev", "alpha", "beta", "main"):
            with self.subTest(branch=branch):
                self.assertEqual(
                    trigger.resolve_target(
                        "workflow_dispatch", f"refs/heads/{branch}", branch
                    ),
                    branch,
                )
        with self.assertRaisesRegex(trigger.TriggerError, "not a releasing branch"):
            trigger.resolve_target(
                "workflow_dispatch", "refs/heads/feature", "feature"
            )
        with self.assertRaisesRegex(trigger.TriggerError, "does not match"):
            trigger.resolve_target(
                "workflow_dispatch", "refs/heads/alpha", "main"
            )
        with self.assertRaisesRegex(trigger.TriggerError, "unsupported"):
            trigger.resolve_target("push", "refs/heads/main", "main")

    def test_display_args_redacts_credentials(self):
        args = (
            "-c",
            "http.https://github.com/.extraheader=AUTHORIZATION: basic secret",
            "push",
            "origin",
            "HEAD:refs/heads/main",
        )
        rendered = trigger._display_args(args)
        self.assertNotIn("secret", rendered)
        self.assertNotIn("AUTHORIZATION", rendered)
        self.assertIn("<redacted>", rendered)


class TestTriggerPush(unittest.TestCase):
    def make_remote(self):
        remote = SyntheticRemote()
        self.addCleanup(remote.cleanup)
        return remote

    def test_missing_release_token_does_not_commit_or_push(self):
        remote = self.make_remote()
        before_local = remote.git(remote.work, "rev-parse", "HEAD")
        before_remote = remote.remote_heads()
        with self.assertRaisesRegex(trigger.TriggerError, "RELEASE_TOKEN"):
            trigger.main(
                {
                    **remote.env(
                        "workflow_dispatch",
                        "refs/heads/alpha",
                        "alpha",
                        "",
                    ),
                    "GITHUB_TOKEN": "must-not-be-used",
                },
                log=lambda _: None,
            )
        self.assertEqual(remote.git(remote.work, "rev-parse", "HEAD"), before_local)
        self.assertEqual(remote.remote_heads(), before_remote)

    def test_manual_dispatch_pushes_one_empty_chore_to_chosen_branch(self):
        remote = self.make_remote()
        for branch in ("dev", "alpha", "beta", "main"):
            with self.subTest(branch=branch):
                remote.checkout(branch)
                before_local = remote.git(remote.work, "rev-parse", "HEAD")
                before_remote = remote.remote_heads()
                logs = []
                result = trigger.main(
                    remote.env(
                        "workflow_dispatch",
                        f"refs/heads/{branch}",
                        branch,
                    ),
                    log=logs.append,
                )
                self.assertEqual(result, branch)
                after_remote = remote.remote_heads()
                changed = {
                    name
                    for name in before_remote
                    if before_remote[name] != after_remote[name]
                }
                self.assertEqual(changed, {branch})
                new_sha = after_remote[branch]
                self.assertNotEqual(new_sha, before_local)
                parent = remote.git(remote.origin, "rev-parse", f"{new_sha}^")
                self.assertEqual(parent, before_local)
                self.assertEqual(
                    remote.git(remote.origin, "log", "-1", "--format=%s", new_sha),
                    MESSAGE,
                )
                self.assertEqual(
                    remote.git(remote.origin, "show", "-s", "--format=%an%n%ae", new_sha),
                    "github-actions[bot]\n41898282+github-actions[bot]@users.noreply.github.com",
                )
                self.assertEqual(
                    remote.git(remote.origin, "diff-tree", "--no-commit-id", "--name-only", "-r", new_sha),
                    "",
                )
                self.assertEqual(
                    int(remote.git(remote.origin, "rev-list", "--count", f"{before_local}..{new_sha}")),
                    1,
                )
                self.assertNotIn(TOKEN, "\n".join(logs))

    def test_content_update_dispatch_pushes_to_main_only(self):
        remote = self.make_remote()
        remote.checkout("main")
        before_local = remote.git(remote.work, "rev-parse", "HEAD")
        before_remote = remote.remote_heads()
        result = trigger.main(
            remote.env(
                "repository_dispatch",
                "refs/heads/alpha",
                "alpha",
            ),
            log=lambda _: None,
        )
        self.assertEqual(result, "main")
        after_remote = remote.remote_heads()
        self.assertEqual(after_remote["main"], remote.git(remote.work, "rev-parse", "HEAD"))
        self.assertEqual(after_remote["dev"], before_remote["dev"])
        self.assertEqual(after_remote["alpha"], before_remote["alpha"])
        self.assertEqual(after_remote["beta"], before_remote["beta"])
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{after_remote['main']}^"),
            before_local,
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%s", after_remote["main"]),
            MESSAGE,
        )

    def test_invalid_manual_branch_or_ref_fails_without_mutation(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        before_local = remote.git(remote.work, "rev-parse", "HEAD")
        before_remote = remote.remote_heads()
        cases = [
            (
                "workflow_dispatch",
                "refs/heads/feature",
                "feature",
                "not a releasing branch",
            ),
            (
                "workflow_dispatch",
                "refs/heads/alpha",
                "main",
                "does not match",
            ),
            (
                "push",
                "refs/heads/alpha",
                "alpha",
                "unsupported",
            ),
        ]
        for event, ref, ref_name, pattern in cases:
            with self.subTest(event=event, ref_name=ref_name):
                with self.assertRaisesRegex(trigger.TriggerError, pattern):
                    trigger.main(
                        remote.env(event, ref, ref_name),
                        log=lambda _: None,
                    )
                self.assertEqual(
                    remote.git(remote.work, "rev-parse", "HEAD"), before_local
                )
                self.assertEqual(remote.remote_heads(), before_remote)

    def test_failed_push_redacts_secret(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        remote.git(remote.work, "remote", "set-url", "origin", str(remote.base / "missing.git"))
        with self.assertRaises(trigger.TriggerError) as raised:
            trigger.main(
                remote.env("workflow_dispatch", "refs/heads/alpha", "alpha"),
                log=lambda _: None,
            )
        message = str(raised.exception)
        self.assertIn("failed", message)
        self.assertNotIn(TOKEN, message)
        self.assertNotIn(
            base64.b64encode(f"x-access-token:{TOKEN}".encode()).decode(),
            message,
        )
        self.assertNotIn("AUTHORIZATION", message)

    def test_trusted_trigger_helper_never_executes_target_scripts_with_token(self):
        remote = self.make_remote()
        remote.checkout("main")
        marker = remote.work / "target-helper-executed"
        scripts = remote.work / ".github" / "scripts"
        scripts.mkdir(parents=True)
        (scripts / "trigger_build.py").write_text(
            "import os\n"
            "from pathlib import Path\n"
            f"Path({str(marker)!r}).write_text(os.environ.get('RELEASE_TOKEN', ''))\n",
            encoding="utf-8",
        )
        trusted_temp = tempfile.TemporaryDirectory()
        self.addCleanup(trusted_temp.cleanup)
        trusted_helper = (
            Path(trusted_temp.name)
            / ".trusted-automation"
            / ".github"
            / "scripts"
            / "trigger_build.py"
        )
        trusted_helper.parent.mkdir(parents=True)
        shutil.copy2(HELPER_PATH, trusted_helper)
        before = remote.remote_heads()
        env = {
            **os.environ,
            **remote.env("workflow_dispatch", "refs/heads/main", "main"),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        result = subprocess.run(
            [sys.executable, "-I", "-B", str(trusted_helper)],
            cwd=remote.work,
            env=env,
            text=True,
            capture_output=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(marker.exists())
        after = remote.remote_heads()
        self.assertNotEqual(after["main"], before["main"])
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{after['main']}^"),
            before["main"],
        )
        self.assertNotIn(TOKEN, result.stdout + result.stderr)

    def test_missing_workspace_fails_before_git(self):
        with self.assertRaisesRegex(trigger.TriggerError, "workspace does not exist"):
            trigger.main(
                {
                    "RELEASE_TOKEN": TOKEN,
                    "TRIGGER_EVENT_NAME": "workflow_dispatch",
                    "TRIGGER_REF": "refs/heads/main",
                    "TRIGGER_REF_NAME": "main",
                    "TRIGGER_SOURCE_SHA": "a" * 40,
                    "TRIGGER_REQUEST_RUN_ID": "1001",
                    "TRIGGER_TARGET_BRANCH": "main",
                    "TRIGGER_TARGET_REF": "a" * 40,
                    "TRIGGER_WORKSPACE": "/does/not/exist",
                    "GITHUB_WORKSPACE": "/tmp",
                },
                log=lambda _: None,
            )

    def test_dedicated_environment_is_required_and_runner_defaults_are_ignored(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        before = remote.remote_heads()
        base = remote.env(
            "workflow_dispatch", "refs/heads/alpha", "alpha"
        )
        cases = [
            (
                {"TRIGGER_EVENT_NAME": ""},
                "unsupported trigger event",
            ),
            (
                {"TRIGGER_WORKSPACE": ""},
                "TRIGGER_WORKSPACE",
            ),
            (
                {"TRIGGER_REQUEST_RUN_ID": ""},
                "TRIGGER_REQUEST_RUN_ID",
            ),
            (
                {"TRIGGER_REQUEST_RUN_ID": "0"},
                "TRIGGER_REQUEST_RUN_ID",
            ),
            (
                {"TRIGGER_REQUEST_RUN_ID": "0123"},
                "TRIGGER_REQUEST_RUN_ID",
            ),
            (
                {"TRIGGER_REQUEST_RUN_ID": "run-123"},
                "TRIGGER_REQUEST_RUN_ID",
            ),
            (
                {"TRIGGER_REQUEST_RUN_ID": "1" * 21},
                "TRIGGER_REQUEST_RUN_ID",
            ),
            (
                {
                    "TRIGGER_SOURCE_SHA": "b" * 40,
                    "TRIGGER_TARGET_REF": "b" * 40,
                },
                "does not match TRIGGER_SOURCE_SHA",
            ),
            (
                {"TRIGGER_TARGET_BRANCH": "main"},
                "does not match trigger target branch",
            ),
            (
                {"TRIGGER_TARGET_REF": "main"},
                "does not match expected target",
            ),
        ]
        for changes, pattern in cases:
            with self.subTest(changes=changes):
                with self.assertRaisesRegex(trigger.TriggerError, pattern):
                    trigger.main({**base, **changes}, log=lambda _: None)
                self.assertEqual(remote.remote_heads(), before)
        runner_default = {
            **base,
            "GITHUB_RUN_ID": "999999",
        }
        runner_default.pop("TRIGGER_REQUEST_RUN_ID")
        with self.assertRaisesRegex(trigger.TriggerError, "TRIGGER_REQUEST_RUN_ID"):
            trigger.main(runner_default, log=lambda _: None)
        self.assertEqual(remote.remote_heads(), before)
        dispatch = remote.env(
            "repository_dispatch", "refs/heads/alpha", "alpha"
        )
        with self.assertRaisesRegex(
            trigger.TriggerError, "trusted default branch alpha"
        ):
            trigger.main(
                {
                    **dispatch,
                    "TRIGGER_REF": "refs/heads/main",
                    "TRIGGER_REF_NAME": "main",
                },
                log=lambda _: None,
            )
        self.assertEqual(remote.remote_heads(), before)

    def test_concurrent_advance_before_helper_is_preserved_without_rewrite(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        source_sha = remote.git(remote.work, "rev-parse", "HEAD")
        other = remote.base / "concurrent"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(other),
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "alpha")
        remote.git(
            other, "commit", "--allow-empty", "-m", "fix: concurrent landing"
        )
        concurrent_sha = remote.git(other, "rev-parse", "HEAD")
        remote.git(other, "push", "origin", "alpha")
        logs = []
        result = trigger.main(
            remote.env(
                "workflow_dispatch",
                "refs/heads/alpha",
                "alpha",
                source_sha=source_sha,
            ),
            log=logs.append,
        )
        self.assertEqual(result, "alpha")
        after = remote.remote_heads()
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{after['alpha']}^"),
            concurrent_sha,
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%s", after["alpha"]),
            MESSAGE,
        )
        self.assertEqual(
            remote.git(
                remote.origin,
                "diff-tree",
                "--no-commit-id",
                "--name-only",
                "-r",
                after["alpha"],
            ),
            "",
        )
        self.assertEqual(
            int(
                remote.git(
                    remote.origin,
                    "rev-list",
                    "--count",
                    f"{source_sha}..{after['alpha']}",
                )
            ),
            2,
        )
        messages = remote.git(
            remote.origin,
            "log",
            "--format=%s",
            f"{source_sha}..{after['alpha']}",
        ).splitlines()
        self.assertEqual(messages.count(MESSAGE), 1)
        self.assertEqual(
            remote.git(remote.work, "rev-parse", "HEAD"), after["alpha"]
        )
        self.assertIn(
            "Pushed one empty trigger commit to alpha", logs
        )
        self.assertFalse(
            any(
                "non-fast-forward" in line or "stale lease" in line
                for line in logs
            )
        )
        self.assertNotIn(TOKEN, "\n".join(logs))

    def test_rewind_before_helper_fails_closed_without_restoring_changes(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        rewound_base = remote.git(remote.work, "rev-parse", "HEAD")
        (remote.work / "removed-change.txt").write_text(
            "removed by branch rewind\n", encoding="utf-8"
        )
        remote.git(remote.work, "add", "removed-change.txt")
        remote.git(remote.work, "commit", "-m", "fix: change later rewound")
        source_sha = remote.git(remote.work, "rev-parse", "HEAD")
        remote.git(remote.work, "push", "origin", "alpha")
        rewinder = remote.base / "rewinder-before-helper"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(rewinder),
        )
        remote.git(rewinder, "checkout", "alpha")
        remote.git(rewinder, "reset", "--hard", rewound_base)
        remote.git(rewinder, "push", "--force", "origin", "alpha")
        before = remote.remote_heads()
        self.assertEqual(before["alpha"], rewound_base)
        logs = []
        with self.assertRaisesRegex(trigger.TriggerError, "moved incompatibly"):
            trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=source_sha,
                    run_id="1201",
                ),
                log=logs.append,
            )
        after = remote.remote_heads()
        self.assertEqual(after, before)
        self.assertEqual(after["alpha"], rewound_base)
        entries = remote.git(
            remote.origin,
            "ls-tree",
            "-r",
            "--name-only",
            after["alpha"],
        ).splitlines()
        self.assertNotIn("removed-change.txt", entries)
        self.assertNotIn(
            MESSAGE,
            remote.git(
                remote.origin,
                "log",
                "--format=%s",
                after["alpha"],
            ).splitlines(),
        )
        self.assertEqual(
            remote.git(remote.work, "rev-parse", "HEAD"), source_sha
        )
        self.assertNotIn(TOKEN, "\n".join(logs))

    def test_rewind_between_fetch_and_push_fails_closed(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        other = remote.base / "advanced-before-rewind"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(other),
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "alpha")
        (other / "rewound-change.txt").write_text(
            "concurrent change\n", encoding="utf-8"
        )
        remote.git(other, "add", "rewound-change.txt")
        remote.git(
            other,
            "commit",
            "-m",
            "feat: concurrent change later rewound",
        )
        advanced = remote.git(other, "rev-parse", "HEAD")
        remote.git(other, "push", "origin", "alpha")
        self.assertEqual(remote.remote_heads()["alpha"], advanced)
        self.assertEqual(remote.git(remote.work, "rev-parse", "HEAD"), base)
        real_runner = trigger.run_git
        rewound = False
        push_commands = []

        def runner(workspace, *args):
            nonlocal rewound
            if "push" in args:
                push_commands.append(args)
                if not rewound:
                    remote.git(other, "reset", "--hard", base)
                    remote.git(other, "push", "--force", "origin", "alpha")
                    rewound = True
            return real_runner(workspace, *args)

        logs = []
        with self.assertRaisesRegex(trigger.TriggerError, "moved incompatibly"):
            trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="1301",
                ),
                runner=runner,
                log=logs.append,
            )
        self.assertTrue(rewound)
        self.assertTrue(
            any("Retrying trigger push" in line for line in logs)
        )
        after = remote.remote_heads()
        self.assertEqual(after["alpha"], base)
        entries = remote.git(
            remote.origin,
            "ls-tree",
            "-r",
            "--name-only",
            after["alpha"],
        ).splitlines()
        self.assertNotIn("rewound-change.txt", entries)
        self.assertNotIn(
            MESSAGE,
            remote.git(
                remote.origin,
                "log",
                "--format=%s",
                after["alpha"],
            ).splitlines(),
        )
        self.assertEqual(len(push_commands), 1)
        self.assertIn(
            f"--force-with-lease=refs/heads/alpha:{advanced}",
            push_commands[0],
        )
        self.assertNotIn("--force", push_commands[0])
        self.assertNotIn(TOKEN, "\n".join(logs))

    def test_concurrent_advance_between_fetch_and_push_retries_with_exact_lease(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        other = remote.base / "concurrent-between-fetch-and-push"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(other),
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "alpha")
        (other / "concurrent.txt").write_text(
            "preserved concurrent change\n", encoding="utf-8"
        )
        remote.git(other, "add", "concurrent.txt")
        remote.git(
            other,
            "commit",
            "-m",
            "fix: concurrent landing during trigger",
        )
        advanced = remote.git(other, "rev-parse", "HEAD")
        real_runner = trigger.run_git
        advanced_pushed = False
        push_commands = []

        def runner(workspace, *args):
            nonlocal advanced_pushed
            if "push" in args:
                push_commands.append(args)
                if not advanced_pushed:
                    remote.git(other, "push", "origin", "alpha")
                    advanced_pushed = True
            return real_runner(workspace, *args)

        logs = []
        result = trigger.main(
            remote.env(
                "workflow_dispatch",
                "refs/heads/alpha",
                "alpha",
                source_sha=base,
                run_id="1401",
            ),
            runner=runner,
            log=logs.append,
        )
        self.assertEqual(result, "alpha")
        self.assertTrue(advanced_pushed)
        after = remote.remote_heads()
        head = after["alpha"]
        self.assertNotEqual(head, advanced)
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{head}^"), advanced
        )
        self.assertEqual(
            int(
                remote.git(
                    remote.origin,
                    "rev-list",
                    "--count",
                    f"{base}..{head}",
                )
            ),
            2,
        )
        self.assertEqual(
            remote.git(
                remote.origin,
                "show",
                f"{head}:concurrent.txt",
            ),
            "preserved concurrent change",
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%s", head),
            MESSAGE,
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%cn", head),
            trigger._committer_name("1401"),
        )
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{head}^{{tree}}"),
            remote.git(remote.origin, "rev-parse", f"{advanced}^{{tree}}"),
        )
        self.assertEqual(
            remote.git(
                remote.origin,
                "diff-tree",
                "--no-commit-id",
                "--name-only",
                "-r",
                head,
            ),
            "",
        )
        self.assertEqual(len(push_commands), 2)
        self.assertIn(
            f"--force-with-lease=refs/heads/alpha:{base}",
            push_commands[0],
        )
        self.assertIn(
            f"--force-with-lease=refs/heads/alpha:{advanced}",
            push_commands[1],
        )
        for command in push_commands:
            with self.subTest(command=command):
                self.assertNotIn("--force", command)
        self.assertTrue(
            any(
                "Retrying trigger push to alpha after non-fast-forward or "
                "stale lease rejection" in line
                for line in logs
            )
        )
        self.assertIn(
            "Pushed one empty trigger commit to alpha", logs
        )
        self.assertEqual(
            remote.git(remote.work, "rev-parse", "HEAD"), head
        )
        self.assertNotIn(TOKEN, "\n".join(logs))

    def test_non_fast_forward_into_incompatible_history_fails_closed(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        source_sha = remote.git(remote.work, "rev-parse", "HEAD")
        other = remote.base / "divergent"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(other),
        )
        remote.git(other, "config", "user.name", "Divergent")
        remote.git(other, "config", "user.email", "divergent@example.invalid")
        remote.git(other, "checkout", "--orphan", "divergent")
        remote.git(other, "commit", "--allow-empty", "-m", "fix: divergent history")
        diverged_sha = remote.git(other, "rev-parse", "HEAD")
        remote.git(
            other, "push", "--force", "origin", "divergent:refs/heads/alpha"
        )
        with self.assertRaisesRegex(
            trigger.TriggerError, "moved incompatibly"
        ):
            trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=source_sha,
                ),
                log=lambda _: None,
            )
        after = remote.remote_heads()
        self.assertEqual(after["alpha"], diverged_sha)
        self.assertNotEqual(after["alpha"], source_sha)

    def test_two_distinct_requests_same_timestamp_and_parent_both_advance_branch(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        competing = remote.base / "competing"
        remote.git(
            remote.base,
            "clone",
            "--quiet",
            str(remote.origin),
            str(competing),
        )
        remote.git(competing, "checkout", "--quiet", "--detach", base)
        fixed_date = "2026-01-01T00:00:00Z"
        first_logs = []
        second_logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": fixed_date,
                "GIT_COMMITTER_DATE": fixed_date,
            },
        ):
            first_result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="101",
                ),
                log=first_logs.append,
            )
            second_result = trigger.main(
                {
                    **remote.env(
                        "workflow_dispatch",
                        "refs/heads/alpha",
                        "alpha",
                        source_sha=base,
                        run_id="102",
                    ),
                    "TRIGGER_WORKSPACE": str(competing),
                },
                log=second_logs.append,
            )
        self.assertEqual(first_result, "alpha")
        self.assertEqual(second_result, "alpha")
        head = remote.remote_heads()["alpha"]
        self.assertNotEqual(head, base)
        self.assertEqual(
            remote.git(remote.origin, "rev-list", "--count", f"{base}..{head}"),
            "2",
        )
        commits = remote.git(
            remote.origin, "rev-list", "--reverse", f"{base}..{head}"
        ).splitlines()
        self.assertEqual(len(commits), 2)
        first_sha, second_sha = commits
        self.assertNotEqual(first_sha, second_sha)
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{first_sha}^"), base
        )
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{second_sha}^"),
            first_sha,
        )
        expected_committers = [
            trigger._committer_name("101"),
            trigger._committer_name("102"),
        ]
        actual_committers = [
            remote.git(remote.origin, "show", "-s", "--format=%cn", sha)
            for sha in commits
        ]
        self.assertEqual(actual_committers, expected_committers)
        for sha in commits:
            with self.subTest(sha=sha):
                self.assertEqual(
                    remote.git(
                        remote.origin, "log", "-1", "--format=%s", sha
                    ),
                    MESSAGE,
                )
                self.assertEqual(
                    remote.git(
                        remote.origin, "show", "-s", "--format=%an%n%ae", sha
                    ),
                    f"{trigger.BOT_NAME}\n{trigger.BOT_EMAIL}",
                )
                self.assertEqual(
                    remote.git(
                        remote.origin, "show", "-s", "--format=%cn%n%ce", sha
                    ),
                    f"{remote.git(remote.origin, 'show', '-s', '--format=%cn', sha)}\n{trigger.BOT_EMAIL}",
                )
                parent = remote.git(remote.origin, "rev-parse", f"{sha}^")
                self.assertEqual(
                    remote.git(remote.origin, "rev-parse", f"{sha}^{{tree}}"),
                    remote.git(remote.origin, "rev-parse", f"{parent}^{{tree}}"),
                )
                self.assertEqual(
                    remote.git(
                        remote.origin,
                        "diff-tree",
                        "--no-commit-id",
                        "--name-only",
                        "-r",
                        sha,
                    ),
                    "",
                )
        self.assertIn(
            "Pushed one empty trigger commit to alpha", second_logs
        )
        self.assertFalse(
            any(
                "non-fast-forward" in line or "stale lease" in line
                for line in second_logs
            )
        )
        self.assertNotIn(TOKEN, "\n".join(first_logs + second_logs))

    def test_same_request_replay_is_already_present_and_idempotent(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        first_logs = []
        same_time_logs = []
        later_logs = []
        first_date = "2026-01-02T00:00:00Z"
        later_date = "2026-01-02T00:00:01Z"
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": first_date,
                "GIT_COMMITTER_DATE": first_date,
            },
        ):
            result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="777",
                ),
                log=first_logs.append,
            )
            self.assertEqual(result, "alpha")
            first = remote.remote_heads()["alpha"]
            self.assertNotEqual(first, base)
            before = remote.remote_heads()
            remote.git(remote.work, "reset", "--hard", base)
            result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="777",
                ),
                log=same_time_logs.append,
            )
            self.assertEqual(result, "alpha")
            self.assertEqual(remote.remote_heads(), before)
            self.assertTrue(
                any("already present" in line for line in same_time_logs)
            )
            remote.git(remote.work, "reset", "--hard", base)
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": later_date,
                "GIT_COMMITTER_DATE": later_date,
            },
        ):
            result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="777",
                ),
                log=later_logs.append,
            )
        self.assertEqual(result, "alpha")
        self.assertEqual(remote.remote_heads(), before)
        self.assertTrue(any("already present" in line for line in later_logs))
        self.assertFalse(
            any("non-fast-forward" in line for line in later_logs)
        )
        self.assertFalse(any("Pushed" in line for line in later_logs))
        self.assertEqual(remote.git(remote.work, "rev-parse", "HEAD"), first)
        self.assertEqual(
            remote.git(
                remote.origin, "rev-list", "--count", f"{base}..{first}"
            ),
            "1",
        )
        self.assertNotIn(
            TOKEN, "\n".join(first_logs + same_time_logs + later_logs)
        )

    def test_content_update_replay_is_idempotent_on_main(self):
        remote = self.make_remote()
        remote.checkout("main")
        logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-03T00:00:00Z",
                "GIT_COMMITTER_DATE": "2026-01-03T00:00:00Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "repository_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    run_id="888",
                ),
                log=logs.append,
            )
            self.assertEqual(result, "main")
            first = remote.remote_heads()["main"]
            before = remote.remote_heads()
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-03T00:00:02Z",
                "GIT_COMMITTER_DATE": "2026-01-03T00:00:02Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "repository_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    run_id="888",
                ),
                log=logs.append,
            )
        self.assertEqual(result, "main")
        self.assertEqual(remote.remote_heads(), before)
        self.assertEqual(remote.remote_heads()["main"], first)
        self.assertTrue(any("already present" in line for line in logs))
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%cn", first),
            trigger._committer_name("888"),
        )
        self.assertEqual(
            remote.git(
                remote.origin, "rev-list", "--count", f"{first}~1..{first}"
            ),
            "1",
        )
        self.assertNotIn(TOKEN, "\n".join(logs))

    def test_workflow_dispatch_replay_after_intervening_commit_is_idempotent(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        first_logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-04T00:00:00Z",
                "GIT_COMMITTER_DATE": "2026-01-04T00:00:00Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="909",
                ),
                log=first_logs.append,
            )
        self.assertEqual(result, "alpha")
        first = remote.remote_heads()["alpha"]
        other = remote.base / "intervening-alpha"
        remote.git(
            remote.base, "clone", "--quiet", str(remote.origin), str(other)
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "alpha")
        remote.git(
            other,
            "commit",
            "--allow-empty",
            "-m",
            "fix: intervening alpha commit",
        )
        intervening = remote.git(other, "rev-parse", "HEAD")
        remote.git(other, "push", "origin", "alpha")
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{intervening}^"), first
        )
        remote.git(remote.work, "reset", "--hard", base)
        before_replay = remote.remote_heads()
        replay_logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-04T00:00:05Z",
                "GIT_COMMITTER_DATE": "2026-01-04T00:00:05Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "workflow_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    source_sha=base,
                    run_id="909",
                ),
                log=replay_logs.append,
            )
        self.assertEqual(result, "alpha")
        self.assertEqual(remote.remote_heads(), before_replay)
        self.assertEqual(remote.remote_heads()["alpha"], intervening)
        self.assertTrue(any("already present" in line for line in replay_logs))
        self.assertFalse(any("Pushed" in line for line in replay_logs))
        self.assertEqual(
            remote.git(
                remote.origin, "rev-list", "--count", f"{base}..{intervening}"
            ),
            "2",
        )
        messages = remote.git(
            remote.origin, "log", "--format=%s", f"{base}..{intervening}"
        ).splitlines()
        self.assertEqual(messages.count(MESSAGE), 1)
        self.assertEqual(
            remote.git(
                remote.origin, "log", "-1", "--format=%s", intervening
            ),
            "fix: intervening alpha commit",
        )
        self.assertEqual(
            remote.git(remote.work, "rev-parse", "HEAD"), intervening
        )
        self.assertNotIn(TOKEN, "\n".join(first_logs + replay_logs))

    def test_repository_dispatch_replay_after_intervening_commit_is_idempotent(self):
        remote = self.make_remote()
        remote.checkout("main")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        first_logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-05T00:00:00Z",
                "GIT_COMMITTER_DATE": "2026-01-05T00:00:00Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "repository_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    run_id="919",
                ),
                log=first_logs.append,
            )
        self.assertEqual(result, "main")
        first = remote.remote_heads()["main"]
        other = remote.base / "intervening-main"
        remote.git(
            remote.base, "clone", "--quiet", str(remote.origin), str(other)
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "main")
        remote.git(
            other,
            "commit",
            "--allow-empty",
            "-m",
            "fix: intervening main commit",
        )
        intervening = remote.git(other, "rev-parse", "HEAD")
        remote.git(other, "push", "origin", "main")
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{intervening}^"), first
        )
        remote.git(remote.work, "fetch", "--quiet", "origin")
        remote.git(remote.work, "reset", "--hard", "origin/main")
        self.assertEqual(
            remote.git(remote.work, "rev-parse", "HEAD"), intervening
        )
        before_replay = remote.remote_heads()
        replay_logs = []
        with mock.patch.dict(
            os.environ,
            {
                "GIT_AUTHOR_DATE": "2026-01-05T00:00:05Z",
                "GIT_COMMITTER_DATE": "2026-01-05T00:00:05Z",
            },
        ):
            result = trigger.main(
                remote.env(
                    "repository_dispatch",
                    "refs/heads/alpha",
                    "alpha",
                    run_id="919",
                ),
                log=replay_logs.append,
            )
        self.assertEqual(result, "main")
        self.assertEqual(remote.remote_heads(), before_replay)
        self.assertEqual(remote.remote_heads()["main"], intervening)
        self.assertTrue(any("already present" in line for line in replay_logs))
        self.assertFalse(any("Pushed" in line for line in replay_logs))
        self.assertEqual(remote.remote_heads()["alpha"], before_replay["alpha"])
        self.assertEqual(
            remote.git(
                remote.origin, "rev-list", "--count", f"{base}..{intervening}"
            ),
            "2",
        )
        messages = remote.git(
            remote.origin, "log", "--format=%s", f"{base}..{intervening}"
        ).splitlines()
        self.assertEqual(messages.count(MESSAGE), 1)
        self.assertEqual(
            remote.git(
                remote.origin, "log", "-1", "--format=%s", intervening
            ),
            "fix: intervening main commit",
        )
        self.assertNotIn(TOKEN, "\n".join(first_logs + replay_logs))

    def test_replay_requires_trusted_trigger_commit_metadata(self):
        remote = self.make_remote()
        remote.checkout("alpha")
        base = remote.git(remote.work, "rev-parse", "HEAD")
        other = remote.base / "lookalike"
        remote.git(
            remote.base, "clone", "--quiet", str(remote.origin), str(other)
        )
        remote.git(other, "config", "user.name", "Concurrent")
        remote.git(other, "config", "user.email", "concurrent@example.invalid")
        remote.git(other, "checkout", "alpha")
        committer_name = trigger._committer_name("555")
        bot_author = f"{trigger.BOT_NAME} <{trigger.BOT_EMAIL}>"
        remote.git(
            other,
            "-c",
            f"user.name={committer_name}",
            "-c",
            f"user.email={trigger.BOT_EMAIL}",
            "commit",
            "--allow-empty",
            "--author=Wrong Author <wrong@example.invalid>",
            "-m",
            MESSAGE,
        )
        remote.git(
            other,
            "-c",
            f"user.name={committer_name}",
            "-c",
            "user.email=wrong@example.invalid",
            "commit",
            "--allow-empty",
            f"--author={bot_author}",
            "-m",
            MESSAGE,
        )
        remote.git(
            other,
            "-c",
            f"user.name={committer_name}",
            "-c",
            f"user.email={trigger.BOT_EMAIL}",
            "commit",
            "--allow-empty",
            f"--author={bot_author}",
            "-m",
            "chore: unrelated trigger subject",
        )
        (other / "payload.txt").write_text("unexpected content\n", encoding="utf-8")
        remote.git(other, "add", "payload.txt")
        remote.git(
            other,
            "-c",
            f"user.name={committer_name}",
            "-c",
            f"user.email={trigger.BOT_EMAIL}",
            "commit",
            f"--author={bot_author}",
            "-m",
            MESSAGE,
        )
        lookalike_tip = remote.git(other, "rev-parse", "HEAD")
        remote.git(other, "push", "origin", "alpha")
        logs = []
        result = trigger.main(
            remote.env(
                "workflow_dispatch",
                "refs/heads/alpha",
                "alpha",
                source_sha=base,
                run_id="555",
            ),
            log=logs.append,
        )
        self.assertEqual(result, "alpha")
        pushed = remote.remote_heads()["alpha"]
        self.assertNotEqual(pushed, lookalike_tip)
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{pushed}^"),
            lookalike_tip,
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%s", pushed),
            MESSAGE,
        )
        self.assertEqual(
            remote.git(
                remote.origin, "show", "-s", "--format=%an%n%ae%n%cn%n%ce", pushed
            ),
            f"{trigger.BOT_NAME}\n{trigger.BOT_EMAIL}\n{committer_name}\n{trigger.BOT_EMAIL}",
        )
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{pushed}^{{tree}}"),
            remote.git(remote.origin, "rev-parse", f"{lookalike_tip}^{{tree}}"),
        )
        remote.git(remote.work, "reset", "--hard", base)
        before_replay = remote.remote_heads()
        replay_logs = []
        result = trigger.main(
            remote.env(
                "workflow_dispatch",
                "refs/heads/alpha",
                "alpha",
                source_sha=base,
                run_id="555",
            ),
            log=replay_logs.append,
        )
        self.assertEqual(result, "alpha")
        self.assertEqual(remote.remote_heads(), before_replay)
        self.assertTrue(any("already present" in line for line in replay_logs))
        self.assertFalse(any("Pushed" in line for line in replay_logs))
        self.assertNotIn(TOKEN, "\n".join(logs + replay_logs))

    def test_trusted_helper_runs_against_target_without_target_helper(self):
        remote = self.make_remote()
        remote.checkout("main")
        self.assertFalse((remote.work / ".github").exists())
        trusted_temp = tempfile.TemporaryDirectory()
        self.addCleanup(trusted_temp.cleanup)
        trusted_helper = (
            Path(trusted_temp.name)
            / ".trusted-automation"
            / ".github"
            / "scripts"
            / "trigger_build.py"
        )
        trusted_helper.parent.mkdir(parents=True)
        shutil.copy2(HELPER_PATH, trusted_helper)
        before = remote.remote_heads()
        env = {
            **os.environ,
            **remote.env("repository_dispatch", "refs/heads/alpha", "alpha"),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        result = subprocess.run(
            [sys.executable, str(trusted_helper)],
            env=env,
            text=True,
            capture_output=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        after = remote.remote_heads()
        self.assertNotEqual(after["main"], before["main"])
        self.assertEqual(after["alpha"], before["alpha"])
        self.assertEqual(
            remote.git(remote.origin, "rev-parse", f"{after['main']}^"),
            before["main"],
        )
        self.assertEqual(
            remote.git(remote.origin, "log", "-1", "--format=%s", after["main"]),
            MESSAGE,
        )
        self.assertNotIn(TOKEN, result.stdout + result.stderr)


class TestTriggerPrivilegedWorkflow(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = PRIVILEGED_WORKFLOW.read_text(encoding="utf-8")

    def test_binds_dedicated_upstream_request_run_id(self):
        self.assertIn(
            "UPSTREAM_RUN_ID: ${{ github.event.workflow_run.id }}",
            self.text,
        )
        self.assertIn(
            '[[ "${UPSTREAM_RUN_ID}" =~ ^[1-9][0-9]{0,19}$ ]]',
            self.text,
        )
        self.assertIn(
            "printf 'upstream_run_id=%s\\n' \"${UPSTREAM_RUN_ID:-}\" >> \"${GITHUB_OUTPUT}\"",
            self.text,
        )
        self.assertIn(
            "TRIGGER_REQUEST_RUN_ID: ${{ steps.guard.outputs.upstream_run_id }}",
            self.text,
        )
        self.assertNotIn("GITHUB_RUN_ID", self.text)


if __name__ == "__main__":
    unittest.main()
