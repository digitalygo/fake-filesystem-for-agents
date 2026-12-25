"""Shared fake fixtures for offline weekly scan orchestration tests."""

import contextlib
import copy
import io
import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from urllib.parse import quote

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))
TESTS = Path(__file__).resolve().parent
if str(TESTS) not in sys.path:
    sys.path.insert(0, str(TESTS))

from weekly_common import IMAGE_BY_COMPONENT, GitHubError, validate_summary
from weekly_scan import Scanner
from weekly_test_support import (
    CURRENT_SHA,
    CURRENT_VERSION,
    FIXED_NOW,
    INVENTORY_PATH,
    REGISTER_PATH,
    ROLLBACK_SHA,
    ROLLBACK_VERSION,
    SCANNED_COMMIT,
    bind_inventory_to_images,
    build_image_set,
    config_bytes,
    digest_bytes,
    make_report,
    manifest_bytes,
)

TAGS_BY_LABEL = {
    "current": ["alpha", CURRENT_VERSION, f"{CURRENT_VERSION}-{CURRENT_SHA[:12]}"],
    "rollback": [ROLLBACK_VERSION, f"{ROLLBACK_VERSION}-{ROLLBACK_SHA[:12]}"],
}


class Result:
    def __init__(self, returncode=0, stdout=b"", stderr=b""):
        self.returncode = returncode
        self.stdout = stdout
        self.stderr = stderr


RELEASES_PATH = "repos/digitalygo/fake-filesystem-for-agents/releases"


class ScanGitHub:
    def __init__(self, *, images):
        self.calls = []
        self.request_calls = []
        self.responses = {}
        self.failures = set()
        self.releases = []
        self.release_pages = {}
        self.release_failure = None
        self.clock = None
        self.delay_for = None
        self._next_release_id = 1
        self.add_release(
            "v" + CURRENT_VERSION,
            CURRENT_SHA,
            published_at="2026-12-07T17:29:47Z",
        )
        self.add_release(
            "v" + ROLLBACK_VERSION,
            ROLLBACK_SHA,
            published_at="2026-10-14T17:17:01Z",
        )

    def add_release(
        self,
        tag,
        sha,
        *,
        published_at,
        prerelease=True,
        draft=False,
        target="alpha",
        release_id=None,
        include_list=True,
    ):
        if release_id is None:
            release_id = self._next_release_id
        self._next_release_id = max(self._next_release_id, release_id + 1)
        encoded_tag = quote(tag, safe="")
        payload = {
            "id": release_id,
            "node_id": f"RE_{release_id}",
            "tag_name": tag,
            "name": tag,
            "body": "",
            "draft": draft,
            "prerelease": prerelease,
            "published_at": published_at,
            "created_at": published_at or "2026-12-01T00:00:00Z",
            "updated_at": published_at or "2026-12-01T00:00:00Z",
            "target_commitish": target,
            "url": f"https://api.github.com/repos/digitalygo/fake-filesystem-for-agents/releases/{release_id}",
            "html_url": f"https://github.com/digitalygo/fake-filesystem-for-agents/releases/tag/{encoded_tag}",
            "assets_url": f"https://api.github.com/repos/digitalygo/fake-filesystem-for-agents/releases/{release_id}/assets",
            "upload_url": f"https://uploads.github.com/repos/digitalygo/fake-filesystem-for-agents/releases/{release_id}/assets{{?name,label}}",
            "tarball_url": None,
            "zipball_url": None,
            "assets": [],
            "mentions_count": 0,
        }
        self.responses[f"repos/digitalygo/fake-filesystem-for-agents/releases/tags/{encoded_tag}"] = payload
        self.responses[f"repos/digitalygo/fake-filesystem-for-agents/git/ref/tags/{encoded_tag}"] = {
            "ref": f"refs/tags/{tag}",
            "object": {"type": "commit", "sha": sha},
        }
        if include_list:
            self.releases.append(copy.deepcopy(payload))

    def get_json(self, path, query=None, *, timeout=None):
        self.calls.append((path, query))
        self.request_calls.append(
            {"path": path, "query": copy.deepcopy(query), "timeout": timeout}
        )
        if self.delay_for is not None and self.clock is not None:
            delay = self.delay_for(path, query)
            if delay:
                if timeout is not None and delay >= timeout:
                    self.clock.advance(timeout)
                    raise GitHubError("GitHub API request failed")
                self.clock.advance(delay)
        if path in self.failures:
            raise GitHubError("GitHub API request failed with HTTP 500", status=500)
        if path == RELEASES_PATH:
            if self.release_failure is not None:
                raise self.release_failure
            page = int((query or {}).get("page", 1))
            per_page = int((query or {}).get("per_page", 100))
            if page in self.release_pages:
                return copy.deepcopy(self.release_pages[page])
            if path in self.responses:
                value = self.responses[path]
                if isinstance(value, list):
                    start = (page - 1) * per_page
                    return copy.deepcopy(value[start:start + per_page])
                return copy.deepcopy(value)
            start = (page - 1) * per_page
            return copy.deepcopy(self.releases[start:start + per_page])
        if path not in self.responses:
            raise GitHubError("GitHub API request failed with HTTP 404", status=404)
        return copy.deepcopy(self.responses[path])


