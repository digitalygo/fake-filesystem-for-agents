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

REPO_ROOT = Path(__file__).resolve().parents[3]
ACTION_PATH = REPO_ROOT / ".github" / "actions" / "setup-python" / "action.yml"
HELPER_PATH = REPO_ROOT / ".github" / "actions" / "setup-python" / "setup-python.sh"
WORKFLOW_PATH = REPO_ROOT / ".github" / "workflows" / "docker-publish-privileged.yml"
PYTHON_RELEASE_TAG = "3.13.12-21673645133"
PYTHON_2404_ASSET = "python-3.13.12-linux-24.04-x64.tar.gz"
PYTHON_2404_SHA256 = "2e5c026d1235d7d2358d58416097d2bb65d15685168f5ae0efeb11ddd110f2bf"
PYTHON_2204_ASSET = "python-3.13.12-linux-22.04-x64.tar.gz"
PYTHON_2204_SHA256 = "fcc79ddac5c4c980a388abb14db644fa8325f570720e80e63620fbb4f5f6b307"
BUILDX_VERSION = "v0.39.1"
BUILDX_ASSET = "buildx-v0.39.1.linux-amd64"
BUILDX_SHA256 = "903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4"
BUILDKIT_IMAGE = (
    "moby/buildkit:v0.35.2@sha256:"
    "806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c"
)
TRUSTED_PYTHON_ACTION = "uses: ./.trusted-automation/.github/actions/setup-python"


def extract_job(text, name):
    lines = text.splitlines()
    collected = []
    inside = False
    for line in lines:
        if line == f"  {name}:":
            inside = True
            collected.append(line)
            continue
        if inside:
            if re.match(r"^  [a-z0-9_-]+:", line):
                break
            collected.append(line)
    if not collected:
        raise AssertionError(f"job {name!r} not found")
    return "\n".join(collected)


def extract_steps(job_text):
    steps = []
    lines = job_text.splitlines()
    inside = False
    current = []
    for line in lines:
        if line == "    steps:":
            inside = True
            continue
        if not inside:
            continue
        if re.match(r"^    [a-z0-9_-]+:", line):
            break
        if line.startswith("      - "):
            if current:
                steps.append("\n".join(current))
            current = [line]
        elif current and (line.startswith("        ") or not line.strip()):
            current.append(line)
    if current:
        steps.append("\n".join(current))
    return steps


def extract_step(steps, name):
    for step in steps:
        if step.splitlines()[0].strip() == f"- name: {name}":
            return step
    raise AssertionError(f"step {name!r} not found")


def extract_run_script(step):
    lines = step.splitlines()
    start = next(
        index
        for index, line in enumerate(lines)
        if re.match(r"^        run:\s*\|\s*$", line)
    )
    script = []
    for line in lines[start + 1:]:
        if line.startswith("          "):
            script.append(line[10:])
        elif not line.strip():
            script.append("")
        else:
            break
    return "\n".join(script)


def make_python_archive(directory, python_exit=0):
    script = f"#!/bin/sh\nexit {python_exit}\n".encode("utf-8")
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data, mode in (
            ("./bin/python3.13", script, 0o755),
            ("./lib/libpython3.13.so.1.0", b"library", 0o644),
            ("./include/python3.13/Python.h", b"header", 0o644),
            ("./share/man/man1/python3.1", b"manual", 0o644),
        ):
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = mode
            archive.addfile(info, io.BytesIO(data))
    content = buffer.getvalue()
    path = directory / "python-fixture.tar.gz"
    path.write_bytes(content)
    return path, hashlib.sha256(content).hexdigest()


