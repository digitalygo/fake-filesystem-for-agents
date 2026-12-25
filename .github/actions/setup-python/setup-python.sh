#!/usr/bin/env bash
set -euo pipefail

umask 077

fail() {
  printf '::error::%s\n' "$1" >&2
  exit 1
}

version="${PYTHON_SETUP_VERSION:-}"
architecture="${PYTHON_SETUP_ARCHITECTURE:-}"
check_latest="${PYTHON_SETUP_CHECK_LATEST:-}"
update_environment="${PYTHON_SETUP_UPDATE_ENVIRONMENT:-}"

[[ "${version}" == "3.13.12" ]] || fail "Python setup requires exact python-version 3.13.12"
[[ "${architecture}" == "x64" ]] || fail "Python setup requires exact architecture x64"
[[ "${check_latest}" == "false" ]] || fail "Python setup requires check-latest false"
[[ "${update_environment}" == "true" ]] || fail "Python setup requires update-environment true"
[[ "${EUID}" -ne 0 ]] || fail "Python setup requires a non-root runner user"
[[ "${RUNNER_OS:-}" == "Linux" && "${RUNNER_ARCH:-}" == "X64" ]] || fail "Python setup requires a GitHub-hosted Linux X64 runner"
[[ "$(uname -s)" == "Linux" && "$(uname -m)" == "x86_64" ]] || fail "Python setup requires a Linux x86_64 host"
[[ -n "${GITHUB_PATH:-}" && -n "${GITHUB_ENV:-}" && -n "${GITHUB_OUTPUT:-}" ]] || fail "Python setup requires GITHUB_PATH, GITHUB_ENV, and GITHUB_OUTPUT"

for tool in bash curl ln mkdir mktemp mv readlink rm sha256sum tar uname; do
  command -v "${tool}" >/dev/null 2>&1 || fail "Python setup missing host prerequisite: ${tool}"
done

