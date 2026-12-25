"""Workflow contract tests for the complete-set Docker publication gate."""
import hashlib
import io
import os
import re
import shlex
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent.parent
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
REQUEST_WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish.yml"
CI_PATH = REPO_ROOT / ".github" / "workflows" / "ci.yml"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"
HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker-publish.py"
VERSION_HELPER_PATH = REPO_ROOT / ".github" / "scripts" / "docker_publish_version.py"

SHA_PIN_RE = re.compile(r"uses:\s*[^\s@]+\@[0-9a-f]{40}(?:\s|#|$)")
PUBLISHER_JOBS = ("validate", "build-scan", "promote", "dispatch", "notify")
PYTHON_ACTION = "uses: ./.trusted-automation/.github/actions/setup-python"
TRUSTED_HELPERS = (
    ".trusted-automation/.github/scripts/docker-publish.py",
    ".trusted-automation/.github/scripts/docker_publish_build.py",
    ".trusted-automation/.github/scripts/docker_publish_request.py",
    ".trusted-automation/.github/scripts/docker_publish_scan.py",
    ".trusted-automation/.github/scripts/docker_publish_version.py",
    ".trusted-automation/.github/actions/setup-python/action.yml",
    ".trusted-automation/.github/actions/setup-python/setup-python.sh",
)
BUILDX_ASSET = "buildx-v0.39.1.linux-amd64"
BUILDX_SHA256 = "903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4"
TRIVY_VERSION = "v0.69.3"
TRIVY_SHA256 = "1816b632dfe529869c740c0913e36bd1629cb7688bd5634f4a858c1d57c88b75"
BUILDKIT_IMAGE = (
    "moby/buildkit:v0.35.2@sha256:"
    "806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
)
PREFLIGHT_TOOLS = {
    "validate": (
        "bash",
        "curl",
        "gh",
        "git",
        "grep",
        "ln",
        "mkdir",
        "mktemp",
        "mv",
        "readlink",
        "rm",
        "sha256sum",
        "tar",
        "uname",
    ),
    "build-scan": (
        "bash",
        "cat",
        "chmod",
        "cp",
        "curl",
        "docker",
        "env",
        "git",
        "gzip",
        "ln",
        "mkdir",
        "mktemp",
        "mv",
        "readlink",
        "rm",
        "sha256sum",
        "tar",
        "uname",
    ),
    "promote": (
        "bash",
        "chmod",
        "cp",
        "curl",
        "docker",
        "env",
        "gh",
        "git",
        "gzip",
        "ln",
        "mkdir",
        "mktemp",
        "mv",
        "readlink",
        "rm",
        "sha256sum",
        "tar",
        "uname",
    ),
    "dispatch": ("bash", "curl", "jq", "uname"),
    "notify": ("bash", "curl", "jq", "sed", "tr", "uname"),
}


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


