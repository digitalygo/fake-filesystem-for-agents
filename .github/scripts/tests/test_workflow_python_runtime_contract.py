import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
WORKFLOWS = {
    ".github/workflows/ci.yml": ("ci",),
    ".github/workflows/release.yml": ("release",),
    ".github/workflows/trigger-build-privileged.yml": ("trigger-release",),
    ".github/workflows/docker-publish-privileged.yml": (
        "validate",
        "build-scan",
        "promote",
    ),
    ".github/workflows/weekly-vulnerability-monitoring.yml": ("scan", "report"),
}
TRUSTED_AUTOMATION_WORKFLOWS = {
    ".github/workflows/release.yml",
    ".github/workflows/trigger-build-privileged.yml",
    ".github/workflows/docker-publish-privileged.yml",
}


def python_action_use(relative_path):
    if relative_path in TRUSTED_AUTOMATION_WORKFLOWS:
        return "uses: ./.trusted-automation/.github/actions/setup-python"
    return "uses: ./.github/actions/setup-python"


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


def step_env(step):
    env = {}
    inside = False
    for line in step.splitlines():
        if line == "        env:":
            inside = True
            continue
        if not inside:
            continue
        if line.startswith("          ") and ":" in line:
            key, value = line.strip().split(":", 1)
            env[key] = value.strip()
        elif not line.strip():
            continue
        else:
            break
    return env


def run_script(step):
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


def setup_verify_pairs():
    pairs = []
    for relative_path, job_names in WORKFLOWS.items():
        text = (REPO_ROOT / relative_path).read_text(encoding="utf-8")
        action_use = python_action_use(relative_path)
        for job_name in job_names:
            steps = extract_steps(extract_job(text, job_name))
            setup_indices = [
                index for index, step in enumerate(steps) if action_use in step
            ]
            if len(setup_indices) != 1:
                raise AssertionError(f"{relative_path} {job_name} setup-python count")
            setup_index = setup_indices[0]
            pairs.append(
                (
                    relative_path,
                    job_name,
                    steps[setup_index],
                    steps[setup_index + 1],
                )
            )
    return pairs