runner_temp="${RUNNER_TEMP:-}"
[[ "${runner_temp}" == /* && -d "${runner_temp}" ]] || fail "Python setup requires an absolute job-scoped RUNNER_TEMP directory"

os_release="${PYTHON_SETUP_OS_RELEASE:-/etc/os-release}"
[[ -r "${os_release}" ]] || fail "Python setup cannot read the host OS release metadata"

os_id=""
os_version_id=""
while IFS='=' read -r key value; do
  value="${value#\"}"
  value="${value%\"}"
  case "${key}" in
    ID) os_id="${value}" ;;
    VERSION_ID) os_version_id="${value}" ;;
  esac
done < "${os_release}"

case "${os_id}:${os_version_id}" in
  ubuntu:24.04)
    asset_name="python-3.13.12-linux-24.04-x64.tar.gz"
    asset_sha256="2e5c026d1235d7d2358d58416097d2bb65d15685168f5ae0efeb11ddd110f2bf"
    ;;
  ubuntu:22.04)
    asset_name="python-3.13.12-linux-22.04-x64.tar.gz"
    asset_sha256="fcc79ddac5c4c980a388abb14db644fa8325f570720e80e63620fbb4f5f6b307"
    ;;
  *)
    fail "Python setup supports only approved Ubuntu 24.04 or 22.04 assets, got ${os_id:-unknown} ${os_version_id:-unknown}"
    ;;
esac

toolcache_root="${AGENT_TOOLSDIRECTORY:-}"
[[ "${toolcache_root}" == /* ]] || fail "AGENT_TOOLSDIRECTORY must be an absolute job-scoped directory"
case "${toolcache_root}" in
  *$'\n'*|*$'\r'*|*/../*|*/..|../*|..) fail "AGENT_TOOLSDIRECTORY must be a clean absolute path" ;;
esac
[[ "${toolcache_root}" == "${runner_temp%/}/"?* ]] || fail "AGENT_TOOLSDIRECTORY must be under RUNNER_TEMP"

resolved_runner_temp="$(readlink -f "${runner_temp}")"
mkdir -p "${toolcache_root}"
[[ -d "${toolcache_root}" && ! -L "${toolcache_root}" ]] || fail "AGENT_TOOLSDIRECTORY must be a job-scoped directory, not a symlink"
resolved_toolcache_root="$(readlink -f "${toolcache_root}")"
[[ "${resolved_toolcache_root}" == "${resolved_runner_temp}/"?* ]] || fail "AGENT_TOOLSDIRECTORY resolves outside RUNNER_TEMP"

scratch=""
staging=""
cleanup() {
  if [[ -n "${scratch}" ]]; then
    rm -rf -- "${scratch}"
  fi
  if [[ -n "${staging}" ]]; then
    rm -rf -- "${staging}"
  fi
}
trap cleanup EXIT

scratch="$(mktemp -d "${resolved_runner_temp}/setup-python.XXXXXXXX")"
case "${scratch}" in
  "${resolved_runner_temp}"/setup-python.*) ;;
  *) fail "Python setup scratch directory is not job-scoped under RUNNER_TEMP" ;;
esac

release_tag="3.13.12-21673645133"
archive="${scratch}/${asset_name}"
archive_url="https://github.com/actions/python-versions/releases/download/${release_tag}/${asset_name}"

curl -fsSL --proto '=https' --tlsv1.2 --connect-timeout 10 --max-time 45 --retry 3 --retry-delay 2 --retry-max-time 90 -o "${archive}" "${archive_url}" || fail "Failed to download checksum-pinned Python archive ${asset_name}"
[[ -f "${archive}" && ! -L "${archive}" && -s "${archive}" ]] || fail "Downloaded Python archive is not a regular non-empty file"
printf '%s  %s\n' "${asset_sha256}" "${archive}" | sha256sum -c - >/dev/null || fail "Python archive checksum mismatch for ${asset_name}; refusing extraction and activation"
tar -tzf "${archive}" ./bin/python3.13 ./lib/libpython3.13.so.1.0 >/dev/null || fail "Python archive is missing required runtime contents"

python_parent="${resolved_toolcache_root}/Python"
install_dir="${python_parent}/3.13.12/x64"
mkdir -p "${python_parent}/3.13.12"
staging="$(mktemp -d "${python_parent}/.3.13.12-x64.XXXXXXXX")"
case "${staging}" in
  "${python_parent}"/.3.13.12-x64.*) ;;
  *) fail "Python setup staging directory is not job-scoped under AGENT_TOOLSDIRECTORY" ;;
esac

tar -xzf "${archive}" -C "${staging}" ./bin ./lib ./include ./share || fail "Failed to extract checksum-verified Python archive"
rm -f -- "${archive}"
[[ -f "${staging}/bin/python3.13" && -x "${staging}/bin/python3.13" && ! -L "${staging}/bin/python3.13" ]] || fail "Extracted Python interpreter is not a regular executable file"
[[ -f "${staging}/lib/libpython3.13.so.1.0" && ! -L "${staging}/lib/libpython3.13.so.1.0" ]] || fail "Extracted Python shared library is missing"
ln -s ./bin/python3.13 "${staging}/python"
if [[ ! -e "${staging}/bin/python" && ! -L "${staging}/bin/python" ]]; then
  ln -s python3.13 "${staging}/bin/python"
fi
if [[ ! -e "${staging}/bin/python313" && ! -L "${staging}/bin/python313" ]]; then
  ln -s python3.13 "${staging}/bin/python313"
fi

verify_runtime() {
  local root="$1"
  local library_path="${root}/lib"
  local python_path="${root}/bin/python"
  if [[ -n "${LD_LIBRARY_PATH:-}" ]]; then
    library_path="${library_path}:${LD_LIBRARY_PATH}"
  fi
  LD_LIBRARY_PATH="${library_path}" "${python_path}" -I -B - "${root}" <<'PY'
import ssl
import sys
from pathlib import Path

expected_root = Path(sys.argv[1]).resolve(strict=True)
if sys.version_info[:3] != (3, 13, 12):
    raise SystemExit(f"::error::Provisioned Python version mismatch: {sys.version}")
selected = Path(sys.executable).resolve(strict=True)
if not selected.is_relative_to(expected_root):
    raise SystemExit(f"::error::Provisioned Python executable {selected} is outside {expected_root}")
if not ssl.create_default_context().get_ca_certs():
    raise SystemExit("::error::Provisioned Python has no trusted TLS roots")
PY
}

verify_runtime "${staging}" || fail "Checksum-verified Python 3.13.12 runtime validation failed before activation"

rm -rf -- "${install_dir}"
mv -- "${staging}" "${install_dir}"
staging=""
verify_runtime "${install_dir}" || {
  rm -rf -- "${install_dir}"
  fail "Installed Python 3.13.12 runtime validation failed before activation"
}

python_path="${install_dir}/bin/python"
resolved_python="$(readlink -f "${python_path}")"
[[ "${resolved_python}" == "${install_dir}/bin/python3.13" ]] || fail "Provisioned Python interpreter path is not the expected job-scoped binary"

{
  printf 'pythonLocation=%s\n' "${install_dir}"
  printf 'PKG_CONFIG_PATH=%s\n' "${install_dir}/lib/pkgconfig"
  printf 'Python_ROOT_DIR=%s\n' "${install_dir}"
  printf 'Python2_ROOT_DIR=%s\n' "${install_dir}"
  printf 'Python3_ROOT_DIR=%s\n' "${install_dir}"
  if [[ -n "${LD_LIBRARY_PATH:-}" ]]; then
    printf 'LD_LIBRARY_PATH=%s\n' "${install_dir}/lib:${LD_LIBRARY_PATH}"
  else
    printf 'LD_LIBRARY_PATH=%s\n' "${install_dir}/lib"
  fi
} >> "${GITHUB_ENV}"
printf '%s\n' "${install_dir}" >> "${GITHUB_PATH}"
printf '%s\n' "${install_dir}/bin" >> "${GITHUB_PATH}"
printf 'python-path=%s\n' "${python_path}" >> "${GITHUB_OUTPUT}"
printf 'python-version=%s\n' "${version}" >> "${GITHUB_OUTPUT}"
printf 'Checksum-verified Python %s installed at %s from actions/python-versions %s asset %s sha256 %s\n' "${version}" "${install_dir}" "${release_tag}" "${asset_name}" "${asset_sha256}"
