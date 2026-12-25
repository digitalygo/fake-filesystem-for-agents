"""Exact-digest scan report validation and sanitized publish-gate diagnostics."""
from __future__ import annotations

import json
import re
from dataclasses import dataclass

DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}\Z")
IMAGE_RE = re.compile(
    r"^[a-z0-9]+(?:[._-][a-z0-9]+)*(?::[0-9]+)?/"
    r"[a-z0-9]+(?:[._/-][a-z0-9]+)*\Z"
)
REFERENCE_RE = re.compile(
    r"^(?P<image>[a-z0-9]+(?:[._-][a-z0-9]+)*(?::[0-9]+)?/"
    r"[a-z0-9]+(?:[._/-][a-z0-9]+)*)@(?P<digest>sha256:[0-9a-f]{64})\Z"
)
PLATFORM_RE = re.compile(r"^(?P<os>[a-z0-9]+)/(?P<arch>[a-z0-9]+)\Z")
BLOCKING_SEVERITIES = frozenset({"HIGH", "CRITICAL"})
KNOWN_SEVERITIES = frozenset({"UNKNOWN", "LOW", "MEDIUM", "HIGH", "CRITICAL"})
SCHEMA_VERSION = 2
CONTAINER_IMAGE_TYPE = "container_image"
SUPPORTED_PLATFORM = "linux/amd64"
MAX_FIELD_LENGTH = 160
MAX_LOG_BYTES = 262144

CAUSE_DB = (
    "DB download/cache failure: Trivy vulnerability database could not be "
    "downloaded, updated, or cached"
)
CAUSE_CREDENTIALS = (
    "registry credentials failure: registry authentication or credentials failed"
)
CAUSE_ACCESS = (
    "registry access failure: registry denied access to the scan target"
)
CAUSE_MISSING = (
    "registry missing artifact: scan target, manifest, or tag was not found"
)
CAUSE_NETWORK = (
    "registry network failure: registry connection or name resolution failed"
)
CAUSE_TIMEOUT = (
    "network timeout: registry or vulnerability database request timed out"
)
CAUSE_OUTPUT = (
    "output/error configuration failure: scanner flags, configuration, or "
    "report output failed"
)
CAUSE_OUTPUT_LOG = (
    "output/error configuration failure: scanner log is missing or unreadable"
)
CAUSE_UNKNOWN = (
    "unknown scanner failure: bounded cause unavailable; troubleshooting: check "
    "scanner flags, configuration, registry credentials and access, network, "
    "and vulnerability DB cache"
)


def _pattern(template: str) -> re.Pattern[str]:
    return re.compile(template, re.IGNORECASE)


DB_PATTERNS = (
    _pattern(
        r"\b(?:vulnerability\s+database|vulnerability\s+db|trivy[-_ ]?db|"
        r"db\s+(?:download|update|cache|init|schema|migration|lock|connection))\b"
    ),
    _pattern(
        r"\b(?:failed|unable)\s+to\s+(?:download|update|fetch|init|initialize|"
        r"open|load|create|write|migrate|lock)\b[^\n]{0,120}\b(?:db|database|cache)\b"
    ),
    _pattern(r"\b(?:download|downloading)\b[^\n]{0,80}\b(?:db|database)\b"),
    _pattern(
        r"\bcache(?:\s+(?:dir|directory|path|lock))?\b[^\n]{0,80}\b(?:error|"
        r"fail(?:ed|ure)?|corrupt|lock(?:ed)?|unavailable|miss(?:ing)?|"
        r"permission|denied|no\s+space|read[- ]only|not\s+found|create|open|"
        r"writ(?:e|able)|unwritable|init)\b"
    ),
    _pattern(
        r"\b(?:error|fail(?:ed|ure)?|unable|corrupt|locked|unavailable)\b"
        r"[^\n]{0,80}\b(?:db|database|cache)\b"
    ),
    _pattern(
        r"\b(?:db|database)\b[^\n]{0,80}\b(?:error|fail(?:ed|ure)?|"
        r"unavailable|corrupt|locked|download|update|cache|init|open|timeout)\b"
    ),
    _pattern(r"\bno\s+space\s+left\s+on\s+device\b"),
    _pattern(r"\bdatabase\s+is\s+locked\b|\bbolt\b[^\n]{0,40}\b(?:open|error|fail|corrupt|timeout)\b"),
)

