"""Executed alias eligibility and promotion handoff tests for the privileged publisher workflow."""
from __future__ import annotations

import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
REPO_ROOT = SCRIPTS_DIR.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
HELPER_PATH = SCRIPTS_DIR / "docker-publish.py"
TRUSTED_HELPERS = (
    "docker-publish.py",
    "docker_publish_build.py",
    "docker_publish_request.py",
    "docker_publish_scan.py",
    "docker_publish_version.py",
)

if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

HELPER_SPEC = importlib.util.spec_from_file_location(
    "docker_publish_alias_promotion_helper", HELPER_PATH
)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
helper = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = helper
HELPER_SPEC.loader.exec_module(helper)

REPOSITORY = "digitalygo/fake-filesystem-for-agents"
IMAGE_BASE = f"ghcr.io/{REPOSITORY}"
API_IMAGE = f"{IMAGE_BASE}-api"
MIGRATE_IMAGE = f"{IMAGE_BASE}-migrate"
CONVERTER_IMAGE = f"{IMAGE_BASE}-converter"
SHA = "8360b2b7e4178fc6b538aab5b248ed3082c169d3"
SHORT_SHA = SHA[:12]
OLD_SHORT_SHA = "112233445566"
API_DIGEST = "sha256:" + "ab12" * 16
MIGRATE_DIGEST = "sha256:" + "cd34" * 16
CONVERTER_DIGEST = "sha256:" + "12ab" * 16
OLD_V2_API_DIGEST = "sha256:" + "a1a1" * 16
OLD_V2_MIGRATE_DIGEST = "sha256:" + "b2b2" * 16
OLD_V2_CONVERTER_DIGEST = "sha256:" + "c3c3" * 16
OLD_V1_API_DIGEST = "sha256:" + "d4d4" * 16
OLD_V1_MIGRATE_DIGEST = "sha256:" + "e5e5" * 16
OLD_V1_CONVERTER_DIGEST = "sha256:" + "f6f6" * 16
OTHER_DIGEST = "sha256:" + "ef56" * 16
IMAGE_DIGESTS = {
    "api": API_DIGEST,
    "migrate": MIGRATE_DIGEST,
    "converter": CONVERTER_DIGEST,
}
IMAGES = {
    "api": API_IMAGE,
    "migrate": MIGRATE_IMAGE,
    "converter": CONVERTER_IMAGE,
}
ALIAS_OUTPUT_KEYS = (
    "eligible",
    "eligible_channel",
    "eligible_minor",
    "eligible_major",
    "eligible_latest",
)
PROMOTE_OUTPUT_KEYS = (
    "api_reference",
    "api_digest",
    "migrate_reference",
    "migrate_digest",
    "converter_reference",
    "converter_digest",
    "release_tag",
    "sha",
    "promoted",
)
JQ_FILTER = (
    ".[] | {id: .id, tag_name: .tag_name, draft: .draft, "
    "prerelease: .prerelease, published_at: .published_at}"
)


def extract_job_block(text: str, job_name: str) -> str:
    lines = text.splitlines()
    job_lines: list[str] = []
    in_job = False
    for line in lines:
        if line.startswith(f"  {job_name}:"):
            in_job = True
            job_lines.append(line)
            continue
        if in_job:
            if re.match(r"^  [a-z0-9_-]+:", line):
                break
            job_lines.append(line)
    if not job_lines:
        raise ValueError(f"job {job_name} not found in workflow")
    return "\n".join(job_lines)


def extract_steps(job_text: str) -> list[str]:
    steps: list[str] = []
    lines = job_text.splitlines()
    in_steps = False
    current: list[str] = []
    for line in lines:
        if line.startswith("    steps:"):
            in_steps = True
            continue
        if in_steps:
            if re.match(r"^    [a-z0-9_-]+:", line):
                break
            if line.startswith("      - "):
                if current:
                    steps.append("\n".join(current))
                    current = []
                current.append(line)
            elif current and (line.startswith("        ") or not line.strip()):
                current.append(line)
    if current:
        steps.append("\n".join(current))
    return steps


def extract_run_script(step: str) -> str:
    lines = step.splitlines()
    start = next(
        index for index, line in enumerate(lines) if line.strip() == "run: |"
    )
    script: list[str] = []
    for line in lines[start + 1:]:
        if line.startswith("          "):
            script.append(line[10:])
        elif not line.strip():
            script.append("")
        else:
            break
    return "\n".join(script)


def release_record(
    tag: str,
    release_id: int,
    published_at: str = "2026-12-01T00:00:00Z",
    *,
    draft: bool = False,
    prerelease: bool | None = None,
) -> dict:
    if prerelease is None:
        prerelease = "-" in tag
    return {
        "id": release_id,
        "tag_name": tag,
        "draft": draft,
        "prerelease": prerelease,
        "published_at": published_at,
        "name": tag,
        "html_url": f"https://github.com/{REPOSITORY}/releases/tag/{tag}",
    }


