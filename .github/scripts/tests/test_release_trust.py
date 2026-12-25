"""Executable trust-guard shell tests for release and trigger workflows."""
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
RELEASE_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "release.yml"
TRIGGER_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "trigger-build.yml"
TRIGGER_PRIVILEGED_WORKFLOW = (
    REPO_ROOT / ".github" / "workflows" / "trigger-build-privileged.yml"
)

REPOSITORY = "digitalygo/fake-filesystem-for-agents"
REPOSITORY_ID = "1274268511"
WORKFLOW_SHA = "1" * 40
UPSTREAM_SHA = "2" * 40


def read(path):
    return path.read_text(encoding="utf-8")


def extract_run_block(path, step_name):
    text = read(path)
    marker = f"- name: {step_name}\n"
    start = text.index(marker)
    run_marker = "        run: |\n"
    run_start = text.index(run_marker, start) + len(run_marker)
    lines = []
    for line in text[run_start:].splitlines():
        if line and not line.startswith("          "):
            break
        lines.append(line[10:] if line.startswith("          ") else "")
    return "\n".join(lines) + "\n"


def release_guard_env():
    return {
        "REPOSITORY": REPOSITORY,
        "REPOSITORY_ID": REPOSITORY_ID,
        "DEFAULT_BRANCH": "alpha",
        "REF": "refs/heads/alpha",
        "REF_TYPE": "branch",
        "WORKFLOW_NAME": "Automated Release",
        "WORKFLOW_REF": (
            f"{REPOSITORY}/.github/workflows/release.yml@refs/heads/alpha"
        ),
        "WORKFLOW_SHA": WORKFLOW_SHA,
        "UPSTREAM_NAME": "ci",
        "UPSTREAM_PATH": ".github/workflows/ci.yml",
        "UPSTREAM_EVENT": "push",
        "UPSTREAM_CONCLUSION": "success",
        "UPSTREAM_REPOSITORY": REPOSITORY,
        "UPSTREAM_REPOSITORY_ID": REPOSITORY_ID,
        "UPSTREAM_BRANCH": "dev",
        "UPSTREAM_SHA": UPSTREAM_SHA,
    }


def trigger_guard_env():
    return {
        "REPOSITORY": REPOSITORY,
        "REPOSITORY_ID": REPOSITORY_ID,
        "DEFAULT_BRANCH": "alpha",
        "REF": "refs/heads/alpha",
        "REF_TYPE": "branch",
        "WORKFLOW_NAME": "Execute release trigger",
        "WORKFLOW_REF": (
            f"{REPOSITORY}/.github/workflows/"
            "trigger-build-privileged.yml@refs/heads/alpha"
        ),
        "WORKFLOW_SHA": WORKFLOW_SHA,
        "UPSTREAM_NAME": "Trigger new release and build",
        "UPSTREAM_PATH": ".github/workflows/trigger-build.yml",
        "UPSTREAM_EVENT": "workflow_dispatch",
        "UPSTREAM_CONCLUSION": "success",
        "UPSTREAM_REPOSITORY": REPOSITORY,
        "UPSTREAM_REPOSITORY_ID": REPOSITORY_ID,
        "UPSTREAM_BRANCH": "dev",
        "UPSTREAM_SHA": UPSTREAM_SHA,
    }


class GuardCase(unittest.TestCase):
    script = ""

    def run_script(self, overrides, *, with_output=True):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        output = Path(temp.name) / "github_output"
        output.write_text("", encoding="utf-8")
        env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            **overrides,
        }
        if with_output:
            env["GITHUB_OUTPUT"] = str(output)
        result = subprocess.run(
            ["bash", "-c", self.script],
            env=env,
            text=True,
            capture_output=True,
        )
        return result, output.read_text(encoding="utf-8")