class FakeRunner:
    def __init__(self, *, images):
        self.images = images
        self.by_subject = {image["subject"]: image for image in images.values()}
        self.digests = {}
        self.platform_digests = {}
        for (label, component), image in images.items():
            for tag in TAGS_BY_LABEL[label]:
                self.digests[(IMAGE_BY_COMPONENT[component], tag)] = image["digest"]
        self.digest_overrides = {}
        self.digest_failures = set()
        self.digest_stderr = {}
        self.manifest_overrides = {}
        self.manifest_failures = set()
        self.config_overrides = {}
        self.config_failures = set()
        self.scan_failures = set()
        self.no_report = set()
        self.report_overrides = {}
        self.version_failures = False
        self.version_payload = {
            "Version": "0.77.0",
            "VulnerabilityDB": {
                "Version": 2,
                "UpdatedAt": "2026-12-24T11:00:00Z",
                "NextUpdate": "2026-12-25T11:00:00Z",
            },
        }
        self.calls = []
        self.raise_for = None
        self.clock = None
        self.delay_for = None

    def __call__(self, args, *, cwd, env, timeout):
        name = Path(args[0]).name
        self.calls.append(
            {"name": name, "args": list(args), "cwd": str(cwd), "env": dict(env), "timeout": timeout}
        )
        if self.delay_for is not None and self.clock is not None:
            delay = self.delay_for(args)
            if delay:
                if timeout is not None and delay >= timeout:
                    self.clock.advance(timeout)
                    raise subprocess.TimeoutExpired(args[0], timeout)
                self.clock.advance(delay)
        if self.raise_for and any(part in " ".join(args) for part in self.raise_for):
            raise RuntimeError("private diagnostic should not escape")
        if name == "crane":
            return self._crane(args)
        if name == "trivy":
            return self._trivy(args)
        return Result(1, stderr=b"private unknown tool diagnostic")

    def _crane(self, args):
        operation = args[1]
        if operation == "digest":
            platform = None
            if "--platform" in args:
                platform_index = args.index("--platform")
                platform = args[platform_index + 1]
            reference = args[-1]
            image, tag = reference.rsplit(":", 1)
            key = (image, tag)
            platform_key = (image, tag, platform) if platform is not None else None

            def lookup(mapping):
                if platform_key is not None and platform_key in mapping:
                    return True, mapping[platform_key]
                if key in mapping:
                    return True, mapping[key]
                return False, None

            if key in self.digest_failures or (
                platform_key is not None
                and platform_key in self.digest_failures
            ):
                return Result(1, stderr=b"private registry diagnostic")
            found_stderr, stderr = lookup(self.digest_stderr)
            if found_stderr:
                if isinstance(stderr, str):
                    stderr = stderr.encode("utf-8")
                return Result(1, stderr=stderr)
            has_platform_value = (
                platform_key is not None
                and platform_key in self.platform_digests
            )
            if key not in self.digests and not has_platform_value:
                host, path = image.split("/", 1)
                error = (
                    f"Error: GET https://{host}/v2/{path}/manifests/{tag}: "
                    f"MANIFEST_UNKNOWN: manifest unknown; map[Tag:{tag}]\n"
                )
                return Result(1, stderr=error.encode("utf-8"))
            if has_platform_value:
                value = self.platform_digests[platform_key]
            else:
                value = self.digests[key]
            overridden, override = lookup(self.digest_overrides)
            if overridden:
                value = override
            if isinstance(value, Exception):
                raise value
            if value is None:
                return Result(1, stderr=b"private registry diagnostic")
            return Result(0, stdout=(value + "\n").encode())
        if operation == "manifest":
            subject = args[2]
            if subject in self.manifest_failures:
                return Result(1, stderr=b"private manifest diagnostic")
            if subject in self.manifest_overrides:
                return Result(0, stdout=self.manifest_overrides[subject])
            if subject not in self.by_subject:
                return Result(1, stderr=b"private manifest diagnostic")
            return Result(0, stdout=self.by_subject[subject]["manifest"])
        if operation == "config":
            subject = args[2]
            if subject in self.config_failures:
                return Result(1, stderr=b"private config diagnostic")
            if subject in self.config_overrides:
                return Result(0, stdout=self.config_overrides[subject])
            if subject not in self.by_subject:
                return Result(1, stderr=b"private config diagnostic")
            return Result(0, stdout=self.by_subject[subject]["config"])
        return Result(1, stderr=b"private crane diagnostic")

    def _trivy(self, args):
        if args[1] == "version":
            if self.version_failures:
                return Result(1, stderr=b"private version diagnostic")
            payload = self.version_payload
            if isinstance(payload, bytes):
                return Result(0, stdout=payload)
            return Result(0, stdout=json.dumps(payload).encode())
        if args[1] == "image":
            output_index = args.index("--output")
            output_path = Path(args[output_index + 1])
            subject = args[-1]
            if subject in self.scan_failures:
                return Result(1, stderr=b"private scanner diagnostic")
            if subject in self.no_report:
                return Result(0, stdout=b"no report written")
            if subject in self.report_overrides:
                raw = self.report_overrides[subject]
                if isinstance(raw, str):
                    raw = raw.encode("utf-8")
                output_path.write_bytes(raw)
                return Result(0)
            if subject not in self.by_subject:
                return Result(1, stderr=b"private scanner diagnostic")
            report = self.by_subject[subject]["report"]
            output_path.write_text(json.dumps(report), encoding="utf-8")
            return Result(0)
        return Result(1, stderr=b"private trivy diagnostic")