def read_github_output(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    if not path.exists():
        return values
    for line in path.read_text(encoding="utf-8").splitlines():
        if not line:
            continue
        key, separator, value = line.partition("=")
        if not separator:
            raise AssertionError(f"malformed github output line: {line!r}")
        values[key] = value
    return values


def state_for(tags: list[str], digests: dict[str, str]) -> dict[str, str]:
    state: dict[str, str] = {}
    for tag in tags:
        for component, image in IMAGES.items():
            state[f"{image}:{tag}"] = digests[component]
    return state


GH_STUB = """#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
log_path = os.environ.get("FAKE_GH_LOG", "")
if log_path:
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(args) + "\\n")
if os.environ.get("FAKE_GH_FAIL") == "1":
    sys.stderr.write("HTTP 503: Service Unavailable\\n")
    sys.exit(1)
expected = [
    "api",
    "--paginate",
    "repos/" + os.environ.get("GITHUB_REPOSITORY", "") + "/releases",
    "--jq",
    os.environ.get("FAKE_GH_JQ", ""),
]
if args != expected:
    sys.stderr.write(f"unexpected gh invocation: {args!r}\\n")
    sys.exit(2)
stream_file = os.environ.get("FAKE_GH_STREAM_FILE", "")
if stream_file:
    sys.stdout.write(Path(stream_file).read_text(encoding="utf-8"))
    sys.exit(0)
raw = json.loads(Path(os.environ["FAKE_GH_RELEASES"]).read_text(encoding="utf-8"))
for release in raw:
    selected = {
        key: release.get(key)
        for key in ("id", "tag_name", "draft", "prerelease", "published_at")
    }
    sys.stdout.write(json.dumps(selected, separators=(",", ":")) + "\\n")
"""

CRANE_STUB = """#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
log_path = os.environ.get("FAKE_CRANE_LOG", "")
if log_path:
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(args) + "\\n")
state_path = Path(os.environ["FAKE_CRANE_STATE"])


def load_state():
    if not state_path.exists():
        return {}
    return json.loads(state_path.read_text(encoding="utf-8"))


def save_state(state):
    state_path.write_text(
        json.dumps(state, indent=2, sort_keys=True) + "\\n", encoding="utf-8"
    )


def absence(image, tag):
    registry, repository = image.split("/", 1)
    url = f"https://{registry}/v2/{repository}/manifests/{tag}"
    sys.stderr.write(
        "2026/12/25 01:39:01 HEAD request failed, falling back on GET: HEAD "
        f"{url}: unexpected status code 404 Not Found "
        "(HEAD responses have no body, use GET for details)\\n"
        f"Error: GET {url}: MANIFEST_UNKNOWN: manifest unknown\\n"
    )
    sys.exit(1)


def resolve_tag(ref, state):
    image, tag = ref.rsplit(":", 1)
    key = f"{image}:{tag}"
    if key in state:
        return image, tag, state[key]
    absence(image, tag)


if not args:
    sys.stderr.write("missing crane command\\n")
    sys.exit(2)
command = args[0]
if command == "version":
    print("0.22.1")
    sys.exit(0)
if command == "digest":
    ref = args[-1]
    wrong_refs = [
        item
        for item in os.environ.get("FAKE_CRANE_WRONG_DIGEST_REFS", "").split(",")
        if item
    ]
    if ref in wrong_refs:
        print(os.environ["FAKE_CRANE_WRONG_DIGEST"])
        sys.exit(0)
    if "@" in ref:
        print(ref.split("@", 1)[1])
        sys.exit(0)
    state = load_state()
    _, _, digest = resolve_tag(ref, state)
    print(digest)
    sys.exit(0)
if command == "tag":
    src_ref = args[1]
    new_tag = args[2]
    state = load_state()
    if "@" in src_ref:
        image, digest = src_ref.split("@", 1)
    else:
        image, _, digest = resolve_tag(src_ref, state)
    target_ref = f"{image}:{new_tag}"
    if target_ref == os.environ.get("FAKE_CRANE_TAG_FAIL_REF", ""):
        sys.stderr.write("registry tag operation denied\\n")
        sys.exit(1)
    if os.environ.get("FAKE_CRANE_TAG_NOOP") != "1":
        state[target_ref] = digest
        save_state(state)
    sys.exit(0)
sys.stderr.write(f"unsupported crane command: {command}\\n")
sys.exit(2)
"""


class TestAliasEligibilityAndPromotionHandoffExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW_PATH.read_text(encoding="utf-8")
        cls.promote_job = extract_job_block(cls.text, "promote")
        steps = extract_steps(cls.promote_job)
        alias_step = next(
            step
            for step in steps
            if step.splitlines()[0] == "      - name: Determine channel alias eligibility"
        )
        promote_step = next(
            step
            for step in steps
            if step.splitlines()[0] == "      - name: Promote scanned images"
        )
        cls.alias_step = alias_step
        cls.promote_step = promote_step
        cls.alias_script = extract_run_script(alias_step)
        cls.promote_script = extract_run_script(promote_step)
        cls.alias_env_mapping = dict(
            re.findall(
                r"^\s+ALIAS_([A-Z_]+): \$\{\{ steps\.alias\.outputs\.([a-z_]+) \}\}$",
                promote_step,
                re.MULTILINE,
            )
        )
        cls.promote_env = {
            name: value
            for name, value in re.findall(
                r"^\s+([A-Z_]+): (.+)$", promote_step, re.MULTILINE
            )
        }

    def make_sandbox(
        self,
        *,
        releases: list[dict],
        release_tag: str,
        channel: str,
        initial_state: dict[str, str] | None = None,
        evidence_release: str | None = None,
        evidence_sha: str | None = None,
        evidence_digests: dict[str, str] | None = None,
    ):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        workspace = root / "workspace"
        evidence_dir = workspace / "evidence"
        trusted_dir = workspace / ".trusted-automation" / ".github" / "scripts"
        fakebin = root / "fakebin"
        runner_temp = root / "runner-temp"
        for directory in (evidence_dir, trusted_dir, fakebin, runner_temp):
            directory.mkdir(parents=True)
        for name in TRUSTED_HELPERS:
            shutil.copy2(SCRIPTS_DIR / name, trusted_dir / name)
        releases_path = root / "releases.json"
        releases_path.write_text(
            json.dumps(releases, indent=2) + "\n", encoding="utf-8"
        )
        state_path = root / "crane-state.json"
        state_path.write_text(
            json.dumps(initial_state or {}, indent=2, sort_keys=True) + "\n",
            encoding="utf-8",
        )
        gh_log = root / "gh.log"
        crane_log = root / "crane.log"
        gh_path = fakebin / "gh"
        crane_path = fakebin / "crane"
        gh_path.write_text(GH_STUB, encoding="utf-8")
        crane_path.write_text(CRANE_STUB, encoding="utf-8")
        gh_path.chmod(0o755)
        crane_path.chmod(0o755)
        evidence_tag = evidence_release or release_tag
        evidence_commit = evidence_sha or SHA
        digests = evidence_digests or IMAGE_DIGESTS
        for component in ("api", "migrate", "converter"):
            helper.write_evidence(
                component=component,
                image=IMAGES[component],
                digest=digests[component],
                release=evidence_tag,
                sha=evidence_commit,
                output_path=str(evidence_dir / f"evidence-{component}.json"),
            )
        alias_output = root / "alias-output.txt"
        promote_output = root / "promote-output.txt"
        alias_output.write_text("", encoding="utf-8")
        promote_output.write_text("", encoding="utf-8")
        environment = {
            "PATH": f"{fakebin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "GITHUB_REPOSITORY": REPOSITORY,
            "GH_TOKEN": "offline-test-token",
            "PYTHONDONTWRITEBYTECODE": "1",
            "IMAGE_BASE": IMAGE_BASE,
            "RELEASE_TAG": release_tag,
            "CHANNEL": channel,
            "COMMIT_SHA": SHA,
            "SHORT_SHA": SHORT_SHA,
            "FAKE_GH_RELEASES": str(releases_path),
            "FAKE_GH_LOG": str(gh_log),
            "FAKE_GH_JQ": JQ_FILTER,
            "FAKE_CRANE_STATE": str(state_path),
            "FAKE_CRANE_LOG": str(crane_log),
        }
        return {
            "root": root,
            "workspace": workspace,
            "state": state_path,
            "gh_log": gh_log,
            "crane_log": crane_log,
            "alias_output": alias_output,
            "promote_output": promote_output,
            "environment": environment,
        }

    def run_alias(self, sandbox, overrides: dict[str, str] | None = None):
        environment = dict(sandbox["environment"])
        environment["GITHUB_OUTPUT"] = str(sandbox["alias_output"])
        if overrides:
            environment.update(overrides)
        return subprocess.run(
            ["/bin/bash", "-ec", self.alias_script],
            cwd=sandbox["workspace"],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def run_promote(
        self,
        sandbox,
        alias_outputs: dict[str, str],
        overrides: dict[str, str] | None = None,
        env_names: dict[str, str] | None = None,
    ):
        environment = dict(sandbox["environment"])
        environment["GITHUB_OUTPUT"] = str(sandbox["promote_output"])
        mapping = env_names or self.alias_env_mapping
        for suffix, output_key in mapping.items():
            environment[f"ALIAS_{suffix}"] = alias_outputs.get(output_key, "")
        if overrides:
            environment.update(overrides)
        return subprocess.run(
            ["/bin/bash", "-ec", self.promote_script],
            cwd=sandbox["workspace"],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def read_state(self, sandbox) -> dict[str, str]:
        return json.loads(Path(sandbox["state"]).read_text(encoding="utf-8"))

    def crane_calls(self, sandbox) -> list[list[str]]:
        path = Path(sandbox["crane_log"])
        if not path.exists():
            return []
        return [
            json.loads(line)
            for line in path.read_text(encoding="utf-8").splitlines()
            if line
        ]

    def assert_no_registry_access(self, sandbox) -> None:
        self.assertEqual(self.crane_calls(sandbox), [])

    def test_workflow_contract_maps_alias_outputs_and_promotion_flags(self):
        self.assertEqual(
            self.alias_env_mapping,
            {
                "ELIGIBLE": "eligible",
                "LATEST_ELIGIBLE": "eligible_latest",
                "MAJOR_ELIGIBLE": "eligible_major",
                "MINOR_ELIGIBLE": "eligible_minor",
            },
        )
        self.assertIn("id: alias", self.alias_step)
        self.assertIn("id: promote", self.promote_step)
        self.assertIn("GH_TOKEN: ${{ github.token }}", self.alias_step)
        self.assertIn("RELEASE_TAG: ${{ env.RELEASE_TAG }}", self.alias_step)
        self.assertIn("CHANNEL: ${{ env.CHANNEL }}", self.alias_step)
        self.assertIn(
            'gh api --paginate "repos/${GITHUB_REPOSITORY}/releases"', self.alias_script
        )
        self.assertIn(f"--jq '{JQ_FILTER}'", self.alias_script)
        self.assertIn(
            'python3 .trusted-automation/.github/scripts/docker-publish.py alias-eligibility',
            self.alias_script,
        )
        self.assertIn('--releases-file "${releases_file}"', self.alias_script)
        self.assertIn('--github-output "${GITHUB_OUTPUT}"', self.alias_script)
        for required in (
            "for value in \"${ALIAS_ELIGIBLE}\" \"${ALIAS_LATEST_ELIGIBLE}\" "
            "\"${ALIAS_MAJOR_ELIGIBLE}\" \"${ALIAS_MINOR_ELIGIBLE}\"; do",
            "echo '::error::Channel alias eligibility output is not a boolean'",
            'alias_flag="--alias-eligible"',
            'alias_flag="--no-alias-eligible"',
            'latest_flag="--alias-latest-eligible"',
            'latest_flag="--no-alias-latest-eligible"',
            'major_flag="--alias-major-eligible"',
            'major_flag="--no-alias-major-eligible"',
            'minor_flag="--alias-minor-eligible"',
            'minor_flag="--no-alias-minor-eligible"',
            "--evidence evidence/evidence-api.json evidence/evidence-migrate.json evidence/evidence-converter.json",
            "--expected-image-base \"${IMAGE_BASE}\"",
            "--release-tag \"${RELEASE_TAG}\"",
            "--channel \"${CHANNEL}\"",
            "--sha \"${COMMIT_SHA}\"",
            "--short-sha \"${SHORT_SHA}\"",
            '"${alias_flag}"',
            '"${latest_flag}"',
            '"${major_flag}"',
            '"${minor_flag}"',
            '--github-output "${GITHUB_OUTPUT}"',
        ):
            self.assertIn(required, self.promote_script)
        self.assertEqual(
            self.promote_env["RELEASE_TAG"], "${{ env.RELEASE_TAG }}"
        )
        self.assertEqual(self.promote_env["CHANNEL"], "${{ env.CHANNEL }}")
        self.assertEqual(self.promote_env["IMAGE_BASE"], "${{ env.IMAGE_BASE }}")
        self.assertEqual(self.promote_env["COMMIT_SHA"], "${{ env.COMMIT_SHA }}")
        self.assertEqual(self.promote_env["SHORT_SHA"], "${{ env.SHORT_SHA }}")
        header = self.promote_job.split("    steps:", 1)[0]
        declared = re.findall(
            r"^\s{6}([a-z_]+): \$\{\{ steps\.promote\.outputs\.([a-z_]+) \}\}$",
            header,
            re.MULTILINE,
        )
        self.assertEqual(
            dict(declared),
            {key: key for key in PROMOTE_OUTPUT_KEYS},
        )
        dispatch = extract_job_block(self.text, "dispatch")
        for env_name, key in (
            ("API_REF", "api_reference"),
            ("MIGRATE_REF", "migrate_reference"),
            ("CONVERTER_REF", "converter_reference"),
            ("RELEASE_TAG", "release_tag"),
            ("COMMIT_SHA", "sha"),
        ):
            self.assertIn(
                f"{env_name}: ${{{{ needs.promote.outputs.{key} }}}}", dispatch
            )

    def test_stable_old_release_after_newer_major_moves_only_major_and_minor(self):
        old_v2 = {
            "api": OLD_V2_API_DIGEST,
            "migrate": OLD_V2_MIGRATE_DIGEST,
            "converter": OLD_V2_CONVERTER_DIGEST,
        }
        old_v1 = {
            "api": OLD_V1_API_DIGEST,
            "migrate": OLD_V1_MIGRATE_DIGEST,
            "converter": OLD_V1_CONVERTER_DIGEST,
        }
        initial = state_for(["2.0.0", f"2.0.0-{OLD_SHORT_SHA}", "2.0", "2", "latest"], old_v2)
        initial.update(state_for(["1.2.3", f"1.2.3-{OLD_SHORT_SHA}", "1.2", "1"], old_v1))
        releases = [
            release_record("v2.0.0", 200, "2026-12-01T00:00:00Z"),
            release_record("v1.2.4", 201, "2026-12-02T00:00:00Z"),
            release_record("v9.9.9", 202, draft=True, published_at=None),
        ]
        sandbox = self.make_sandbox(
            releases=releases,
            release_tag="v1.2.4",
            channel="stable",
            initial_state=initial,
        )
        alias_result = self.run_alias(sandbox)
        self.assertEqual(
            alias_result.returncode, 0, alias_result.stderr + alias_result.stdout
        )
        self.assertEqual(
            sandbox["alias_output"].read_text(encoding="utf-8").splitlines(),
            [
                "eligible=false",
                "eligible_channel=false",
                "eligible_minor=true",
                "eligible_major=true",
                "eligible_latest=false",
            ],
        )
        alias_outputs = read_github_output(sandbox["alias_output"])
        self.assertEqual(tuple(alias_outputs), ALIAS_OUTPUT_KEYS)
        self.assertIn("aliases ['1.2', '1'] are eligible for v1.2.4", alias_result.stdout)
        self.assertIn("aliases ['latest'] will not be moved", alias_result.stdout)
        self.assertIn("newest {'latest': 'v2.0.0'}", alias_result.stdout)
        promote_result = self.run_promote(sandbox, alias_outputs)
        self.assertEqual(
            promote_result.returncode, 0, promote_result.stderr + promote_result.stdout
        )
        outputs = read_github_output(sandbox["promote_output"])
        self.assertEqual(tuple(outputs), PROMOTE_OUTPUT_KEYS)
        self.assertEqual(
            outputs["promoted"].split(","),
            [
                f"{API_IMAGE}:1.2.4",
                f"{API_IMAGE}:1.2.4-{SHORT_SHA}",
                f"{MIGRATE_IMAGE}:1.2.4",
                f"{MIGRATE_IMAGE}:1.2.4-{SHORT_SHA}",
                f"{CONVERTER_IMAGE}:1.2.4",
                f"{CONVERTER_IMAGE}:1.2.4-{SHORT_SHA}",
                f"{API_IMAGE}:1.2",
                f"{MIGRATE_IMAGE}:1.2",
                f"{CONVERTER_IMAGE}:1.2",
                f"{API_IMAGE}:1",
                f"{MIGRATE_IMAGE}:1",
                f"{CONVERTER_IMAGE}:1",
            ],
        )
        for component in ("api", "migrate", "converter"):
            self.assertEqual(
                outputs[f"{component}_reference"],
                f"{IMAGES[component]}@{IMAGE_DIGESTS[component]}",
            )
            self.assertEqual(outputs[f"{component}_digest"], IMAGE_DIGESTS[component])
        self.assertEqual(outputs["release_tag"], "v1.2.4")
        self.assertEqual(outputs["sha"], SHA)
        expected = dict(initial)
        for component, image in IMAGES.items():
            expected[f"{image}:1.2.4"] = IMAGE_DIGESTS[component]
            expected[f"{image}:1.2.4-{SHORT_SHA}"] = IMAGE_DIGESTS[component]
            expected[f"{image}:1.2"] = IMAGE_DIGESTS[component]
            expected[f"{image}:1"] = IMAGE_DIGESTS[component]
        self.assertEqual(self.read_state(sandbox), expected)
        calls = self.crane_calls(sandbox)
        self.assertFalse(
            any(call[0] == "tag" and call[2] == "latest" for call in calls)
        )

    def test_stable_independent_alias_flags_only_move_eligible_scopes(self):
        old_v2 = {
            "api": OLD_V2_API_DIGEST,
            "migrate": OLD_V2_MIGRATE_DIGEST,
            "converter": OLD_V2_CONVERTER_DIGEST,
        }
        old_v1 = {
            "api": OLD_V1_API_DIGEST,
            "migrate": OLD_V1_MIGRATE_DIGEST,
            "converter": OLD_V1_CONVERTER_DIGEST,
        }
        cases = (
            (
                "minor-only",
                [
                    release_record("v2.0.0", 300, "2026-12-01T00:00:00Z"),
                    release_record("v1.3.0", 301, "2026-12-03T00:00:00Z"),
                    release_record("v1.2.4", 302, "2026-12-02T00:00:00Z"),
                ],
                ["false", "false", "true", "false", "false"],
                ["1.2"],
            ),
            (
                "newest-release-stale-order",
                [
                    release_record("v1.2.4", 303, "2026-12-01T00:00:00Z"),
                    release_record("v1.2.3", 304, "2026-12-02T00:00:00Z"),
                ],
                ["true", "false", "true", "true", "true"],
                ["1.2", "1", "latest"],
            ),
        )
        for name, releases, expected_flags, promoted_aliases in cases:
            with self.subTest(case=name):
                initial = state_for(["2.0.0", "2", "latest"], old_v2)
                initial.update(state_for(["1.3.0", "1.2.3", "1.2", "1"], old_v1))
                sandbox = self.make_sandbox(
                    releases=releases,
                    release_tag="v1.2.4",
                    channel="stable",
                    initial_state=initial,
                )
                alias_result = self.run_alias(sandbox)
                self.assertEqual(
                    alias_result.returncode,
                    0,
                    alias_result.stderr + alias_result.stdout,
                )
                lines = sandbox["alias_output"].read_text(encoding="utf-8").splitlines()
                self.assertEqual(
                    lines,
                    [
                        f"eligible={expected_flags[0]}",
                        f"eligible_channel={expected_flags[1]}",
                        f"eligible_minor={expected_flags[2]}",
                        f"eligible_major={expected_flags[3]}",
                        f"eligible_latest={expected_flags[4]}",
                    ],
                )
                alias_outputs = read_github_output(sandbox["alias_output"])
                promote_result = self.run_promote(sandbox, alias_outputs)
                self.assertEqual(
                    promote_result.returncode,
                    0,
                    promote_result.stderr + promote_result.stdout,
                )
                expected_state = dict(initial)
                for component, image in IMAGES.items():
                    expected_state[f"{image}:1.2.4"] = IMAGE_DIGESTS[component]
                    expected_state[f"{image}:1.2.4-{SHORT_SHA}"] = IMAGE_DIGESTS[component]
                for alias in promoted_aliases:
                    for component, image in IMAGES.items():
                        expected_state[f"{image}:{alias}"] = IMAGE_DIGESTS[component]
                self.assertEqual(self.read_state(sandbox), expected_state)
                outputs = read_github_output(sandbox["promote_output"])
                self.assertEqual(
                    outputs["promoted"].split(","),
                    [
                        ref
                        for component in ("api", "migrate", "converter")
                        for ref in (
                            f"{IMAGES[component]}:1.2.4",
                            f"{IMAGES[component]}:1.2.4-{SHORT_SHA}",
                        )
                    ]
                    + [
                        f"{IMAGES[component]}:{alias}"
                        for alias in promoted_aliases
                        for component in ("api", "migrate", "converter")
                    ],
                )

    def test_prerelease_channel_alias_eligibility_and_no_numeric_aliases(self):
        old_beta = {
            "api": OLD_V1_API_DIGEST,
            "migrate": OLD_V1_MIGRATE_DIGEST,
            "converter": OLD_V1_CONVERTER_DIGEST,
        }
        old_stable = {
            "api": OLD_V2_API_DIGEST,
            "migrate": OLD_V2_MIGRATE_DIGEST,
            "converter": OLD_V2_CONVERTER_DIGEST,
        }
        cases = (
            (
                "eligible",
                [
                    release_record("v2.0.0-beta.1", 401, "2026-12-01T00:00:00Z"),
                    release_record("v2.0.0-beta.2", 402, "2026-12-02T00:00:00Z"),
                    release_record("v2.0.0", 403, "2026-12-03T00:00:00Z"),
                    release_record("v9.0.0-alpha.1", 404, "2026-12-04T00:00:00Z"),
                ],
                ["true", "true", "false", "false", "false"],
                True,
            ),
            (
                "stale-newer-published",
                [
                    release_record("v2.0.0-beta.3", 405, "2026-12-01T00:00:00Z"),
                    release_record("v2.0.0-beta.2", 406, "2026-12-02T00:00:00Z"),
                ],
                ["false", "false", "false", "false", "false"],
                False,
            ),
        )
        for name, releases, expected_flags, eligible in cases:
            with self.subTest(case=name):
                initial = state_for(["2.0.0", "2.0", "2", "latest"], old_stable)
                initial.update(
                    state_for(
                        ["2.0.0-beta.1", f"2.0.0-beta.1-{OLD_SHORT_SHA}", "beta"],
                        old_beta,
                    )
                )
                sandbox = self.make_sandbox(
                    releases=releases,
                    release_tag="v2.0.0-beta.2",
                    channel="beta",
                    initial_state=initial,
                )
                alias_result = self.run_alias(sandbox)
                self.assertEqual(
                    alias_result.returncode,
                    0,
                    alias_result.stderr + alias_result.stdout,
                )
                self.assertEqual(
                    sandbox["alias_output"].read_text(encoding="utf-8").splitlines(),
                    [
                        f"eligible={expected_flags[0]}",
                        f"eligible_channel={expected_flags[1]}",
                        f"eligible_minor={expected_flags[2]}",
                        f"eligible_major={expected_flags[3]}",
                        f"eligible_latest={expected_flags[4]}",
                    ],
                )
                alias_outputs = read_github_output(sandbox["alias_output"])
                promote_result = self.run_promote(sandbox, alias_outputs)
                self.assertEqual(
                    promote_result.returncode,
                    0,
                    promote_result.stderr + promote_result.stdout,
                )
                expected_state = dict(initial)
                for component, image in IMAGES.items():
                    expected_state[f"{image}:2.0.0-beta.2"] = IMAGE_DIGESTS[component]
                    expected_state[f"{image}:2.0.0-beta.2-{SHORT_SHA}"] = IMAGE_DIGESTS[component]
                    if eligible:
                        expected_state[f"{image}:beta"] = IMAGE_DIGESTS[component]
                self.assertEqual(self.read_state(sandbox), expected_state)
                outputs = read_github_output(sandbox["promote_output"])
                promoted = [
                    ref
                    for component in ("api", "migrate", "converter")
                    for ref in (
                        f"{IMAGES[component]}:2.0.0-beta.2",
                        f"{IMAGES[component]}:2.0.0-beta.2-{SHORT_SHA}",
                    )
                ]
                if eligible:
                    promoted.extend(
                        f"{IMAGES[component]}:beta"
                        for component in ("api", "migrate", "converter")
                    )
                self.assertEqual(outputs["promoted"].split(","), promoted)
                for alias in ("latest", "2", "2.0"):
                    self.assertEqual(
                        self.read_state(sandbox)[f"{API_IMAGE}:{alias}"],
                        OLD_V2_API_DIGEST,
                    )

    def test_gh_release_listing_failure_reports_exact_error_and_writes_no_outputs(self):
        sandbox = self.make_sandbox(
            releases=[release_record("v1.2.4", 501)],
            release_tag="v1.2.4",
            channel="stable",
        )
        result = self.run_alias(sandbox, {"FAKE_GH_FAIL": "1"})
        self.assertNotEqual(result.returncode, 0)
        expected = (
            "::error::Failed to list published GitHub releases; cannot verify whether "
            "v1.2.4 is the newest release in channel 'stable'. Channel alias will not be moved"
        )
        self.assertIn(expected, result.stdout + result.stderr)
        self.assertEqual(sandbox["alias_output"].read_text(encoding="utf-8"), "")
        self.assertEqual(
            json.loads(sandbox["gh_log"].read_text(encoding="utf-8")),
            [
                "api",
                "--paginate",
                f"repos/{REPOSITORY}/releases",
                "--jq",
                JQ_FILTER,
            ],
        )
        self.assert_no_registry_access(sandbox)

    def test_alias_eligibility_rejects_invalid_release_preconditions(self):
        cases = (
            (
                "tag-channel-mismatch",
                [release_record("v1.2.4", 601)],
                "v1.2.4",
                "beta",
                "release tag 'v1.2.4' does not match channel 'beta'",
            ),
            (
                "tag-missing-from-channel",
                [release_record("v2.0.0", 602)],
                "v1.2.4",
                "stable",
                "release tag 'v1.2.4' was not found among published stable releases",
            ),
            (
                "no-channel-releases",
                [release_record("v1.2.4-beta.1", 603)],
                "v1.2.4",
                "stable",
                "no published releases were found in channel 'stable'",
            ),
            (
                "prerelease-flag-mismatch",
                [release_record("v2.0.0-beta.2", 604, prerelease=False)],
                "v2.0.0-beta.2",
                "beta",
                "GitHub release 'v2.0.0-beta.2' prerelease flag False does not match channel 'beta'",
            ),
            (
                "duplicate-release-id",
                [
                    release_record("v1.2.4", 605),
                    release_record("v2.0.0", 605),
                ],
                "v1.2.4",
                "stable",
                "duplicate GitHub release id 605",
            ),
        )
        for name, releases, release_tag, channel, message in cases:
            with self.subTest(case=name):
                sandbox = self.make_sandbox(
                    releases=releases,
                    release_tag=release_tag,
                    channel=channel,
                )
                result = self.run_alias(sandbox)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stdout + result.stderr)
                self.assertEqual(
                    sandbox["alias_output"].read_text(encoding="utf-8"), ""
                )
                self.assert_no_registry_access(sandbox)
        sandbox = self.make_sandbox(
            releases=[release_record("v1.2.4", 606)],
            release_tag="v1.2.4",
            channel="stable",
        )
        malformed_stream = sandbox["root"] / "malformed-stream.json"
        malformed_stream.write_text("{broken", encoding="utf-8")
        result = self.run_alias(
            sandbox, {"FAKE_GH_STREAM_FILE": str(malformed_stream)}
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(
            "published release metadata is not valid JSON",
            result.stdout + result.stderr,
        )
        self.assertEqual(sandbox["alias_output"].read_text(encoding="utf-8"), "")
        self.assert_no_registry_access(sandbox)

    def test_promote_rejects_non_boolean_alias_outputs_before_registry_access(self):
        sandbox = self.make_sandbox(
            releases=[release_record("v1.2.4", 701)],
            release_tag="v1.2.4",
            channel="stable",
        )
        valid_alias_outputs = {
            "eligible": "false",
            "eligible_channel": "false",
            "eligible_minor": "true",
            "eligible_major": "true",
            "eligible_latest": "false",
        }
        for suffix in ("ELIGIBLE", "LATEST_ELIGIBLE", "MAJOR_ELIGIBLE", "MINOR_ELIGIBLE"):
            for invalid in ("", "yes", "TRUE"):
                with self.subTest(suffix=suffix, invalid=invalid):
                    result = self.run_promote(
                        sandbox,
                        valid_alias_outputs,
                        overrides={f"ALIAS_{suffix}": invalid},
                    )
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(
                        "::error::Channel alias eligibility output is not a boolean",
                        result.stdout + result.stderr,
                    )
                    self.assertEqual(
                        sandbox["promote_output"].read_text(encoding="utf-8"), ""
                    )
                    self.assert_no_registry_access(sandbox)

    def test_promote_rejects_incomplete_or_mismatched_evidence_before_registry_access(self):
        valid_alias_outputs = {
            "eligible": "false",
            "eligible_channel": "false",
            "eligible_minor": "true",
            "eligible_major": "true",
            "eligible_latest": "false",
        }
        cases = (
            (
                "release-mismatch",
                {"evidence_release": "v2.0.0"},
                "component 'api' release 'v2.0.0' does not match expected 'v1.2.4'",
            ),
            (
                "sha-mismatch",
                {"evidence_sha": "0" * 40},
                "does not match expected '8360b2b7e4178fc6b538aab5b248ed3082c169d3'",
            ),
            (
                "digest-invalid",
                {"evidence_digests": {"api": "sha256:bad", "migrate": MIGRATE_DIGEST, "converter": CONVERTER_DIGEST}},
                "digest",
            ),
        )
        for name, sandbox_options, message in cases:
            if name == "digest-invalid":
                with self.subTest(case=name):
                    sandbox = self.make_sandbox(
                        releases=[release_record("v1.2.4", 801)],
                        release_tag="v1.2.4",
                        channel="stable",
                    )
                    evidence_dir = sandbox["workspace"] / "evidence"
                    bad = json.loads(
                        (evidence_dir / "evidence-api.json").read_text(encoding="utf-8")
                    )
                    bad["digest"] = "sha256:bad"
                    (evidence_dir / "evidence-api.json").write_text(
                        json.dumps(bad) + "\n", encoding="utf-8"
                    )
                    result = self.run_promote(sandbox, valid_alias_outputs)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(message, result.stdout + result.stderr)
                    self.assertEqual(
                        sandbox["promote_output"].read_text(encoding="utf-8"), ""
                    )
                    self.assert_no_registry_access(sandbox)
                continue
            with self.subTest(case=name):
                sandbox = self.make_sandbox(
                    releases=[release_record("v1.2.4", 802)],
                    release_tag="v1.2.4",
                    channel="stable",
                    **sandbox_options,
                )
                result = self.run_promote(sandbox, valid_alias_outputs)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stdout + result.stderr)
                self.assertEqual(
                    sandbox["promote_output"].read_text(encoding="utf-8"), ""
                )
                self.assert_no_registry_access(sandbox)
        with self.subTest(case="missing-evidence"):
            sandbox = self.make_sandbox(
                releases=[release_record("v1.2.4", 803)],
                release_tag="v1.2.4",
                channel="stable",
            )
            (sandbox["workspace"] / "evidence" / "evidence-migrate.json").unlink()
            result = self.run_promote(sandbox, valid_alias_outputs)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("failed to read evidence file", result.stdout + result.stderr)
            self.assertEqual(sandbox["promote_output"].read_text(encoding="utf-8"), "")
            self.assert_no_registry_access(sandbox)

    def test_promote_fails_closed_on_immutable_pin_conflict_before_any_tag(self):
        releases = [
            release_record("v1.2.4", 901, "2026-12-01T00:00:00Z"),
            release_record("v1.2.3", 902, "2026-12-02T00:00:00Z"),
        ]
        initial = {
            f"{API_IMAGE}:1.2.4-{SHORT_SHA}": OTHER_DIGEST,
        }
        sandbox = self.make_sandbox(
            releases=releases,
            release_tag="v1.2.4",
            channel="stable",
            initial_state=initial,
        )
        alias_result = self.run_alias(sandbox)
        self.assertEqual(
            alias_result.returncode, 0, alias_result.stderr + alias_result.stdout
        )
        alias_outputs = read_github_output(sandbox["alias_output"])
        self.assertEqual(alias_outputs["eligible_latest"], "true")
        promote_result = self.run_promote(sandbox, alias_outputs)
        self.assertNotEqual(promote_result.returncode, 0)
        self.assertIn(
            f"immutable pin '1.2.4-{SHORT_SHA}' already exists on {API_IMAGE} "
            f"with digest {OTHER_DIGEST} != {API_DIGEST}",
            promote_result.stdout + promote_result.stderr,
        )
        self.assertEqual(self.read_state(sandbox), initial)
        self.assertEqual(sandbox["promote_output"].read_text(encoding="utf-8"), "")
        calls = self.crane_calls(sandbox)
        self.assertTrue(calls)
        self.assertTrue(all(call[0] == "digest" for call in calls))

    def test_promote_fails_closed_when_registry_resolution_differs_after_tag(self):
        releases = [release_record("v1.2.4", 911, "2026-12-01T00:00:00Z")]
        sandbox = self.make_sandbox(
            releases=releases,
            release_tag="v1.2.4",
            channel="stable",
        )
        alias_result = self.run_alias(sandbox)
        self.assertEqual(
            alias_result.returncode, 0, alias_result.stderr + alias_result.stdout
        )
        alias_outputs = read_github_output(sandbox["alias_output"])
        promote_result = self.run_promote(
            sandbox,
            alias_outputs,
            overrides={
                "FAKE_CRANE_WRONG_DIGEST_REFS": f"{API_IMAGE}:1.2.4",
                "FAKE_CRANE_WRONG_DIGEST": OTHER_DIGEST,
            },
        )
        self.assertNotEqual(promote_result.returncode, 0)
        self.assertIn("resolved elsewhere", promote_result.stdout + promote_result.stderr)
        self.assertIn(
            f"promotion failed on {API_IMAGE}:1.2.4",
            promote_result.stdout + promote_result.stderr,
        )
        self.assertEqual(sandbox["promote_output"].read_text(encoding="utf-8"), "")
        self.assertEqual(
            self.read_state(sandbox),
            {f"{API_IMAGE}:1.2.4": API_DIGEST},
        )

    def test_promote_fails_closed_when_registry_tag_write_is_denied(self):
        releases = [release_record("v1.2.4", 921, "2026-12-01T00:00:00Z")]
        initial = {f"{API_IMAGE}:latest": OLD_V1_API_DIGEST}
        sandbox = self.make_sandbox(
            releases=releases,
            release_tag="v1.2.4",
            channel="stable",
            initial_state=initial,
        )
        alias_result = self.run_alias(sandbox)
        self.assertEqual(
            alias_result.returncode, 0, alias_result.stderr + alias_result.stdout
        )
        alias_outputs = read_github_output(sandbox["alias_output"])
        promote_result = self.run_promote(
            sandbox,
            alias_outputs,
            overrides={"FAKE_CRANE_TAG_FAIL_REF": f"{API_IMAGE}:1.2.4"},
        )
        self.assertNotEqual(promote_result.returncode, 0)
        self.assertIn(
            "registry tag operation denied",
            promote_result.stdout + promote_result.stderr,
        )
        self.assertEqual(
            self.read_state(sandbox), initial
        )
        self.assertEqual(sandbox["promote_output"].read_text(encoding="utf-8"), "")


if __name__ == "__main__":
    unittest.main()
