"""Historical Dockerfile recovery, trusted automation, and workflow trust-boundary tests."""
from __future__ import annotations

import contextlib
import importlib.util
import io
import os
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS_DIR = Path(__file__).resolve().parent.parent
REPO_ROOT = SCRIPTS_DIR.parent.parent
HELPER_PATH = SCRIPTS_DIR / "docker-publish.py"
BUILD_PATH = SCRIPTS_DIR / "docker_publish_build.py"
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
REQUEST_WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish.yml"
DOCKERFILE_PATH = REPO_ROOT / "Dockerfile"


def load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


helper = load_module("docker_publish_recovery_helper", HELPER_PATH)
build = load_module("docker_publish_build_under_test", BUILD_PATH)

LEGACY_DOCKERFILE = """# syntax=docker/dockerfile:1
# Go 1.26.9 multi-stage build. Produces separate api, migrate, and converter binaries. Default build target: api (last stage).

FROM golang:1.26.9-alpine3.24@sha256:3082400e369fa24d5fc60bca20edab3f6d604e0c5a690ec66b295eff4dd87ade AS builder
WORKDIR /build
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o api ./cmd/api
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o migrate ./cmd/migrate
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o converter ./cmd/converter

# migrate target
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS migrate
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
COPY --from=builder /build/migrate /usr/local/bin/migrate
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/migrate"]

# converter target
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS converter
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget pandoc-cli ffmpeg typst poppler-utils
COPY --from=builder /build/converter /usr/local/bin/converter
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/converter"]

# api target
FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS api
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata wget
COPY --from=builder /build/api /usr/local/bin/api
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/api"]
"""