def rebuild_image(
    images,
    label,
    component,
    *,
    architecture="amd64",
    os_name="linux",
    multiarch=False,
    variant=None,
    suffix="variant",
    version="1.1.0-alpha.6",
    include_container_version=True,
):
    config = config_bytes(
        component,
        f"{label}-{suffix}-{architecture}-{os_name}",
        architecture=architecture,
        os_name=os_name,
        variant=variant,
        version=version,
        include_container_version=include_container_version,
    )
    config_digest = digest_bytes(config)
    manifest = manifest_bytes(config_digest, multiarch=multiarch)
    digest = digest_bytes(manifest)
    subject = f"{IMAGE_BY_COMPONENT[component]}@{digest}"
    images[(label, component)] = {
        "component": component,
        "label": label,
        "config": config,
        "config_digest": config_digest,
        "manifest": manifest,
        "digest": digest,
        "subject": subject,
        "report": make_report(component, subject, config_digest),
    }
    return images[(label, component)]


def install_index_wrapping_reviewed_child(
    runner,
    images,
    label,
    component,
    *,
    tags=None,
    extra_architecture="arm64",
):
    child = images[(label, component)]
    extra_config = config_bytes(
        component,
        f"{label}-index-{extra_architecture}",
        architecture=extra_architecture,
    )
    extra_config_digest = digest_bytes(extra_config)
    extra_manifest = manifest_bytes(extra_config_digest)
    extra_digest = digest_bytes(extra_manifest)
    extra_subject = f"{IMAGE_BY_COMPONENT[component]}@{extra_digest}"
    extra_image = {
        "component": component,
        "label": label,
        "config": extra_config,
        "config_digest": extra_config_digest,
        "manifest": extra_manifest,
        "digest": extra_digest,
        "subject": extra_subject,
        "report": make_report(component, extra_subject, extra_config_digest),
    }
    index_manifest = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": child["digest"],
                    "size": len(child["manifest"]),
                    "platform": {"architecture": "amd64", "os": "linux"},
                },
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": extra_digest,
                    "size": len(extra_manifest),
                    "platform": {
                        "architecture": extra_architecture,
                        "os": "linux",
                    },
                },
            ],
        },
        separators=(",", ":"),
        sort_keys=True,
    ).encode("utf-8")
    index_digest = digest_bytes(index_manifest)
    index_subject = f"{IMAGE_BY_COMPONENT[component]}@{index_digest}"
    index_image = {
        "component": component,
        "label": label,
        "config": child["config"],
        "config_digest": child["config_digest"],
        "manifest": index_manifest,
        "digest": index_digest,
        "subject": index_subject,
        "report": child["report"],
    }
    runner.by_subject[index_subject] = index_image
    runner.by_subject[extra_subject] = extra_image
    selected_tags = TAGS_BY_LABEL[label] if tags is None else tags
    image = IMAGE_BY_COMPONENT[component]
    for tag in selected_tags:
        runner.digests[(image, tag)] = index_digest
        runner.platform_digests[(image, tag, "linux/amd64")] = child["digest"]
        runner.platform_digests[
            (image, tag, f"linux/{extra_architecture}")
        ] = extra_digest
    return index_image