class SetupPythonActionContractTests(unittest.TestCase):
    def test_action_is_composite_and_runs_repo_local_shell_helper(self):
        action = ACTION_PATH.read_text(encoding="utf-8")
        helper = HELPER_PATH.read_text(encoding="utf-8")
        self.assertTrue(HELPER_PATH.is_file())
        self.assertTrue(os.access(HELPER_PATH, os.X_OK))
        self.assertIn("using: composite", action)
        self.assertIn('bash "$GITHUB_ACTION_PATH/setup-python.sh"', action)
        self.assertIn("AGENT_TOOLSDIRECTORY: ${{ inputs.toolcache-root }}", action)
        self.assertIn("value: ${{ steps.install.outputs.python-path }}", action)
        self.assertNotIn("actions/setup-python@", action)
        self.assertNotIn("actions/setup-python@", helper)
        for value in (
            PYTHON_RELEASE_TAG,
            "https://github.com/actions/python-versions/releases/download/${release_tag}/${asset_name}",
            PYTHON_2404_ASSET,
            PYTHON_2404_SHA256,
            PYTHON_2204_ASSET,
            PYTHON_2204_SHA256,
            '[[ "${version}" == "3.13.12" ]]',
            '[[ "${architecture}" == "x64" ]]',
            '[[ "${check_latest}" == "false" ]]',
            '[[ "${update_environment}" == "true" ]]',
            '[[ "${EUID}" -ne 0 ]]',
            "AGENT_TOOLSDIRECTORY must be under RUNNER_TEMP",
            "Python setup requires a non-root runner user",
        ):
            self.assertIn(value, helper)
        self.assertNotIn("setup.sh", helper)
        checksum_index = helper.index("sha256sum -c -")
        self.assertLess(checksum_index, helper.index("tar -tzf"))
        self.assertLess(checksum_index, helper.index("tar -xzf"))
        self.assertLess(checksum_index, helper.index("mv --"))
        self.assertLess(checksum_index, helper.index("LD_LIBRARY_PATH="))
        for forbidden in ("sudo ", "apt-get", "apk add", "install.sh", "src/install-python.ts"):
            self.assertNotIn(forbidden, helper)
        for option in (
            "--connect-timeout 10",
            "--max-time 45",
            "--retry 3",
            "--retry-delay 2",
            "--retry-max-time 90",
        ):
            self.assertIn(option, helper)

    def test_all_workflows_use_trusted_local_action_paths(self):
        for relative_path, action_use in (
            (".github/workflows/ci.yml", "uses: ./.github/actions/setup-python"),
            (".github/workflows/release.yml", TRUSTED_PYTHON_ACTION),
            (".github/workflows/trigger-build-privileged.yml", TRUSTED_PYTHON_ACTION),
            (".github/workflows/docker-publish-privileged.yml", TRUSTED_PYTHON_ACTION),
            (".github/workflows/weekly-vulnerability-monitoring.yml", "uses: ./.github/actions/setup-python"),
        ):
            with self.subTest(workflow=relative_path):
                text = (REPO_ROOT / relative_path).read_text(encoding="utf-8")
                self.assertNotIn("actions/setup-python@", text)
                self.assertIn(action_use, text)
                if action_use == TRUSTED_PYTHON_ACTION:
                    self.assertLess(
                        text.index("path: .trusted-automation"),
                        text.index(action_use),
                    )
                    for helper in (
                        ".trusted-automation/.github/actions/setup-python/action.yml",
                        ".trusted-automation/.github/actions/setup-python/setup-python.sh",
                    ):
                        self.assertIn(helper, text)


