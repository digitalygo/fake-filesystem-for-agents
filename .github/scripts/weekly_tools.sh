#!/usr/bin/env bash
set -euo pipefail
umask 077

: "${SCRATCH:?SCRATCH is required}"
case "${SCRATCH}" in
  /*) ;;
  *) echo "SCRATCH must be an absolute path" >&2; exit 1 ;;
esac

mkdir -p \
  "${SCRATCH}/bin" \
  "${SCRATCH}/work" \
  "${SCRATCH}/reports" \
  "${SCRATCH}/cache" \
  "${SCRATCH}/docker" \
  "${SCRATCH}/home" \
  "${SCRATCH}/tmp"
chmod 700 "${SCRATCH}" "${SCRATCH}/bin" "${SCRATCH}/work" "${SCRATCH}/reports" \
  "${SCRATCH}/cache" "${SCRATCH}/docker" "${SCRATCH}/home" "${SCRATCH}/tmp"

tool_failure() {
  printf '::error::Weekly tool provisioning failed at %s stage for %s: %s\n' "$2" "$1" "$3" >&2
  exit 1
}

fetch_tool() {
  local name="$1"
  local url="$2"
  local checksum="$3"
  local archive="${SCRATCH}/tmp/${name}.tar.gz"
  rm -f "${archive}"
  if ! curl \
    --proto '=https' \
    --proto-redir '=https' \
    --tlsv1.2 \
    --fail \
    --silent \
    --show-error \
    --location \
    --connect-timeout 10 \
    --max-time 45 \
    --retry 3 \
    --retry-delay 2 \
    --retry-max-time 90 \
    "${url}" \
    -o "${archive}" >/dev/null 2>&1; then
    rm -f "${archive}"
    tool_failure "${name}" "download" "download failed; refusing extraction and execution"
  fi
  if ! printf '%s  %s\n' "${checksum}" "${archive}" | sha256sum --check --status - >/dev/null 2>&1; then
    rm -f "${archive}"
    tool_failure "${name}" "checksum" "checksum mismatch; refusing extraction and execution"
  fi
  if ! tar -xzf "${archive}" -C "${SCRATCH}/bin" "${name}" >/dev/null 2>&1; then
    rm -f "${archive}" "${SCRATCH}/bin/${name}"
    tool_failure "${name}" "extraction" "extraction failed; refusing execution"
  fi
  rm -f "${archive}"
}

CRANE_VERSION="v0.22.1"
CRANE_SHA256="0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0"
TRIVY_VERSION="v0.77.0"
TRIVY_SHA256="c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6"

fetch_tool \
  crane \
  "https://github.com/google/go-containerregistry/releases/download/${CRANE_VERSION}/go-containerregistry_Linux_x86_64.tar.gz" \
  "${CRANE_SHA256}"
fetch_tool \
  trivy \
  "https://github.com/aquasecurity/trivy/releases/download/${TRIVY_VERSION}/trivy_${TRIVY_VERSION#v}_Linux-64bit.tar.gz" \
  "${TRIVY_SHA256}"

chmod 755 "${SCRATCH}/bin/crane" "${SCRATCH}/bin/trivy"
crane_version="$(
  env -i \
    HOME="${SCRATCH}/home" \
    PATH="${SCRATCH}/bin:/usr/bin:/bin" \
    "${SCRATCH}/bin/crane" version
  printf x
)"
if [[ "${crane_version}" != $'0.22.1\nx' ]]; then
  tool_failure "crane" "version" "unexpected crane version output; refusing execution"
fi
if ! env -i \
  HOME="${SCRATCH}/home" \
  PATH="${SCRATCH}/bin:/usr/bin:/bin" \
  TRIVY_CACHE_DIR="${SCRATCH}/version-cache" \
  "${SCRATCH}/bin/trivy" --version | grep -Fx 'Version: 0.77.0' >/dev/null; then
  tool_failure "trivy" "version" "unexpected trivy version output; refusing execution"
fi