_UNSET = object()


class ScanTestCase(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.mkdtemp(prefix="weekly-scan-test-")
        self.addCleanup(shutil.rmtree, self.temp)
        self.scratch = Path(self.temp) / "scratch"
        self.images = build_image_set()
        self.github = ScanGitHub(images=self.images)
        self.runner = FakeRunner(images=self.images)
        self.register_path = REGISTER_PATH
        self.inventory_template = json.loads(
            INVENTORY_PATH.read_text(encoding="utf-8")
        )
        self._managed_inventory_path = Path(self.temp) / "weekly-inventory.json"
        self.inventory_path = self._managed_inventory_path
        self.write_managed_inventory()
        self.token = "test-token-value"
        self.actor = "tester"

    def write_managed_inventory(self):
        bound = bind_inventory_to_images(self.inventory_template, self.images)
        self._managed_inventory_path.write_text(json.dumps(bound), encoding="utf-8")
        return self._managed_inventory_path

    def run_scan(
        self,
        *,
        token=None,
        actor=None,
        github=_UNSET,
        runner=_UNSET,
        clock=None,
        scan_budget_seconds=None,
    ):
        if self.inventory_path == self._managed_inventory_path:
            self.write_managed_inventory()
        scanner = Scanner(
            repository="digitalygo/fake-filesystem-for-agents",
            trusted_branch="alpha",
            scanned_commit=SCANNED_COMMIT,
            inventory_path=self.inventory_path,
            register_path=self.register_path,
            scratch=self.scratch,
            crane_bin="/tools/crane",
            trivy_bin="/tools/trivy",
            github=self.github if github is _UNSET else github,
            runner=self.runner if runner is _UNSET else runner,
            token=self.token if token is None else token,
            actor=self.actor if actor is None else actor,
            now=lambda: FIXED_NOW,
            summary_path=self.scratch / "summary.json",
            clock=clock,
            scan_budget_seconds=scan_budget_seconds,
        )
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            status, summary = scanner.scan()
        validate_summary(summary)
        return status, summary, stdout.getvalue()

    def leg(self, summary, source_id, component):
        branch = summary["branches"][0]
        return next(
            leg
            for leg in branch["legs"]
            if leg["source_id"] == source_id and leg["component"] == component
        )

    def write_register(self, exceptions):
        path = Path(self.temp) / "register.json"
        path.write_text(
            json.dumps({"version": 1, "exceptions": exceptions}), encoding="utf-8"
        )
        self.register_path = path
        return path

    def install_image(self, label, component, image):
        self.images[(label, component)] = image
        self.runner.by_subject[image["subject"]] = image
        for tag in TAGS_BY_LABEL[label]:
            self.runner.digests[(IMAGE_BY_COMPONENT[component], tag)] = image["digest"]
        return image
