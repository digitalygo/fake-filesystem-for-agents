"""Shared deterministic fixtures for offline weekly monitoring tests."""

import copy
import hashlib
import json
import sys
from datetime import datetime, timezone
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))

from weekly_common import COMPONENTS, IMAGE_BY_COMPONENT

REPO_ROOT = Path(__file__).resolve().parents[3]
INVENTORY_PATH = REPO_ROOT / ".security" / "weekly-inventory.json"
REGISTER_PATH = REPO_ROOT / ".security" / "vulnerabilities.json"
FIXED_NOW = datetime(2026, 12, 24, 12, 0, tzinfo=timezone.utc)
SCANNED_COMMIT = "96e9cfdc453f766fd4a982775000543bc6dcaa56"
CURRENT_SHA = "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62"
ROLLBACK_SHA = "688a99b722fe8825968fc0472293b602dc8a3f6f"
CURRENT_VERSION = "1.1.0-alpha.6"
ROLLBACK_VERSION = "1.1.0-alpha.3"
GO_PSEUDO_VERSION = "v0.0.0-20240606120523-5a60cdf6a761"
OS_SENTINELS = ("alpine-release", "busybox", "ca-certificates", "musl", "tzdata")
GO_SENTINELS = {
    "api": (
        "github.com/aws/aws-sdk-go-v2",
        "github.com/aws/smithy-go",
        "github.com/jackc/pgx/v5",
    ),
    "migrate": ("github.com/jackc/pgx/v5", "github.com/pressly/goose/v3"),
    "converter": (),
}


def digest_bytes(raw):
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def config_bytes(
    component,
    label,
    *,
    architecture="amd64",
    os_name="linux",
    variant=None,
    version="1.1.0-alpha.6",
    include_container_version=True,
):
    environment = ["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"]
    if include_container_version:
        environment.append(f"DIGITALYGO_CONTAINER_VERSION={version}")
    value = {
        "architecture": architecture,
        "config": {
            "Cmd": [f"/usr/local/bin/{component}"],
            "Env": environment,
        },
        "os": os_name,
        "rootfs": {
            "diff_ids": ["sha256:" + "1" * 64, "sha256:" + "2" * 64],
            "type": "layers",
        },
    }
    if variant is not None:
        value["variant"] = variant
    value["config"]["Env"].append(f"FIXTURE_LABEL={component}-{label}")
    return json.dumps(value, separators=(",", ":"), sort_keys=True).encode("utf-8")


def manifest_bytes(config_digest, *, multiarch=False, media_type=None):
    if multiarch:
        value = {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": "sha256:" + "3" * 64,
                    "platform": {"architecture": "amd64", "os": "linux"},
                }
            ],
        }
        return json.dumps(value, separators=(",", ":"), sort_keys=True).encode("utf-8")
    value = {
        "schemaVersion": 2,
        "mediaType": media_type or "application/vnd.oci.image.manifest.v1+json",
        "config": {
            "digest": config_digest,
            "mediaType": "application/vnd.oci.image.config.v1+json",
            "size": 100,
        },
        "layers": [
            {
                "mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
                "digest": "sha256:" + "4" * 64,
                "size": 200,
            }
        ],
    }
    return json.dumps(value, separators=(",", ":"), sort_keys=True).encode("utf-8")


def os_packages(os_name="3.22.5"):
    versions = {
        "alpine-release": f"{os_name}-r0",
        "busybox": "1.37.0-r12",
        "ca-certificates": "20250619-r0",
        "musl": "1.2.5-r9",
        "tzdata": "2025b-r0",
    }
    return [
        {
            "Name": name,
            "Version": versions[name],
            "ID": f"{name}@{versions[name]}",
            "Arch": "x86_64",
        }
        for name in OS_SENTINELS
    ]


def go_packages(component):
    packages = [
        {
            "Name": component,
            "ID": component,
            "Relationship": "root",
        },
        {
            "Name": "stdlib",
            "Version": "v1.26.10",
            "ID": "stdlib@v1.26.10",
        },
    ]
    versions = {
        "github.com/aws/aws-sdk-go-v2": "v1.42.0",
        "github.com/aws/smithy-go": "v1.27.1",
        "github.com/jackc/pgx/v5": "v5.10.0",
        "github.com/pressly/goose/v3": "v3.27.1",
    }
    for name in GO_SENTINELS[component]:
        version = versions[name]
        packages.append(
            {
                "Name": name,
                "Version": version,
                "ID": f"{name}@{version}",
            }
        )
    return packages