OUTPUT_CONFIG_PATTERNS = (
    _pattern(
        r"\b(?:unknown|unsupported|unrecognized)\s+(?:flag|option|argument)\b|"
        r"\bflag\s+provided\s+but\s+not\s+defined\b|\binvalid\s+flag\b|"
        r"\bflag\s+needs\s+an\s+argument\b|\bbad\s+flag\s+syntax\b"
    ),
    _pattern(
        r"\binvalid\s+(?:argument|value|configuration|config|option)\b|"
        r"\bincorrect\s+usage\b|\busage:\s+trivy\b|"
        r"\bmissing\s+(?:required\s+)?(?:argument|flag|parameter|value)\b|"
        r"\binvalid\b[^\n]{0,40}\b(?:output|report|format|flag|config)\b|"
        r"\bunexpected\s+(?:flag|argument|output|report)\b|"
        r"\bfailed\s+to\s+parse\b[^\n]{0,60}\b(?:flag|arg|config|option)\b"
    ),
    _pattern(
        r"\b(?:failed|unable)\s+to\s+(?:write|create|open|save|encode|marshal|"
        r"serialize)\b[^\n]{0,120}\b(?:output|report|result|json|file|path)\b"
    ),
    _pattern(
        r"\b(?:output|report)\b[^\n]{0,60}\b(?:error|fail(?:ed|ure)?|not\s+found|"
        r"missing|empty|invalid|unwritable|permission)\b"
    ),
    _pattern(
        r"\b(?:failed|unable)\s+to\s+(?:load|read|parse|decode)\b[^\n]{0,120}"
        r"\bconfig(?:uration)?\b|\bconfig(?:uration)?\s+(?:error|fail(?:ed|ure)?|"
        r"invalid|missing|not\s+found)\b"
    ),
    _pattern(
        r"\byaml:|\bjson:\s+cannot\s+unmarshal\b|\bfailed\s+to\s+unmarshal\b|"
        r"\bmalformed\s+(?:json|yaml|config|report)\b|\binvalid\s+report\b"
    ),
)

TIMEOUT_PATTERNS = (
    _pattern(
        r"\b(?:i/o\s+timeout|context\s+deadline\s+exceeded|deadline\s+exceeded|"
        r"timed?\s*out|timeout)\b"
    ),
)

CREDENTIAL_PATTERNS = (
    _pattern(
        r"\bunauthori[sz]ed\b|\b401\b|\bauthentication\s+(?:required|failed|error)\b|"
        r"\bfailed\s+to\s+authenticate\b|\bbad\s+credentials\b|"
        r"\binvalid\s+credentials\b|\bcredentials?\b[^\n]{0,40}\b(?:invalid|"
        r"missing|required|rejected|failed|error)\b|"
        r"\bfailed\s+to\s+authorize\b|\bauthorization\s+failed\b|"
        r"\bno\s+basic\s+auth\s+credentials\b|"
        r"\b(?:incorrect|invalid)\s+username\s+or\s+password\b|"
        r"\busername\s+and\s+password\s+required\b|"
        r"\baccess\s+denied\s+due\s+to\s+credentials\b"
    ),
)

ACCESS_PATTERNS = (
    _pattern(
        r"\b403\b|\bforbidden\b|\brequested\s+access\s+to\s+the\s+resource\s+"
        r"is\s+denied\b|\bpull\s+access\s+denied\b|\baccess\s+denied\b|"
        r"\bdenied\b[^\n]{0,40}\baccess\b|\binsufficient_scope\b|"
        r"\bpermission\s+denied\b[^\n]{0,80}\b(?:registry|image|manifest|"
        r"repository|pull|tag|digest|ghcr|docker)\b|"
        r"\b(?:registry|image|manifest|repository|pull|tag|digest|ghcr|docker)\b"
        r"[^\n]{0,80}\bpermission\s+denied\b"
    ),
)

MISSING_PATTERNS = (
    _pattern(
        r"\bmanifest[_-]?(?:unknown|not\s+found)\b|\bmanifest\s+unknown\b|"
        r"\bname[_-]?unknown\b|\brepository\s+name\s+not\s+known\b|"
        r"\brepository\s+not\s+found\b|\b(?:tag|image|digest)\s+(?:not\s+found|"
        r"does\s+not\s+exist|missing)\b|\bno\s+such\s+(?:manifest|image|"
        r"repository|tag|digest)\b|\b404\b"
    ),
    _pattern(
        r"\b(?:registry|manifest|image|repository|tag|digest|ghcr\.io|docker\.io)\b"
        r"[^\n]{0,80}\bnot\s+found\b|\bnot\s+found\b[^\n]{0,80}"
        r"\b(?:registry|manifest|image|repository|tag|digest|ghcr\.io|docker\.io)\b"
    ),
)