def extract_run_script(step: str) -> str:
    lines = step.splitlines()
    start = next(
        index
        for index, line in enumerate(lines)
        if line.strip() == "run: |"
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


class TestReleaseUnitMatrix(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.build_scan = extract_job_block(cls.text, "build-scan")
        cls.steps = extract_steps(cls.build_scan)

    def test_matrix_covers_exact_components(self):
        matrix_match = re.search(r"matrix:\s*\n\s+include:\s*\n([\s\S]*?)\n    env:", self.build_scan)
        self.assertIsNotNone(matrix_match)
        matrix_text = matrix_match.group(1)
        components = re.findall(r"- component:\s*([a-z0-9-]+)", matrix_text)
        self.assertEqual(components, ["api", "migrate", "converter"])

    def test_matrix_uses_exact_release_context_and_suffix_targets(self):
        matrix_match = re.search(r"matrix:\s*\n\s+include:\s*\n([\s\S]*?)\n    env:", self.build_scan)
        self.assertIsNotNone(matrix_match)
        matrix_text = matrix_match.group(1)
        for component in ("api", "migrate", "converter"):
            with self.subTest(component=component):
                self.assertIn(f"component: {component}", matrix_text)
                self.assertIn(f"target: {component}", matrix_text)
        self.assertIn("context: release-source", matrix_text)

    def test_build_uses_digest_only_no_tags_and_version_build_args(self):
        build_step = next((s for s in self.steps if "docker/build-push-action@" in s), None)
        self.assertIsNotNone(build_step)
        assert build_step is not None
        self.assertIn("push-by-digest=true", build_step)
        self.assertIn("type=image", build_step)
        self.assertNotIn("\n          tags:", build_step)
        self.assertNotIn("tags: |", build_step)
        self.assertIn("platforms: linux/amd64", build_step)
        self.assertIn("target: ${{ matrix.target }}", build_step)
        self.assertIn("context: ${{ matrix.context }}", build_step)
        self.assertIn("file: ${{ steps.dockerfile.outputs.file }}", build_step)
        self.assertIn("DIGITALYGO_CONTAINER_VERSION=${{ env.VERSION }}", build_step)
        self.assertIn("DIGITALYGO_CONTAINER_REVISION=${{ env.COMMIT_SHA }}", build_step)

    def test_buildx_and_buildkit_are_pinned_and_verified_before_build(self):
        provision = next(
            (s for s in self.steps if "Provision checksum-verified Docker Buildx plugin" in s.splitlines()[0]),
            None,
        )
        login = next((s for s in self.steps if "Log in to GHCR" in s.splitlines()[0]), None)
        builder = next(
            (s for s in self.steps if "Create pinned Docker Buildx builder" in s.splitlines()[0]),
            None,
        )
        verify = next(
            (s for s in self.steps if "Verify pinned Docker Buildx and BuildKit" in s), None
        )
        build = next((s for s in self.steps if "docker/build-push-action@" in s), None)
        self.assertIsNotNone(provision)
        self.assertIsNotNone(login)
        self.assertIsNotNone(builder)
        self.assertIsNotNone(verify)
        self.assertIsNotNone(build)
        assert provision is not None and login is not None and builder is not None
        assert verify is not None and build is not None
        self.assertNotIn("docker/setup-buildx-action@", self.text)
        self.assertIn("id: buildx-plugin", provision)
        self.assertIn("BUILDX_ASSET_NAME: buildx-v0.39.1.linux-amd64", self.text)
        self.assertIn(f"BUILDX_LINUX_AMD64_SHA256: {BUILDX_SHA256}", self.text)
        provision_script = extract_run_script(provision)
        for token in (
            ': "${BUILDX_VERSION:?BUILDX_VERSION is required}"',
            ': "${BUILDX_ASSET_NAME:?BUILDX_ASSET_NAME is required}"',
            ': "${BUILDX_LINUX_AMD64_SHA256:?BUILDX_LINUX_AMD64_SHA256 is required}"',
            '[[ "${BUILDX_VERSION}" == "v0.39.1" ]]',
            '[[ "${BUILDX_ASSET_NAME}" == "buildx-v0.39.1.linux-amd64" ]]',
            'https://github.com/docker/buildx/releases/download/${BUILDX_VERSION}/${BUILDX_ASSET_NAME}',
            'scratch="$(mktemp -d "${runner_temp}/docker-publish-buildx.XXXXXXXX")"',
            'mkdir -p "${scratch}/config/cli-plugins" "${scratch}/tmp"',
            'docker_config="${scratch}/config"',
            'printf \'%s  %s\\n\' "${BUILDX_LINUX_AMD64_SHA256}" "${asset_path}" | sha256sum -c - >/dev/null',
            'chmod 0755 "${asset_path}"',
            'cp -- "${asset_path}" "${docker_config}/cli-plugins/docker-buildx"',
            'chmod 0755 "${docker_config}/cli-plugins/docker-buildx"',
            '[[ -f "${plugin_path}" && -x "${plugin_path}" && ! -L "${plugin_path}" ]]',
            'version_output="$(env HOME="${scratch}/tmp" DOCKER_CONFIG="${docker_config}" docker buildx version)"',
            "printf 'DOCKER_CONFIG=%s\\n' \"${docker_config}\" >> \"${GITHUB_ENV}\"",
            "printf 'docker-config=%s\\n' \"${docker_config}\" >> \"${GITHUB_OUTPUT}\"",
        ):
            self.assertIn(token, provision_script)
        checksum_index = provision_script.index("sha256sum -c -")
        self.assertLess(checksum_index, provision_script.index("chmod 0755"))
        self.assertLess(checksum_index, provision_script.index("cli-plugins/docker-buildx"))
        self.assertLess(checksum_index, provision_script.index("docker buildx version"))
        self.assertIn("DOCKER_CONFIG: ${{ steps.buildx-plugin.outputs.docker-config }}", login)
        self.assertIn("id: buildx", builder)
        self.assertIn("DOCKER_CONFIG: ${{ steps.buildx-plugin.outputs.docker-config }}", builder)
        builder_script = extract_run_script(builder)
        for token in (
            f'buildkit_image="{BUILDKIT_IMAGE}"',
            'docker buildx create \\',
            '--driver docker-container \\',
            '--driver-opt "image=${buildkit_image}" \\',
            '--platform linux/amd64 \\',
            '--use',
            "printf 'name=%s\\n' \"${builder_name}\" >> \"${GITHUB_OUTPUT}\"",
        ):
            self.assertIn(token, builder_script)
        self.assertIn("builder: ${{ steps.buildx.outputs.name }}", build)
        for token in (
            "BUILDX_BUILDER: ${{ steps.buildx.outputs.name }}",
            'buildx_version="v0.39.1"',
            'buildkit_version="v0.35.2"',
            f'buildkit_image="{BUILDKIT_IMAGE}"',
            "docker buildx version",
            "docker buildx inspect --bootstrap",
            "parse_buildx_inspect",
            "BuildKit\\ version|BuildKit",
            "option_re=",
        ):
            self.assertIn(token, verify)
        self.assertLess(self.steps.index(provision), self.steps.index(login))
        self.assertLess(self.steps.index(login), self.steps.index(builder))
        self.assertLess(self.steps.index(builder), self.steps.index(verify))
        self.assertLess(self.steps.index(verify), self.steps.index(build))

    def test_verify_digest_checks_config_version_and_revision(self):
        step = next((s for s in self.steps if "Verify pushed digest and container version" in s), None)
        self.assertIsNotNone(step)
        assert step is not None
        self.assertIn("verify-digest", step)
        self.assertIn("--expected-version", step)
        self.assertIn("--expected-revision", step)
        self.assertIn("steps.digest.outputs.reference", self.build_scan)

    def test_fail_fast_false(self):
        self.assertIn("fail-fast: false", self.build_scan)

    def test_no_reusable_build_cache_from_unprotected_input(self):
        build_step = next((s for s in self.steps if "docker/build-push-action@" in s), None)
        self.assertIsNotNone(build_step)
        assert build_step is not None
        self.assertNotIn("cache-from", build_step)
        self.assertNotIn("cache-to", build_step)
        self.assertNotIn("type=gha", self.text)
        self.assertNotIn("actions/cache", self.text)

    def test_promote_needs_full_build_scan(self):
        promote = extract_job_block(self.text, "promote")
        needs_match = re.search(r"needs:\s*\n((?:\s+-\s+[^\n]+\n)+)", promote)
        self.assertIsNotNone(needs_match)
        assert needs_match is not None
        self.assertIn("- build-scan", needs_match.group(1))
        self.assertIn("- validate", needs_match.group(1))

    def test_no_promote_if_always(self):
        promote = extract_job_block(self.text, "promote")
        header = promote.split("    steps:")[0]
        self.assertNotIn("always()", header)

    def test_required_build_scan_checks_fail_closed_without_continue_on_error(self):
        self.assertNotIn("continue-on-error", self.build_scan)
        required_names = (
            "Provision checksum-verified Docker Buildx plugin",
            "Create pinned Docker Buildx builder",
            "Verify pinned Docker Buildx and BuildKit",
            "Build and push image by digest",
            "Verify pushed digest and container version",
            "Install checksum-verified Trivy in job scratch",
            "Scan exact pushed digest for secrets in image layers and config",
            "Write evidence artifact",
            "Upload evidence artifact",
        )
        for name in required_names:
            with self.subTest(step=name):
                step = next(
                    (
                        candidate
                        for candidate in self.steps
                        if f"name: {name}" in candidate.splitlines()[0]
                    ),
                    None,
                )
                self.assertIsNotNone(step)
                assert step is not None
                self.assertNotIn("continue-on-error", step)
                self.assertNotIn("if:", step)

    def test_build_scan_positive_gate_order_preserves_last_scan_gate(self):
        ordered_names = (
            "Prepare bounded release Dockerfile",
            "Provision checksum-verified Docker Buildx plugin",
            "Create pinned Docker Buildx builder",
            "Verify pinned Docker Buildx and BuildKit",
            "Install crane",
            "Verify selected crane executable",
            "Build and push image by digest",
            "Verify pushed digest and container version",
            "Install checksum-verified Trivy in job scratch",
            "Scan exact pushed digest for secrets in image layers and config",
            "Write evidence artifact",
            "Upload evidence artifact",
            "Write status artifact",
            "Upload status artifact",
        )
        indices = []
        for name in ordered_names:
            with self.subTest(step=name):
                index = next(
                    (
                        position
                        for position, candidate in enumerate(self.steps)
                        if f"name: {name}" in candidate.splitlines()[0]
                    ),
                    None,
                )
                self.assertIsNotNone(index)
                assert index is not None
                indices.append(index)
        self.assertEqual(indices, sorted(indices))
        self.assertEqual(len(set(indices)), len(indices))
        scan_index = indices[ordered_names.index("Scan exact pushed digest for secrets in image layers and config")]
        scan = self.steps[scan_index]
        self.assertIn("--scanners secret", scan)
        self.assertIn("--image-config-scanners secret", scan)
        self.assertIn("evaluate-secret-scan", scan)
        for forbidden in (
            "vuln",
            "triage",
            "disposition",
            "--pkg-types",
            "--ignore-unfixed",
            "--severity HIGH,CRITICAL",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, scan)
        for step in self.steps:
            first_line = step.splitlines()[0]
            if "Write status artifact" in first_line or "Upload status artifact" in first_line:
                self.assertIn("if: always()", step)
            else:
                self.assertNotIn("if: always()", step)

    def test_docker_publish_job_dag_keeps_scan_gate_before_publication(self):
        jobs = re.findall(
            r"(?m)^  ([a-z0-9_-]+):$",
            self.text.split("\njobs:\n", 1)[1],
        )
        self.assertEqual(jobs, ["validate", "build-scan", "promote", "dispatch", "notify"])
        build_header = self.build_scan.split("    steps:", 1)[0]
        self.assertIn("needs: validate", build_header)
        self.assertNotIn("always()", build_header)
        promote = extract_job_block(self.text, "promote")
        promote_header = promote.split("    steps:", 1)[0]
        self.assertIn("needs:\n      - validate\n      - build-scan\n", promote_header)
        self.assertNotIn("always()", promote_header)
        dispatch = extract_job_block(self.text, "dispatch")
        dispatch_header = dispatch.split("    steps:", 1)[0]
        self.assertIn("needs: promote", dispatch_header)
        self.assertNotIn("always()", dispatch_header)
        notify = extract_job_block(self.text, "notify")
        notify_header = notify.split("    steps:", 1)[0]
        self.assertIn(
            "needs:\n      - validate\n      - build-scan\n      - promote\n      - dispatch\n",
            notify_header,
        )
        self.assertIn("if: always()", notify_header)

    def test_buildx_build_digest_evidence_and_scan_contract_links(self):
        builder = next(
            (step for step in self.steps if "Create pinned Docker Buildx builder" in step.splitlines()[0]),
            None,
        )
        build = next(
            (step for step in self.steps if "docker/build-push-action@" in step),
            None,
        )
        self.assertIsNotNone(builder)
        self.assertIsNotNone(build)
        assert builder is not None and build is not None
        self.assertNotIn("docker/setup-buildx-action@", self.text)
        self.assertIn("id: buildx", builder)
        self.assertIn(
            "uses: docker/build-push-action@53b7df96c91f9c12dcc8a07bcb9ccacbed38856a",
            build,
        )
        self.assertIn("builder: ${{ steps.buildx.outputs.name }}", build)
        for token in (
            "push-by-digest=true",
            "name-canonical=true",
            "push=true",
            "context: ${{ matrix.context }}",
            "file: ${{ steps.dockerfile.outputs.file }}",
            "target: ${{ matrix.target }}",
            "platforms: linux/amd64",
        ):
            self.assertIn(token, build)
        digest = next(
            (
                step
                for step in self.steps
                if "Verify pushed digest and container version" in step.splitlines()[0]
            ),
            None,
        )
        self.assertIsNotNone(digest)
        assert digest is not None
        self.assertIn("DIGEST: ${{ steps.build.outputs.digest }}", digest)
        self.assertIn("--expected-version", digest)
        self.assertIn("--expected-revision", digest)
        self.assertIn('echo "reference=${verified}" >> "$GITHUB_OUTPUT"', digest)
        self.assertIn('echo "digest=${DIGEST}" >> "$GITHUB_OUTPUT"', digest)
        evidence = next(
            (
                step
                for step in self.steps
                if "Write evidence artifact" in step.splitlines()[0]
            ),
            None,
        )
        self.assertIsNotNone(evidence)
        assert evidence is not None
        for token in (
            "DIGEST: ${{ steps.digest.outputs.digest }}",
            "OUTPUT: evidence-${{ matrix.component }}.json",
            "write-evidence",
            '--component "${COMPONENT}"',
            '--image "${IMAGE}"',
            '--digest "${DIGEST}"',
            '--release "${RELEASE_TAG}"',
            '--sha "${COMMIT_SHA}"',
            '--output "${OUTPUT}"',
        ):
            self.assertIn(token, evidence)
        upload = next(
            (
                step
                for step in self.steps
                if "Upload evidence artifact" in step.splitlines()[0]
            ),
            None,
        )
        self.assertIsNotNone(upload)
        assert upload is not None
        self.assertIn(
            "uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a",
            upload,
        )
        self.assertIn("name: evidence-${{ matrix.component }}", upload)
        self.assertIn("path: evidence-${{ matrix.component }}.json", upload)
        self.assertIn("if-no-files-found: error", upload)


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

    def test_trivy_version_and_checksum_pinned_in_job_scratch(self):
        self.assertIn("TRIVY_VERSION: v0.69.3", self.text)
        self.assertIn(
            "TRIVY_LINUX_AMD64_SHA256: 1816b632dfe529869c740c0913e36bd1629cb7688bd5634f4a858c1d57c88b75",
            self.text,
        )
        step = self._find_step("Install checksum-verified Trivy in job scratch")
        self.assertIn("releases/download/${TRIVY_VERSION}/trivy_${TRIVY_VERSION#v}_Linux-64bit.tar.gz", step)
        self.assertIn("sha256sum -c -", step)
        self.assertIn("mktemp -d \"$RUNNER_TEMP/docker-publish-scan.XXXXXXXX\"", step)
        self.assertIn('"Version: ${TRIVY_VERSION#v}"', step)
        self.assertNotIn("aquasecurity/trivy-action@", self.text)
        self.assertNotIn("skip-setup-trivy", self.text)

    def test_secret_scan_targets_exact_digest_and_runs_unconditionally(self):
        step = self._find_step("Scan exact pushed digest for secrets in image layers and config")
        self.assertIn("REFERENCE: ${{ steps.digest.outputs.reference }}", step)
        self.assertIn("--image-src remote", step)
        self.assertIn("--platform linux/amd64", step)
        self.assertIn("--ignorefile /dev/null", step)
        self.assertIn("--scanners secret", step)
        self.assertIn("--image-config-scanners secret", step)
        self.assertEqual(step.count("--scanners secret"), 1)
        self.assertEqual(step.count("--image-config-scanners"), 1)
        self.assertLess(step.index("--scanners secret"), step.index("--image-config-scanners secret"))
        self.assertIn("--severity UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL", step)
        self.assertEqual(step.count("--exit-code 0 --format json"), 1)
        self.assertIn("set +e", step)
        self.assertNotIn("vuln_status", step)
        self.assertIn("secret_status=$?", step)
        self.assertIn('"${REFERENCE}" >"${secret_log}" 2>&1', step)
        self.assertIn("evaluate-secret-scan", step)
        self.assertNotIn("evaluate-scans", step)
        self.assertIn("--secret-report", step)
        self.assertIn("--secret-exit \"${secret_status}\"", step)
        self.assertIn('--secret-log "${secret_log}"', step)
        self.assertLess(step.index('--secret-log "${secret_log}"'), step.index("rm -f"))
        self.assertIn('rm -f "${secret_log}" "${secret_report}"', step)
        for forbidden in (
            "vuln",
            "triage",
            "disposition",
            "--pkg-types",
            "--ignore-unfixed",
            "--severity HIGH,CRITICAL",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, step)
        self.assertNotIn("continue-on-error", step)
        self.assertNotIn("if:", step)

    def test_workflow_has_no_vulnerability_scan_or_disposition(self):
        text = self.text.lower()
        for forbidden in (
            "vuln",
            "triage",
            "disposition",
            "--pkg-types",
            "--ignore-unfixed",
            "vulnerabilities.json",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, text)

    def test_no_raw_report_or_scanner_cache_artifacts_uploaded(self):
        self.assertNotIn("skip-files", self.build_scan)
        self.assertNotIn("skip-dirs", self.build_scan)
        self.assertNotIn("ignore-policy", self.build_scan)
        self.assertNotIn(".trivyignore", self.build_scan)
        self.assertNotIn("actions/cache", self.text)
        uploads = [s for s in self.steps if "actions/upload-artifact@" in s]
        self.assertEqual(len(uploads), 2)
        for upload in uploads:
            self.assertIn("if-no-files-found: error", upload)
        self.assertNotIn("vulnerabilities.json", self.text)
        self.assertNotIn("secrets.json", "\n".join(uploads))
        self.assertNotIn("trivy", "\n".join(uploads).lower())

    def test_scanner_cache_is_job_scoped_not_persisted(self):
        self.assertIn("id: trivy", self.build_scan)
        self.assertIn("TRIVY_CACHE_DIR: ${{ steps.trivy.outputs.cache }}", self.build_scan)
        self.assertIn("--cache-dir \"${TRIVY_CACHE_DIR}\"", self.build_scan)
        self.assertNotIn(".cache/trivy", self.text)
        self.assertNotIn("cache: true", self.text.lower())


class TestTrivyProvisioningExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        steps = extract_steps(extract_job_block(cls.text, "build-scan"))
        step = next(
            step
            for step in steps
            if step.splitlines()[0] == "      - name: Install checksum-verified Trivy in job scratch"
        )
        cls.script = extract_run_script(step)

    def make_archive(self, directory: Path, payload: bytes):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo("trivy")
            info.size = len(payload)
            info.mode = 0o755
            archive.addfile(info, io.BytesIO(payload))
        content = buffer.getvalue()
        path = directory / "trivy-fixture.tar.gz"
        path.write_bytes(content)
        return path, hashlib.sha256(content).hexdigest()

    def make_harness(self, root: Path, *, archive_bytes: bytes | None = None):
        runner_temp = root / "runner-temp"
        runner_temp.mkdir()
        fakebin = root / "fakebin"
        fakebin.mkdir()
        stub = (
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "printf '%s\\n' \"$*\" >> \"${FAKE_TRIVY_LOG}\"\n"
            f"printf '%s\\n' {shlex.quote('Version: ' + TRIVY_VERSION.removeprefix('v'))}\n"
        ).encode("utf-8")
        if archive_bytes is None:
            archive_path, checksum = self.make_archive(root, stub)
        else:
            archive_path = root / "trivy-fixture.tar.gz"
            archive_path.write_bytes(archive_bytes)
            checksum = hashlib.sha256(archive_bytes).hexdigest()
        curl_log = root / "curl.log"
        tar_log = root / "tar.log"
        sha_log = root / "sha256sum.log"
        trivy_log = root / "trivy.log"
        github_output = root / "github_output"
        github_output.write_text("", encoding="utf-8")
        curl = fakebin / "curl"
        curl.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(curl_log))}\n"
            "if [[ \"${FAKE_CURL_FAIL:-}\" == \"1\" ]]; then\n"
            "  printf '%s\\n' 'UNTRUSTED-DOWNLOAD-DIAGNOSTIC' >&2\n"
            "  exit 22\n"
            "fi\n"
            "output=''\n"
            "while [[ $# -gt 0 ]]; do\n"
            "  if [[ \"$1\" == \"-o\" ]]; then output=\"$2\"; shift 2; continue; fi\n"
            "  shift\n"
            "done\n"
            "[[ -n \"${output}\" ]]\n"
            "cp \"${FAKE_CURL_SOURCE}\" \"${output}\"\n",
            encoding="utf-8",
        )
        curl.chmod(0o755)
        real_tar = shutil.which("tar") or "/usr/bin/tar"
        tar = fakebin / "tar"
        tar.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(tar_log))}\n"
            f"exec {shlex.quote(real_tar)} \"$@\"\n",
            encoding="utf-8",
        )
        tar.chmod(0o755)
        real_sha256sum = shutil.which("sha256sum") or "/usr/bin/sha256sum"
        sha256sum = fakebin / "sha256sum"
        sha256sum.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"tee -a {shlex.quote(str(sha_log))} | {shlex.quote(real_sha256sum)} \"$@\"\n",
            encoding="utf-8",
        )
        sha256sum.chmod(0o755)
        environment = {
            "PATH": f"{fakebin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "GITHUB_OUTPUT": str(github_output),
            "TRIVY_VERSION": TRIVY_VERSION,
            "TRIVY_LINUX_AMD64_SHA256": checksum,
            "FAKE_CURL_SOURCE": str(archive_path),
            "FAKE_TRIVY_LOG": str(trivy_log),
        }
        return {
            "environment": environment,
            "runner_temp": runner_temp,
            "archive": archive_path,
            "checksum": checksum,
            "curl_log": curl_log,
            "tar_log": tar_log,
            "sha_log": sha_log,
            "trivy_log": trivy_log,
            "github_output": github_output,
            "stub": stub,
        }

    def run_setup(self, environment: dict[str, str], overrides=None):
        env = dict(environment)
        if overrides:
            env.update(overrides)
        return subprocess.run(
            ["/bin/bash", "-ec", self.script],
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_pinned_trivy_setup_checks_checksum_then_extracts_stub_without_real_trivy(self):
        self.assertIn(f"TRIVY_VERSION: {TRIVY_VERSION}", self.text)
        self.assertIn(f"TRIVY_LINUX_AMD64_SHA256: {TRIVY_SHA256}", self.text)
        self.assertEqual(
            TRIVY_SHA256,
            "1816b632dfe529869c740c0913e36bd1629cb7688bd5634f4a858c1d57c88b75",
        )
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            harness = self.make_harness(root)
            result = self.run_setup(harness["environment"])
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
            curl_text = harness["curl_log"].read_text(encoding="utf-8")
            self.assertIn(
                "https://github.com/aquasecurity/trivy/releases/download/v0.69.3/trivy_0.69.3_Linux-64bit.tar.gz",
                curl_text,
            )
            sha_text = harness["sha_log"].read_text(encoding="utf-8")
            self.assertIn(harness["checksum"], sha_text)
            self.assertIn("trivy.tar.gz", sha_text)
            tar_lines = harness["tar_log"].read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(tar_lines), 1)
            self.assertIn("-xzf", tar_lines[0])
            self.assertIn("trivy", tar_lines[0])
            self.assertEqual(
                harness["trivy_log"].read_text(encoding="utf-8").splitlines(),
                ["--version"],
            )
            outputs = harness["github_output"].read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(outputs), 3)
            scratch = Path(outputs[0].split("=", 1)[1])
            self.assertEqual(scratch.parent, harness["runner_temp"])
            self.assertRegex(scratch.name, r"^docker-publish-scan\.[A-Za-z0-9]+$")
            self.assertEqual(outputs[1], f"bin={scratch}/bin")
            self.assertEqual(outputs[2], f"cache={scratch}/cache")
            extracted = scratch / "bin" / "trivy"
            self.assertTrue(extracted.is_file())
            self.assertTrue(os.access(extracted, os.X_OK))
            self.assertEqual(extracted.read_bytes(), harness["stub"])
            self.assertFalse((scratch / "trivy.tar.gz").exists())

    def test_checksum_mismatch_stops_before_extraction_or_execution(self):
        cases = ("official-hash-vs-fixture", "expected-hash-vs-tampered-archive")
        for name in cases:
            with self.subTest(case=name), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                harness = self.make_harness(root)
                checksum = (
                    TRIVY_SHA256
                    if name == "official-hash-vs-fixture"
                    else harness["checksum"]
                )
                if name == "expected-hash-vs-tampered-archive":
                    harness["archive"].write_bytes(b"tampered trivy archive")
                result = self.run_setup(
                    harness["environment"],
                    {"TRIVY_LINUX_AMD64_SHA256": checksum},
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("FAILED", result.stdout + result.stderr)
                self.assertIn(checksum, harness["sha_log"].read_text(encoding="utf-8"))
                self.assertFalse(harness["tar_log"].exists())
                self.assertFalse(harness["trivy_log"].exists())
                self.assertEqual(harness["github_output"].read_text(encoding="utf-8"), "")
                self.assertEqual(
                    list(harness["runner_temp"].glob("docker-publish-scan.*/bin/trivy")),
                    [],
                )

    def test_download_failure_names_tool_and_stage_before_extraction_or_activation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            harness = self.make_harness(root)
            result = self.run_setup(
                harness["environment"],
                {"FAKE_CURL_FAIL": "1"},
            )
            self.assertNotEqual(result.returncode, 0)
            output = result.stdout + result.stderr
            self.assertIn("::error::", output)
            self.assertIn("download stage", output)
            self.assertIn("download failed", output)
            self.assertIn("trivy", output)
            self.assertNotIn("UNTRUSTED-DOWNLOAD-DIAGNOSTIC", output)
            self.assertNotIn("https://", output)
            self.assertNotIn(str(harness["runner_temp"]), output)
            self.assertTrue(harness["curl_log"].exists())
            self.assertFalse(harness["tar_log"].exists())
            self.assertFalse(harness["trivy_log"].exists())
            self.assertEqual(harness["github_output"].read_text(encoding="utf-8"), "")
            self.assertEqual(
                list(harness["runner_temp"].glob("docker-publish-scan.*/bin/trivy")),
                [],
            )

    def test_corrupt_archive_fails_before_trivy_execution(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            harness = self.make_harness(root, archive_bytes=b"not a gzip archive")
            result = self.run_setup(harness["environment"])
            self.assertNotEqual(result.returncode, 0)
            output = result.stdout + result.stderr
            self.assertIn("::error::", output)
            self.assertIn("extraction stage", output)
            self.assertIn("extraction failed", output)
            self.assertIn("trivy", output)
            self.assertNotIn("not in gzip format", output)
            self.assertNotIn(str(harness["runner_temp"]), output)
            self.assertEqual(len(harness["tar_log"].read_text(encoding="utf-8").splitlines()), 1)
            self.assertFalse(harness["trivy_log"].exists())
            self.assertEqual(harness["github_output"].read_text(encoding="utf-8"), "")
            self.assertEqual(
                list(harness["runner_temp"].glob("docker-publish-scan.*/bin/trivy")),
                [],
            )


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
        for expected in ("build", "digest", "scan", "evidence", "evidence_upload"):
            self.assertIn(expected, ids)

    def test_status_capture_always(self):
        write_step = next((s for s in self.steps if "Write status artifact" in s), None)
        upload_step = next((s for s in self.steps if "Upload status artifact" in s), None)
        self.assertIsNotNone(write_step)
        self.assertIsNotNone(upload_step)
        assert write_step is not None and upload_step is not None
        self.assertIn("if: always()", write_step)
        self.assertIn("if: always()", upload_step)
        self.assertIn('"scan": "${{ steps.scan.outcome }}"', write_step)
        self.assertIn('"evidence_upload": "${{ steps.evidence_upload.outcome }}"', write_step)

    def test_evidence_upload_strict_and_after_scan(self):
        names = [step.splitlines()[0] for step in self.steps]
        scan_index = next(i for i, step in enumerate(self.steps) if "id: scan" in step)
        evidence_index = next(i for i, step in enumerate(self.steps) if "Write evidence artifact" in step)
        upload_index = next(i for i, step in enumerate(self.steps) if "Upload evidence artifact" in step)
        self.assertLess(scan_index, evidence_index)
        self.assertLess(evidence_index, upload_index)
        upload_step = self.steps[upload_index]
        self.assertIn("if-no-files-found: error", upload_step)
        self.assertIn("evidence-${{ matrix.component }}", upload_step)
        self.assertNotIn("always()", self.steps[evidence_index])
        self.assertNotIn("always()", upload_step)
        self.assertTrue(names)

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
        self.assertGreaterEqual(len(steps), 2)
        script = steps[-1]
        for key in ("api_reference", "migrate_reference", "converter_reference"):
            self.assertIn(key, script)
        self.assertIn('event_type: "renovate-run"', script)
        self.assertIn("exit 1", script)

    def test_dispatch_fails_when_outputs_missing(self):
        steps = extract_steps(self.dispatch)
        script = steps[-1]
        self.assertIn('if [ -z "${RELEASE_TAG}" ]', script)
        self.assertIn("API_REF", script)
        self.assertIn("MIGRATE_REF", script)
        self.assertIn("CONVERTER_REF", script)

    def test_dispatch_is_optional_when_token_missing(self):
        script = extract_steps(self.dispatch)[-1]
        self.assertIn("if [ -z \"${SWARM_REPOSITORY_DISPATCH_TOKEN}\" ]; then", script)
        self.assertIn("exit 0", script)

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

    def test_notify_starts_with_exact_emoji_and_skips_missing_webhook(self):
        last = extract_steps(self.notify)[-1]
        self.assertIn('emoji="✅"', last)
        self.assertIn('emoji="❌"', last)
        self.assertIn('text="${emoji} Docker publish ${outcome}', last)
        self.assertIn("KCHAT_WEBHOOK_URL", last)
        self.assertIn("echo \"KChat notification skipped", last)
        self.assertIn("exit 0", last)
        self.assertIn("continuing", last)


class TestBranchModelAndRelease(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.request_text = REQUEST_WORKFLOW_PATH.read_text(encoding="utf-8")
        cls.helper = HELPER_PATH.read_text(encoding="utf-8")
        cls.version_helper = VERSION_HELPER_PATH.read_text(encoding="utf-8")

    def test_canonical_branch_model_all_channels(self):
        self.assertIn('ALLOWED_CHANNELS = ("stable", "alpha", "beta", "dev")', self.version_helper)
        self.assertIn('"stable": "main"', self.version_helper)
        for channel in ("alpha", "beta", "dev"):
            self.assertIn(f'"{channel}": "{channel}"', self.version_helper)
        self.assertNotIn("ref_protected", self.text)

    def test_release_tags_are_v_prefixed_and_resolved_by_trusted_helper(self):
        validate = extract_job_block(self.text, "validate")
        self.assertIn("resolve-release", validate)
        self.assertIn("--github-output", validate)
        self.assertIn("releases/tags/${RELEASE_TAG}", validate)
        self.assertIn("verify-release", validate)
        self.assertIn("raw.startswith(\"v\")", self.version_helper)
        self.assertNotIn("branch=alpha", validate)
        self.assertNotIn("branch=main", validate)

    def test_alias_eligibility_uses_published_releases_for_all_channels(self):
        promote = extract_job_block(self.text, "promote")
        self.assertIn("repos/${GITHUB_REPOSITORY}/releases", promote)
        self.assertIn("--paginate", promote)
        for field in ("id", "tag_name", "draft", "prerelease", "published_at"):
            self.assertIn(f"{field}: .{field}", promote)
        self.assertIn("alias-eligibility", promote)
        self.assertIn("--releases-file", promote)
        for output in (
            "steps.alias.outputs.eligible_latest",
            "steps.alias.outputs.eligible_major",
            "steps.alias.outputs.eligible_minor",
        ):
            self.assertIn(output, promote)
        for flag in (
            "--alias-latest-eligible",
            "--no-alias-latest-eligible",
            "--alias-major-eligible",
            "--no-alias-major-eligible",
            "--alias-minor-eligible",
            "--no-alias-minor-eligible",
        ):
            self.assertIn(flag, promote)
        self.assertNotIn("pattern='^v[0-9]+\\.[0-9]+\\.[0-9]+-alpha", promote)
        self.assertIn("published", self.version_helper)
        self.assertIn("duplicate GitHub release id", self.version_helper)
        self.assertIn("parse_release_metadata_stream", self.helper)

    def test_release_metadata_binding_precedes_build_and_uses_peeled_tag_sha(self):
        validate = extract_job_block(self.text, "validate")
        build_scan = extract_job_block(self.text, "build-scan")
        self.assertIn("--expected-sha \"${EXPECTED_SHA}\"", validate)
        self.assertIn("EXPECTED_SHA: ${{ steps.verify.outputs.sha }}", validate)
        self.assertIn("target_commitish: .target_commitish", validate)
        self.assertIn("--expected-sha", self.helper)
        self.assertIn("verify_release_commit", self.version_helper)
        self.assertIn("LEGACY_RELEASE_COMMITS", self.version_helper)
        self.assertIn("branch-only target_commitish", self.version_helper)
        self.assertLess(
            validate.index("Verify tag and branch reachability"),
            validate.index("Verify published GitHub release for channel and original release commit"),
        )
        self.assertLess(
            validate.index("Verify published GitHub release for channel and original release commit"),
            validate.index("Require production Dockerfile"),
        )
        self.assertNotIn("verify-release", build_scan)
        self.assertNotIn("--expected-sha", build_scan)

    def test_validate_exports_published_identity_only_after_verify_release(self):
        validate = extract_job_block(self.text, "validate")
        header = validate.split("    steps:", 1)[0]
        self.assertIn("sha: ${{ steps.release_identity.outputs.sha }}", header)
        self.assertIn(
            "short_sha: ${{ steps.release_identity.outputs.short_sha }}",
            header,
        )
        self.assertNotIn("sha: ${{ steps.verify.outputs.sha }}", header)
        self.assertNotIn("short_sha: ${{ steps.verify.outputs.short_sha }}", header)
        steps = extract_steps(validate)
        verify_step = next(step for step in steps if "id: verify\n" in step)
        verify_script = extract_run_script(verify_step)
        self.assertIn('printf \'sha=%s\\n\' "${sha}" >> "$GITHUB_OUTPUT"', verify_script)
        self.assertNotIn("short_sha", verify_script)
        identity_step = next(
            step for step in steps if "id: release_identity\n" in step
        )
        self.assertIn(
            "Verify published GitHub release for channel and original release commit",
            identity_step,
        )
        self.assertIn(
            "EXPECTED_SHA: ${{ steps.verify.outputs.sha }}", identity_step
        )
        identity_script = extract_run_script(identity_step)
        verification_index = identity_script.index("verify-release")
        output_index = identity_script.index('echo "sha=${EXPECTED_SHA}"')
        self.assertLess(verification_index, output_index)
        self.assertIn(
            "echo \"short_sha=${EXPECTED_SHA:0:12}\"", identity_script
        )

    def test_stale_release_does_not_move_alias_and_manual_recovery_is_supported(self):
        self.assertIn("workflow_dispatch:", self.request_text)
        self.assertIn("inputs:", self.request_text)
        self.assertIn("description: Published release tag", self.request_text)
        self.assertIn("alias_eligibility", self.helper)
        self.assertIn("not the newest published release", self.helper)
        self.assertIn("--alias-eligible", self.helper)

    def test_trusted_automation_checkout_from_reviewed_workflow_ref(self):
        for job_name in ("validate", "build-scan", "promote"):
            with self.subTest(job=job_name):
                job = extract_job_block(self.text, job_name)
                self.assertIn("ref: ${{ github.workflow_sha }}", job)
                self.assertIn("path: .trusted-automation", job)
                self.assertIn("persist-credentials: false", job)
        self.assertNotIn("pull_request_target", self.text)
        self.assertNotIn("persist-credentials: true", self.text)
        self.assertNotIn("python3 .github/scripts/docker-publish.py", self.text)
        self.assertIn(".trusted-automation/.github/scripts/docker-publish.py", self.text)

    def test_product_checkout_is_exact_release_commit_not_input_or_workflow(self):
        validate = extract_job_block(self.text, "validate")
        build_scan = extract_job_block(self.text, "build-scan")
        self.assertIn("path: release-source", validate)
        self.assertIn("format('refs/tags/{0}', steps.resolve.outputs.tag)", validate)
        self.assertIn("path: release-source", build_scan)
        self.assertIn("ref: ${{ needs.validate.outputs.sha }}", build_scan)
        self.assertIn("git -C release-source rev-parse HEAD", build_scan)
        self.assertIn("git -C release-source status --porcelain", build_scan)
        self.assertNotIn("ref: ${{ inputs.tag }}", self.text)
        self.assertNotIn("ref: refs/tags/${{ inputs.tag }}", self.text)

    def test_product_context_is_exact_release_commit_and_compat_file_is_outside_context(self):
        build_scan = extract_job_block(self.text, "build-scan")
        self.assertIn("--source release-source/Dockerfile", build_scan)
        self.assertIn("--output \".trusted-automation/.compat/Dockerfile-${COMPONENT}\"", build_scan)
        self.assertIn("context: ${{ matrix.context }}", build_scan)
        self.assertNotIn("context: .", build_scan)
        self.assertNotIn("COPY . .", build_scan.split("docker/build-push-action@", 1)[0].split("Prepare bounded release Dockerfile", 1)[-1])

    def test_validate_checks_release_commit_event_and_channel_reachability(self):
        verify = extract_job_block(self.text, "validate")
        self.assertIn("refs/tags/${RELEASE_TAG}^{commit}", verify)
        self.assertIn('EVENT_NAME}" = "release"', verify)
        self.assertIn("refs/remotes/origin/${BRANCH}", verify)
        self.assertIn("git merge-base --is-ancestor", verify)
        self.assertIn("git status --porcelain", verify)

    def test_release_trigger_is_published_only_for_release_events(self):
        self.assertRegex(self.request_text, r"release:\s*\n\s+types:\s*\[published\]")
        self.assertNotIn("workflow_run", self.request_text)
        self.assertNotIn("\n  workflow_dispatch:", self.text)
        self.assertNotIn("\n  release:", self.text)
        self.assertNotIn("push:", extract_job_block(self.text, "validate"))
        self.assertNotIn("pull_request", self.text + self.request_text)


class TestPinningConcurrencyPermissions(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()

    def test_every_action_pinned_by_sha(self):
        for line in self.text.splitlines():
            stripped = line.strip()
            if "uses:" not in stripped:
                continue
            uses = stripped.split("uses:", 1)[1].strip()
            if uses.startswith("./"):
                self.assertEqual(uses, "./.trusted-automation/.github/actions/setup-python")
                continue
            if "docker/" in stripped or "actions/" in stripped or "aquasecurity/" in stripped:
                self.assertRegex(stripped, r"@[0-9a-f]{40}(\s|#|$)", f"unpinned action: {stripped}")

    def test_no_floating_versions(self):
        self.assertNotRegex(self.text, r"uses:\s*[^\s]+\@v\d")

    def test_public_repository_uses_github_hosted_ubuntu_24_04(self):
        labels = re.findall(r"^\s*runs-on:\s*(\S+)\s*$", self.text, re.MULTILINE)
        self.assertTrue(labels)
        self.assertEqual(set(labels), {"ubuntu-24.04"})
        self.assertNotIn("self-hosted", self.text)
        self.assertNotIn("ci-contabo", self.text)

    def test_python_setup_uses_trusted_local_action_without_cross_run_cache_and_no_go_setup(self):
        self.assertNotIn("actions/setup-python@", self.text)
        self.assertEqual(self.text.count(PYTHON_ACTION), 3)
        self.assertNotIn("RUNNER_TOOL_CACHE", self.text)
        for step in extract_steps(extract_job_block(self.text, "validate")) + extract_steps(
            extract_job_block(self.text, "build-scan")
        ) + extract_steps(extract_job_block(self.text, "promote")):
            if PYTHON_ACTION in step:
                self.assertIn("python-version: '3.13.12'", step)
                self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/", step)
                self.assertNotIn("cache:", step)
        self.assertNotIn("actions/setup-go@", self.text)
        self.assertNotIn("GOTOOLCHAIN", self.text)
        self.assertNotIn("go install", self.text)
        self.assertNotIn("GOSUMDB", self.text)
        self.assertNotIn("GONOSUMDB", self.text)

    def test_pinned_checksum_verified_crane_is_selected_before_use_in_both_jobs(self):
        self.assertIn("CRANE_VERSION: v0.22.1", self.text)
        self.assertIn(
            "CRANE_LINUX_AMD64_SHA256: 0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0",
            self.text,
        )
        for job in ("build-scan", "promote"):
            with self.subTest(job=job):
                steps = extract_steps(extract_job_block(self.text, job))
                install_index = next(
                    index for index, step in enumerate(steps) if "name: Install crane" in step
                )
                verify_index = next(
                    index
                    for index, step in enumerate(steps)
                    if "name: Verify selected crane executable" in step
                )
                self.assertEqual(verify_index, install_index + 1)
                install = steps[install_index]
                install_script = extract_run_script(install)
                for required in (
                    ': "${CRANE_VERSION:?CRANE_VERSION is required}"',
                    ': "${CRANE_LINUX_AMD64_SHA256:?CRANE_LINUX_AMD64_SHA256 is required}"',
                    'scratch="$(mktemp -d "$RUNNER_TEMP/docker-publish-crane.XXXXXXXX")"',
                    '"${RUNNER_TEMP}"/docker-publish-crane.*) ;;',
                    "https://github.com/google/go-containerregistry/releases/download/${CRANE_VERSION}/go-containerregistry_Linux_x86_64.tar.gz",
                    "sha256sum -c -",
                    'tar -xzf "${archive}" -C "${scratch}/bin" crane',
                    '[[ -f "${crane_bin}" && -x "${crane_bin}" && ! -L "${crane_bin}" ]]',
                    '"${crane_bin}" version',
                    '[[ "${version_output}" == "${CRANE_VERSION#v}" ]]',
                    'printf \'%s\\n\' "${scratch}/bin" >> "$GITHUB_PATH"',
                    'printf \'crane=%s\\n\' "${crane_bin}" >> "$GITHUB_OUTPUT"',
                ):
                    self.assertIn(required, install_script)
                self.assertIn("id: crane", install)
                verify = steps[verify_index]
                self.assertIn("CRANE_BIN: ${{ steps.crane.outputs.crane }}", verify)
                verify_script = extract_run_script(verify)
                for required in (
                    ': "${CRANE_BIN:?CRANE_BIN is required}"',
                    ': "${CRANE_VERSION:?CRANE_VERSION is required}"',
                    '"${RUNNER_TEMP}"/docker-publish-crane.*/bin/crane) ;;',
                    '[[ -f "${CRANE_BIN}" && -x "${CRANE_BIN}" && ! -L "${CRANE_BIN}" ]]',
                    'selected="$(command -v crane)"',
                    '[[ "${selected}" == "${CRANE_BIN}" ]]',
                    '"${selected}" version',
                    '[[ "${version_output}" == "${CRANE_VERSION#v}" ]]',
                ):
                    self.assertIn(required, verify_script)
                if job == "build-scan":
                    digest_index = next(
                        index for index, step in enumerate(steps) if "name: Verify pushed digest and container version" in step
                    )
                    self.assertLess(verify_index, digest_index)
                else:
                    promote_index = next(
                        index for index, step in enumerate(steps) if "name: Promote scanned images" in step
                    )
                    self.assertLess(verify_index, promote_index)

    def test_workflow_concurrency(self):
        self.assertIn("concurrency:", self.text)
        self.assertIn("group: docker-publish-${{ github.event.workflow_run.id }}", self.text)
        self.assertIn("cancel-in-progress: false", self.text)

    def test_promotion_concurrency_queues_pending_runs_and_stays_serialized(self):
        promote = extract_job_block(self.text, "promote")
        header = promote.split("    steps:", 1)[0]
        self.assertIn(
            "concurrency:\n"
            "      group: docker-publish-promote-${{ github.repository }}\n"
            "      cancel-in-progress: false\n"
            "      queue: max",
            header,
        )
        self.assertNotIn("cancel-in-progress: true", header)
        self.assertEqual(re.findall(r"^\s+queue:\s*(\S+)\s*$", header, re.MULTILINE), ["max"])

    def test_least_permissions(self):
        self.assertIn("permissions:\n  contents: read", self.text)
        for job in ("validate", "build-scan", "promote", "dispatch", "notify"):
            block = extract_job_block(self.text, job)
            header = block.split("    steps:")[0]
            self.assertIn("permissions:", header, f"job {job} missing permissions")
        build_header = extract_job_block(self.text, "build-scan").split("    steps:")[0]
        promote_header = extract_job_block(self.text, "promote").split("    steps:")[0]
        self.assertIn("actions: read", extract_job_block(self.text, "validate").split("    steps:")[0])
        self.assertIn("packages: write", build_header)
        self.assertIn("packages: write", promote_header)
        for job in ("validate", "dispatch", "notify"):
            header = extract_job_block(self.text, job).split("    steps:")[0]
            self.assertNotIn("packages: write", header)
            self.assertNotIn("contents: write", header)
        self.assertNotIn("attestations: write", self.text)
        self.assertNotIn("id-token: write", self.text)

    def test_timeouts_present(self):
        for job, timeout in (("validate", "10"), ("build-scan", "45"), ("promote", "30")):
            block = extract_job_block(self.text, job)
            header = block.split("    steps:")[0]
            self.assertIn(f"timeout-minutes: {timeout}", header)

    def test_no_host_mutation_or_unsafe_tools(self):
        self.assertNotIn("sudo ", self.text)
        self.assertNotIn("apt-get", self.text)
        self.assertNotIn("apk add", self.text)
        self.assertNotIn("/usr/local/bin", self.text)
        self.assertIn('scratch="$(mktemp -d "$RUNNER_TEMP/docker-publish-scan.XXXXXXXX")"', self.text)
        self.assertIn('scratch="$(mktemp -d "$RUNNER_TEMP/docker-publish-crane.XXXXXXXX")"', self.text)


class TestPublisherPreflightAndPython(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.jobs = {
            job: extract_steps(extract_job_block(cls.text, job))
            for job in PUBLISHER_JOBS
        }

    def test_every_publisher_job_starts_with_fail_closed_host_preflight(self):
        for job in PUBLISHER_JOBS:
            with self.subTest(job=job):
                steps = self.jobs[job]
                preflight = steps[0]
                self.assertIn("Preflight", preflight.splitlines()[0])
                self.assertIn("id: preflight", preflight)
                for expression in (
                    "github.repository",
                    "github.repository_id",
                    "github.event.repository.private",
                    "github.event.repository.visibility",
                    "github.event.repository.default_branch",
                    "github.ref",
                    "github.ref_type",
                    "github.event_name",
                    "github.workflow",
                    "github.workflow_ref",
                    "github.workflow_sha",
                    "runner.environment",
                    "runner.os",
                    "runner.arch",
                ):
                    self.assertIn(expression, preflight)
                script = extract_run_script(preflight)
                for required in (
                    '"${REPOSITORY}" == "digitalygo/fake-filesystem-for-agents"',
                    '"${REPOSITORY_ID}" == "1274268511"',
                    '"${VISIBILITY}/${REPOSITORY_PRIVATE}" == "public/false"',
                    '"${DEFAULT_BRANCH}" == "alpha"',
                    '"${REF_TYPE}" == "branch" && "${REF}" == "refs/heads/alpha"',
                    '"${EVENT_NAME}" == "workflow_run"',
                    '"${WORKFLOW_NAME}" == "Docker publish privileged"',
                    '"${WORKFLOW_REF}" == "digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish-privileged.yml@refs/heads/alpha"',
                    '"${WORKFLOW_SHA}" =~ ^[0-9a-f]{40}$',
                    '"${FAMILY}" == "github-hosted"',
                    '"${RUNNER_OS}" == "Linux" && "${RUNNER_ARCH}" == "X64"',
                    'uname -s',
                    'uname -m',
                    '"${EUID}" -ne 0',
                    'command -v "${tool}"',
                    '/etc/ssl/certs/ca-certificates.crt',
                ):
                    self.assertIn(required, script)
                self.assertNotIn("python3", script)
                self.assertIn(
                    "for tool in " + " ".join(PREFLIGHT_TOOLS[job]) + "; do",
                    script,
                )
                for index, step in enumerate(steps):
                    if any(
                        action in step
                        for action in (
                            "actions/checkout@",
                            "./.trusted-automation/.github/actions/setup-python",
                            "actions/download-artifact@",
                        )
                    ):
                        self.assertGreater(index, 0)

    def test_docker_capabilities_checked_only_by_jobs_that_use_docker(self):
        build_script = extract_run_script(self.jobs["build-scan"][0])
        for required in (
            "docker --version",
            "docker info >/dev/null",
        ):
            self.assertIn(required, build_script)
        self.assertNotIn("docker buildx", build_script)
        promote_script = extract_run_script(self.jobs["promote"][0])
        for required in ("docker --version", "docker info >/dev/null"):
            self.assertIn(required, promote_script)
        self.assertNotIn("docker buildx", promote_script)
        for job in ("validate", "dispatch", "notify"):
            script = extract_run_script(self.jobs[job][0])
            self.assertNotIn("docker --version", script)
            self.assertNotIn("docker buildx", script)
            self.assertNotIn("docker info", script)

    def test_exact_python_is_verified_immediately_after_setup(self):
        for job in ("validate", "build-scan", "promote"):
            with self.subTest(job=job):
                steps = self.jobs[job]
                setup_index = next(
                    index
                    for index, step in enumerate(steps)
                    if PYTHON_ACTION in step
                )
                setup = steps[setup_index]
                self.assertIn(PYTHON_ACTION, setup)
                self.assertGreater(
                    setup_index,
                    next(
                        index
                        for index, step in enumerate(steps)
                        if "actions/checkout@" in step and "path: .trusted-automation" in step
                    ),
                )
                self.assertIn("python-version: '3.13.12'", setup)
                self.assertIn("architecture: x64", setup)
                self.assertIn("check-latest: false", setup)
                self.assertIn("update-environment: 'true'", setup)
                self.assertIn("AGENT_TOOLSDIRECTORY: ${{ runner.temp }}/", setup)
                self.assertIn("docker-publish-", setup)
                self.assertNotIn("RUNNER_TOOL_CACHE", setup)
                verify = steps[setup_index + 1]
                self.assertIn("Verify Python 3.13.12 runtime", verify.splitlines()[0])
                self.assertIn("EXPECTED_PYTHON_ROOT: ${{ runner.temp }}/", verify)
                self.assertNotIn("RUNNER_TOOL_CACHE", verify)
                setup_root = next(
                    line for line in setup.splitlines() if "AGENT_TOOLSDIRECTORY:" in line
                ).split(":", 1)[1]
                verify_root = next(
                    line for line in verify.splitlines() if "EXPECTED_PYTHON_ROOT:" in line
                ).split(":", 1)[1]
                self.assertEqual(setup_root, verify_root)
                verify_script = extract_run_script(verify)
                self.assertNotIn("RUNNER_TOOL_CACHE", verify_script)
                self.assertIn("python3 -I -B -", verify_script)
                self.assertIn("sys.version_info[:3] == (3, 13, 12)", verify_script)
                self.assertIn("ssl.create_default_context().get_ca_certs()", verify_script)


class TestTrustedAutomationEnforcementOrder(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = load_workflow_text()
        cls.jobs = {
            job: extract_steps(extract_job_block(cls.text, job))
            for job in ("validate", "build-scan", "promote")
        }

    def test_guard_follows_trusted_checkout_and_precedes_local_action(self):
        for job, steps in self.jobs.items():
            with self.subTest(job=job):
                checkout_indices = [
                    index
                    for index, step in enumerate(steps)
                    if "actions/checkout@" in step
                    and "path: .trusted-automation" in step
                ]
                self.assertEqual(len(checkout_indices), 1)
                guard_indices = [
                    index
                    for index, step in enumerate(steps)
                    if step.splitlines()[0]
                    == "      - name: Verify trusted workflow source"
                ]
                self.assertEqual(len(guard_indices), 1)
                action_indices = [
                    index
                    for index, step in enumerate(steps)
                    if PYTHON_ACTION in step
                ]
                self.assertEqual(len(action_indices), 1)
                checkout_index = checkout_indices[0]
                guard_index = guard_indices[0]
                action_index = action_indices[0]
                self.assertEqual(guard_index, checkout_index + 1)
                self.assertLess(guard_index, action_index)
                guard = steps[guard_index]
                self.assertIn("WORKFLOW_SHA: ${{ github.workflow_sha }}", guard)
                guard_script = extract_run_script(guard)
                for required in (
                    "[[ -d .trusted-automation && ! -L .trusted-automation ]]",
                    'trusted_root="$(readlink -f .trusted-automation)"',
                    'resolved_helper="$(readlink -f "${helper}")"',
                    '"${resolved_helper}" == "${trusted_root}/"*',
                    'actual_trusted="$(git -C .trusted-automation rev-parse HEAD)"',
                    '"${actual_trusted}" == "${WORKFLOW_SHA}"',
                ):
                    self.assertIn(required, guard_script)
                for helper in TRUSTED_HELPERS:
                    self.assertIn(
                        f"[[ -f {helper} && ! -L {helper} ]]",
                        guard_script,
                    )
                    self.assertIn(helper, guard_script)

    def test_helpers_and_data_checkouts_follow_trusted_enforcement(self):
        for job, steps in self.jobs.items():
            with self.subTest(job=job):
                guard_index = next(
                    index
                    for index, step in enumerate(steps)
                    if step.splitlines()[0]
                    == "      - name: Verify trusted workflow source"
                )
                action_index = next(
                    index
                    for index, step in enumerate(steps)
                    if PYTHON_ACTION in step
                )
                for index, step in enumerate(steps):
                    if index < guard_index:
                        self.assertNotIn(PYTHON_ACTION, step)
                        self.assertNotIn("python3 ", step)
                release_indices = [
                    index
                    for index, step in enumerate(steps)
                    if "actions/checkout@" in step
                    and "path: release-source" in step
                ]
                if job in ("validate", "build-scan"):
                    self.assertEqual(len(release_indices), 1)
                    release_index = release_indices[0]
                    self.assertGreater(release_index, guard_index)
                    self.assertGreater(release_index, action_index)
                    release_step = steps[release_index]
                    self.assertIn("persist-credentials: false", release_step)
                    self.assertNotIn("ssh-key", release_step)
                    self.assertNotIn("token:", release_step)
                else:
                    self.assertEqual(release_indices, [])
                if job == "build-scan":
                    verify_product_index = next(
                        index
                        for index, step in enumerate(steps)
                        if step.splitlines()[0]
                        == "      - name: Verify product checkout matches release commit"
                    )
                    prepare_index = next(
                        index
                        for index, step in enumerate(steps)
                        if "name: Prepare bounded release Dockerfile" in step
                    )
                    self.assertGreater(verify_product_index, release_indices[0])
                    self.assertLess(verify_product_index, prepare_index)


class TestTrustedWorkflowSourceExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = load_workflow_text()
        cls.guards = {}
        for job in ("validate", "build-scan", "promote"):
            steps = extract_steps(extract_job_block(text, job))
            guard = next(
                step
                for step in steps
                if step.splitlines()[0] == "      - name: Verify trusted workflow source"
            )
            cls.guards[job] = extract_run_script(guard)

    def git(self, cwd, *args):
        result = subprocess.run(
            ["git", "-C", str(cwd), *args],
            check=True,
            text=True,
            capture_output=True,
        )
        return result.stdout.strip()

    def make_fixture(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        trusted = root / ".trusted-automation"
        trusted.mkdir()
        for helper in TRUSTED_HELPERS:
            relative = helper.removeprefix(".trusted-automation/")
            path = trusted / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(f"trusted fixture {relative}\n", encoding="utf-8")
        self.git(trusted, "init", "--quiet", "-b", "main")
        self.git(trusted, "config", "user.name", "Fixture")
        self.git(trusted, "config", "user.email", "fixture@example.invalid")
        self.git(trusted, "config", "commit.gpgsign", "false")
        self.git(trusted, "add", "--all")
        self.git(trusted, "commit", "--quiet", "-m", "trusted workflow fixture")
        head = self.git(trusted, "rev-parse", "HEAD")
        self.assertRegex(head, r"^[0-9a-f]{40}$")
        return root, trusted, head

    def run_guard(self, job, root, workflow_sha):
        environment = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(root),
            "WORKFLOW_SHA": workflow_sha,
        }
        return subprocess.run(
            ["/bin/bash", "-ec", self.guards[job]],
            cwd=root,
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_accepts_canonical_trusted_checkout_in_each_job(self):
        for job in self.guards:
            with self.subTest(job=job):
                root, _, head = self.make_fixture()
                result = self.run_guard(job, root, head)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_rejects_wrong_workflow_sha_in_each_job(self):
        for job in self.guards:
            with self.subTest(job=job):
                root, _, _ = self.make_fixture()
                result = self.run_guard(job, root, "f" * 40)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("does not match workflow commit", result.stdout + result.stderr)

    def test_rejects_missing_or_symlinked_helper_in_each_job(self):
        for job in self.guards:
            for helper in TRUSTED_HELPERS:
                for mutation in ("missing", "symlink"):
                    with self.subTest(job=job, helper=helper, mutation=mutation):
                        root, trusted, head = self.make_fixture()
                        relative = helper.removeprefix(".trusted-automation/")
                        path = trusted / relative
                        if mutation == "missing":
                            path.unlink()
                        else:
                            target = root / "outside-helper"
                            target.write_text("outside fixture\n", encoding="utf-8")
                            path.unlink()
                            path.symlink_to(target)
                        result = self.run_guard(job, root, head)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn(
                            f"requires trusted {helper}",
                            result.stdout + result.stderr,
                        )

    def test_rejects_helper_resolving_outside_trusted_checkout_in_each_job(self):
        groups = (
            ("scripts", ".github/scripts"),
            ("actions", ".github/actions/setup-python"),
        )
        for job in self.guards:
            for name, relative in groups:
                with self.subTest(job=job, group=name):
                    root, trusted, head = self.make_fixture()
                    source = trusted / relative
                    outside = root / f"outside-{name}"
                    source.rename(outside)
                    source.symlink_to(outside)
                    result = self.run_guard(job, root, head)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(
                        "resolves outside the trusted workflow checkout",
                        result.stdout + result.stderr,
                    )


class TestCheckoutGuardExecution(unittest.TestCase):
    TAG = "v1.2.3-alpha.1"
    BRANCH = "alpha"

    @classmethod
    def setUpClass(cls):
        text = load_workflow_text()
        validate_steps = extract_steps(extract_job_block(text, "validate"))
        build_steps = extract_steps(extract_job_block(text, "build-scan"))
        cls.release_guard = extract_run_script(
            next(
                step
                for step in validate_steps
                if step.splitlines()[0]
                == "      - name: Verify tag and branch reachability"
            )
        )
        cls.product_guard = extract_run_script(
            next(
                step
                for step in build_steps
                if step.splitlines()[0]
                == "      - name: Verify product checkout matches release commit"
            )
        )

    def git(self, cwd, *args):
        result = subprocess.run(
            ["git", "-C", str(cwd), *args],
            check=True,
            text=True,
            capture_output=True,
        )
        return result.stdout.strip()

    def make_repository(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        repo = root / "release-source"
        repo.mkdir()
        self.git(repo, "init", "--quiet", "-b", self.BRANCH)
        self.git(repo, "config", "user.name", "Fixture")
        self.git(repo, "config", "user.email", "fixture@example.invalid")
        self.git(repo, "config", "commit.gpgsign", "false")
        self.git(repo, "config", "tag.gpgsign", "false")
        return root, repo

    def commit_fixture(self, repo, message):
        (repo / "fixture.txt").write_text(message + "\n", encoding="utf-8")
        self.git(repo, "add", "--all")
        self.git(repo, "commit", "--quiet", "-m", message)
        return self.git(repo, "rev-parse", "HEAD")

    def make_release_fixture(
        self,
        *,
        create_tag=True,
        create_branch=True,
        advance_branch=False,
    ):
        root, repo = self.make_repository()
        sha = self.commit_fixture(repo, "release fixture")
        if create_tag:
            self.git(
                repo,
                "tag",
                "--annotate",
                self.TAG,
                "--message",
                "release fixture",
            )
        branch_tip = (
            self.commit_fixture(repo, "branch advance")
            if advance_branch
            else sha
        )
        if create_branch:
            self.git(
                repo,
                "update-ref",
                f"refs/remotes/origin/{self.BRANCH}",
                branch_tip,
            )
        if create_tag:
            self.git(repo, "checkout", "--quiet", "--detach", f"refs/tags/{self.TAG}")
        else:
            self.git(repo, "checkout", "--quiet", "--detach", sha)
        return root, sha, branch_tip

    def make_product_fixture(self):
        root, repo = self.make_repository()
        first = self.commit_fixture(repo, "product fixture")
        second = self.commit_fixture(repo, "later product fixture")
        return root, repo, first, second

    def run_release_guard(self, root, sha, *, event_name, event_sha):
        output = root / "github-output.txt"
        environment = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(root),
            "RELEASE_TAG": self.TAG,
            "BRANCH": self.BRANCH,
            "EVENT_NAME": event_name,
            "EVENT_SHA": event_sha,
            "GITHUB_OUTPUT": str(output),
        }
        result = subprocess.run(
            ["/bin/bash", "-ec", self.release_guard],
            cwd=root,
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )
        return result, output

    def run_product_guard(self, root, expected_sha):
        environment = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(root),
            "EXPECTED_SHA": expected_sha,
        }
        return subprocess.run(
            ["/bin/bash", "-ec", self.product_guard],
            cwd=root,
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def assert_guard_fails(self, result, message):
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(message, result.stdout + result.stderr)

    def test_release_guard_accepts_manual_and_release_exact_sha(self):
        cases = (
            ("workflow_dispatch", False),
            ("release", False),
            ("release", True),
        )
        for event_name, advance_branch in cases:
            with self.subTest(event_name=event_name, advance_branch=advance_branch):
                root, sha, _ = self.make_release_fixture(
                    advance_branch=advance_branch
                )
                result, output = self.run_release_guard(
                    root,
                    sha,
                    event_name=event_name,
                    event_sha=sha,
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                self.assertEqual(
                    output.read_text(encoding="utf-8"),
                    f"sha={sha}\n",
                )

    def test_release_guard_rejects_mismatched_release_event_sha(self):
        root, sha, branch_tip = self.make_release_fixture(advance_branch=True)
        result, output = self.run_release_guard(
            root,
            sha,
            event_name="release",
            event_sha=branch_tip,
        )
        self.assert_guard_fails(
            result,
            f"Release event commit {branch_tip} does not match release tag commit {sha}",
        )
        self.assertFalse(output.exists())

    def test_release_guard_rejects_missing_branch_or_tag(self):
        cases = (
            (
                "missing_tag",
                {"create_tag": False},
                f"Release tag 'refs/tags/{self.TAG}' was not found or does not resolve to a commit",
            ),
            (
                "missing_branch",
                {"create_branch": False},
                f"Release branch '{self.BRANCH}' was not found in the repository",
            ),
        )
        for name, options, message in cases:
            with self.subTest(name=name):
                root, sha, _ = self.make_release_fixture(**options)
                result, output = self.run_release_guard(
                    root,
                    sha,
                    event_name="release",
                    event_sha=sha,
                )
                self.assert_guard_fails(result, message)
                self.assertFalse(output.exists())

    def test_release_guard_rejects_disjoint_branch_and_tag(self):
        root, sha, _ = self.make_release_fixture(create_branch=False)
        repo = root / "release-source"
        self.git(repo, "checkout", "--quiet", "--orphan", "disjoint")
        self.git(repo, "rm", "-rf", "--quiet", ".")
        disjoint = self.commit_fixture(repo, "disjoint fixture")
        self.git(
            repo,
            "update-ref",
            f"refs/remotes/origin/{self.BRANCH}",
            disjoint,
        )
        self.git(repo, "checkout", "--quiet", "--detach", f"refs/tags/{self.TAG}")
        result, output = self.run_release_guard(
            root,
            sha,
            event_name="release",
            event_sha=sha,
        )
        self.assert_guard_fails(
            result,
            f"Release tag commit {sha} is not reachable from release branch '{self.BRANCH}'",
        )
        self.assertFalse(output.exists())

    def test_release_guard_rejects_wrong_checked_out_commit(self):
        root, repo = self.make_repository()
        sha = self.commit_fixture(repo, "release fixture")
        self.git(repo, "tag", "--annotate", self.TAG, "--message", "release fixture")
        later = self.commit_fixture(repo, "later fixture")
        self.git(
            repo,
            "update-ref",
            f"refs/remotes/origin/{self.BRANCH}",
            later,
        )
        result, output = self.run_release_guard(
            root,
            sha,
            event_name="release",
            event_sha=sha,
        )
        self.assert_guard_fails(
            result,
            f"Checked-out commit {later} does not match refs/tags/{self.TAG} ({sha})",
        )
        self.assertFalse(output.exists())

    def test_release_guard_rejects_dirty_worktree(self):
        root, sha, _ = self.make_release_fixture()
        repo = root / "release-source"
        (repo / "fixture.txt").write_text("dirty\n", encoding="utf-8")
        result, output = self.run_release_guard(
            root,
            sha,
            event_name="release",
            event_sha=sha,
        )
        self.assert_guard_fails(
            result,
            "Release tag checkout has unexpected local changes",
        )
        self.assertFalse(output.exists())

    def test_product_guard_accepts_exact_clean_release_commit(self):
        root, _, _, second = self.make_product_fixture()
        result = self.run_product_guard(root, second)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_product_guard_rejects_wrong_checkout(self):
        root, repo, first, second = self.make_product_fixture()
        self.git(repo, "checkout", "--quiet", "--detach", first)
        result = self.run_product_guard(root, second)
        self.assert_guard_fails(
            result,
            f"Product checkout does not resolve to the verified release commit {second}",
        )

    def test_product_guard_rejects_dirty_checkout(self):
        for name, filename, content in (
            ("modified", "fixture.txt", "dirty\n"),
            ("untracked", "untracked.txt", "untracked\n"),
        ):
            with self.subTest(name=name):
                root, _, _, second = self.make_product_fixture()
                repo = root / "release-source"
                (repo / filename).write_text(content, encoding="utf-8")
                result = self.run_product_guard(root, second)
                self.assert_guard_fails(
                    result,
                    "Product checkout has unexpected local changes",
                )


class TestPublisherPreflightExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = load_workflow_text()
        cls.scripts = {
            job: extract_run_script(extract_steps(extract_job_block(text, job))[0])
            for job in PUBLISHER_JOBS
        }

    def make_environment(self, root: Path, job: str):
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        log = root / "docker.log"
        for tool in PREFLIGHT_TOOLS[job]:
            path = bin_dir / tool
            if tool == "uname":
                content = (
                    "#!/bin/bash\n"
                    "case \"${1:-}\" in\n"
                    "  -s) printf '%s\\n' \"${FAKE_UNAME_S:-Linux}\" ;;\n"
                    "  -m) printf '%s\\n' \"${FAKE_UNAME_M:-x86_64}\" ;;\n"
                    "  *) exit 1 ;;\n"
                    "esac\n"
                )
            elif tool == "docker":
                content = (
                    "#!/bin/bash\n"
                    "set -euo pipefail\n"
                    "printf '%s\\n' \"$*\" >> \"${FAKE_DOCKER_LOG}\"\n"
                    "case \"${1:-}\" in\n"
                    "  --version) [ \"${FAKE_DOCKER_FAIL:-}\" != version ] ;;\n"
                    "  buildx) [ \"${FAKE_DOCKER_FAIL:-}\" != buildx ] ;;\n"
                    "  info) [ \"${FAKE_DOCKER_FAIL:-}\" != info ] ;;\n"
                    "  *) exit 1 ;;\n"
                    "esac\n"
                )
            else:
                content = "#!/bin/bash\nexit 0\n"
            path.write_text(content, encoding="utf-8")
            path.chmod(0o755)
        environment = {
            "PATH": str(bin_dir),
            "HOME": str(root),
            "FAKE_DOCKER_LOG": str(log),
            "FAKE_UNAME_S": "Linux",
            "FAKE_UNAME_M": "x86_64",
            "REPOSITORY": "digitalygo/fake-filesystem-for-agents",
            "REPOSITORY_ID": "1274268511",
            "VISIBILITY": "public",
            "REPOSITORY_PRIVATE": "false",
            "DEFAULT_BRANCH": "alpha",
            "REF": "refs/heads/alpha",
            "REF_TYPE": "branch",
            "EVENT_NAME": "workflow_run",
            "WORKFLOW_NAME": "Docker publish privileged",
            "WORKFLOW_REF": "digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish-privileged.yml@refs/heads/alpha",
            "WORKFLOW_SHA": "1" * 40,
            "FAMILY": "github-hosted",
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
        }
        return environment, bin_dir, log

    def run_preflight(self, job: str, environment: dict[str, str]):
        return subprocess.run(
            ["/bin/bash", "-ec", self.scripts[job]],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_valid_hosted_preflight_passes_with_exact_docker_checks(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        for job in PUBLISHER_JOBS:
            with self.subTest(job=job), tempfile.TemporaryDirectory() as directory:
                environment, _, log = self.make_environment(Path(directory), job)
                result = self.run_preflight(job, environment)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                lines = log.read_text(encoding="utf-8").splitlines() if log.exists() else []
                if job in ("build-scan", "promote"):
                    self.assertEqual(lines, ["--version", "info"])
                else:
                    self.assertEqual(lines, [])

    def test_preflight_fails_closed_on_placement_event_or_platform_mismatch(self):
        cases = (
            {"REPOSITORY": "other/repo"},
            {"REPOSITORY_ID": "1"},
            {"VISIBILITY": "private"},
            {"REPOSITORY_PRIVATE": "true"},
            {"VISIBILITY": "unknown"},
            {"DEFAULT_BRANCH": "main"},
            {"REF": "refs/heads/main"},
            {"REF_TYPE": "tag"},
            {"EVENT_NAME": "push"},
            {"EVENT_NAME": "pull_request"},
            {"EVENT_NAME": "release"},
            {"WORKFLOW_NAME": "Docker publish"},
            {"WORKFLOW_REF": "digitalygo/fake-filesystem-for-agents/.github/workflows/docker-publish-privileged.yml@refs/heads/dev"},
            {"WORKFLOW_SHA": "abc"},
            {"WORKFLOW_SHA": "A" * 40},
            {"FAMILY": "self-hosted"},
            {"RUNNER_OS": "Windows"},
            {"RUNNER_ARCH": "ARM64"},
            {"FAKE_UNAME_S": "Darwin"},
            {"FAKE_UNAME_M": "aarch64"},
        )
        for job in PUBLISHER_JOBS:
            with tempfile.TemporaryDirectory() as directory:
                environment, _, _ = self.make_environment(Path(directory), job)
                for overrides in cases:
                    with self.subTest(job=job, overrides=overrides):
                        result = self.run_preflight(job, environment | overrides)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("::error::", result.stdout + result.stderr)

    def test_preflight_requires_every_declared_host_tool(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        for job in PUBLISHER_JOBS:
            for tool in PREFLIGHT_TOOLS[job]:
                with self.subTest(job=job, tool=tool), tempfile.TemporaryDirectory() as directory:
                    environment, bin_dir, _ = self.make_environment(Path(directory), job)
                    (bin_dir / tool).unlink()
                    result = self.run_preflight(job, environment)
                    joined = result.stdout + result.stderr
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("::error::", joined)
                    if tool == "uname":
                        self.assertIn("requires a Linux X64 runner", joined)
                    else:
                        self.assertIn(f"missing host prerequisite: {tool}", joined)

    def test_docker_preflight_fails_closed_without_cli_or_daemon(self):
        if os.geteuid() == 0:
            self.skipTest("preflight requires a non-root runner user")
        cases = (
            ("build-scan", "version", "Docker CLI"),
            ("build-scan", "info", "Docker daemon access"),
            ("promote", "version", "Docker CLI"),
            ("promote", "info", "Docker daemon access"),
        )
        for job, failure, message in cases:
            with self.subTest(job=job, failure=failure), tempfile.TemporaryDirectory() as directory:
                environment, _, _ = self.make_environment(Path(directory), job)
                result = self.run_preflight(
                    job, environment | {"FAKE_DOCKER_FAIL": failure}
                )
                joined = result.stdout + result.stderr
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("::error::", joined)
                self.assertIn(message, joined)


class TestBuildxVerificationExecution(unittest.TestCase):
    BUILDER = "builder-test"
    BUILDKIT_IMAGE = (
        "moby/buildkit:v0.35.2@sha256:"
        "806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
    )
    UPSTREAM_INSPECT = (
        "Name:          builder-test\n"
        "Driver:        docker-container\n"
        "Last Activity: 2026-12-24 21:00:00 +0000 UTC\n"
        "\n"
        "Nodes:\n"
        "Name:                  builder-test0\n"
        "Endpoint:              unix:///var/run/docker.sock\n"
        'Driver Options:        env.BUILDKIT_STEP_LOG_MAX_SIZE="10485760" '
        'image="moby/buildkit:v0.35.2@sha256:'
        '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"\n'
        "Status:                running\n"
        "BuildKit daemon flags: --allow-insecure-entitlement security.insecure "
        "--allow-insecure-entitlement network.host\n"
        "BuildKit version:      v0.35.2\n"
        "Platforms:             linux/amd64\n"
    )
    LEGACY_TABS_INSPECT = (
        "Name:\tbuilder-test\n"
        "Driver:\tdocker-container\n"
        "\n"
        "Nodes:\n"
        "Name:\tbuilder-test0\n"
        'Driver Options:\timage="moby/buildkit:v0.35.2@sha256:'
        '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"\n'
        "Status:\trunning\n"
        "BuildKit:\tv0.35.2\n"
    )
    TABS_INSPECT = (
        "Name:\tbuilder-test\n"
        "Driver:\tdocker-container\n"
        "Nodes:\n"
        "Name:\tbuilder-test0\n"
        'Driver Options:\timage="moby/buildkit:v0.35.2@sha256:'
        '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"\n'
        "BuildKit version:\tv0.35.2\n"
    )

    @classmethod
    def setUpClass(cls):
        text = load_workflow_text()
        steps = extract_steps(extract_job_block(text, "build-scan"))
        step = next(s for s in steps if "Verify pinned Docker Buildx and BuildKit" in s)
        cls.script = extract_run_script(step)

    def run_verification(self, overrides=None):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        bin_dir = root / "fakebin"
        bin_dir.mkdir()
        docker = bin_dir / "docker"
        docker.write_text(
            "#!/bin/bash\n"
            "set -euo pipefail\n"
            'printf \'%s\\n\' "$*" >> "${FAKE_DOCKER_LOG}"\n'
            'if [ "$1" = "buildx" ] && [ "$2" = "version" ]; then\n'
            '  printf \'%s\\n\' "${FAKE_BUILDX_VERSION_OUTPUT:-github.com/docker/buildx v0.39.1 0123456}"\n'
            "  exit 0\n"
            "fi\n"
            'if [ "$1" = "buildx" ] && [ "$2" = "inspect" ]; then\n'
            '  if [ "${FAKE_INSPECT_FAIL:-}" = "1" ]; then\n'
            "    echo 'inspect failed' >&2\n"
            "    exit 1\n"
            "  fi\n"
            '  printf \'%s\\n\' "${FAKE_BUILDX_INSPECT_OUTPUT}"\n'
            "  exit 0\n"
            "fi\n"
            "exit 1\n",
            encoding="utf-8",
        )
        docker.chmod(0o755)
        log = root / "docker.log"
        environment = {
            "PATH": str(bin_dir),
            "HOME": str(root),
            "BUILDX_BUILDER": self.BUILDER,
            "FAKE_DOCKER_LOG": str(log),
            "FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT,
        }
        if overrides:
            environment.update(overrides)
        result = subprocess.run(
            ["/bin/bash", "-ec", self.script],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )
        lines = log.read_text(encoding="utf-8").splitlines() if log.exists() else []
        return result, lines

    def test_accepts_exact_pinned_buildx_buildkit_and_image(self):
        for fixture in (self.UPSTREAM_INSPECT, self.LEGACY_TABS_INSPECT, self.TABS_INSPECT):
            with self.subTest(fixture=fixture.splitlines()[-1]):
                result, lines = self.run_verification(
                    {"FAKE_BUILDX_INSPECT_OUTPUT": fixture}
                )
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                self.assertEqual(lines, ["buildx version", "buildx inspect --bootstrap"])

    def test_fails_closed_on_version_builder_image_or_inspect_mismatch(self):
        cases = (
            {"FAKE_BUILDX_VERSION_OUTPUT": "github.com/docker/buildx v0.39.0 0123456"},
            {"FAKE_BUILDX_VERSION_OUTPUT": "github.com/docker/buildx v0.39.10 0123456"},
            {"FAKE_BUILDX_VERSION_OUTPUT": "github.com/other/buildx v0.39.1 0123456"},
            {"FAKE_BUILDX_VERSION_OUTPUT": "github.com/docker/buildx v0.39.1 0123456 extra"},
            {"FAKE_BUILDX_VERSION_OUTPUT": "github.com/docker/buildx v0.39.1 zzz"},
            {"BUILDX_BUILDER": ""},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "Name:          builder-test\n", "Name:          other-builder\n", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "Driver:        docker-container", "Driver:        docker", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                'image="moby/buildkit:v0.35.2@sha256:'
                '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"',
                'image="moby/buildkit:v0.35.2@sha256:' + "0" * 64 + '"',
                1,
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                'image="moby/buildkit:v0.35.2@sha256:'
                '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"',
                'image=moby/buildkit:v0.35.2@sha256:'
                '806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c',
                1,
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "BuildKit version:      v0.35.2", "BuildKit version:      v0.35.1", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "BuildKit version:      v0.35.2", "Buildkit:      v0.35.2", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "BuildKit version:      v0.35.2\n", "", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT + "BuildKit:      v0.35.2\n"},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "Driver:        docker-container\n",
                "Driver:        docker-container\nError:          boom\n",
                1,
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": self.UPSTREAM_INSPECT.replace(
                "\nNodes:\n", "\nName:          builder-test\nNodes:\n", 1
            )},
            {"FAKE_BUILDX_INSPECT_OUTPUT": "Driver: docker-container\n"},
            {"FAKE_INSPECT_FAIL": "1"},
        )
        for overrides in cases:
            with self.subTest(overrides=overrides):
                result, _ = self.run_verification(overrides)
                self.assertGreater(result.returncode, 0)
                self.assertIn("::error::", result.stdout + result.stderr)

    def test_verification_uses_no_host_package_manager(self):
        for token in ("sudo", "apt-get", "apk add", "dnf install", "yum install"):
            self.assertNotIn(token, self.script)


class TestCraneInstallAndVerificationExecution(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = load_workflow_text()
        cls.install_scripts = {}
        cls.verify_scripts = {}
        for job in ("build-scan", "promote"):
            steps = extract_steps(extract_job_block(text, job))
            install = next(step for step in steps if "name: Install crane" in step)
            verify = next(
                step for step in steps if "name: Verify selected crane executable" in step
            )
            cls.install_scripts[job] = extract_run_script(install)
            cls.verify_scripts[job] = extract_run_script(verify)

    def make_crane(self, path: Path, version: str) -> None:
        path.write_text(
            "#!/bin/bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' '{version}'\n",
            encoding="utf-8",
        )
        path.chmod(0o755)

    def make_archive(self, directory: Path, version: str) -> tuple[Path, str]:
        script = (
            "#!/bin/bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' '{version}'\n"
        ).encode("utf-8")
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo("crane")
            info.size = len(script)
            info.mode = 0o755
            archive.addfile(info, io.BytesIO(script))
        content = buffer.getvalue()
        path = directory / "crane.tar.gz"
        path.write_bytes(content)
        return path, hashlib.sha256(content).hexdigest()

    def run_install(
        self,
        job: str,
        *,
        archive_version: str = "0.22.1",
        checksum_override: str | None = None,
        omit_version: bool = False,
        mktemp_outside: bool = False,
        curl_fail: bool = False,
        corrupt_archive: bool = False,
    ):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        runner_temp = root / "runner-temp"
        runner_temp.mkdir()
        fakebin = root / "fakebin"
        fakebin.mkdir()
        archive_path, checksum = self.make_archive(root, archive_version)
        if corrupt_archive:
            archive_path.write_bytes(b"not a gzip archive")
            checksum = hashlib.sha256(archive_path.read_bytes()).hexdigest()
        curl = fakebin / "curl"
        curl.write_text(
            "#!/bin/bash\n"
            "set -euo pipefail\n"
            "if [[ \"${FAKE_CURL_FAIL:-}\" == \"1\" ]]; then\n"
            "  printf '%s\\n' 'UNTRUSTED-DOWNLOAD-DIAGNOSTIC' >&2\n"
            "  exit 22\n"
            "fi\n"
            "output=''\n"
            "while [ \"$#\" -gt 0 ]; do\n"
            "  if [ \"$1\" = '-o' ]; then output=\"$2\"; shift 2; continue; fi\n"
            "  shift\n"
            "done\n"
            '[[ -n "${output}" ]]\n'
            'cp "${FAKE_CURL_SOURCE}" "${output}"\n',
            encoding="utf-8",
        )
        curl.chmod(0o755)
        if mktemp_outside:
            mktemp = fakebin / "mktemp"
            mktemp.write_text(
                "#!/bin/bash\nset -euo pipefail\nprintf '%s\\n' '/tmp/not-runner-temp'\n",
                encoding="utf-8",
            )
            mktemp.chmod(0o755)
        github_path = root / "github_path"
        github_output = root / "github_output"
        environment = {
            "PATH": f"{fakebin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "GITHUB_PATH": str(github_path),
            "GITHUB_OUTPUT": str(github_output),
            "CRANE_VERSION": "v0.22.1",
            "CRANE_LINUX_AMD64_SHA256": checksum_override or checksum,
            "FAKE_CURL_SOURCE": str(archive_path),
            "FAKE_CURL_FAIL": "1" if curl_fail else "",
        }
        if omit_version:
            environment.pop("CRANE_VERSION")
        result = subprocess.run(
            ["/bin/bash", "-ec", self.install_scripts[job]],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )
        return result, runner_temp, github_path, github_output

    def test_installs_pinned_checksum_verified_crane_in_both_jobs(self):
        for job in self.install_scripts:
            with self.subTest(job=job):
                result, runner_temp, github_path, github_output = self.run_install(job)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                path_lines = github_path.read_text(encoding="utf-8").splitlines()
                self.assertEqual(len(path_lines), 1)
                bin_dir = Path(path_lines[0])
                self.assertEqual(bin_dir.parent.parent, runner_temp)
                self.assertRegex(bin_dir.parent.name, r"^docker-publish-crane\.")
                self.assertEqual(bin_dir.name, "bin")
                crane_bin = bin_dir / "crane"
                self.assertTrue(crane_bin.is_file())
                self.assertTrue(os.access(crane_bin, os.X_OK))
                self.assertEqual(
                    subprocess.run([str(crane_bin), "version"], capture_output=True, text=True, check=False).stdout,
                    "0.22.1\n",
                )
                self.assertEqual(
                    github_output.read_text(encoding="utf-8").splitlines(),
                    [f"crane={crane_bin}"],
                )
                self.assertFalse((bin_dir.parent / "tmp" / "crane.tar.gz").exists())

    def test_download_failure_names_tool_and_stage_before_extraction_or_activation(self):
        for job in self.install_scripts:
            with self.subTest(job=job):
                result, runner_temp, github_path, github_output = self.run_install(
                    job, curl_fail=True
                )
                self.assertNotEqual(result.returncode, 0)
                output = result.stdout + result.stderr
                self.assertIn("::error::", output)
                self.assertIn("download stage", output)
                self.assertIn("download failed", output)
                self.assertIn("crane", output)
                self.assertNotIn("UNTRUSTED-DOWNLOAD-DIAGNOSTIC", output)
                self.assertNotIn("https://", output)
                self.assertNotIn(str(runner_temp), output)
                self.assertEqual(
                    github_path.read_text(encoding="utf-8")
                    if github_path.exists()
                    else "",
                    "",
                )
                self.assertEqual(
                    github_output.read_text(encoding="utf-8")
                    if github_output.exists()
                    else "",
                    "",
                )
                self.assertEqual(
                    list(runner_temp.glob("docker-publish-crane.*/bin/crane")), []
                )

    def test_extraction_failure_names_tool_and_stage_before_activation(self):
        for job in self.install_scripts:
            with self.subTest(job=job):
                result, runner_temp, github_path, github_output = self.run_install(
                    job, corrupt_archive=True
                )
                self.assertNotEqual(result.returncode, 0)
                output = result.stdout + result.stderr
                self.assertIn("::error::", output)
                self.assertIn("extraction stage", output)
                self.assertIn("extraction failed", output)
                self.assertIn("crane", output)
                self.assertNotIn("not in gzip format", output)
                self.assertNotIn(str(runner_temp), output)
                self.assertEqual(
                    github_path.read_text(encoding="utf-8")
                    if github_path.exists()
                    else "",
                    "",
                )
                self.assertEqual(
                    github_output.read_text(encoding="utf-8")
                    if github_output.exists()
                    else "",
                    "",
                )
                self.assertEqual(
                    list(runner_temp.glob("docker-publish-crane.*/bin/crane")), []
                )

    def test_rejects_checksum_or_version_mismatch(self):
        cases = (
            {"checksum_override": "0" * 64},
            {"archive_version": "0.21.0"},
            {"omit_version": True},
            {"mktemp_outside": True},
        )
        for job in self.install_scripts:
            for overrides in cases:
                with self.subTest(job=job, overrides=overrides):
                    result, _, _, _ = self.run_install(job, **overrides)
                    self.assertNotEqual(result.returncode, 0)
                    output = result.stdout + result.stderr
                    if overrides.get("mktemp_outside"):
                        self.assertIn("not job-scoped under RUNNER_TEMP", output)
                    if overrides.get("omit_version"):
                        self.assertIn("CRANE_VERSION is required", output)
                    if overrides.get("archive_version"):
                        self.assertIn("does not match pinned 0.22.1", output)

    def run_verify(
        self,
        job: str,
        *,
        version: str = "0.22.1",
        path_kind: str = "verified",
        symlink: bool = False,
        missing_bin: bool = False,
    ):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        runner_temp = root / "runner-temp"
        runner_temp.mkdir()
        bin_dir = runner_temp / "docker-publish-crane.ABC123" / "bin"
        bin_dir.mkdir(parents=True)
        crane_bin = bin_dir / "crane"
        self.make_crane(crane_bin, version)
        if symlink:
            target = root / "crane-target"
            self.make_crane(target, version)
            crane_bin.unlink()
            crane_bin.symlink_to(target)
        if missing_bin:
            crane_bin.unlink(missing_ok=True)
        selected_path = bin_dir
        selected_bin = crane_bin
        if path_kind == "host":
            host_bin = root / "host-bin"
            host_bin.mkdir()
            self.make_crane(host_bin / "crane", "0.22.1")
            selected_path = host_bin
            selected_bin = host_bin / "crane"
        elif path_kind == "outside":
            outside = root / "outside" / "bin"
            outside.mkdir(parents=True)
            self.make_crane(outside / "crane", "0.22.1")
            selected_path = outside
            selected_bin = outside / "crane"
        environment = {
            "PATH": f"{selected_path}:{bin_dir}:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "CRANE_BIN": str(selected_bin),
            "CRANE_VERSION": "v0.22.1",
        }
        return subprocess.run(
            ["/bin/bash", "-ec", self.verify_scripts[job]],
            env=environment,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_verifies_selected_crane_path_and_version_in_both_jobs(self):
        for job in self.verify_scripts:
            with self.subTest(job=job):
                result = self.run_verify(job)
                self.assertEqual(result.returncode, 0, result.stderr + result.stdout)

    def test_rejects_host_shadowed_missing_wrong_or_outside_crane(self):
        cases = (
            {"path_kind": "host"},
            {"path_kind": "outside"},
            {"symlink": True},
            {"missing_bin": True},
            {"version": "0.21.0"},
            {"version": "v0.22.1"},
        )
        for job in self.verify_scripts:
            for overrides in cases:
                with self.subTest(job=job, overrides=overrides):
                    result = self.run_verify(job, **overrides)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("::error::", result.stdout + result.stderr)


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

    def test_ci_branches_cover_canonical_release_branches(self):
        match = re.search(r"on:\s*\n\s+push:\s*\n\s+branches:\s*\[([^\]]+)\]", self.text)
        if match is not None:
            branches = {branch.strip() for branch in match.group(1).split(",")}
        else:
            match = re.search(
                r"on:\s*\n\s+push:\s*\n\s+branches:\s*\n((?:\s+-\s+[^\n]+\n)+)",
                self.text,
            )
            self.assertIsNotNone(match)
            assert match is not None
            branches = {
                line.strip()[2:].strip()
                for line in match.group(1).splitlines()
                if line.strip().startswith("- ")
            }
        self.assertEqual(branches, {"dev", "alpha", "beta", "main"})


if __name__ == "__main__":
    unittest.main()