class TestDockerfilePreparation(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.addCleanup(self.temp.cleanup)
        self.source = self.root / "Dockerfile"
        self.output = self.root / "prepared" / "Dockerfile"
        self.source.write_text(LEGACY_DOCKERFILE, encoding="utf-8")

    def test_legacy_dockerfile_gets_only_bounded_target_injection(self):
        for target in ("api", "migrate", "converter"):
            with self.subTest(target=target):
                self.source.write_text(LEGACY_DOCKERFILE, encoding="utf-8")
                mode = build.prepare_dockerfile(
                    str(self.source), target, str(self.output)
                )
                self.assertEqual(mode, "legacy-compatibility-injection")
                prepared = self.output.read_text(encoding="utf-8")
                self.assertEqual(self.source.read_text(encoding="utf-8"), LEGACY_DOCKERFILE)
                self.assertIn(
                    "ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local", prepared
                )
                self.assertIn(
                    "ARG DIGITALYGO_CONTAINER_REVISION=unknown", prepared
                )
                self.assertIn(
                    "ENV DIGITALYGO_CONTAINER_VERSION=${DIGITALYGO_CONTAINER_VERSION}",
                    prepared,
                )
                self.assertIn(
                    'LABEL org.opencontainers.image.version="${DIGITALYGO_CONTAINER_VERSION}" '
                    'org.opencontainers.image.revision="${DIGITALYGO_CONTAINER_REVISION}"',
                    prepared,
                )
                marker = "FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS " + target
                position = prepared.index(marker)
                injected = prepared.index("ARG DIGITALYGO_CONTAINER_VERSION", position)
                next_stage = prepared.find("\nFROM ", position + len(marker))
                self.assertTrue(injected > position)
                if next_stage != -1:
                    self.assertLess(injected, next_stage)
                self.assertEqual(prepared.count("ARG DIGITALYGO_CONTAINER_VERSION"), 1)
                self.assertEqual(prepared.count("ENV DIGITALYGO_CONTAINER_VERSION"), 1)

    def test_current_dockerfile_is_native_for_every_target(self):
        for target in ("api", "migrate", "converter"):
            with self.subTest(target=target):
                mode = build.prepare_dockerfile(
                    str(DOCKERFILE_PATH), target, str(self.output)
                )
                self.assertEqual(mode, "native")
                self.assertEqual(
                    self.output.read_text(encoding="utf-8"),
                    DOCKERFILE_PATH.read_text(encoding="utf-8"),
                )

    def test_missing_target_and_duplicate_target_fail_closed(self):
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(self.source), "missing", str(self.output))
        duplicate = self.root / "duplicate.Dockerfile"
        duplicate.write_text(
            LEGACY_DOCKERFILE
            + "\nFROM alpine:3.22@sha256:"
            + "0" * 64
            + " AS api\n",
            encoding="utf-8",
        )
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(duplicate), "api", str(self.output))
        self.assertFalse(self.output.exists())

    def test_partial_metadata_fails_closed_without_injection(self):
        partial = self.root / "partial.Dockerfile"
        partial.write_text(
            LEGACY_DOCKERFILE.replace(
                "FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS api\n",
                "FROM alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce AS api\n"
                "ARG DIGITALYGO_CONTAINER_VERSION=0.0.0-local\n",
            ),
            encoding="utf-8",
        )
        with self.assertRaises(build.DockerfilePreparationError) as ctx:
            build.prepare_dockerfile(str(partial), "api", str(self.output))
        self.assertIn("partial", str(ctx.exception))
        self.assertFalse(self.output.exists())
        labels_only = self.root / "labels.Dockerfile"
        labels_only.write_text(
            LEGACY_DOCKERFILE.replace(
                "ENTRYPOINT [\"/usr/local/bin/api\"]",
                "LABEL org.opencontainers.image.version=\"1.2.3\"\nENTRYPOINT [\"/usr/local/bin/api\"]",
            ),
            encoding="utf-8",
        )
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(labels_only), "api", str(self.output))

    def test_source_and_target_input_errors_fail_closed(self):
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(self.root / "missing"), "api", str(self.output))
        empty = self.root / "empty.Dockerfile"
        empty.write_text("", encoding="utf-8")
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(empty), "api", str(self.output))
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(self.source), "bad target", str(self.output))
        binary = self.root / "binary.Dockerfile"
        binary.write_bytes(b"\xff\xfe\x00")
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(binary), "api", str(self.output))
        oversized = self.root / "oversized.Dockerfile"
        oversized.write_text("A" * (build.MAX_DOCKERFILE_BYTES + 1), encoding="utf-8")
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(oversized), "api", str(self.output))

    def test_output_write_error_is_normalized(self):
        with self.assertRaises(build.DockerfilePreparationError):
            build.prepare_dockerfile(str(self.source), "api", str(self.root))

    def test_prepare_dockerfile_cli_reports_mode(self):
        stdout = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = helper.main(
                [
                    "prepare-dockerfile",
                    "--source", str(self.source),
                    "--target", "api",
                    "--output", str(self.output),
                ]
            )
        self.assertEqual(code, 0, stderr.getvalue())
        self.assertIn("mode=legacy-compatibility-injection", stdout.getvalue())
        self.assertIn("target=api", stdout.getvalue())
        with contextlib.redirect_stderr(io.StringIO()):
            code = helper.main(
                [
                    "prepare-dockerfile",
                    "--source", str(self.source),
                    "--target", "missing",
                    "--output", str(self.output),
                ]
            )
        self.assertEqual(code, 1)


