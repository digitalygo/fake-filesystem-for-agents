"""Execution and trust-boundary tests for Docker publish KChat notification."""
from __future__ import annotations

import json
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
REPO_ROOT = SCRIPTS_DIR.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"

REPOSITORY = "digitalygo/fake-filesystem-for-agents"
REPOSITORY_ID = "1274268511"
RELEASE_TAG = "v1.2.3-alpha.1"
UPSTREAM_SHA = "2" * 40
VERIFIED_SHA = "3" * 40
LEGACY_TAG = "v1.1.0-alpha.6"
LEGACY_SHA = "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62"
STEP_NAME = "Send KChat notification"
API_BASE = "https://api.github.com/"


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def extract_step_block(text: str, step_name: str) -> str:
    marker = f"      - name: {step_name}\n"
    start = text.index(marker)
    end = text.find("\n      - name:", start + len(marker))
    return text[start : end if end != -1 else len(text)]


def extract_run_block(text: str, step_name: str) -> str:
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


def release_body(
    *,
    tag=RELEASE_TAG,
    release_id=42,
    target_commitish=VERIFIED_SHA,
    prerelease=True,
    draft=False,
    published_at="2026-12-01T12:00:00Z",
    tag_name=None,
):
    return {
        "id": release_id,
        "tag_name": tag if tag_name is None else tag_name,
        "draft": draft,
        "prerelease": prerelease,
        "published_at": published_at,
        "target_commitish": target_commitish,
    }


def tag_ref_body(tag=RELEASE_TAG, *, object_type="commit", sha=VERIFIED_SHA, ref=None):
    return {
        "ref": f"refs/tags/{tag}" if ref is None else ref,
        "object": {"type": object_type, "sha": sha},
    }


def api_responses(release=None, ref=None, tag_objects=None, *, tag=RELEASE_TAG):
    responses = {}
    if release is not None:
        responses[f"repos/{REPOSITORY}/releases/tags/{tag}"] = release
    if ref is not None:
        responses[f"repos/{REPOSITORY}/git/ref/tags/{tag}"] = ref
    for sha, payload in (tag_objects or {}).items():
        responses[f"repos/{REPOSITORY}/git/tags/{sha}"] = payload
    return responses


def modern_responses(
    *,
    tag=RELEASE_TAG,
    release_sha=VERIFIED_SHA,
    tag_object_sha=None,
    target_commitish=None,
    release_overrides=None,
    ref_overrides=None,
):
    release = release_body(
        tag=tag,
        target_commitish=release_sha if target_commitish is None else target_commitish,
    )
    release.update(release_overrides or {})
    if tag_object_sha is None:
        ref = tag_ref_body(tag, sha=release_sha)
        ref.update(ref_overrides or {})
        return api_responses(wrapped(release), wrapped(ref), tag=tag)
    ref = tag_ref_body(tag, object_type="tag", sha=tag_object_sha)
    ref.update(ref_overrides or {})
    tag_object = {"object": {"type": "commit", "sha": release_sha}}
    return api_responses(
        wrapped(release),
        wrapped(ref),
        {tag_object_sha: wrapped(tag_object)},
        tag=tag,
    )


def wrapped(body):
    return {"body": json.dumps(body)}