class SetupPythonHelperExecutionTests(unittest.TestCase):
    def make_harness(self, root, *, os_id="ubuntu", version_id="24.04"):
        runner_temp = root / "runner-temp"
        runner_temp.mkdir()
        toolcache = runner_temp / "toolcache"
        os_release = root / "os-release"
        os_release.write_text(
            f'ID={os_id}\nVERSION_ID="{version_id}"\n', encoding="utf-8"
        )
        fakebin = root / "fakebin"
        fakebin.mkdir()
        archive, checksum = make_python_archive(root)
        fakebin_path = fakebin
        curl_log = root / "curl.log"
        tar_log = root / "tar.log"
        curl = fakebin_path / "curl"
        curl.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(curl_log))}\n"
            "output=''\n"
            "while [[ $# -gt 0 ]]; do\n"
            "  if [[ \"$1\" == \"-o\" ]]; then output=\"$2\"; shift 2; continue; fi\n"
            "  shift\n"
            "done\n"
            "[[ -n \"${output}\" ]]\n"
            "cp \"${FAKE_ARCHIVE_SOURCE}\" \"${output}\"\n",
            encoding="utf-8",
        )
        curl.chmod(0o755)
        tar_binary = shutil.which("tar")
        tar = fakebin_path / "tar"
        tar.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(tar_log))}\n"
            f"exec {shlex.quote(tar_binary)} \"$@\"\n",
            encoding="utf-8",
        )
        tar.chmod(0o755)
        github_path = root / "github_path"
        github_env = root / "github_env"
        github_output = root / "github_output"
        for path in (github_path, github_env, github_output):
            path.write_text("", encoding="utf-8")
        environment = {
            "PATH": f"{fakebin}:/usr/bin:/bin",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "AGENT_TOOLSDIRECTORY": str(toolcache),
            "GITHUB_PATH": str(github_path),
            "GITHUB_ENV": str(github_env),
            "GITHUB_OUTPUT": str(github_output),
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
            "PYTHON_SETUP_VERSION": "3.13.12",
            "PYTHON_SETUP_ARCHITECTURE": "x64",
            "PYTHON_SETUP_CHECK_LATEST": "false",
            "PYTHON_SETUP_UPDATE_ENVIRONMENT": "true",
            "PYTHON_SETUP_OS_RELEASE": str(os_release),
            "FAKE_ARCHIVE_SOURCE": str(archive),
        }
        return environment, toolcache, github_path, github_env, github_output, archive, checksum, curl_log, tar_log

    def run_helper(self, script_path, environment, overrides=None):
        env = dict(environment)
        if overrides:
            env.update(overrides)
        return subprocess.run(
            ["/bin/bash", "-ec", str(script_path)],
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_checksum_mismatch_fails_before_extraction_or_activation(self):
        if os.geteuid() == 0:
            self.skipTest("helper rejects root")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                toolcache,
                github_path,
                github_env,
                github_output,
                _,
                _,
                curl_log,
                tar_log,
            ) = self.make_harness(root)
            result = self.run_helper(HELPER_PATH, environment)
            self.assertNotEqual(result.returncode, 0)
            output = result.stdout + result.stderr
            self.assertIn("checksum mismatch", output)
            self.assertIn(PYTHON_2404_ASSET, output)
            self.assertTrue(curl_log.exists())
            self.assertFalse(tar_log.exists())
            self.assertFalse((toolcache / "Python").exists())
            self.assertEqual(github_path.read_text(encoding="utf-8"), "")
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")

    def test_ubuntu_2204_asset_selection_is_exact_and_checksum_pinned(self):
        if os.geteuid() == 0:
            self.skipTest("helper rejects root")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                toolcache,
                github_path,
                github_env,
                github_output,
                _,
                _,
                curl_log,
                tar_log,
            ) = self.make_harness(root, version_id="22.04")
            result = self.run_helper(HELPER_PATH, environment)
            self.assertNotEqual(result.returncode, 0)
            output = result.stdout + result.stderr
            self.assertIn("checksum mismatch", output)
            self.assertIn(PYTHON_2204_ASSET, output)
            self.assertIn(PYTHON_2204_ASSET, curl_log.read_text(encoding="utf-8"))
            self.assertFalse(tar_log.exists())
            self.assertFalse((toolcache / "Python").exists())
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")

    def test_unsupported_platform_fails_before_download_or_extraction(self):
        if os.geteuid() == 0:
            self.skipTest("helper rejects root")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                toolcache,
                github_path,
                github_env,
                github_output,
                _,
                _,
                curl_log,
                tar_log,
            ) = self.make_harness(root, version_id="20.04")
            result = self.run_helper(HELPER_PATH, environment)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("approved Ubuntu 24.04 or 22.04 assets", result.stdout + result.stderr)
            self.assertFalse(curl_log.exists())
            self.assertFalse(tar_log.exists())
            self.assertFalse((toolcache / "Python").exists())
            self.assertEqual(github_path.read_text(encoding="utf-8"), "")
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")

    def test_positive_installation_activates_checksum_verified_fixture_in_user_space(self):
        if os.geteuid() == 0:
            self.skipTest("helper rejects root")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                toolcache,
                github_path,
                github_env,
                github_output,
                archive,
                checksum,
                _,
                _,
            ) = self.make_harness(root)
            helper_source = HELPER_PATH.read_text(encoding="utf-8")
            del archive
            adapted = helper_source.replace(PYTHON_2404_SHA256, checksum)
            script_path = root / "setup-python.sh"
            script_path.write_text(adapted, encoding="utf-8")
            script_path.chmod(0o755)
            result = self.run_helper(script_path, environment)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
            install_dir = toolcache / "Python" / "3.13.12" / "x64"
            python_path = install_dir / "bin" / "python"
            self.assertEqual(
                github_output.read_text(encoding="utf-8").splitlines(),
                [f"python-path={python_path}", "python-version=3.13.12"],
            )
            self.assertEqual(
                github_path.read_text(encoding="utf-8").splitlines(),
                [str(install_dir), str(install_dir / "bin")],
            )
            env_lines = github_env.read_text(encoding="utf-8").splitlines()
            for expected in (
                f"pythonLocation={install_dir}",
                f"PKG_CONFIG_PATH={install_dir}/lib/pkgconfig",
                f"Python_ROOT_DIR={install_dir}",
                f"Python2_ROOT_DIR={install_dir}",
                f"Python3_ROOT_DIR={install_dir}",
                f"LD_LIBRARY_PATH={install_dir}/lib",
            ):
                self.assertIn(expected, env_lines)
            self.assertTrue(python_path.is_symlink())
            self.assertEqual(os.path.realpath(python_path), str(install_dir / "bin" / "python3.13"))
            self.assertTrue((install_dir / "python").is_symlink())
            self.assertTrue((install_dir / "lib" / "libpython3.13.so.1.0").is_file())
            self.assertTrue(os.access(install_dir / "bin" / "python3.13", os.X_OK))
            self.assertEqual(list((root / "runner-temp").glob("setup-python.*")), [])
            self.assertIn("Checksum-verified Python 3.13.12 installed", result.stdout)

    def test_runtime_validation_failure_leaves_no_active_runtime(self):
        if os.geteuid() == 0:
            self.skipTest("helper rejects root")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            runner_temp = root / "runner-temp"
            runner_temp.mkdir()
            toolcache = runner_temp / "toolcache"
            os_release = root / "os-release"
            os_release.write_text('ID=ubuntu\nVERSION_ID="24.04"\n', encoding="utf-8")
            archive, checksum = make_python_archive(root, python_exit=1)
            fakebin = root / "fakebin"
            fakebin.mkdir()
            curl = fakebin / "curl"
            curl.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "output=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == \"-o\" ]]; then output=\"$2\"; shift 2; continue; fi\n"
                "  shift\n"
                "done\n"
                "cp \"${FAKE_ARCHIVE_SOURCE}\" \"${output}\"\n",
                encoding="utf-8",
            )
            curl.chmod(0o755)
            github_path = root / "github_path"
            github_env = root / "github_env"
            github_output = root / "github_output"
            for path in (github_path, github_env, github_output):
                path.write_text("", encoding="utf-8")
            helper_source = HELPER_PATH.read_text(encoding="utf-8")
            script_path = root / "setup-python.sh"
            script_path.write_text(helper_source.replace(PYTHON_2404_SHA256, checksum), encoding="utf-8")
            script_path.chmod(0o755)
            environment = {
                "PATH": f"{fakebin}:/usr/bin:/bin",
                "HOME": str(root),
                "RUNNER_TEMP": str(runner_temp),
                "AGENT_TOOLSDIRECTORY": str(toolcache),
                "GITHUB_PATH": str(github_path),
                "GITHUB_ENV": str(github_env),
                "GITHUB_OUTPUT": str(github_output),
                "RUNNER_OS": "Linux",
                "RUNNER_ARCH": "X64",
                "PYTHON_SETUP_VERSION": "3.13.12",
                "PYTHON_SETUP_ARCHITECTURE": "x64",
                "PYTHON_SETUP_CHECK_LATEST": "false",
                "PYTHON_SETUP_UPDATE_ENVIRONMENT": "true",
                "PYTHON_SETUP_OS_RELEASE": str(os_release),
                "FAKE_ARCHIVE_SOURCE": str(archive),
            }
            result = self.run_helper(script_path, environment)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("runtime validation failed before activation", result.stdout + result.stderr)
            self.assertFalse((toolcache / "Python" / "3.13.12" / "x64").exists())
            self.assertEqual(github_path.read_text(encoding="utf-8"), "")
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")
            self.assertEqual(list(runner_temp.glob("setup-python.*")), [])


class BuildxDockerProvisioningExecutionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = WORKFLOW_PATH.read_text(encoding="utf-8")
        steps = extract_steps(extract_job(text, "build-scan"))
        cls.provision_script = extract_run_script(
            extract_step(steps, "Provision checksum-verified Docker Buildx plugin")
        )
        cls.builder_script = extract_run_script(
            extract_step(steps, "Create pinned Docker Buildx builder")
        )

    def make_provision_harness(self, root):
        runner_temp = root / "runner-temp"
        runner_temp.mkdir()
        fakebin = root / "fakebin"
        fakebin.mkdir()
        plugin_payload = b"#!/bin/sh\nprintf 'github.com/docker/buildx v0.39.1 0123456\\n'\n"
        fixture = root / "buildx-fixture"
        fixture.write_bytes(plugin_payload)
        checksum = hashlib.sha256(plugin_payload).hexdigest()
        curl = fakebin / "curl"
        curl.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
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
            "cp \"${FAKE_ARCHIVE_SOURCE}\" \"${output}\"\n",
            encoding="utf-8",
        )
        curl.chmod(0o755)
        docker_log = root / "docker.log"
        docker = fakebin / "docker"
        docker.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            f"printf '%s|%s\\n' \"${{DOCKER_CONFIG:-}}\" \"$*\" >> {shlex.quote(str(docker_log))}\n"
            "if [[ \"$1\" == \"buildx\" && \"$2\" == \"version\" ]]; then\n"
            "  [[ -x \"${DOCKER_CONFIG}/cli-plugins/docker-buildx\" ]] || exit 1\n"
            "  printf 'github.com/docker/buildx v0.39.1 0123456\\n'\n"
            "  exit 0\n"
            "fi\n"
            "exit 1\n",
            encoding="utf-8",
        )
        docker.chmod(0o755)
        github_env = root / "github_env"
        github_output = root / "github_output"
        github_env.write_text("", encoding="utf-8")
        github_output.write_text("", encoding="utf-8")
        environment = {
            "PATH": f"{fakebin}:/usr/bin:/bin",
            "HOME": str(root),
            "RUNNER_TEMP": str(runner_temp),
            "GITHUB_ENV": str(github_env),
            "GITHUB_OUTPUT": str(github_output),
            "BUILDX_VERSION": BUILDX_VERSION,
            "BUILDX_ASSET_NAME": BUILDX_ASSET,
            "BUILDX_LINUX_AMD64_SHA256": checksum,
            "FAKE_ARCHIVE_SOURCE": str(fixture),
        }
        return environment, runner_temp, github_env, github_output, docker_log, fixture, checksum

    def run_provision(self, environment, overrides=None):
        env = dict(environment)
        if overrides:
            env.update(overrides)
        return subprocess.run(
            ["/bin/bash", "-ec", self.provision_script],
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_provisions_checksum_verified_plugin_with_docker_config_before_execution(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                runner_temp,
                github_env,
                github_output,
                docker_log,
                fixture,
                checksum,
            ) = self.make_provision_harness(root)
            result = self.run_provision(environment)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
            outputs = github_output.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(outputs), 2)
            docker_config = outputs[0].split("=", 1)[1]
            plugin_path = outputs[1].split("=", 1)[1]
            self.assertEqual(outputs[0], f"docker-config={docker_config}")
            self.assertEqual(outputs[1], f"buildx-bin={plugin_path}")
            self.assertEqual(Path(docker_config).parent.parent, runner_temp)
            self.assertRegex(Path(docker_config).parent.name, r"^docker-publish-buildx\.")
            self.assertEqual(plugin_path, f"{docker_config}/cli-plugins/docker-buildx")
            self.assertTrue(Path(plugin_path).is_file())
            self.assertEqual(Path(plugin_path).read_bytes(), fixture.read_bytes())
            self.assertTrue(os.access(plugin_path, os.X_OK))
            self.assertFalse(Path(docker_config).parent.joinpath("tmp", BUILDX_ASSET).exists())
            self.assertEqual(
                github_env.read_text(encoding="utf-8").splitlines(),
                [f"DOCKER_CONFIG={docker_config}"],
            )
            log_lines = docker_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(log_lines), 1)
            self.assertEqual(log_lines[0], f"{docker_config}|buildx version")
            self.assertEqual(checksum, hashlib.sha256(fixture.read_bytes()).hexdigest())
            self.assertEqual(
                BUILDX_SHA256,
                "903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4",
            )

    def test_checksum_mismatch_refuses_install_and_execution(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                runner_temp,
                github_env,
                github_output,
                docker_log,
                _,
                _,
            ) = self.make_provision_harness(root)
            result = self.run_provision(
                environment, {"BUILDX_LINUX_AMD64_SHA256": "0" * 64}
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("checksum mismatch", result.stdout + result.stderr)
            self.assertFalse(docker_log.exists())
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")
            installed = list(
                runner_temp.glob("docker-publish-buildx.*/config/cli-plugins/docker-buildx")
            )
            self.assertEqual(installed, [])

    def test_download_failure_reports_sanitized_tool_and_stage_without_activation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (
                environment,
                runner_temp,
                github_env,
                github_output,
                docker_log,
                _,
                _,
            ) = self.make_provision_harness(root)
            result = self.run_provision(environment, {"FAKE_CURL_FAIL": "1"})
            self.assertNotEqual(result.returncode, 0)
            output = result.stdout + result.stderr
            self.assertIn("::error::", output)
            self.assertIn("download stage", output)
            self.assertIn("download failed", output)
            self.assertIn("buildx", output.lower())
            self.assertNotIn("UNTRUSTED-DOWNLOAD-DIAGNOSTIC", output)
            self.assertNotIn("https://", output)
            self.assertNotIn(str(runner_temp), output)
            self.assertFalse(docker_log.exists())
            self.assertEqual(github_env.read_text(encoding="utf-8"), "")
            self.assertEqual(github_output.read_text(encoding="utf-8"), "")
            self.assertEqual(
                list(
                    runner_temp.glob(
                        "docker-publish-buildx.*/config/cli-plugins/docker-buildx"
                    )
                ),
                [],
            )

    def test_version_or_asset_mismatch_fails_before_download_or_install(self):
        cases = (
            {"BUILDX_VERSION": "v0.39.2"},
            {"BUILDX_ASSET_NAME": "buildx-v0.39.1.linux-arm64"},
            {"BUILDX_LINUX_AMD64_SHA256": "not-a-digest"},
        )
        for overrides in cases:
            with self.subTest(overrides=overrides):
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    (
                        environment,
                        runner_temp,
                        github_env,
                        github_output,
                        docker_log,
                        _,
                        _,
                    ) = self.make_provision_harness(root)
                    result = self.run_provision(environment, overrides)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(docker_log.exists())
                    self.assertEqual(github_env.read_text(encoding="utf-8"), "")
                    self.assertEqual(github_output.read_text(encoding="utf-8"), "")
                    self.assertEqual(
                        list(
                            runner_temp.glob(
                                "docker-publish-buildx.*/config/cli-plugins/docker-buildx"
                            )
                        ),
                        [],
                    )

    def test_builder_creation_uses_pinned_driver_buildkit_digest_and_platform(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            fakebin = root / "fakebin"
            fakebin.mkdir()
            docker_log = root / "docker.log"
            docker = fakebin / "docker"
            docker.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                f"printf '%s\\n' \"$*\" >> {shlex.quote(str(docker_log))}\n",
                encoding="utf-8",
            )
            docker.chmod(0o755)
            github_output = root / "github_output"
            github_output.write_text("", encoding="utf-8")
            environment = {
                "PATH": f"{fakebin}:/usr/bin:/bin",
                "HOME": str(root),
                "DOCKER_CONFIG": str(root / "docker-config"),
                "GITHUB_OUTPUT": str(github_output),
                "GITHUB_RUN_ID": "42",
                "GITHUB_RUN_ATTEMPT": "2",
            }
            result = subprocess.run(
                ["/bin/bash", "-ec", self.builder_script],
                env=environment,
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
            self.assertEqual(
                github_output.read_text(encoding="utf-8").splitlines(),
                ["name=docker-publish-buildx-42-2"],
            )
            self.assertEqual(
                docker_log.read_text(encoding="utf-8").splitlines(),
                [
                    "buildx create --name docker-publish-buildx-42-2 "
                    "--driver docker-container "
                    f"--driver-opt image={BUILDKIT_IMAGE} "
                    "--platform linux/amd64 --use"
                ],
            )
            missing = subprocess.run(
                ["/bin/bash", "-ec", self.builder_script],
                env={key: value for key, value in environment.items() if key != "DOCKER_CONFIG"},
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertNotEqual(missing.returncode, 0)


if __name__ == "__main__":
    unittest.main()