class TestWorkflowTrustBoundaries(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = WORKFLOW_PATH.read_text(encoding="utf-8")
        cls.request_text = REQUEST_WORKFLOW_PATH.read_text(encoding="utf-8")
        cls.lines = cls.text.splitlines()

    def test_all_checkout_references_are_trusted_or_verified(self):
        refs = []
        for line in self.lines:
            stripped = line.strip()
            if stripped.startswith("ref:"):
                refs.append(stripped.split("ref:", 1)[1].strip())
        self.assertIn("${{ github.workflow_sha }}", refs)
        self.assertIn("${{ needs.validate.outputs.sha }}", refs)
        self.assertIn("${{ format('refs/tags/{0}', steps.resolve.outputs.tag) }}", refs)
        self.assertNotIn("${{ inputs.tag }}", refs)
        self.assertNotIn("${{ github.event.release.tag_name }}", refs)
        self.assertNotIn("${{ github.head_ref }}", refs)
        self.assertNotIn("${{ github.ref_name }}", refs)

    def test_workflow_never_runs_product_checkout_helpers(self):
        forbidden = (
            "python3 .github/scripts",
            "python3 ./"
            ".github/scripts",
            "sh .github/scripts",
        )
        for fragment in forbidden:
            self.assertNotIn(fragment, self.text)
        self.assertIn(".trusted-automation/.github/scripts/docker-publish.py", self.text)

    def test_untrusted_input_is_not_interpolated_directly_into_run_scripts(self):
        for line in self.lines:
            if line.strip().startswith("run:"):
                self.assertNotIn("${{ inputs.tag", line)
                self.assertNotIn("${{ github.event.release.tag_name", line)

    def test_scan_and_evidence_steps_fail_closed_without_always(self):
        build_scan = self.text.split("\n  build-scan:", 1)[1].split("\n  promote:", 1)[0]
        for name in (
            "Install checksum-verified Trivy in job scratch",
            "Scan exact pushed digest for secrets in image layers and config",
            "Write evidence artifact",
            "Upload evidence artifact",
        ):
            block = build_scan.split(f"- name: {name}", 1)[1]
            block = block.split("\n      - name:", 1)[0]
            self.assertNotIn("continue-on-error", block, name)
            self.assertNotIn("if: always()", block, name)
        self.assertIn(
            "needs:\n      - validate\n      - build-scan",
            self.text.split("\n  promote:", 1)[1].split("\n    runs-on:", 1)[0],
        )

    def test_workflow_has_no_pull_request_target_or_host_mutation(self):
        self.assertNotIn("pull_request_target", self.text)
        self.assertNotIn("sudo", self.text)
        self.assertNotIn("apt-get", self.text)
        self.assertNotIn("apk add", self.text)

    def test_manual_recovery_input_is_published_release_gated(self):
        self.assertIn("workflow_dispatch:", self.request_text)
        self.assertIn("tag:", self.request_text)
        self.assertIn("description: Published release tag", self.request_text)
        validate = self.text.split("\n  validate:", 1)[1].split("\n  build-scan:", 1)[0]
        self.assertIn("releases/tags/${RELEASE_TAG}", validate)
        self.assertIn("verify-release", validate)
        self.assertIn("--expected-sha \"${EXPECTED_SHA}\"", validate)
        self.assertIn("EXPECTED_SHA: ${{ steps.verify.outputs.sha }}", validate)
        self.assertIn("verify-request-run", validate)
        self.assertIn("UPSTREAM_WORKFLOW_ID", validate)
        version_helper_text = (SCRIPTS_DIR / "docker_publish_version.py").read_text(encoding="utf-8")
        self.assertIn('release.get("draft") is not False', version_helper_text)
        self.assertIn('release.get("published_at")', version_helper_text)
        self.assertIn("target_commitish", version_helper_text)
        self.assertIn("LEGACY_RELEASE_COMMITS", version_helper_text)

    def test_kchat_emoji_is_first_character_and_optional(self):
        notify = self.text.split("\n  notify:", 1)[1]
        self.assertIn('emoji="✅"', notify)
        self.assertIn('emoji="❌"', notify)
        self.assertIn('text="${emoji} Docker publish', notify)
        self.assertIn('if [ -z "${KCHAT_WEBHOOK_URL:-}" ]', notify)
        self.assertIn("exit 0", notify)

    def test_swarm_dispatch_is_post_promotion_and_optional(self):
        dispatch = self.text.split("\n  dispatch:", 1)[1].split("\n  notify:", 1)[0]
        self.assertIn("needs: promote", dispatch)
        self.assertIn('event_type: "renovate-run"', dispatch)
        self.assertIn('if [ -z "${SWARM_REPOSITORY_DISPATCH_TOKEN}" ]', dispatch)
        self.assertIn("exit 0", dispatch)

    def test_no_cache_restore_or_global_host_tools(self):
        self.assertNotIn("actions/cache", self.text)
        self.assertNotIn("docker system prune", self.text)
        self.assertNotIn("/usr/local/bin", self.text)
        self.assertIn("RUNNER_TEMP", self.text)


if __name__ == "__main__":
    unittest.main()