NETWORK_PATTERNS = (
    _pattern(
        r"\bconnection\s+(?:refused|reset(?:\s+by\s+peer)?|closed|aborted)\b|"
        r"\bbroken\s+pipe\b|\bunexpected\s+eof\b|\bnetwork\s+is\s+unreachable\b|"
        r"\bno\s+route\s+to\s+host\b|\bno\s+such\s+host\b|"
        r"\btemporary\s+failure\s+in\s+name\s+resolution\b|\bdns\b|"
        r"\bdial\s+tcp\b|\btls\s+handshake\b|\bx509:|\bcertificate\b|"
        r"\bbad\s+gateway\b|\bservice\s+unavailable\b|\bgateway\s+timeout\b|"
        r"\binternal\s+server\s+error\b|\b50[0234]\b|\bproxyconnect\b|"
        r"\bremote\s+error\b"
    ),
)

OUTPUT_FALLBACK_PATTERNS = (
    _pattern(
        r"\bno\s+such\s+file\s+or\s+directory\b|\bpermission\s+denied\b|"
        r"\bread[- ]only\s+file\s+system\b|\bnot\s+a\s+directory\b|"
        r"\bdisk\s+quota\b"
    ),
)


class ScanValidationError(ValueError):
    pass


@dataclass(frozen=True)
class VulnerabilityFinding:
    vulnerability_id: str
    package: str
    installed_version: str
    severity: str
    fixed_version: str


@dataclass(frozen=True)
class SecretFinding:
    rule_id: str
    severity: str


@dataclass(frozen=True)
class ScanEvaluation:
    reference: str
    component: str | None
    platform: str
    vulnerability_findings: tuple[VulnerabilityFinding, ...]
    secret_findings: tuple[SecretFinding, ...]
    operational_failures: tuple[str, ...]

    @property
    def failed(self) -> bool:
        return bool(
            self.vulnerability_findings
            or self.secret_findings
            or self.operational_failures
        )


def _sanitize(value: object) -> str:
    if not isinstance(value, str):
        value = "" if value is None else str(value)
    cleaned = "".join(
        character if character.isprintable() and character not in "\r\n\t" else "?"
        for character in value
    ).strip()
    if not cleaned:
        return "<unknown>"
    if len(cleaned) > MAX_FIELD_LENGTH:
        return cleaned[:MAX_FIELD_LENGTH] + "..."
    return cleaned


def parse_expected_reference(reference: str) -> tuple[str, str]:
    if not isinstance(reference, str):
        raise ScanValidationError("expected scan reference is missing")
    match = REFERENCE_RE.fullmatch(reference)
    if match is None:
        raise ScanValidationError(
            "expected scan reference is not a canonical "
            "repository@sha256 digest reference"
        )
    return match.group("image"), match.group("digest")


def validate_platform(platform: str) -> str:
    match = PLATFORM_RE.fullmatch(platform or "")
    if match is None:
        raise ScanValidationError("scan platform is malformed; expected os/arch")
    if platform != SUPPORTED_PLATFORM:
        raise ScanValidationError(
            f"scan platform is unsupported; expected {SUPPORTED_PLATFORM}"
        )
    return platform