class TestNotificationWorkflowBoundary(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = read(WORKFLOW_PATH)
        cls.step = extract_step_block(cls.text, STEP_NAME)
        cls.script = extract_run_block(cls.text, STEP_NAME)

    def test_notification_step_uses_only_validated_env_inputs_and_read_only_scope(self):
        job = self.text.split("\n  notify:\n", 1)[1]
        header = job.split("    steps:", 1)[0]
        self.assertIn("permissions:\n      contents: read", header)
        self.assertNotIn("contents: write", header)
        self.assertNotIn("packages: write", header)
        self.assertNotIn("actions: write", header)
        for expression in (
            "GH_TOKEN: ${{ github.token }}",
            "UPSTREAM_RUN_ID: ${{ github.event.workflow_run.id }}",
            "UPSTREAM_WORKFLOW_ID: ${{ github.event.workflow_run.workflow_id }}",
            'UPSTREAM_NAME: ${{ github.event.workflow_run.name }}',
            "UPSTREAM_PATH: ${{ github.event.workflow_run.path }}",
            "UPSTREAM_EVENT: ${{ github.event.workflow_run.event }}",
            "UPSTREAM_CONCLUSION: ${{ github.event.workflow_run.conclusion }}",
            "UPSTREAM_REPOSITORY: ${{ github.event.workflow_run.head_repository.full_name }}",
            "UPSTREAM_REPOSITORY_ID: ${{ github.event.workflow_run.head_repository.id }}",
            "UPSTREAM_BRANCH: ${{ github.event.workflow_run.head_branch }}",
            "UPSTREAM_SHA: ${{ github.event.workflow_run.head_sha }}",
            "UPSTREAM_DISPLAY_TITLE: ${{ github.event.workflow_run.display_title }}",
        ):
            with self.subTest(expression=expression):
                self.assertIn(expression, self.step)
        self.assertNotIn("${{", self.script)
        self.assertNotIn("actions/setup-python@", job)
        self.assertNotIn("setup-python", job)
        self.assertNotIn("setup-buildx", job)
        self.assertNotIn("actions/checkout@", job)
        self.assertNotIn("git push", self.script)
        self.assertIn(API_BASE, self.script)
        self.assertIn("releases/tags/", self.script)
        self.assertIn("git/ref/tags/", self.script)
        self.assertIn("git/tags/", self.script)
        self.assertIn('emoji="✅"', self.script)
        self.assertIn('emoji="❌"', self.script)
        self.assertIn('if [ -z "${KCHAT_WEBHOOK_URL:-}" ]', self.script)
        self.assertIn('echo "KChat notification skipped', self.script)
        self.assertIn("COMMIT_SHA: ${{ needs.validate.outputs.sha }}", self.step)
        self.assertIn(
            'if [ "${VALIDATE_RESULT}" = "success" ] && [ -n "${output_sha}" ]',
            self.script,
        )


class TestNotificationExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.script = extract_run_block(read(WORKFLOW_PATH), STEP_NAME)

    def run_notification(
        self,
        overrides=None,
        webhook="https://kchat.invalid/hook",
        status_files=None,
        github_responses=None,
        gh_token="test-gh-token",
    ):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        bin_dir = root / "bin"
        bin_dir.mkdir()
        payload_path = root / "payload.txt"
        log_path = root / "curl.log"
        responses_path = root / "github_responses.json"
        responses_path.write_text(
            json.dumps(github_responses or {}),
            encoding="utf-8",
        )
        curl_path = bin_dir / "curl"
        curl_path.write_text(
            "#!/usr/bin/env python3\n"
            "import json\n"
            "import os\n"
            "import sys\n"
            "from pathlib import Path\n"
            "args = sys.argv[1:]\n"
            "with open(os.environ['FAKE_CURL_LOG'], 'a', encoding='utf-8') as log:\n"
            "    log.write(json.dumps(args) + '\\n')\n"
            "url = next((a for a in reversed(args) if a.startswith('http://') or a.startswith('https://')), '')\n"
            "payload = None\n"
            "wants_code = False\n"
            "for index, arg in enumerate(args):\n"
            "    if arg == '-d' and index + 1 < len(args):\n"
            "        payload = args[index + 1]\n"
            "    if arg == '-w' and index + 1 < len(args) and args[index + 1] == '%{http_code}':\n"
            "        wants_code = True\n"
            "if url.startswith('https://api.github.com/'):\n"
            "    responses = json.loads(Path(os.environ['FAKE_CURL_RESPONSES_PATH']).read_text(encoding='utf-8'))\n"
            "    path = url.removeprefix('https://api.github.com/')\n"
            "    response = responses.get(url, responses.get(path))\n"
            "    if response is None:\n"
            "        sys.exit(22)\n"
            "    if isinstance(response, int):\n"
            "        sys.exit(response)\n"
            "    status = response.get('status', 200)\n"
            "    if status < 200 or status >= 300:\n"
            "        sys.exit(22)\n"
            "    body = response.get('body', '')\n"
            "    if not isinstance(body, str):\n"
            "        body = json.dumps(body)\n"
            "    sys.stdout.write(body)\n"
            "    sys.exit(0)\n"
            "if payload is not None:\n"
            "    Path(os.environ['FAKE_CURL_PAYLOAD']).write_text(payload, encoding='utf-8')\n"
            "if wants_code:\n"
            "    sys.stdout.write(os.environ.get('FAKE_KCHAT_STATUS', '200'))\n"
            "sys.exit(0)\n",
            encoding="utf-8",
        )
        curl_path.chmod(0o755)
        if status_files:
            status_dir = root / "status"
            status_dir.mkdir()
            for name, content in status_files.items():
                (status_dir / name).write_text(content, encoding="utf-8")
        env = {
            "PATH": f"{bin_dir}:/usr/bin:/bin",
            "HOME": str(root),
            "FAKE_CURL_LOG": str(log_path),
            "FAKE_CURL_PAYLOAD": str(payload_path),
            "FAKE_CURL_RESPONSES_PATH": str(responses_path),
            "GITHUB_REPOSITORY": REPOSITORY,
            "REPOSITORY": REPOSITORY,
            "REPOSITORY_ID": REPOSITORY_ID,
            "KCHAT_WEBHOOK_URL": webhook,
            "GH_TOKEN": gh_token,
            "RELEASE_TAG": "",
            "BRANCH": "",
            "COMMIT_SHA": "",
            "VALIDATE_RESULT": "failure",
            "BUILD_SCAN_RESULT": "skipped",
            "PROMOTE_RESULT": "skipped",
            "DISPATCH_RESULT": "skipped",
            "API_REF": "",
            "MIGRATE_REF": "",
            "CONVERTER_REF": "",
            "UPSTREAM_RUN_ID": "123456789",
            "UPSTREAM_WORKFLOW_ID": "337255950",
            "UPSTREAM_NAME": "Docker publish",
            "UPSTREAM_PATH": ".github/workflows/docker-publish.yml",
            "UPSTREAM_EVENT": "release",
            "UPSTREAM_CONCLUSION": "success",
            "UPSTREAM_REPOSITORY": REPOSITORY,
            "UPSTREAM_REPOSITORY_ID": REPOSITORY_ID,
            "UPSTREAM_BRANCH": RELEASE_TAG,
            "UPSTREAM_SHA": UPSTREAM_SHA,
            "UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG} {UPSTREAM_SHA}",
        }
        env.update(overrides or {})
        result = subprocess.run(
            ["/bin/bash", "-e", "-o", "pipefail", "-c", self.script],
            cwd=root,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )
        payload_text = payload_path.read_text(encoding="utf-8") if payload_path.exists() else ""
        calls = []
        if log_path.exists():
            for line in log_path.read_text(encoding="utf-8").splitlines():
                if line:
                    calls.append(json.loads(line))
        return result, payload_text, calls

    def manual_overrides(self, display_title=None, **extra):
        overrides = {
            "UPSTREAM_EVENT": "workflow_dispatch",
            "UPSTREAM_BRANCH": "alpha",
            "UPSTREAM_PATH": ".github/workflows/docker-publish.yml@refs/heads/alpha",
            "UPSTREAM_DISPLAY_TITLE": (
                f"workflow_dispatch {RELEASE_TAG}"
                if display_title is None
                else display_title
            ),
        }
        overrides.update(extra)
        return overrides

    def api_calls(self, calls):
        return [
            call
            for call in calls
            if any(arg.startswith(API_BASE) for arg in call)
        ]

    def webhook_calls(self, calls):
        return [call for call in calls if call and not call[0].startswith(API_BASE)]

    def test_early_release_failure_reports_validated_tag_and_commit(self):
        result, payload_text, calls = self.run_notification(
            github_responses=modern_responses(release_sha=UPSTREAM_SHA)
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertTrue(self.webhook_calls(calls))
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                "❌ Docker publish failed for "
                f"{REPOSITORY} {RELEASE_TAG} (unavailable) at {UPSTREAM_SHA}: "
            ),
            text,
        )
        self.assertIn(
            "validate=failure build-scan=skipped promote=skipped dispatch=skipped",
            text,
        )
        self.assertIn("api: failed or missing", text)
        self.assertIn("migrate: failed or missing", text)
        self.assertIn("converter: failed or missing", text)
        api_calls = self.api_calls(calls)
        self.assertEqual(len(api_calls), 2)
        for call in api_calls:
            self.assertNotIn("-d", call)
            self.assertNotIn("-X", call)

    def test_early_automatic_failure_before_resolution_reports_canonical_identity(self):
        result, payload_text, calls = self.run_notification(
            {"UPSTREAM_CONCLUSION": "failure"},
            github_responses=modern_responses(release_sha=UPSTREAM_SHA),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                f"(unavailable) at {UPSTREAM_SHA}: "
            ),
            text,
        )
        self.assertIn("validate=failure", text)
        self.assertNotIn("✅", text)
        self.assertEqual(len(self.api_calls(calls)), 2)

    def test_early_release_failure_rejects_mismatched_published_identity(self):
        published_sha = "e" * 40
        result, payload_text, calls = self.run_notification(
            github_responses=modern_responses(release_sha=published_sha)
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                "(unavailable) at unavailable: "
            ),
            text,
        )
        self.assertNotIn(UPSTREAM_SHA, text)
        self.assertNotIn(published_sha, text)
        self.assertIn(
            "commit metadata unavailable: release-event-commit-mismatch",
            result.stdout,
        )
        api_calls = self.api_calls(calls)
        self.assertEqual(len(api_calls), 2)
        for call in api_calls:
            self.assertNotIn("-d", call)
            self.assertNotIn("-X", call)

    def test_early_release_failure_reports_unavailable_when_resolver_fails(self):
        result, payload_text, calls = self.run_notification()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                "(unavailable) at unavailable: "
            ),
            text,
        )
        self.assertNotIn(UPSTREAM_SHA, text)
        self.assertIn(
            "commit metadata unavailable: release-metadata-request-failed",
            result.stdout,
        )
        self.assertEqual(len(self.api_calls(calls)), 1)

    def test_early_manual_failure_resolves_modern_published_release_commit(self):
        for display_title in (
            f"workflow_dispatch {RELEASE_TAG}",
            f"workflow_dispatch {RELEASE_TAG} {UPSTREAM_SHA}",
        ):
            with self.subTest(display_title=display_title):
                result, payload_text, calls = self.run_notification(
                    self.manual_overrides(display_title),
                    github_responses=modern_responses(),
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                text = json.loads(payload_text)["text"]
                self.assertTrue(
                    text.startswith(
                        f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                        f"(unavailable) at {VERIFIED_SHA}: "
                    ),
                    text,
                )
                self.assertNotIn(UPSTREAM_SHA, text)
                self.assertIn("validate=failure", text)
                api_calls = self.api_calls(calls)
                self.assertEqual(len(api_calls), 2)
                for call in api_calls:
                    self.assertNotIn("-d", call)
                    self.assertNotIn("-X", call)
                self.assertIn("releases/tags/", " ".join(api_calls[0]))
                self.assertIn("git/ref/tags/", " ".join(api_calls[1]))

    def test_manual_checkout_sha_rejected_by_release_identity_is_never_reported(self):
        rejected_checkout_sha = VERIFIED_SHA
        mismatched_release_sha = "e" * 40
        responses = api_responses(
            release=wrapped(
                release_body(target_commitish=mismatched_release_sha)
            ),
            ref=wrapped(tag_ref_body(sha=rejected_checkout_sha)),
        )
        for supplied_commit in (rejected_checkout_sha, ""):
            with self.subTest(supplied_commit=supplied_commit):
                result, payload_text, calls = self.run_notification(
                    self.manual_overrides(COMMIT_SHA=supplied_commit),
                    github_responses=responses,
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                text = json.loads(payload_text)["text"]
                self.assertIn(
                    f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                    "(unavailable) at unavailable: ",
                    text,
                )
                self.assertNotIn(rejected_checkout_sha, text)
                self.assertNotIn(mismatched_release_sha, text)
                self.assertIn(
                    "commit metadata unavailable: release-target-commit-mismatch",
                    result.stdout,
                )
                api_calls = self.api_calls(calls)
                self.assertEqual(len(api_calls), 2)
                for call in api_calls:
                    self.assertNotIn("-d", call)
                    self.assertNotIn("-X", call)

    def test_failed_validation_ignores_supplied_commit_and_uses_published_identity(self):
        rejected_checkout_sha = "4" * 40
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(COMMIT_SHA=rejected_checkout_sha),
            github_responses=modern_responses(release_sha=VERIFIED_SHA),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                f"(unavailable) at {VERIFIED_SHA}: "
            ),
            text,
        )
        self.assertNotIn(rejected_checkout_sha, text)
        self.assertEqual(len(self.api_calls(calls)), 2)

    def test_manual_valid_request_with_pinned_actual_release_commit(self):
        pinned_sha = "4" * 40
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(
                f"workflow_dispatch {RELEASE_TAG} {pinned_sha}",
                UPSTREAM_SHA=pinned_sha,
            ),
            github_responses=modern_responses(release_sha=pinned_sha),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                f"(unavailable) at {pinned_sha}: "
            ),
            text,
        )
        self.assertEqual(len(self.api_calls(calls)), 2)

    def test_manual_early_failure_resolves_annotated_and_legacy_release_identity(self):
        tag_object_sha = "a" * 40
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(),
            github_responses=modern_responses(tag_object_sha=tag_object_sha),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(text.startswith(f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} (unavailable) at {VERIFIED_SHA}: "), text)
        self.assertEqual(len(self.api_calls(calls)), 3)
        self.assertIn("git/tags/", " ".join(self.api_calls(calls)[2]))

        legacy_release = wrapped(
            release_body(tag=LEGACY_TAG, target_commitish="alpha")
        )
        legacy_ref = wrapped(tag_ref_body(LEGACY_TAG, sha=LEGACY_SHA))
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(f"workflow_dispatch {LEGACY_TAG}"),
            github_responses=api_responses(
                release=legacy_release,
                ref=legacy_ref,
                tag=LEGACY_TAG,
            ),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn("reviewed legacy release inventory", result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertIn(
            f"❌ Docker publish failed for {REPOSITORY} {LEGACY_TAG} (unavailable) at {LEGACY_SHA}: ",
            text,
        )
        self.assertNotIn(UPSTREAM_SHA, text)
        self.assertEqual(len(self.api_calls(calls)), 2)

    def test_manual_early_failure_accepts_legacy_annotated_tag_and_modern_legacy_target(self):
        legacy_tag_object = "b" * 40
        release = wrapped(
            release_body(
                tag=LEGACY_TAG,
                target_commitish="alpha",
                published_at="2026-11-20T08:30:00+01:00",
            )
        )
        ref = wrapped(tag_ref_body(LEGACY_TAG, object_type="tag", sha=legacy_tag_object))
        tag_object = wrapped({"object": {"type": "commit", "sha": LEGACY_SHA}})
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(f"workflow_dispatch {LEGACY_TAG}"),
            github_responses=api_responses(
                release=release,
                ref=ref,
                tag_objects={legacy_tag_object: tag_object},
                tag=LEGACY_TAG,
            ),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertIn(f"at {LEGACY_SHA}: ", text)
        self.assertEqual(len(self.api_calls(calls)), 3)

        modern_legacy = "v1.1.0-alpha.7"
        modern_legacy_sha = "96e9cfdc453f766fd4a982775000543bc6dcaa56"
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(f"workflow_dispatch {modern_legacy}"),
            github_responses=modern_responses(
                tag=modern_legacy,
                release_sha=modern_legacy_sha,
            ),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertIn(f"at {modern_legacy_sha}: ", text)

    def test_manual_early_failure_fails_closed_on_cloud_failure(self):
        marker = "CLOUD_FAILURE_MARKER_7c2e"
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(),
            github_responses={
                f"repos/{REPOSITORY}/releases/tags/{RELEASE_TAG}": {
                    "status": 500,
                    "body": marker,
                }
            },
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertIn(
            f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} (unavailable) at unavailable: ",
            text,
        )
        self.assertNotIn(marker, text)
        self.assertNotIn(marker, result.stdout + result.stderr)
        self.assertIn("commit metadata unavailable", result.stdout)
        self.assertEqual(len(self.api_calls(calls)), 1)

    def test_manual_early_failure_fails_closed_on_missing_token_and_invalid_metadata(self):
        marker = "UNTRUSTED_METADATA_MARKER_4d1b"
        result, payload_text, calls = self.run_notification(
            self.manual_overrides(),
            gh_token="",
            github_responses=modern_responses(),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertIn(" at unavailable: ", text)
        self.assertIn("github-token-missing", result.stdout)
        self.assertFalse(self.api_calls(calls))

        cases = []
        cases.append(
            (
                "release-tag-mismatch",
                api_responses(
                    release=wrapped(release_body(tag_name="v9.9.9-alpha.1")),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-draft",
                api_responses(
                    release=wrapped(release_body(draft=True)),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-channel-mismatch",
                api_responses(
                    release=wrapped(release_body(prerelease=False)),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-id-invalid",
                api_responses(
                    release=wrapped(release_body(release_id=0)),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-published-at-invalid",
                api_responses(
                    release=wrapped(release_body(published_at="2026-99-99T00:00:00Z")),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-target-blank",
                api_responses(
                    release=wrapped(release_body(target_commitish="")),
                    ref=wrapped(tag_ref_body()),
                ),
            )
        )
        cases.append(
            (
                "release-target-uppercase-sha",
                api_responses(
                    release=wrapped(release_body(target_commitish="A" * 40)),
                    ref=wrapped(tag_ref_body(sha=VERIFIED_SHA)),
                ),
            )
        )
        cases.append(
            (
                "release-target-mismatch",
                api_responses(
                    release=wrapped(release_body(target_commitish="f" * 40)),
                    ref=wrapped(tag_ref_body(sha=VERIFIED_SHA)),
                ),
            )
        )
        cases.append(
            (
                "unreviewed-branch-target",
                api_responses(
                    release=wrapped(release_body(target_commitish="alpha")),
                    ref=wrapped(tag_ref_body(sha=VERIFIED_SHA)),
                ),
            )
        )
        cases.append(
            (
                "tag-ref-missing",
                api_responses(release=wrapped(release_body())),
            )
        )
        cases.append(
            (
                "tag-ref-wrong-name",
                api_responses(
                    release=wrapped(release_body()),
                    ref=wrapped(tag_ref_body(ref=f"refs/tags/{marker}")),
                ),
            )
        )
        cases.append(
            (
                "tag-ref-not-commit",
                api_responses(
                    release=wrapped(release_body()),
                    ref=wrapped(tag_ref_body(object_type="tree")),
                ),
            )
        )
        cases.append(
            (
                "tag-peel-invalid",
                api_responses(
                    release=wrapped(release_body()),
                    ref=wrapped(tag_ref_body(object_type="tag", sha="c" * 40)),
                    tag_objects={"c" * 40: wrapped({"object": {"type": "tree", "sha": VERIFIED_SHA}})},
                ),
            )
        )
        chain = {"status": 200, "body": json.dumps({"object": {"type": "tag", "sha": "d" * 40}})}
        cases.append(
            (
                "tag-peel-depth-exceeded",
                api_responses(
                    release=wrapped(release_body()),
                    ref=wrapped(tag_ref_body(object_type="tag", sha="d" * 40)),
                    tag_objects={"d" * 40: chain},
                ),
            )
        )
        cases.append(
            (
                "legacy-peeled-mismatch",
                api_responses(
                    release=wrapped(
                        release_body(tag=LEGACY_TAG, target_commitish="alpha")
                    ),
                    ref=wrapped(tag_ref_body(LEGACY_TAG, sha=VERIFIED_SHA)),
                    tag=LEGACY_TAG,
                ),
            )
        )
        cases.append(
            (
                "legacy-tag-ref-missing",
                api_responses(
                    release=wrapped(
                        release_body(tag=LEGACY_TAG, target_commitish="alpha")
                    ),
                    tag=LEGACY_TAG,
                ),
            )
        )
        cases.append(
            (
                "invalid-json-metadata",
                {
                    f"repos/{REPOSITORY}/releases/tags/{RELEASE_TAG}": {
                        "status": 200,
                        "body": f"{marker} not json",
                    }
                },
            )
        )
        for name, responses in cases:
            with self.subTest(case=name):
                tag = LEGACY_TAG if name.startswith("legacy-") else RELEASE_TAG
                result, payload_text, calls = self.run_notification(
                    self.manual_overrides(f"workflow_dispatch {tag}"),
                    github_responses=responses,
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                text = json.loads(payload_text)["text"]
                self.assertIn(
                    f"❌ Docker publish failed for {REPOSITORY} {tag} "
                    "(unavailable) at unavailable: ",
                    text,
                )
                self.assertNotIn(marker, text)
                self.assertNotIn(marker, result.stdout + result.stderr)
                self.assertTrue(self.webhook_calls(calls))
                api_calls = self.api_calls(calls)
                self.assertLessEqual(len(api_calls), 6)
                for call in api_calls:
                    self.assertNotIn("-d", call)
                    self.assertNotIn("-X", call)

    def test_verified_outputs_and_configured_emoji_are_reported(self):
        status_files = {
            "status-api.json": json.dumps(
                {"component": "api", "status": "success", "build": "success"}
            ),
            "status-migrate.json": json.dumps(
                {"component": "migrate", "status": "failure", "scan": "failure"}
            ),
            "status-converter.json": json.dumps(
                {"component": "converter", "status": "success", "build": "success"}
            ),
        }
        overrides = {
            "RELEASE_TAG": RELEASE_TAG,
            "BRANCH": "alpha",
            "COMMIT_SHA": VERIFIED_SHA,
            "VALIDATE_RESULT": "success",
            "BUILD_SCAN_RESULT": "failure",
            "PROMOTE_RESULT": "skipped",
            "DISPATCH_RESULT": "skipped",
            "API_REF": f"ghcr.io/{REPOSITORY}-api@sha256:{'a' * 64}",
            "MIGRATE_REF": "",
            "CONVERTER_REF": f"ghcr.io/{REPOSITORY}-converter@sha256:{'c' * 64}",
        }
        result, payload_text, calls = self.run_notification(
            overrides, status_files=status_files
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertFalse(self.api_calls(calls))
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                f"(alpha) at {VERIFIED_SHA}: "
            ),
            text,
        )
        self.assertIn(f"api: success (ghcr.io/{REPOSITORY}-api@sha256:{'a' * 64})", text)
        self.assertIn("migrate: failed (scan)", text)
        self.assertIn(
            f"converter: success (ghcr.io/{REPOSITORY}-converter@sha256:{'c' * 64})",
            text,
        )
        success_overrides = {
            "RELEASE_TAG": RELEASE_TAG,
            "BRANCH": "alpha",
            "COMMIT_SHA": VERIFIED_SHA,
            "VALIDATE_RESULT": "success",
            "BUILD_SCAN_RESULT": "success",
            "PROMOTE_RESULT": "success",
            "DISPATCH_RESULT": "success",
        }
        result, payload_text, calls = self.run_notification(success_overrides)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertFalse(self.api_calls(calls))
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"✅ Docker publish success for {REPOSITORY} {RELEASE_TAG} "
                f"(alpha) at {VERIFIED_SHA}: "
            ),
            text,
        )

    def test_canonical_failure_status_never_reports_success(self):
        success_overrides = {
            "RELEASE_TAG": RELEASE_TAG,
            "BRANCH": "alpha",
            "COMMIT_SHA": VERIFIED_SHA,
            "VALIDATE_RESULT": "success",
            "BUILD_SCAN_RESULT": "success",
            "PROMOTE_RESULT": "success",
            "DISPATCH_RESULT": "success",
            "UPSTREAM_CONCLUSION": "failure",
        }
        result, payload_text, _ = self.run_notification(success_overrides)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} {RELEASE_TAG} "
                f"(alpha) at {VERIFIED_SHA}: "
            ),
            text,
        )
        self.assertNotIn("✅", text)

    def test_untrusted_inputs_are_sanitized_and_never_echoed(self):
        marker = "UNTRUSTED_MARKER_9f3a"
        status_files = {
            "status-api.json": json.dumps(
                {"component": marker, "status": marker, marker: "failure"}
            )
        }
        overrides = {
            "RELEASE_TAG": f"v1.2.3;{marker}",
            "BRANCH": f"alpha;{marker}",
            "COMMIT_SHA": marker,
            "VALIDATE_RESULT": marker,
            "BUILD_SCAN_RESULT": marker,
            "PROMOTE_RESULT": marker,
            "DISPATCH_RESULT": marker,
            "API_REF": f"ghcr.io/{REPOSITORY}-api@sha256:{marker}",
            "MIGRATE_REF": marker,
            "CONVERTER_REF": marker,
            "UPSTREAM_RUN_ID": marker,
            "UPSTREAM_WORKFLOW_ID": marker,
            "UPSTREAM_NAME": marker,
            "UPSTREAM_PATH": marker,
            "UPSTREAM_EVENT": marker,
            "UPSTREAM_CONCLUSION": marker,
            "UPSTREAM_REPOSITORY": marker,
            "UPSTREAM_REPOSITORY_ID": marker,
            "UPSTREAM_BRANCH": marker,
            "UPSTREAM_SHA": marker,
            "UPSTREAM_DISPLAY_TITLE": f"release {RELEASE_TAG} {UPSTREAM_SHA} {marker}",
        }
        result, payload_text, calls = self.run_notification(
            overrides, status_files=status_files
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertTrue(self.webhook_calls(calls))
        text = json.loads(payload_text)["text"]
        self.assertNotIn(marker, text)
        self.assertNotIn(marker, result.stdout + result.stderr)
        self.assertTrue(
            text.startswith(f"❌ Docker publish failed for {REPOSITORY} unavailable "),
            text,
        )
        self.assertIn("validate=unknown", text)
        self.assertIn("api: failed (unknown)", text)

    def test_blank_or_arbitrary_fields_are_not_sent(self):
        marker = "   "
        overrides = {
            "RELEASE_TAG": marker,
            "BRANCH": marker,
            "COMMIT_SHA": marker,
            "VALIDATE_RESULT": "",
            "BUILD_SCAN_RESULT": "",
            "PROMOTE_RESULT": "",
            "DISPATCH_RESULT": "",
            "API_REF": marker,
            "MIGRATE_REF": "",
            "CONVERTER_REF": "",
            "UPSTREAM_RUN_ID": "",
            "UPSTREAM_WORKFLOW_ID": "",
            "UPSTREAM_NAME": "",
            "UPSTREAM_PATH": "",
            "UPSTREAM_EVENT": "",
            "UPSTREAM_CONCLUSION": "",
            "UPSTREAM_REPOSITORY": "",
            "UPSTREAM_REPOSITORY_ID": "",
            "UPSTREAM_BRANCH": "",
            "UPSTREAM_SHA": "",
            "UPSTREAM_DISPLAY_TITLE": "",
        }
        result, payload_text, calls = self.run_notification(overrides)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertTrue(self.webhook_calls(calls))
        text = json.loads(payload_text)["text"]
        self.assertTrue(
            text.startswith(
                f"❌ Docker publish failed for {REPOSITORY} unavailable (unavailable) "
                "at unavailable: validate=unknown build-scan=unknown "
                "promote=unknown dispatch=unknown; "
            ),
            text,
        )
        self.assertNotIn("  ", text)
        self.assertNotIn(marker, text)

    def test_missing_webhook_skips_without_curl_invocation(self):
        result, payload_text, calls = self.run_notification(
            webhook="",
            github_responses=modern_responses(),
        )
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertIn("KChat notification skipped", result.stdout)
        self.assertEqual(payload_text, "")
        self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main()
