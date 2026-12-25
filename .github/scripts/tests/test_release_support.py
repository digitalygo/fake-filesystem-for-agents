"""End-to-end release publication tests with synthetic Git and HTTP APIs."""
import hashlib
import importlib.util
import json
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlsplit

HELPER_PATH = Path(__file__).resolve().parent.parent / "release.py"
HELPER_SPEC = importlib.util.spec_from_file_location("release_publish", HELPER_PATH)
assert HELPER_SPEC is not None and HELPER_SPEC.loader is not None
release = importlib.util.module_from_spec(HELPER_SPEC)
sys.modules[HELPER_SPEC.name] = release
HELPER_SPEC.loader.exec_module(release)

REPOSITORY = "digitalygo/fake-filesystem-for-agents"
TOKEN = "test-release-token"
_FAKES_BY_URL = {}


class SyntheticRepo:
    def __init__(self):
        self._temp = tempfile.TemporaryDirectory()
        self.root = Path(self._temp.name)
        self.git("init", "-b", "main")
        self.git("config", "user.name", "Release Test")
        self.git("config", "user.email", "release-test@example.invalid")

    def cleanup(self):
        self._temp.cleanup()

    def git(self, *args, input_text=None):
        result = subprocess.run(
            ["git", "-C", str(self.root), *args],
            check=True,
            text=True,
            input=input_text,
            capture_output=True,
        )
        return result.stdout.strip()

    def commit(self, message):
        self.git("commit", "--allow-empty", "--cleanup=verbatim", "-F", "-", input_text=message + "\n")
        return self.git("rev-parse", "HEAD")

    def tag(self, name, rev="HEAD"):
        self.git("tag", name, rev)

    def branch(self, name, start="HEAD"):
        self.git("checkout", "-b", name, start)

    def checkout(self, name):
        self.git("checkout", name)

    def merge(self, branch, message):
        self.git("merge", "--no-ff", "-m", message, branch)
        return self.git("rev-parse", "HEAD")