def _validate_identity(
    report: object,
    *,
    expected_reference: str,
    expected_platform: str,
    label: str,
) -> list[object]:
    if not isinstance(report, dict):
        raise ScanValidationError(f"{label} scan report is not a JSON object")
    if report.get("SchemaVersion") != SCHEMA_VERSION:
        raise ScanValidationError(
            f"{label} scan report has an unsupported SchemaVersion"
        )
    artifact_name = report.get("ArtifactName")
    if not isinstance(artifact_name, str) or artifact_name != expected_reference:
        raise ScanValidationError(
            f"{label} scan covered an unexpected artifact instead of the "
            f"exact published digest reference {expected_reference!r}"
        )
    if report.get("ArtifactType") != CONTAINER_IMAGE_TYPE:
        raise ScanValidationError(
            f"{label} scan was not produced against a container image"
        )
    metadata = report.get("Metadata")
    if not isinstance(metadata, dict):
        raise ScanValidationError(
            f"{label} scan report has no identity metadata"
        )
    expected_image, expected_digest = parse_expected_reference(expected_reference)
    image_id = metadata.get("ImageID")
    if not isinstance(image_id, str) or DIGEST_RE.fullmatch(image_id) is None:
        raise ScanValidationError(
            f"{label} scan report metadata has no valid ImageID digest"
        )
    repo_digests = metadata.get("RepoDigests")
    if not isinstance(repo_digests, list) or not repo_digests:
        raise ScanValidationError(
            f"{label} scan report metadata has no RepoDigests"
        )
    for entry in repo_digests:
        if not isinstance(entry, str) or "@" not in entry:
            raise ScanValidationError(
                f"{label} scan report metadata contains a malformed repository digest"
            )
        entry_digest = entry.rsplit("@", 1)[1]
        if DIGEST_RE.fullmatch(entry_digest) is None:
            raise ScanValidationError(
                f"{label} scan report metadata contains a malformed repository digest"
            )
        if entry_digest != expected_digest:
            raise ScanValidationError(
                f"{label} scan report covers a foreign digest"
            )
    if expected_reference not in repo_digests:
        raise ScanValidationError(
            f"{label} scan report does not bind to the canonical reference "
            f"{expected_reference!r}"
        )
    image_config = metadata.get("ImageConfig")
    if not isinstance(image_config, dict):
        raise ScanValidationError(
            f"{label} scan report metadata has no ImageConfig"
        )
    expected_os, expected_arch = expected_platform.split("/", 1)
    if (
        image_config.get("os") != expected_os
        or image_config.get("architecture") != expected_arch
    ):
        raise ScanValidationError(
            f"{label} scan report covers an unexpected platform, expected "
            f"{expected_platform}"
        )
    if IMAGE_RE.fullmatch(expected_image) is None:
        raise ScanValidationError("expected scan image repository is malformed")
    results = report.get("Results")
    if results is None:
        return []
    if not isinstance(results, list):
        raise ScanValidationError(f"{label} scan report Results is not a list")
    return results


def _load_report(path: str) -> object:
    try:
        with open(path, "rb") as handle:
            raw = handle.read()
    except OSError as exc:
        raise ScanValidationError("scan report is missing or unreadable") from exc
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ScanValidationError("scan report is not valid UTF-8") from exc
    if not text.strip():
        raise ScanValidationError("scan report is empty; the scan did not complete")
    try:
        return json.loads(text)
    except json.JSONDecodeError as exc:
        raise ScanValidationError("scan report is not valid JSON") from exc


def _parse_vulnerability(entry: object) -> VulnerabilityFinding | None:
    if not isinstance(entry, dict):
        raise ScanValidationError("scan report contains a malformed vulnerability entry")
    vulnerability_id = entry.get("VulnerabilityID")
    package = entry.get("PkgName")
    installed = entry.get("InstalledVersion")
    severity = entry.get("Severity")
    fixed = entry.get("FixedVersion")
    if not isinstance(vulnerability_id, str) or not vulnerability_id.strip():
        raise ScanValidationError(
            "scan report contains a vulnerability without an identifier"
        )
    if not isinstance(package, str) or not package.strip():
        raise ScanValidationError(
            "scan report contains a vulnerability without a package name"
        )
    if not isinstance(installed, str) or not installed.strip():
        raise ScanValidationError(
            "scan report contains a vulnerability without an installed version"
        )
    if not isinstance(severity, str) or severity.upper() not in KNOWN_SEVERITIES:
        raise ScanValidationError(
            "scan report contains a vulnerability with malformed severity"
        )
    if fixed is not None and not isinstance(fixed, str):
        raise ScanValidationError(
            "scan report contains a vulnerability with a malformed fixed version"
        )
    normalized_severity = severity.upper()
    fixed_version = (fixed or "").strip()
    if (
        normalized_severity not in BLOCKING_SEVERITIES
        or not fixed_version
    ):
        return None
    return VulnerabilityFinding(
        vulnerability_id=_sanitize(vulnerability_id),
        package=_sanitize(package),
        installed_version=_sanitize(installed),
        severity=normalized_severity,
        fixed_version=_sanitize(fixed_version),
    )