def make_report(component, subject, config_digest, *, os_name="3.22.5"):
    return {
        "SchemaVersion": 2,
        "ArtifactName": subject,
        "ArtifactType": "container_image",
        "Trivy": {"Version": "0.77.0"},
        "Metadata": {
            "ImageID": config_digest,
            "Reference": subject,
            "RepoDigests": [subject],
            "OS": {"Family": "alpine", "Name": os_name},
            "ImageConfig": {"os": "linux", "architecture": "amd64"},
        },
        "Results": [
            {
                "Class": "os-pkgs",
                "Type": "alpine",
                "Target": f"{subject} (alpine {os_name})",
                "Packages": os_packages(os_name),
            },
            {
                "Class": "lang-pkgs",
                "Type": "gobinary",
                "Target": f"usr/local/bin/{component}",
                "Packages": go_packages(component),
            },
        ],
    }


def build_image(component, label, *, version="1.1.0-alpha.6", include_container_version=True):
    config = config_bytes(
        component,
        label,
        version=version,
        include_container_version=include_container_version,
    )
    config_digest = digest_bytes(config)
    manifest = manifest_bytes(config_digest)
    digest = digest_bytes(manifest)
    subject = f"{IMAGE_BY_COMPONENT[component]}@{digest}"
    return {
        "component": component,
        "label": label,
        "config": config,
        "config_digest": config_digest,
        "manifest": manifest,
        "digest": digest,
        "subject": subject,
        "report": make_report(component, subject, config_digest),
    }


def add_vulnerability(
    report,
    component,
    *,
    package="stdlib",
    version="v1.26.10",
    vulnerability_id="CVE-2099-12345",
    severity="HIGH",
    fixed_version="",
    status="affected",
):
    result = next(
        item
        for item in report["Results"]
        if item["Type"] == "gobinary" and item["Target"] == f"usr/local/bin/{component}"
    )
    result["Vulnerabilities"] = [
        {
            "VulnerabilityID": vulnerability_id,
            "PkgName": package,
            "PkgID": f"{package}@{version}",
            "InstalledVersion": version,
            "Severity": severity,
            "FixedVersion": fixed_version,
            "Status": status,
        }
    ]
    return report


def bind_inventory_to_images(data, images):
    candidate = copy.deepcopy(data)
    for channel in candidate["channels"]:
        for source in channel.get("sources", []):
            if source.get("version") == ROLLBACK_VERSION:
                label = "rollback"
            elif source.get("version") == CURRENT_VERSION:
                label = "current"
            else:
                continue
            source["expected_digests"] = {
                component: images[(label, component)]["digest"]
                for component in COMPONENTS
            }
    return candidate


def build_image_set(*, include_container_version=True):
    images = {}
    for label, version, sha in (
        ("current", CURRENT_VERSION, CURRENT_SHA),
        ("rollback", ROLLBACK_VERSION, ROLLBACK_SHA),
    ):
        for component in COMPONENTS:
            images[(label, component)] = build_image(
                component,
                f"{label}-{version}-{sha[:12]}",
                version=version,
                include_container_version=include_container_version,
            )
    return images


def add_go_dependency(report, component, name, version):
    result = next(
        item
        for item in report["Results"]
        if item["Type"] == "gobinary" and item["Target"] == f"usr/local/bin/{component}"
    )
    result["Packages"].append(
        {
            "Name": name,
            "Version": version,
            "ID": f"{name}@{version}",
        }
    )
    return report


def replace_go_version(report, component, package, version):
    result = next(
        item
        for item in report["Results"]
        if item["Type"] == "gobinary" and item["Target"] == f"usr/local/bin/{component}"
    )
    entry = next(item for item in result["Packages"] if item["Name"] == package)
    entry["Version"] = version
    entry["ID"] = f"{package}@{version}"
    return report


def exception_for_image(
    image,
    *,
    artifact,
    vulnerability_id="CVE-2099-12345",
    package="stdlib",
    installed_version="v1.26.10",
    severity="HIGH",
    fixed_version="",
    expires="2099-01-01",
    status="risk_accepted",
):
    entry = {
        "id": vulnerability_id,
        "artifact": artifact,
        "subject": image["subject"],
        "target": f"usr/local/bin/{image['component']}",
        "package_type": "gobinary",
        "package": package,
        "installed_version": installed_version,
        "status": status,
        "severity": severity,
        "fixed_version": fixed_version,
        "reason": "Reviewed applicability and mitigation evidence.",
        "evidence": "Reviewed advisory evidence.",
        "owner": "Repository maintainers",
        "expires": expires,
    }
    if status in {"risk_accepted", "mitigated"}:
        entry["approval"] = "Documented security owner approval."
    return entry