class TestWorkflowPythonRuntimeContract(unittest.TestCase):
    def test_every_setup_python_pair_verifies_selected_path_in_job_tool_root(self):
        pairs = setup_verify_pairs()
        self.assertEqual(len(pairs), 8)
        for relative_path, job_name, setup, verify in pairs:
            with self.subTest(workflow=relative_path, job=job_name):
                workflow_text = (REPO_ROOT / relative_path).read_text(encoding="utf-8")
                self.assertNotIn("RUNNER_TOOL_CACHE", workflow_text)
                self.assertNotIn("actions/setup-python@", workflow_text)
                self.assertIn(python_action_use(relative_path), setup)
                setup_match = re.search(
                    r"(?m)^        id:\s*([A-Za-z0-9_-]+)\s*$", setup
                )
                self.assertIsNotNone(setup_match)
                assert setup_match is not None
                setup_id = setup_match.group(1)
                self.assertIn("python-version: '3.13.12'", setup)
                self.assertIn("architecture: x64", setup)
                self.assertIn("check-latest: false", setup)
                self.assertIn("update-environment: 'true'", setup)
                setup_env = step_env(setup)
                tool_root_expression = setup_env.get("AGENT_TOOLSDIRECTORY")
                self.assertIsNotNone(tool_root_expression)
                assert tool_root_expression is not None
                self.assertIn(f"toolcache-root: {tool_root_expression}", setup)
                self.assertTrue(tool_root_expression.startswith("${{ runner.temp }}/"))
                self.assertNotIn("RUNNER_TOOL_CACHE", setup_env)
                self.assertIn("Verify Python 3.13.12 runtime", verify.splitlines()[0])
                verify_env = step_env(verify)
                self.assertEqual(
                    verify_env.get("PYTHON_PATH"),
                    f"${{{{ steps.{setup_id}.outputs.python-path }}}}",
                )
                self.assertEqual(
                    verify_env.get("EXPECTED_PYTHON_ROOT"),
                    tool_root_expression,
                )
                self.assertNotIn("RUNNER_TOOL_CACHE", verify_env)
                for key in list(setup_env) + list(verify_env):
                    self.assertFalse(
                        key.startswith("GITHUB_"),
                        f"{relative_path} {job_name} overwrites runner-owned {key}",
                    )
                script = run_script(verify)
                self.assertNotIn("RUNNER_TOOL_CACHE", script)
                self.assertIn("python3 -I -B - <<'PY'", script)
                self.assertIn("sys.version_info[:3] == (3, 13, 12)", script)
                self.assertIn("ssl.create_default_context().get_ca_certs()", script)
                for required in (
                    'os.environ.get("PYTHON_PATH", "")',
                    'os.environ.get("EXPECTED_PYTHON_ROOT", "")',
                    "Path(sys.executable)",
                    ".resolve(strict=True)",
                    "resolved_setup.is_relative_to(resolved_expected_root)",
                    "resolved_selected.is_relative_to(resolved_expected_root)",
                    "resolved_selected != resolved_setup",
                    "setup-python python-path and expected job-scoped Python root are required",
                ):
                    self.assertIn(required, script)

    def test_python_runtime_guard_rejects_missing_escaping_wrong_host_cache_and_same_version_outside_selection(self):
        pairs = setup_verify_pairs()
        self.assertEqual(len(pairs), 8)
        real_python = Path(sys.executable).resolve()
        local_path = os.environ.get("PATH", "/usr/bin:/bin")
        for relative_path, job_name, _, verify in pairs:
            with self.subTest(workflow=relative_path, job=job_name):
                script = run_script(verify)
                with tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    expected_root = root / "python-root"
                    expected_root.mkdir()
                    outside_bin = root / "outside-bin"
                    outside_bin.mkdir()
                    (outside_bin / "python3").symlink_to(real_python)
                    environment = {
                        "PATH": f"{outside_bin}:{local_path}",
                        "HOME": str(root),
                        "PYTHONDONTWRITEBYTECODE": "1",
                    }
                    missing = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env=environment
                        | {"PYTHON_PATH": "", "EXPECTED_PYTHON_ROOT": str(expected_root)},
                        text=True,
                        capture_output=True,
                        check=False,
                    )
                    self.assertNotEqual(missing.returncode, 0)
                    self.assertIn(
                        "python-path and expected job-scoped Python root are required",
                        missing.stdout + missing.stderr,
                    )
                    imported_host_cache = root / "imported-host-toolcache"
                    imported_host_cache.mkdir()
                    imported_host_python = imported_host_cache / "python3"
                    imported_host_python.symlink_to(real_python)
                    self.assertEqual(imported_host_python.resolve(), real_python)
                    wrong_host_cache = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env=environment
                        | {
                            "PATH": f"{imported_host_cache}:{local_path}",
                            "PYTHON_PATH": str(imported_host_python),
                            "EXPECTED_PYTHON_ROOT": str(expected_root),
                        },
                        text=True,
                        capture_output=True,
                        check=False,
                    )
                    self.assertNotEqual(wrong_host_cache.returncode, 0)
                    self.assertIn(
                        "setup-python python-path escapes the expected job-scoped Python root",
                        wrong_host_cache.stdout + wrong_host_cache.stderr,
                    )
                    self.assertNotIn(
                        "version_info",
                        wrong_host_cache.stdout + wrong_host_cache.stderr,
                    )
                    cached_stub = expected_root / "python3"
                    cached_stub.write_text("#!/bin/sh\n", encoding="utf-8")
                    outside = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env=environment
                        | {
                            "PYTHON_PATH": str(cached_stub),
                            "EXPECTED_PYTHON_ROOT": str(expected_root),
                        },
                        text=True,
                        capture_output=True,
                        check=False,
                    )
                    self.assertNotEqual(outside.returncode, 0)
                    self.assertIn(
                        "Selected Python executable is outside the expected job-scoped Python root",
                        outside.stdout + outside.stderr,
                    )
                    self.assertNotIn("version_info", outside.stdout + outside.stderr)
                    symlink_bin = expected_root / "bin"
                    symlink_bin.mkdir()
                    symlink_python = symlink_bin / "python3"
                    symlink_python.symlink_to(real_python)
                    escaping = subprocess.run(
                        ["/bin/bash", "-ec", script],
                        env=environment
                        | {
                            "PATH": f"{symlink_bin}:{local_path}",
                            "PYTHON_PATH": str(symlink_python),
                            "EXPECTED_PYTHON_ROOT": str(expected_root),
                        },
                        text=True,
                        capture_output=True,
                        check=False,
                    )
                    self.assertNotEqual(escaping.returncode, 0)
                    self.assertIn(
                        "setup-python python-path escapes the expected job-scoped Python root",
                        escaping.stdout + escaping.stderr,
                    )


if __name__ == "__main__":
    unittest.main()