def _vulnerability_findings(results: list[object]) -> tuple[VulnerabilityFinding, ...]:
    findings: list[VulnerabilityFinding] = []
    for result in results:
        if not isinstance(result, dict):
            raise ScanValidationError("scan report contains a malformed result entry")
        vulnerabilities = result.get("Vulnerabilities")
        if vulnerabilities is None:
            continue
        if not isinstance(vulnerabilities, list):
            raise ScanValidationError(
                "scan report contains a malformed Vulnerabilities result"
            )
        for entry in vulnerabilities:
            finding = _parse_vulnerability(entry)
            if finding is not None:
                findings.append(finding)
    return tuple(findings)


def _secret_findings(results: list[object]) -> tuple[SecretFinding, ...]:
    findings: list[SecretFinding] = []
    for result in results:
        if not isinstance(result, dict):
            raise ScanValidationError("scan report contains a malformed result entry")
        secrets = result.get("Secrets")
        if secrets is None:
            continue
        if not isinstance(secrets, list):
            raise ScanValidationError(
                "scan report contains a malformed Secrets result"
            )
        for entry in secrets:
            if not isinstance(entry, dict):
                raise ScanValidationError(
                    "scan report contains a malformed secret entry"
                )
            rule_id = entry.get("RuleID")
            if not isinstance(rule_id, str) or not rule_id.strip():
                raise ScanValidationError(
                    "scan report contains a secret finding without a rule identifier"
                )
            severity = entry.get("Severity")
            if severity is None:
                severity_text = "UNKNOWN"
            elif not isinstance(severity, str) or severity.upper() not in KNOWN_SEVERITIES:
                raise ScanValidationError(
                    "scan report contains a secret finding with malformed severity"
                )
            else:
                severity_text = severity.upper()
            findings.append(
                SecretFinding(
                    rule_id=_sanitize_rule_id(rule_id),
                    severity=severity_text,
                )
            )
    return tuple(findings)


RULE_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._:-]{0,95}\Z")


def _sanitize_rule_id(value: str) -> str:
    stripped = value.strip()
    if RULE_ID_RE.fullmatch(stripped):
        return stripped
    return "<redacted-rule-id>"


def _matches(patterns: tuple[re.Pattern[str], ...], text: str) -> bool:
    return any(pattern.search(text) for pattern in patterns)


ANSI_ESCAPE_RE = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")
LOG_ENTRY_RE = re.compile(
    r"^\s*(?:(?:time|timestamp)=\S+\s+)?"
    r"(?:(?:\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?"
    r"(?:Z|[+-]\d{2}:?\d{2})?)\s+)*"
    r"(?:(?:level\s*=\s*)|\[)?"
    r"(?P<level>fatal|fata|error|erro|panic|pani|critical|"
    r"warn(?:ing)?|info|debug|debu|trace)"
    r"(?:\])?"
    r"(?=[\s:\-\]\[]|$)",
    re.IGNORECASE,
)
FAILURE_LOG_LEVELS = frozenset(
    {"fatal", "fata", "error", "erro", "panic", "pani", "critical"}
)


def _failing_log_entries(text: str) -> tuple[list[str], bool]:
    entries: list[list[str]] = []
    current: list[str] | None = None
    saw_level = False
    for raw_line in text.splitlines():
        line = ANSI_ESCAPE_RE.sub("", raw_line).strip()
        if not line:
            continue
        match = LOG_ENTRY_RE.match(line)
        if match is None:
            if current is not None:
                current.append(line)
            continue
        saw_level = True
        level = match.group("level").lower()
        if level in FAILURE_LOG_LEVELS:
            message = line[match.end():].lstrip(" \t:-[]")
            current = [message or line]
            entries.append(current)
        else:
            current = None
    return ["\n".join(entry) for entry in entries], saw_level


def _classify_cause(text: str) -> str:
    if _matches(DB_PATTERNS, text):
        return CAUSE_DB
    if _matches(OUTPUT_CONFIG_PATTERNS, text):
        return CAUSE_OUTPUT
    if _matches(TIMEOUT_PATTERNS, text):
        return CAUSE_TIMEOUT
    if _matches(CREDENTIAL_PATTERNS, text):
        return CAUSE_CREDENTIALS
    if _matches(ACCESS_PATTERNS, text):
        return CAUSE_ACCESS
    if _matches(MISSING_PATTERNS, text):
        return CAUSE_MISSING
    if _matches(NETWORK_PATTERNS, text):
        return CAUSE_NETWORK
    if _matches(OUTPUT_FALLBACK_PATTERNS, text):
        return CAUSE_OUTPUT
    return CAUSE_UNKNOWN