class TestReleaseTrustGuard(GuardCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            RELEASE_WORKFLOW, "Verify trusted release request"
        )

    def test_accepts_all_releasing_branches_and_path_forms(self):
        for branch in ("dev", "alpha", "beta", "main"):
            for path in (
                ".github/workflows/ci.yml",
                f".github/workflows/ci.yml@{branch}",
                f".github/workflows/ci.yml@refs/heads/{branch}",
            ):
                with self.subTest(branch=branch, path=path):
                    env = release_guard_env()
                    env.update({"UPSTREAM_BRANCH": branch, "UPSTREAM_PATH": path})
                    result, output = self.run_script(env)
                    self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                    self.assertEqual(
                        output,
                        f"branch={branch}\nsha={UPSTREAM_SHA}\n",
                    )

    def test_rejects_spoofed_or_untrusted_metadata(self):
        cases = [
            ({"REPOSITORY": "digitalygo/other"}, "canonical repository"),
            ({"REPOSITORY_ID": "1"}, "canonical repository id"),
            ({"DEFAULT_BRANCH": "main"}, "trusted default branch alpha"),
            ({"REF": "refs/heads/main"}, "trusted default alpha workflow ref"),
            ({"REF_TYPE": "tag"}, "trusted default alpha workflow ref"),
            ({"WORKFLOW_NAME": "Other"}, "unexpected workflow definition"),
            ({"WORKFLOW_REF": f"{REPOSITORY}/.github/workflows/release.yml@refs/heads/dev"}, "default alpha release workflow source"),
            ({"WORKFLOW_SHA": "abc"}, "exact github.workflow_sha commit"),
            ({"WORKFLOW_SHA": "A" * 40}, "exact github.workflow_sha commit"),
            ({"UPSTREAM_NAME": "Other"}, "upstream ci workflow"),
            ({"UPSTREAM_EVENT": "workflow_dispatch"}, "upstream push event"),
            ({"UPSTREAM_EVENT": "pull_request"}, "upstream push event"),
            ({"UPSTREAM_CONCLUSION": "failure"}, "successful upstream ci run"),
            ({"UPSTREAM_CONCLUSION": "skipped"}, "successful upstream ci run"),
            ({"UPSTREAM_REPOSITORY": "attacker/repo"}, "canonical upstream source repository"),
            ({"UPSTREAM_REPOSITORY_ID": "1"}, "canonical upstream source repository id"),
            ({"UPSTREAM_BRANCH": "feature"}, "allowed releasing branch"),
            ({"UPSTREAM_PATH": ".github/workflows/other.yml"}, "upstream workflow path"),
            ({"UPSTREAM_PATH": ".github/workflows/ci.yml@refs/heads/feature"}, "upstream workflow path"),
            ({"UPSTREAM_SHA": "123"}, "exact upstream release commit SHA"),
            ({"UPSTREAM_SHA": "A" * 40}, "exact upstream release commit SHA"),
        ]
        for overrides, pattern in cases:
            with self.subTest(overrides=overrides):
                result, output = self.run_script({**release_guard_env(), **overrides})
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)
                self.assertEqual(output, "")


class TestTriggerTrustGuard(GuardCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            TRIGGER_PRIVILEGED_WORKFLOW, "Verify trusted trigger request"
        )

    def test_accepts_manual_requests_on_all_releasing_branches(self):
        for branch in ("dev", "alpha", "beta", "main"):
            for path in (
                ".github/workflows/trigger-build.yml",
                f".github/workflows/trigger-build.yml@{branch}",
                f".github/workflows/trigger-build.yml@refs/heads/{branch}",
            ):
                with self.subTest(branch=branch, path=path):
                    env = trigger_guard_env()
                    env.update({"UPSTREAM_BRANCH": branch, "UPSTREAM_PATH": path})
                    result, output = self.run_script(env)
                    self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                    self.assertIn("upstream_event=workflow_dispatch\n", output)
                    self.assertIn(f"upstream_branch={branch}\n", output)
                    self.assertIn(f"upstream_sha={UPSTREAM_SHA}\n", output)
                    self.assertIn(f"target_branch={branch}\n", output)
                    self.assertIn(f"target_ref={UPSTREAM_SHA}\n", output)

    def test_content_update_dispatch_targets_main_from_default_alpha(self):
        for path in (
            ".github/workflows/trigger-build.yml",
            ".github/workflows/trigger-build.yml@alpha",
            ".github/workflows/trigger-build.yml@refs/heads/alpha",
        ):
            with self.subTest(path=path):
                env = trigger_guard_env()
                env.update(
                    {
                        "UPSTREAM_EVENT": "repository_dispatch",
                        "UPSTREAM_BRANCH": "alpha",
                        "UPSTREAM_PATH": path,
                    }
                )
                result, output = self.run_script(env)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                self.assertIn("upstream_event=repository_dispatch\n", output)
                self.assertIn("upstream_branch=alpha\n", output)
                self.assertIn(f"upstream_sha={UPSTREAM_SHA}\n", output)
                self.assertIn("target_branch=main\n", output)
                self.assertIn("target_ref=main\n", output)

    def test_rejects_spoofed_or_untrusted_metadata(self):
        cases = [
            ({"REPOSITORY": "digitalygo/other"}, "canonical repository"),
            ({"REPOSITORY_ID": "1"}, "canonical repository id"),
            ({"DEFAULT_BRANCH": "main"}, "trusted default branch alpha"),
            ({"REF": "refs/heads/main"}, "trusted default alpha workflow ref"),
            ({"WORKFLOW_NAME": "Other"}, "unexpected workflow definition"),
            ({"WORKFLOW_REF": f"{REPOSITORY}/.github/workflows/trigger-build-privileged.yml@refs/heads/dev"}, "default alpha trigger workflow source"),
            ({"WORKFLOW_SHA": "abc"}, "exact github.workflow_sha commit"),
            ({"UPSTREAM_NAME": "Other"}, "upstream Trigger new release and build workflow"),
            ({"UPSTREAM_CONCLUSION": "cancelled"}, "successful upstream request"),
            ({"UPSTREAM_REPOSITORY": "attacker/repo"}, "canonical upstream source repository"),
            ({"UPSTREAM_REPOSITORY_ID": "1"}, "canonical upstream source repository id"),
            ({"UPSTREAM_BRANCH": "feature"}, "allowed releasing branch"),
            ({"UPSTREAM_PATH": ".github/workflows/release.yml"}, "upstream workflow path"),
            ({"UPSTREAM_SHA": "123"}, "exact upstream commit SHA"),
            ({"UPSTREAM_SHA": "A" * 40}, "exact upstream commit SHA"),
            (
                {
                    "UPSTREAM_EVENT": "repository_dispatch",
                    "UPSTREAM_BRANCH": "main",
                },
                "requires trusted default branch alpha",
            ),
            (
                {"UPSTREAM_EVENT": "push"},
                "supports only manual and content-update dispatch events",
            ),
        ]
        for overrides, pattern in cases:
            with self.subTest(overrides=overrides):
                result, output = self.run_script({**trigger_guard_env(), **overrides})
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)
                self.assertEqual(output, "")


