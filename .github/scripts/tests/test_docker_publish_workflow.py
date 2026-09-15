"""Workflow contract tests for the complete-set Docker publication gate."""
import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish.yml"
CI_PATH = REPO_ROOT / ".github" / "workflows" / "ci.yml"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"
HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker-publish.py"

SHA_PIN_RE = re.compile(r"uses:\s*[^\s@]+\@[0-9a-f]{40}(?:\s|#|$)")


def load_workflow_text() -> str:
    return WORKFLOW_PATH.read_text(encoding="utf-8")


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


class TestReleaseUnitMatrix(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.build_scan = extract_job_block(cls.text, "build-scan")

    def test_matrix_covers_exact_components(self):
        matrix_match = re.search(r"matrix:\s*\n\s+include:\s*\n([\s\S]*?)\n    env:", self.build_scan)
        self.assertIsNotNone(matrix_match)
        matrix_text = matrix_match.group(1)
        components = re.findall(r"- component:\s*([a-z0-9-]+)", matrix_text)
        self.assertEqual(components, ["api", "migrate", "converter"])

    def test_matrix_uses_root_context_and_single_dockerfile_targets(self):
        matrix_match = re.search(r"matrix:\s*\n\s+include:\s*\n([\s\S]*?)\n    env:", self.build_scan)
        self.assertIsNotNone(matrix_match)
        matrix_text = matrix_match.group(1)
        for component in ("api", "migrate", "converter"):
            with self.subTest(component=component):
                self.assertIn(f"component: {component}", matrix_text)
        self.assertIn("context: .", matrix_text)
        self.assertIn("file: ./Dockerfile", matrix_text)
        self.assertIn("target: api", matrix_text)
        self.assertIn("target: migrate", matrix_text)
        self.assertIn("target: converter", matrix_text)

    def test_build_uses_digest_only_no_tags(self):
        steps = extract_steps(self.build_scan)
        build_step = next((s for s in steps if "docker/build-push-action@" in s), None)
        self.assertIsNotNone(build_step)
        self.assertIn("push-by-digest=true", build_step)
        self.assertIn("type=image", build_step)
        self.assertNotIn("\n          tags:", build_step)
        self.assertNotIn("tags: |", build_step)
        self.assertIn("platforms: linux/amd64", build_step)
        self.assertIn("target: ${{ matrix.target }}", build_step)
        self.assertIn("context: ${{ matrix.context }}", build_step)

    def test_fail_fast_false(self):
        self.assertIn("fail-fast: false", self.build_scan)

    def test_promote_needs_full_build_scan(self):
        promote = extract_job_block(self.text, "promote")
        needs_match = re.search(r"needs:\s*\n((?:\s+-\s+[^\n]+\n)+)", promote)
        self.assertIsNotNone(needs_match)
        self.assertIn("- build-scan", needs_match.group(1))
        self.assertIn("- validate", needs_match.group(1))

    def test_no_promote_if_always(self):
        promote = extract_job_block(self.text, "promote")
        header = promote.split("    steps:")[0]
        self.assertNotIn("always()", header)


class TestScanPolicy(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.build_scan = extract_job_block(cls.text, "build-scan")
        cls.steps = extract_steps(cls.build_scan)

    def _find_step(self, fragment: str) -> str:
        for step in self.steps:
            if fragment in step:
                return step
        raise AssertionError(f"step containing {fragment!r} not found")

    def test_trivy_version_pinned(self):
        self.assertIn("version: v0.69.3", self.build_scan)

    def test_vuln_scan_exact_policy(self):
        vuln_step = self._find_step("Scan vulnerabilities")
        self.assertIn("scanners: vuln", vuln_step)
        self.assertIn("vuln-type: os,library", vuln_step)
        self.assertIn("severity: HIGH,CRITICAL", vuln_step)
        self.assertIn("ignore-unfixed: true", vuln_step)
        self.assertIn("exit-code: '1'", vuln_step)
        self.assertIn("scan-type: image", vuln_step)

    def test_secret_scan_all_severities(self):
        secret_step = self._find_step("Scan secrets")
        self.assertIn("scanners: secret", secret_step)
        self.assertIn("severity: UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL", secret_step)
        self.assertIn("exit-code: '1'", secret_step)
        self.assertIn("scan-type: image", secret_step)

    def test_no_ignore_rules_or_continue_on_error(self):
        self.assertNotIn("skip-files", self.build_scan)
        self.assertNotIn("skip-dirs", self.build_scan)
        self.assertNotIn("ignore-policy", self.build_scan)
        self.assertNotIn(".trivyignore", self.build_scan)
        for step in self.steps:
            if "trivy-action@" in step or "build-push-action@" in step or "verify" in step.lower():
                self.assertNotIn("continue-on-error", step)


class TestStatusEvidenceBehavior(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.build_scan = extract_job_block(cls.text, "build-scan")
        cls.steps = extract_steps(cls.build_scan)

    def test_status_step_ids_present(self):
        ids: set[str] = set()
        for step in self.steps:
            match = re.search(r"id:\s*([a-zA-Z0-9_-]+)", step)
            if match:
                ids.add(match.group(1))
        for expected in ("build", "digest", "vuln", "secret", "evidence", "evidence_upload"):
            self.assertIn(expected, ids)

    def test_status_capture_always(self):
        write_step = next((s for s in self.steps if "Write status artifact" in s), None)
        upload_step = next((s for s in self.steps if "Upload status artifact" in s), None)
        self.assertIsNotNone(write_step)
        self.assertIsNotNone(upload_step)
        assert write_step is not None and upload_step is not None
        self.assertIn("if: always()", write_step)
        self.assertIn("if: always()", upload_step)
        self.assertIn('"evidence_upload": "${{ steps.evidence_upload.outcome }}"', write_step)

    def test_evidence_upload_strict(self):
        upload_step = next((s for s in self.steps if "Upload evidence artifact" in s), None)
        self.assertIsNotNone(upload_step)
        assert upload_step is not None
        self.assertIn("if-no-files-found: error", upload_step)
        self.assertIn("evidence-${{ matrix.component }}", upload_step)

    def test_promote_downloads_exact_evidence(self):
        promote = extract_job_block(self.text, "promote")
        steps = extract_steps(promote)
        names = []
        for step in steps:
            if "actions/download-artifact@" in step:
                match = re.search(r"\n\s+name:\s*([^\s\n]+)", step)
                if match:
                    names.append(match.group(1))
        self.assertEqual(names, ["evidence-api", "evidence-migrate", "evidence-converter"])
        self.assertIn(
            "--evidence evidence/evidence-api.json evidence/evidence-migrate.json evidence/evidence-converter.json",
            promote,
        )

    def test_promote_declares_all_outputs(self):
        promote = extract_job_block(self.text, "promote")
        header = promote.split("    steps:")[0]
        for output in (
            "api_reference:",
            "migrate_reference:",
            "converter_reference:",
            "api_digest:",
            "migrate_digest:",
            "converter_digest:",
        ):
            self.assertIn(output, header)


class TestDispatchNotify(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.dispatch = extract_job_block(cls.text, "dispatch")
        cls.notify = extract_job_block(cls.text, "notify")

    def test_dispatch_needs_promote_only(self):
        self.assertIn("needs: promote", self.dispatch)

    def test_dispatch_sources_from_promote_without_fallback(self):
        self.assertIn("${{ needs.promote.outputs.api_reference }}", self.dispatch)
        self.assertIn("${{ needs.promote.outputs.migrate_reference }}", self.dispatch)
        self.assertIn("${{ needs.promote.outputs.converter_reference }}", self.dispatch)
        self.assertIn("${{ needs.promote.outputs.release_tag }}", self.dispatch)
        self.assertIn("${{ needs.promote.outputs.sha }}", self.dispatch)
        env_match = re.search(r"env:\s*\n((?:\s+[A-Z0-9_]+:\s*[^\n]+\n)+)", self.dispatch)
        self.assertIsNotNone(env_match)
        assert env_match is not None
        self.assertNotIn("||", env_match.group(1))

    def test_dispatch_payload_carries_all_three_references(self):
        steps = extract_steps(self.dispatch)
        self.assertEqual(len(steps), 1)
        script = steps[0]
        for key in ("api_reference", "migrate_reference", "converter_reference"):
            self.assertIn(key, script)
        self.assertIn('event_type: "renovate-run"', script)
        self.assertIn("exit 1", script)

    def test_dispatch_fails_when_outputs_missing(self):
        steps = extract_steps(self.dispatch)
        script = steps[0]
        self.assertIn('if [ -z "${RELEASE_TAG}" ]', script)
        self.assertIn("API_REF", script)
        self.assertIn("MIGRATE_REF", script)
        self.assertIn("CONVERTER_REF", script)

    def test_notify_always_and_summarizes_all_three(self):
        header = self.notify.split("    steps:")[0]
        self.assertIn("if: always()", header)
        steps = extract_steps(self.notify)
        names = []
        for step in steps:
            if "actions/download-artifact@" in step:
                self.assertIn("continue-on-error: true", step)
                match = re.search(r"\n\s+name:\s*([^\s\n]+)", step)
                if match:
                    names.append(match.group(1))
        self.assertEqual(names, ["status-api", "status-migrate", "status-converter"])
        last = steps[-1]
        self.assertIn("for component in api migrate converter", last)
        self.assertIn("api) component_ref=", last)
        self.assertIn("migrate) component_ref=", last)
        self.assertIn("converter) component_ref=", last)


class TestBranchModelAndRelease(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.helper = HELPER_PATH.read_text(encoding="utf-8")

    def test_no_beta_or_dev_branches(self):
        validate = extract_job_block(self.text, "validate")
        self.assertIn("branch=alpha", validate)
        self.assertIn("branch=main", validate)
        self.assertNotIn("branch=beta", validate)
        self.assertNotIn("branch=dev", validate)
        self.assertNotIn("-beta", validate)
        self.assertNotIn("-dev", validate)

    def test_helper_channels_alpha_only(self):
        self.assertIn('"stable", "alpha"', self.helper)
        self.assertNotIn('"beta"', self.helper)
        self.assertIn("(alpha)", self.helper)

    def test_alias_eligibility_uses_gh_releases(self):
        promote = extract_job_block(self.text, "promote")
        self.assertIn("repos/${GITHUB_REPOSITORY}/releases", promote)
        self.assertIn("eligible=true", promote)
        self.assertIn("eligible=false", promote)

    def test_stable_aliases_and_alpha_alias(self):
        self.assertIn('"latest"', self.helper)
        self.assertIn('"alpha"', self.helper)


class TestPinningConcurrencyPermissions(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()

    def test_every_action_pinned_by_sha(self):
        for line in self.text.splitlines():
            stripped = line.strip()
            if stripped.startswith("- uses:") or "uses:" in stripped:
                if "docker/" in stripped or "actions/" in stripped or "aquasecurity/" in stripped:
                    self.assertRegex(stripped, r"@[0-9a-f]{40}(\s|#|$)", f"unpinned action: {stripped}")

    def test_no_floating_versions(self):
        self.assertNotRegex(self.text, r"uses:\s*[^\s]+\@v\d")

    def test_workflow_concurrency(self):
        self.assertIn("concurrency:", self.text)
        self.assertIn("group: docker-publish-", self.text)
        self.assertIn("cancel-in-progress: false", self.text)

    def test_least_permissions(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        for job in ("validate", "build-scan", "promote", "dispatch", "notify"):
            block = extract_job_block(self.text, job)
            header = block.split("    steps:")[0]
            self.assertIn("permissions:", header, f"job {job} missing permissions")

    def test_timeouts_present(self):
        for job, timeout in (("validate", "10"), ("build-scan", "45"), ("promote", "30")):
            block = extract_job_block(self.text, job)
            header = block.split("    steps:")[0]
            self.assertIn(f"timeout-minutes: {timeout}", header)


class TestDockerfileAlpineRefresh(unittest.TestCase):
    def test_runtime_stages_upgrade_before_install(self):
        text = DOCKERFILE_PATH.read_text(encoding="utf-8")
        stages = re.split(r"^FROM\s+", text, flags=re.MULTILINE)[1:]
        runtime_stages = [s for s in stages if re.match(r"alpine:", s)]
        self.assertEqual(len(runtime_stages), 3)
        for stage in runtime_stages:
            self.assertIn("apk upgrade --no-cache", stage)
            upgrade_pos = stage.index("apk upgrade --no-cache")
            install_pos = stage.index("apk add --no-cache")
            self.assertLess(upgrade_pos, install_pos)

    def test_base_digests_still_pinned(self):
        text = DOCKERFILE_PATH.read_text(encoding="utf-8")
        alpine_refs = re.findall(r"alpine:3\.22@sha256:[0-9a-f]{64}", text)
        self.assertEqual(len(alpine_refs), 3)


class TestCiContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = CI_PATH.read_text(encoding="utf-8")

    def test_python_suite_invoked(self):
        self.assertIn(".github/scripts/tests", self.text)
        self.assertIn("python3 -m unittest", self.text)

    def test_python_compile_gate(self):
        self.assertIn("py_compile", self.text)
        self.assertIn(".github/scripts/docker-publish.py", self.text)

    def test_builds_all_three_targets(self):
        self.assertIn("--target api", self.text)
        self.assertIn("--target migrate", self.text)
        self.assertIn("--target converter", self.text)

    def test_ci_branches_alpha_main_only(self):
        self.assertIn("main", self.text)
        self.assertIn("alpha", self.text)
        self.assertNotIn("beta", self.text)


if __name__ == "__main__":
    unittest.main()