def classify_scan_log(text: str) -> str:
    if not isinstance(text, str) or not text.strip():
        return CAUSE_UNKNOWN
    entries, saw_level = _failing_log_entries(text)
    if entries:
        return _classify_cause("\n".join(entries))
    if saw_level:
        return CAUSE_UNKNOWN
    return _classify_cause(text)


def _classify_log_path(path: str) -> str:
    try:
        with open(path, "rb") as handle:
            raw = handle.read(MAX_LOG_BYTES + 1)
    except OSError:
        return CAUSE_OUTPUT_LOG
    if len(raw) > MAX_LOG_BYTES:
        raw = raw[:MAX_LOG_BYTES]
    return classify_scan_log(raw.decode("utf-8", errors="replace"))


def evaluate_scan_gate(
    *,
    reference: str,
    vuln_report_path: str,
    secret_report_path: str,
    vuln_exit_code: int,
    secret_exit_code: int,
    component: str | None = None,
    platform: str = SUPPORTED_PLATFORM,
    vuln_log_path: str | None = None,
    secret_log_path: str | None = None,
) -> ScanEvaluation:
    parse_expected_reference(reference)
    validate_platform(platform)
    for label, code in (
        ("vulnerability", vuln_exit_code),
        ("secret", secret_exit_code),
    ):
        if isinstance(code, bool) or not isinstance(code, int) or code < 0:
            raise ScanValidationError(
                f"{label} scan exit status {code!r} is invalid"
            )

    operational: list[str] = []
    vulnerability_findings: tuple[VulnerabilityFinding, ...] = ()
    secret_findings: tuple[SecretFinding, ...] = ()

    legs = (
        (
            "vulnerability",
            vuln_report_path,
            vuln_exit_code,
            "vulnerability",
            vuln_log_path,
        ),
        ("secret", secret_report_path, secret_exit_code, "secret", secret_log_path),
    )
    for label, path, exit_code, kind, log_path in legs:
        report_error: ScanValidationError | None = None
        try:
            report = _load_report(path)
            results = _validate_identity(
                report,
                expected_reference=reference,
                expected_platform=platform,
                label=label,
            )
            if kind == "vulnerability":
                vulnerability_findings = _vulnerability_findings(results)
            else:
                secret_findings = _secret_findings(results)
        except ScanValidationError as exc:
            report_error = exc
        leg_failed = exit_code != 0 or report_error is not None
        cause = None
        if leg_failed and log_path is not None:
            cause = _classify_log_path(log_path)
        if exit_code != 0:
            message = f"{label} scan command failed with exit status {exit_code}"
            if cause is not None:
                message += f": {cause}"
            operational.append(message)
        if report_error is not None:
            message = f"{label} scan failed: {report_error}"
            if exit_code == 0 and cause is not None:
                message += f"; cause: {cause}"
            operational.append(message)

    return ScanEvaluation(
        reference=reference,
        component=component,
        platform=platform,
        vulnerability_findings=vulnerability_findings,
        secret_findings=secret_findings,
        operational_failures=tuple(operational),
    )


def format_diagnostics(result: ScanEvaluation) -> list[str]:
    context = f"target={result.reference} platform={result.platform}"
    if result.component:
        context += f" component={_sanitize(result.component)}"
    lines: list[str] = []
    for failure in result.operational_failures:
        lines.append(
            f"{context}: operational or incomplete scan failure: {failure}"
        )
    for finding in result.vulnerability_findings:
        lines.append(
            f"{context}: blocking fixable {finding.severity} vulnerability "
            f"{finding.vulnerability_id} package={finding.package} "
            f"installed={finding.installed_version} fixed={finding.fixed_version}"
        )
    for finding in result.secret_findings:
        lines.append(
            f"{context}: secret finding rule={finding.rule_id} "
            f"severity={finding.severity}"
        )
    if result.failed:
        lines.append(
            f"{context}: scan gate failed; no image evidence will be written "
            "and no tag will be created"
        )
    else:
        lines.append(
            f"{context}: scan gate passed; no fixable HIGH/CRITICAL "
            "vulnerabilities and no secret findings"
        )
    return lines