def trigger_request_preflight_env():
    return {
        "REPOSITORY": REPOSITORY,
        "REPOSITORY_ID": REPOSITORY_ID,
        "REPOSITORY_PRIVATE": "false",
        "VISIBILITY": "public",
        "EVENT_NAME": "workflow_dispatch",
        "FAMILY": "github-hosted",
        "RUNNER_OS": "Linux",
        "RUNNER_ARCH": "X64",
    }


class TestTriggerRequestPreflight(GuardCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            TRIGGER_WORKFLOW, "Preflight hosted runner prerequisites"
        )

    def test_accepts_trusted_public_hosted_request_environment(self):
        for event in ("workflow_dispatch", "repository_dispatch"):
            with self.subTest(event=event):
                result, _ = self.run_script(
                    {**trigger_request_preflight_env(), "EVENT_NAME": event},
                    with_output=False,
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_rejects_untrusted_visibility_runner_or_event_environment(self):
        cases = [
            ({"REPOSITORY": "digitalygo/other"}, "canonical repository"),
            ({"REPOSITORY_ID": "1"}, "canonical repository id"),
            ({"VISIBILITY": "private"}, "public repository"),
            ({"REPOSITORY_PRIVATE": "true"}, "public repository"),
            ({"EVENT_NAME": "push"}, "supports only repository_dispatch"),
            ({"FAMILY": "self-hosted"}, "GitHub-hosted runners"),
            ({"RUNNER_OS": "Windows"}, "Linux X64 runner"),
            ({"RUNNER_ARCH": "ARM64"}, "Linux X64 runner"),
        ]
        for overrides, pattern in cases:
            with self.subTest(overrides=overrides):
                result, _ = self.run_script(
                    {**trigger_request_preflight_env(), **overrides},
                    with_output=False,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)


class TestTriggerRequestValidation(GuardCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            TRIGGER_WORKFLOW, "Validate trigger request"
        )

    def test_accepts_manual_releasing_branches_and_content_update(self):
        for branch in ("dev", "alpha", "beta", "main"):
            with self.subTest(branch=branch):
                result, _ = self.run_script(
                    {
                        "EVENT_NAME": "workflow_dispatch",
                        "REF": f"refs/heads/{branch}",
                        "REF_NAME": branch,
                    },
                    with_output=False,
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        result, _ = self.run_script(
            {
                "EVENT_NAME": "repository_dispatch",
                "REF": "refs/heads/alpha",
                "REF_NAME": "alpha",
            },
            with_output=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_rejects_non_releasing_and_mismatched_manual_refs(self):
        cases = [
            (
                {
                    "EVENT_NAME": "workflow_dispatch",
                    "REF": "refs/heads/feature",
                    "REF_NAME": "feature",
                },
                "not a releasing branch",
            ),
            (
                {
                    "EVENT_NAME": "workflow_dispatch",
                    "REF": "refs/heads/alpha",
                    "REF_NAME": "main",
                },
                "does not match",
            ),
            (
                {
                    "EVENT_NAME": "push",
                    "REF": "refs/heads/alpha",
                    "REF_NAME": "alpha",
                },
                "unsupported trigger event",
            ),
        ]
        for env, pattern in cases:
            with self.subTest(env=env):
                result, _ = self.run_script(env, with_output=False)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)



class GitTrustFixture:
    def __init__(self, testcase):
        self._temp = tempfile.TemporaryDirectory()
        testcase.addCleanup(self._temp.cleanup)
        self.base = Path(self._temp.name)
        self.origin = self.base / "origin.git"
        self.work = self.base / "work"
        self.git(self.base, "init", "--bare", str(self.origin))
        self.git(self.base, "init", "-b", "alpha", str(self.work))
        self.git(self.work, "config", "user.name", "Fixture")
        self.git(self.work, "config", "user.email", "fixture@example.invalid")
        self.git(self.work, "remote", "add", "origin", str(self.origin))
        self.base_sha = self.commit("feat: bootstrap")
        for branch in ("dev", "beta", "main"):
            self.git(self.work, "branch", branch, self.base_sha)
        self.git(self.work, "checkout", "dev")
        self.dev_sha = self.commit("fix: dev change")
        self.git(self.work, "checkout", "beta")
        self.beta_sha = self.commit("fix: beta change")
        self.git(self.work, "checkout", "main")
        self.main_sha = self.commit("fix: main change")
        self.git(self.work, "checkout", "alpha")
        self.alpha_sha = self.commit("ci: trusted workflow")
        self.git(self.work, "push", "origin", "--all")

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

    def clone(self, name, ref):
        target = self.base / name
        self.git(self.base, "clone", "--quiet", str(self.origin), str(target))
        self.git(target, "checkout", "--quiet", "--detach", ref)
        return target

    def make_trusted_checkout(self, ref, files):
        trusted = self.clone(".trusted-automation", ref)
        for relative in files:
            path = trusted / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("trusted\n", encoding="utf-8")

    def run_script(self, script, env):
        return subprocess.run(
            ["bash", "-c", script],
            cwd=self.base,
            env={"PATH": os.environ.get("PATH", "/usr/bin:/bin"), **env},
            text=True,
            capture_output=True,
        )


PYTHON_ACTION_FILES = (
    ".github/actions/setup-python/action.yml",
    ".github/actions/setup-python/setup-python.sh",
)
RELEASE_TRUSTED_FILES = (
    ".github/scripts/release.py",
    ".github/scripts/release_model.py",
    *PYTHON_ACTION_FILES,
)
TRIGGER_TRUSTED_FILES = (
    ".github/scripts/trigger_build.py",
    *PYTHON_ACTION_FILES,
)


class TestReleaseCheckoutVerification(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            RELEASE_WORKFLOW,
            "Verify trusted workflow source and exact release checkout",
        )

    def test_accepts_exact_trusted_source_and_reachable_release_commit(self):
        fixture = GitTrustFixture(self)
        fixture.make_trusted_checkout(
            fixture.alpha_sha, RELEASE_TRUSTED_FILES
        )
        fixture.clone("release-source", fixture.dev_sha)
        result = fixture.run_script(
            self.script,
            {
                "WORKFLOW_SHA": fixture.alpha_sha,
                "RELEASE_BRANCH": "dev",
                "RELEASE_SHA": fixture.dev_sha,
            },
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_reports_superseded_release_request_without_failing_preflight(self):
        fixture = GitTrustFixture(self)
        fixture.make_trusted_checkout(
            fixture.alpha_sha, RELEASE_TRUSTED_FILES
        )
        fixture.clone("release-source", fixture.base_sha)
        result = fixture.run_script(
            self.script,
            {
                "WORKFLOW_SHA": fixture.alpha_sha,
                "RELEASE_BRANCH": "dev",
                "RELEASE_SHA": fixture.base_sha,
            },
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn("superseded", result.stdout + result.stderr)
        self.assertIn(fixture.base_sha, result.stdout + result.stderr)
        self.assertIn(fixture.dev_sha, result.stdout + result.stderr)

    def test_rejects_unreachable_trusted_source_and_release_data(self):
        cases = [
            (
                "main",
                "dev",
                "main",
                "dev",
                "dev",
                "trusted workflow commit is not reachable from default branch alpha",
            ),
            (
                "alpha",
                "main",
                "alpha",
                "dev",
                "main",
                "is not reachable from branch dev",
            ),
            (
                "alpha",
                "dev",
                "alpha",
                "dev",
                "main",
                "release checkout does not match upstream commit",
            ),
        ]
        for (
            trusted_ref,
            clone_ref,
            workflow_ref,
            release_branch,
            release_ref,
            pattern,
        ) in cases:
            with self.subTest(pattern=pattern):
                fixture = GitTrustFixture(self)
                fixture.make_trusted_checkout(
                    getattr(fixture, f"{trusted_ref}_sha"),
                    RELEASE_TRUSTED_FILES,
                )
                fixture.clone(
                    "release-source",
                    getattr(fixture, f"{clone_ref}_sha"),
                )
                env = {
                    "WORKFLOW_SHA": getattr(fixture, f"{workflow_ref}_sha"),
                    "RELEASE_BRANCH": release_branch,
                    "RELEASE_SHA": getattr(fixture, f"{release_ref}_sha"),
                }
                result = fixture.run_script(self.script, env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(pattern, result.stdout + result.stderr)


class TestTriggerCheckoutVerification(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(
            TRIGGER_PRIVILEGED_WORKFLOW,
            "Verify trusted workflow source and target checkout",
        )

    def test_accepts_manual_branch_and_content_update_data_checkouts(self):
        cases = [
            (
                "dev",
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "dev",
                    "UPSTREAM_SHA": "dev",
                    "TARGET_BRANCH": "dev",
                    "TARGET_REF": "dev",
                },
            ),
            (
                "main",
                {
                    "UPSTREAM_EVENT": "repository_dispatch",
                    "UPSTREAM_BRANCH": "alpha",
                    "UPSTREAM_SHA": "alpha",
                    "TARGET_BRANCH": "main",
                    "TARGET_REF": "main",
                },
            ),
        ]
        for clone_ref, env_refs in cases:
            with self.subTest(clone_ref=clone_ref):
                fixture = GitTrustFixture(self)
                fixture.make_trusted_checkout(
                    fixture.alpha_sha,
                    TRIGGER_TRUSTED_FILES,
                )
                fixture.clone(
                    "target-source",
                    getattr(fixture, f"{clone_ref}_sha"),
                )
                env = {
                    "WORKFLOW_SHA": fixture.alpha_sha,
                    **{
                        key: (
                            getattr(fixture, f"{value}_sha")
                            if key == "UPSTREAM_SHA"
                            and value in ("alpha", "dev", "main")
                            else value
                        )
                        for key, value in env_refs.items()
                    },
                }
                result = fixture.run_script(self.script, env)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_rejects_unreachable_or_mismatched_checkouts(self):
        cases = [
            (
                "main",
                "alpha",
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "dev",
                    "UPSTREAM_SHA": "main",
                    "TARGET_BRANCH": "dev",
                    "TARGET_REF": "main",
                },
                "is not reachable from branch dev",
            ),
            (
                "main",
                "alpha",
                {
                    "UPSTREAM_EVENT": "repository_dispatch",
                    "UPSTREAM_BRANCH": "alpha",
                    "UPSTREAM_SHA": "main",
                    "TARGET_BRANCH": "main",
                    "TARGET_REF": "main",
                },
                "is not reachable from default branch alpha",
            ),
            (
                "main",
                "main",
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "dev",
                    "UPSTREAM_SHA": "main",
                    "TARGET_BRANCH": "dev",
                    "TARGET_REF": "main",
                },
                "trusted workflow commit is not reachable from default branch alpha",
            ),
            (
                "dev",
                "alpha",
                {
                    "UPSTREAM_EVENT": "workflow_dispatch",
                    "UPSTREAM_BRANCH": "dev",
                    "UPSTREAM_SHA": "main",
                    "TARGET_BRANCH": "dev",
                    "TARGET_REF": "main",
                },
                "target checkout does not match upstream commit",
            ),
        ]
        for clone_ref, trusted_ref, env_refs, pattern in cases:
            fixture = GitTrustFixture(self)
            fixture.make_trusted_checkout(
                getattr(fixture, f"{trusted_ref}_sha"),
                TRIGGER_TRUSTED_FILES,
            )
            fixture.clone(
                "target-source",
                getattr(fixture, f"{clone_ref}_sha"),
            )
            env = {
                "WORKFLOW_SHA": getattr(fixture, f"{trusted_ref}_sha"),
                **{
                    key: (
                        getattr(fixture, f"{value}_sha")
                        if key == "UPSTREAM_SHA"
                        and value in ("alpha", "dev", "main")
                        else value
                    )
                    for key, value in env_refs.items()
                },
            }
            result = fixture.run_script(self.script, env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(pattern, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