class FakeGitHub:
    def __init__(self, repository=REPOSITORY, token=TOKEN):
        self.repository = repository
        self.token = token
        self.tags = {}
        self.annotated_tags = {}
        self.tag_objects = {}
        self.tag_object_error_status = None
        self.releases = []
        self.branch_heads = {}
        self.branch_sequences = {}
        self.branch_error_status = None
        self.requests = []
        self.next_release_id = 100
        self.tag_collision_once = False
        self.release_collision_once = False
        self.tag_error_status = None
        self.release_error_status = None
        self.wrong_tag_sha = None
        self.release_response_published_at = True
        self.release_response_draft = False
        self.release_response_target = None
        self.page_size_override = None

        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                return

            def _send(self, status, payload):
                body = json.dumps(payload).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def _record(self):
                length = int(self.headers.get("Content-Length", "0"))
                raw = self.rfile.read(length) if length else b""
                try:
                    payload = json.loads(raw.decode("utf-8")) if raw else None
                except (UnicodeDecodeError, json.JSONDecodeError):
                    payload = None
                fake.requests.append(
                    {
                        "method": self.command,
                        "path": self.path,
                        "payload": payload,
                        "authorization": self.headers.get("Authorization"),
                    }
                )
                return payload

            def _handle(self, method):
                payload = self._record()
                if self.headers.get("Authorization") != f"Bearer {fake.token}":
                    self._send(401, {"message": "Bad credentials"})
                    return
                parts = urlsplit(self.path)
                path = unquote(parts.path)
                prefix = f"/repos/{fake.repository}"
                if not path.startswith(prefix):
                    self._send(404, {"message": "Not Found"})
                    return
                rest = path[len(prefix):]
                query = parse_qs(parts.query)
                if method == "GET" and rest.startswith("/git/ref/heads/"):
                    if fake.branch_error_status is not None:
                        self._send(
                            fake.branch_error_status,
                            {"message": "Injected branch failure"},
                        )
                        return
                    branch = rest.removeprefix("/git/ref/heads/")
                    sequence = fake.branch_sequences.get(branch)
                    if sequence:
                        sha = sequence.pop(0)
                    else:
                        sha = fake.branch_heads.get(branch)
                    if sha is None:
                        self._send(404, {"message": "Not Found"})
                        return
                    self._send(
                        200,
                        {
                            "ref": f"refs/heads/{branch}",
                            "object": {"sha": sha, "type": "commit"},
                        },
                    )
                    return
                if method == "GET" and rest == "/releases":
                    page = int(query.get("page", ["1"])[0])
                    per_page = int(query.get("per_page", ["30"])[0])
                    if fake.page_size_override is not None:
                        per_page = fake.page_size_override
                    start = (page - 1) * per_page
                    self._send(200, fake.releases[start:start + per_page])
                    return
                if method == "POST" and rest == "/git/refs":
                    if fake.tag_error_status is not None:
                        self._send(fake.tag_error_status, {"message": "Injected tag failure"})
                        return
                    ref = payload.get("ref", "")
                    tag = ref.removeprefix("refs/tags/")
                    sha = payload.get("sha")
                    if fake.tag_collision_once:
                        fake.tag_collision_once = False
                        fake.tags.setdefault(tag, "f" * 40)
                    if tag in fake.tags:
                        self._send(
                            422,
                            {
                                "message": "Reference already exists",
                                "errors": [
                                    {
                                        "resource": "Reference",
                                        "code": "already_exists",
                                        "field": "ref",
                                    }
                                ],
                            },
                        )
                        return
                    stored = fake.wrong_tag_sha or sha
                    fake.tags[tag] = stored
                    self._send(
                        201,
                        {
                            "ref": ref,
                            "object": {"sha": stored, "type": "commit"},
                        },
                    )
                    return
                if method == "GET" and rest.startswith("/git/tags/"):
                    if fake.tag_object_error_status is not None:
                        self._send(
                            fake.tag_object_error_status,
                            {"message": "Injected tag object failure"},
                        )
                        return
                    tag_sha = rest.removeprefix("/git/tags/")
                    if tag_sha not in fake.tag_objects:
                        self._send(404, {"message": "Not Found"})
                        return
                    self._send(200, fake.tag_objects[tag_sha])
                    return
                if rest.startswith("/git/ref/tags/"):
                    tag = rest.removeprefix("/git/ref/tags/")
                    if tag not in fake.tags:
                        self._send(404, {"message": "Not Found"})
                        return
                    annotated = tag in fake.annotated_tags
                    self._send(
                        200,
                        {
                            "ref": f"refs/tags/{tag}",
                            "object": {
                                "sha": (
                                    fake.annotated_tags[tag]
                                    if annotated
                                    else fake.tags[tag]
                                ),
                                "type": "tag" if annotated else "commit",
                            },
                        },
                    )
                    return
                if method == "GET" and rest.startswith("/releases/tags/"):
                    tag = rest.removeprefix("/releases/tags/")
                    found = next(
                        (item for item in fake.releases if item["tag_name"] == tag),
                        None,
                    )
                    if found is None:
                        self._send(404, {"message": "Not Found"})
                    else:
                        self._send(200, found)
                    return
                if method == "POST" and rest == "/releases":
                    if fake.release_error_status is not None:
                        status = fake.release_error_status
                        self._send(status, {"message": "Injected release failure"})
                        return
                    tag = payload.get("tag_name")
                    existing = next(
                        (item for item in fake.releases if item["tag_name"] == tag),
                        None,
                    )
                    if fake.release_collision_once:
                        fake.release_collision_once = False
                        fake.tags.setdefault(tag, payload.get("target_commitish"))
                        if existing is None:
                            item = fake._make_release(payload)
                            fake.releases.append(item)
                            existing = item
                    if existing is not None:
                        self._send(
                            422,
                            {
                                "message": "Validation Failed",
                                "errors": [
                                    {
                                        "resource": "Release",
                                        "code": "already_exists",
                                        "field": "tag_name",
                                    }
                                ],
                            },
                        )
                        return
                    if tag not in fake.tags:
                        fake.tags[tag] = payload.get("target_commitish")
                    item = fake._make_release(payload)
                    fake.releases.append(item)
                    self._send(201, item)
                    return
                self._send(405, {"message": "Method Not Allowed"})

            def do_GET(self):
                self._handle("GET")

            def do_POST(self):
                self._handle("POST")

            def do_PATCH(self):
                self._handle("PATCH")

            def do_DELETE(self):
                self._handle("DELETE")

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def _make_release(self, payload):
        self.next_release_id += 1
        draft = payload.get("draft", False)
        item = {
            "id": self.next_release_id,
            "tag_name": payload.get("tag_name"),
            "target_commitish": self.release_response_target or payload.get("target_commitish"),
            "name": payload.get("name"),
            "body": payload.get("body"),
            "draft": draft,
            "prerelease": payload.get("prerelease", False),
            "published_at": (
                "2026-12-24T00:00:00Z"
                if not draft and self.release_response_published_at
                else None
            ),
            "make_latest": payload.get("make_latest"),
        }
        if self.release_response_draft:
            item["draft"] = True
        return item

    @property
    def url(self):
        url = f"http://127.0.0.1:{self.server.server_port}"
        _FAKES_BY_URL[url] = self
        return url

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)
        for url, fake in list(_FAKES_BY_URL.items()):
            if fake is self:
                del _FAKES_BY_URL[url]

    def annotate_tag(self, tag, commit, tag_object_sha=None):
        tag_object_sha = tag_object_sha or hashlib.sha1(
            f"tag:{tag}:{commit}".encode("utf-8")
        ).hexdigest()
        self.tags[tag] = commit
        self.annotated_tags[tag] = tag_object_sha
        self.tag_objects[tag_object_sha] = {
            "sha": tag_object_sha,
            "tag": tag,
            "object": {"sha": commit, "type": "commit"},
        }
        return tag_object_sha

    def preload_release(
        self,
        tag,
        sha,
        prerelease=False,
        *,
        target_commitish=None,
        annotated=False,
    ):
        if annotated:
            self.annotate_tag(tag, sha)
        else:
            self.tags[tag] = sha
        self.releases.append(
            {
                "id": 1,
                "tag_name": tag,
                "target_commitish": (
                    sha if target_commitish is None else target_commitish
                ),
                "name": tag,
                "body": "existing",
                "draft": False,
                "prerelease": prerelease,
                "published_at": "2026-01-01T00:00:00Z",
            }
        )


def preload_tag_release(fake, repo, tag, prerelease=False):
    fake.preload_release(tag, repo.git("rev-parse", tag), prerelease)


def env_for(repo, branch, sha, api_url, token=TOKEN):
    fake = _FAKES_BY_URL.get(api_url.rstrip("/"))
    if fake is not None:
        fake.branch_heads[branch] = sha
    return {
        "RELEASE_TOKEN": token,
        "RELEASE_REPOSITORY": REPOSITORY,
        "RELEASE_BRANCH": branch,
        "RELEASE_REF": f"refs/heads/{branch}",
        "RELEASE_SHA": sha,
        "RELEASE_WORKSPACE": str(repo.root),
        "RELEASE_API_URL": api_url,
        "GITHUB_REPOSITORY": REPOSITORY,
        "GITHUB_REF": "refs/heads/alpha",
        "GITHUB_REF_NAME": "alpha",
        "GITHUB_SHA": "f" * 40,
        "GITHUB_WORKSPACE": str(repo.root / "runner-workspace"),
        "GITHUB_EVENT_NAME": "workflow_run",
        "GITHUB_API_URL": "http://127.0.0.1:1",
    }
