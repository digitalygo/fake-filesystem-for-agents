"""Offline validation tests for the reviewed weekly vulnerability inventory."""

import copy
import json
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1]
if str(SCRIPTS) not in sys.path:
    sys.path.insert(0, str(SCRIPTS))

from weekly_common import InputError
from weekly_inventory import load_inventory, validate_inventory


REPO_ROOT = Path(__file__).resolve().parents[3]
INVENTORY_PATH = REPO_ROOT / ".security" / "weekly-inventory.json"


def valid_expected_digests():
    return {
        component: "sha256:" + "a" * 64
        for component in ("api", "migrate", "converter")
    }


class ReviewedInventoryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.raw = json.loads(INVENTORY_PATH.read_text(encoding="utf-8"))
        cls.inventory = load_inventory(INVENTORY_PATH)

    def test_reviewed_alpha_scope_and_rollback(self):
        self.assertEqual(self.inventory.repository, "digitalygo/fake-filesystem-for-agents")
        self.assertEqual(self.inventory.default_branch, "alpha")
        self.assertEqual(self.inventory.platform, "linux/amd64")
        active = {channel.branch: channel for channel in self.inventory.active_channels}
        self.assertEqual(set(active), {"alpha"})
        sources = {source.id: source for source in active["alpha"].sources}
        self.assertEqual(
            set(sources), {"alpha-current", "alpha-rollback-v1.1.0-alpha.3"}
        )
        current = sources["alpha-current"]
        self.assertEqual(current.kind, "channel")
        self.assertEqual(current.version, "1.1.0-alpha.6")
        self.assertEqual(current.release_tag, "v1.1.0-alpha.6")
        self.assertEqual(current.source_sha, "b46c1c6fc7dfb667a7ba3d55938384a871c7ce62")
        self.assertEqual(current.alias_tag, "alpha")
        self.assertEqual(current.version_tag, "1.1.0-alpha.6")
        self.assertEqual(current.immutable_tag, "1.1.0-alpha.6-b46c1c6fc7df")
        self.assertEqual(
            current.expected_digests,
            {
                "api": "sha256:3162dab9986e7a05fde6330878b791f2edf84f089cdbc70a59930643e4cca838",
                "migrate": "sha256:9aedd9af9a004b3764cd54708e2262533e7b4bdc8f69e102226390a63e116bf6",
                "converter": "sha256:7cb079768059c34e866da000c895ccc0fcb67d80d1794433c2a7db20da588d8b",
            },
        )
        self.assertTrue(current.legacy_missing_container_version)
        rollback = sources["alpha-rollback-v1.1.0-alpha.3"]
        self.assertEqual(rollback.kind, "pinned")
        self.assertEqual(rollback.version, "1.1.0-alpha.3")
        self.assertEqual(rollback.release_tag, "v1.1.0-alpha.3")
        self.assertEqual(rollback.source_sha, "688a99b722fe8825968fc0472293b602dc8a3f6f")
        self.assertIsNone(rollback.alias_tag)
        self.assertEqual(rollback.immutable_tag, "1.1.0-alpha.3-688a99b722fe")
        self.assertEqual(
            rollback.expected_digests,
            {
                "api": "sha256:c11141ec21a9013b88bd416f417585686674be88665fb9686ffd475ea405eb89",
                "migrate": "sha256:995b12d0e4b0a78f603959655d84b347d970a2be72f381663ed10d5a69ec747b",
                "converter": "sha256:8c5945570fa11df13c91eeb84684f04e30c243d6e711991191c39d9069217d7e",
            },
        )
        self.assertTrue(rollback.legacy_missing_container_version)
        retired = {
            release.version: release
            for release in active["alpha"].retired
        }
        self.assertEqual(set(retired), {"1.1.0-alpha.2", "1.1.0-alpha.4"})
        self.assertEqual(
            retired["1.1.0-alpha.2"].source_sha,
            "d446afa866b6ddd7754617307cdbcd351d46e25b",
        )
        self.assertEqual(
            retired["1.1.0-alpha.4"].source_sha,
            "82f727638090c4aaa2bce874633de827b33a9385",
        )
        for release in retired.values():
            self.assertEqual(release.release_tag, f"v{release.version}")
            self.assertIn("retired", release.reason)
            self.assertIn("outside current and approved rollback support", release.reason)

    def test_seventeen_retired_releases_are_supported_history(self):
        candidate = copy.deepcopy(self.raw)
        alpha = next(
            item for item in candidate["channels"] if item["branch"] == "alpha"
        )
        alpha["retired"] = [
            {
                "version": f"1.1.0-alpha.{20 + index}",
                "release_tag": f"v1.1.0-alpha.{20 + index}",
                "source_sha": f"{index + 1:040x}",
                "reason": "Reviewed retired alpha history outside supported coverage.",
            }
            for index in range(17)
        ]
        inventory = validate_inventory(candidate)
        active_alpha = next(
            channel
            for channel in inventory.active_channels
            if channel.branch == "alpha"
        )
        self.assertEqual(len(active_alpha.retired), 17)
        self.assertEqual(
            active_alpha.retired[0].version,
            "1.1.0-alpha.20",
        )

    def test_conditional_future_channels_are_explicit(self):
        channels = {channel.branch: channel for channel in self.inventory.channels}
        self.assertEqual(set(channels), {"alpha", "beta", "dev", "main"})
        for branch in ("dev", "beta", "main"):
            with self.subTest(branch=branch):
                channel = channels[branch]
                self.assertEqual(channel.status, "conditional")
                self.assertEqual(channel.sources, ())
                self.assertIn("Activate only after", channel.requirement or "")

    def test_rationale_coverage_and_components_are_documented(self):
        rationale = self.raw["rationale"]
        self.assertIn("v1.1.0-alpha.6", rationale)
        self.assertIn("v1.1.0-alpha.7", rationale)
        self.assertIn("v1.1.0-alpha.3", rationale)
        self.assertIn("No stable artifact", rationale)
        self.assertIn("v1.1.0-alpha.7", " ".join(self.raw["coverage"]["limitations"]))
        self.assertEqual(
            self.inventory.components,
            {
                "api": {
                    "image": "ghcr.io/digitalygo/fake-filesystem-for-agents-api",
                    "binary": "usr/local/bin/api",
                },
                "migrate": {
                    "image": "ghcr.io/digitalygo/fake-filesystem-for-agents-migrate",
                    "binary": "usr/local/bin/migrate",
                },
                "converter": {
                    "image": "ghcr.io/digitalygo/fake-filesystem-for-agents-converter",
                    "binary": "usr/local/bin/converter",
                },
            },
        )

    def test_missing_or_duplicate_inventory_is_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.assertRaises(InputError):
                load_inventory(root / "missing.json")
            path = root / "duplicate.json"
            path.write_text('{"version":1,"version":1}', encoding="utf-8")
            with self.assertRaises(InputError):
                load_inventory(path)
            path.write_text("not json", encoding="utf-8")
            with self.assertRaises(InputError):
                load_inventory(path)


class InvalidInventoryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.base = json.loads(INVENTORY_PATH.read_text(encoding="utf-8"))

    def reject(self, mutate):
        candidate = copy.deepcopy(self.base)
        mutate(candidate)
        with self.assertRaises(InputError):
            validate_inventory(candidate)

    def channel(self, data, branch):
        return next(item for item in data["channels"] if item["branch"] == branch)

    def test_top_level_and_component_rejections(self):
        self.reject(lambda data: data.update(version=2))
        self.reject(lambda data: data.update(repository="other/repo"))
        self.reject(lambda data: data.update(default_branch="main"))
        self.reject(lambda data: data.update(platform="linux/arm64"))
        self.reject(lambda data: data.update(extra=True))
        self.reject(lambda data: data.update(rationale=""))
        self.reject(lambda data: data["coverage"].update(supported=[]))
        self.reject(lambda data: data["coverage"]["limitations"].append(""))
        self.reject(lambda data: data["components"].pop("api"))
        self.reject(lambda data: data["components"]["api"].update(image="ghcr.io/other"))
        self.reject(lambda data: data["components"]["api"].update(binary="/bin/api"))
        self.reject(lambda data: data["components"]["api"].update(extra="x"))

    def test_channel_structure_rejections(self):
        self.reject(lambda data: data["channels"].pop())
        self.reject(lambda data: self.channel(data, "alpha").update(status="conditional"))
        self.reject(lambda data: self.channel(data, "dev").update(sources=[]))
        self.reject(lambda data: self.channel(data, "dev").update(extra="x"))
        self.reject(lambda data: self.channel(data, "beta").update(requirement=""))

        def duplicate_branch(data):
            data["channels"][2]["branch"] = "dev"

        self.reject(duplicate_branch)

        def no_active(data):
            for item in data["channels"]:
                item.clear()
            data["channels"][0].update(
                branch="alpha", status="conditional", requirement="not active"
            )

        self.reject(no_active)

        def no_channel_source(data):
            alpha = self.channel(data, "alpha")
            alpha["sources"] = [alpha["sources"][1]]

        self.reject(no_channel_source)

        def two_channel_sources(data):
            alpha = self.channel(data, "alpha")
            alpha["sources"][1]["kind"] = "channel"
            alpha["sources"][1]["alias_tag"] = "alpha"

        self.reject(two_channel_sources)

    def test_future_channel_can_be_activated_only_with_matching_branch_semantics(self):
        candidate = copy.deepcopy(self.base)
        main_channel = self.channel(candidate, "main")
        main_channel.clear()
        main_channel.update(
            branch="main",
            status="active",
            sources=[
                {
                    "id": "main-current",
                    "kind": "channel",
                    "release_tag": "v1.2.0",
                    "version": "1.2.0",
                    "source_sha": "b" * 40,
                    "alias_tag": "latest",
                    "version_tag": "1.2.0",
                    "immutable_tag": "1.2.0-" + "b" * 12,
                    "expected_digests": valid_expected_digests(),
                }
            ],
        )
        inventory = validate_inventory(candidate)
        active = {channel.branch: channel for channel in inventory.active_channels}
        self.assertIn("main", active)
        self.assertEqual(active["main"].sources[0].alias_tag, "latest")

    def test_build_metadata_rollover_sources_accept_translated_tags(self):
        candidate = copy.deepcopy(self.base)
        source = self.channel(candidate, "alpha")["sources"][0]
        source.update(
            release_tag="v1.2.0-alpha.4+build.7",
            version="1.2.0-alpha.4+build.7",
            source_sha="a" * 40,
            version_tag="1.2.0-alpha.4_build.7",
            immutable_tag="1.2.0-alpha.4_build.7__" + "a" * 12,
        )
        inventory = validate_inventory(candidate)
        alpha = next(channel for channel in inventory.active_channels if channel.branch == "alpha")
        current = next(source for source in alpha.sources if source.id == "alpha-current")
        self.assertEqual(current.version, "1.2.0-alpha.4+build.7")
        self.assertEqual(current.release_tag, "v1.2.0-alpha.4+build.7")
        self.assertEqual(current.artifact_release, "v1.2.0-alpha.4+build.7")
        self.assertEqual(current.version_tag, "1.2.0-alpha.4_build.7")
        self.assertEqual(current.immutable_tag, "1.2.0-alpha.4_build.7__aaaaaaaaaaaa")

        boundary = copy.deepcopy(self.base)
        boundary_source = self.channel(boundary, "alpha")["sources"][0]
        max_version = "1.2.0-alpha.4+" + "a" * 100
        max_tag = max_version.replace("+", "_")
        boundary_source.update(
            release_tag=f"v{max_version}",
            version=max_version,
            source_sha="a" * 40,
            version_tag=max_tag,
            immutable_tag=max_tag + "__aaaaaaaaaaaa",
        )
        boundary_inventory = validate_inventory(boundary)
        boundary_alpha = next(
            channel
            for channel in boundary_inventory.active_channels
            if channel.branch == "alpha"
        )
        self.assertEqual(
            len(boundary_alpha.sources[0].immutable_tag),
            128,
        )

        stable = copy.deepcopy(self.base)
        main = self.channel(stable, "main")
        main.clear()
        main.update(
            branch="main",
            status="active",
            sources=[
                {
                    "id": "main-stable-metadata",
                    "kind": "channel",
                    "release_tag": "v1.2.0+build.5",
                    "version": "1.2.0+build.5",
                    "source_sha": "b" * 40,
                    "alias_tag": "latest",
                    "version_tag": "1.2.0_build.5",
                    "immutable_tag": "1.2.0_build.5__bbbbbbbbbbbb",
                    "expected_digests": valid_expected_digests(),
                }
            ],
        )
        stable_inventory = validate_inventory(stable)
        active_main = next(
            channel for channel in stable_inventory.active_channels if channel.branch == "main"
        )
        self.assertEqual(active_main.sources[0].version, "1.2.0+build.5")
        self.assertEqual(active_main.sources[0].version_tag, "1.2.0_build.5")
        self.assertEqual(
            active_main.sources[0].immutable_tag, "1.2.0_build.5__bbbbbbbbbbbb"
        )

    def test_build_metadata_tag_translation_and_length_rejections(self):
        def metadata(data):
            source = self.channel(data, "alpha")["sources"][0]
            source.update(
                release_tag="v1.2.0-alpha.4+build.7",
                version="1.2.0-alpha.4+build.7",
                source_sha="a" * 40,
                version_tag="1.2.0-alpha.4_build.7",
                immutable_tag="1.2.0-alpha.4_build.7__" + "a" * 12,
            )
            return source

        metadata(copy.deepcopy(self.base))
        self.reject(lambda data: metadata(data).update(version_tag="1.2.0-alpha.4+build.7"))
        self.reject(
            lambda data: metadata(data).update(
                immutable_tag="1.2.0-alpha.4+build.7__" + "a" * 12
            )
        )
        self.reject(lambda data: metadata(data).update(release_tag="v1.2.0-alpha.4"))
        self.reject(
            lambda data: metadata(data).update(
                version="1.2.0-alpha.4+build..7",
                release_tag="v1.2.0-alpha.4+build..7",
                version_tag="1.2.0-alpha.4_build..7",
            )
        )
        long_version = "1.2.0-alpha.4+" + "a" * 115
        self.reject(
            lambda data: metadata(data).update(
                version=long_version,
                release_tag=f"v{long_version}",
                version_tag=long_version.replace("+", "_"),
                immutable_tag=long_version.replace("+", "_") + "__" + "a" * 12,
            )
        )
        pinned_version = "1.2.0-alpha.4+" + "a" * 102
        pinned_tag = pinned_version.replace("+", "_")

        def long_pin(data):
            source = metadata(data)
            source.update(
                version=pinned_version,
                release_tag=f"v{pinned_version}",
                version_tag=pinned_tag,
                immutable_tag=pinned_tag + "__" + "a" * 12,
            )

        self.reject(long_pin)

        def mismatched_branch(data):
            source = metadata(data)
            main = self.channel(data, "main")
            main.clear()
            main.update(
                branch="main",
                status="active",
                sources=[
                    {
                        "id": "main-current",
                        "kind": "channel",
                        "release_tag": source["release_tag"],
                        "version": source["version"],
                        "source_sha": source["source_sha"],
                        "alias_tag": "latest",
                        "version_tag": source["version_tag"],
                        "immutable_tag": source["immutable_tag"],
                        "expected_digests": copy.deepcopy(source["expected_digests"]),
                    }
                ],
            )

        self.reject(mismatched_branch)

    def test_retired_generation_rejections(self):
        def retired(data):
            return self.channel(data, "alpha")["retired"]

        self.reject(lambda data: self.channel(data, "alpha").update(retired={}))
        self.reject(
            lambda data: self.channel(data, "alpha").update(
                retired=[copy.deepcopy(retired(data)[0]) for _ in range(17)]
            )
        )
        self.reject(lambda data: retired(data)[0].pop("reason"))
        self.reject(lambda data: retired(data)[0].update(extra="x"))
        self.reject(lambda data: retired(data)[0].update(version=123))
        self.reject(lambda data: retired(data)[0].update(version="1.1.0-beta.2"))
        self.reject(lambda data: retired(data)[0].update(release_tag="v1.1.0-alpha.4"))
        self.reject(lambda data: retired(data)[0].update(source_sha="a" * 39))
        self.reject(lambda data: retired(data)[0].update(reason=""))
        self.reject(lambda data: retired(data)[0].update(reason="r" * 601))
        self.reject(lambda data: retired(data)[1].update(version="1.1.0-alpha.2", release_tag="v1.1.0-alpha.2"))
        self.reject(lambda data: retired(data)[0].update(version="1.1.0-alpha.6", release_tag="v1.1.0-alpha.6"))
        self.reject(lambda data: self.channel(data, "dev").update(retired=[]))

        candidate = copy.deepcopy(self.base)
        self.channel(candidate, "alpha").pop("retired")
        self.assertEqual(validate_inventory(candidate).active_channels[0].retired, ())

    def test_source_field_rejections(self):
        def current(data):
            return self.channel(data, "alpha")["sources"][0]

        def nonlegacy_source_without_pins(data):
            item = self.channel(data, "main")
            item.clear()
            item.update(
                branch="main",
                status="active",
                sources=[
                    {
                        "id": "main-current",
                        "kind": "channel",
                        "release_tag": "v1.2.0",
                        "version": "1.2.0",
                        "source_sha": "b" * 40,
                        "alias_tag": "latest",
                        "version_tag": "1.2.0",
                        "immutable_tag": "1.2.0-" + "b" * 12,
                    }
                ],
            )

        self.reject(nonlegacy_source_without_pins)

        def nonlegacy_rollover_without_pins(data):
            alpha = self.channel(data, "alpha")
            source = copy.deepcopy(alpha["sources"][0])
            source.pop("expected_digests", None)
            source.pop("legacy_missing_container_version", None)
            source.update(
                id="alpha-rollover",
                release_tag="v1.2.0-alpha.4",
                version="1.2.0-alpha.4",
                source_sha="a" * 40,
                version_tag="1.2.0-alpha.4",
                immutable_tag="1.2.0-alpha.4-" + "a" * 12,
            )
            alpha["sources"][0] = source

        self.reject(nonlegacy_rollover_without_pins)

        def legacy_without_expected_pins(data):
            current(data).pop("legacy_missing_container_version", None)
            current(data).pop("expected_digests")

        self.reject(legacy_without_expected_pins)
        self.reject(lambda data: current(data).update(expected_digests=[]))
        self.reject(lambda data: current(data).update(expected_digests="not-a-map"))
        self.reject(lambda data: current(data).update(id="Bad ID"))
        self.reject(lambda data: current(data).update(kind="other"))
        self.reject(lambda data: current(data).update(version="1.1.0-alpha.06"))
        self.reject(lambda data: current(data).update(release_tag="v1.1.0-alpha.7"))
        self.reject(lambda data: current(data).update(source_sha="b" * 39))
        self.reject(lambda data: current(data).update(alias_tag="latest"))
        self.reject(lambda data: current(data).update(version_tag="1.1.0-alpha.7"))
        self.reject(lambda data: current(data).update(immutable_tag="1.1.0-alpha.6-aaaaaaaaaaaa"))
        self.reject(lambda data: current(data).update(legacy_missing_container_version="yes"))
        self.reject(lambda data: current(data).update(legacy_missing_container_version=1))
        self.reject(lambda data: current(data).update(legacy_missing_container_version=None))
        self.reject(lambda data: current(data).pop("expected_digests"))
        self.reject(lambda data: current(data).update(expected_digests=None))
        self.reject(lambda data: current(data)["expected_digests"].pop("api"))
        self.reject(lambda data: current(data)["expected_digests"].pop("migrate"))
        self.reject(lambda data: current(data)["expected_digests"].pop("converter"))
        self.reject(lambda data: current(data)["expected_digests"].update(other="sha256:" + "a" * 64))
        self.reject(lambda data: current(data)["expected_digests"].update(api="sha256:" + "A" * 64))
        self.reject(lambda data: current(data)["expected_digests"].update(api="sha256:" + "a" * 63))
        self.reject(lambda data: current(data)["expected_digests"].update(api="not-a-digest"))
        self.reject(lambda data: current(data)["expected_digests"].update(api=123))
        self.reject(lambda data: current(data)["expected_digests"].update(api=None))
        self.reject(
            lambda data: self.channel(data, "alpha")["sources"][1]["expected_digests"].pop(
                "converter"
            )
        )
        self.reject(
            lambda data: self.channel(data, "alpha")["sources"][1].update(
                expected_digests={}
            )
        )

        def omitted_legacy_mark_defaults_to_strict(data):
            current(data).pop("legacy_missing_container_version")
            inventory = validate_inventory(data)
            alpha = next(channel for channel in inventory.active_channels if channel.branch == "alpha")
            self.assertFalse(alpha.sources[0].legacy_missing_container_version)

        omitted_legacy_mark_defaults_to_strict(copy.deepcopy(self.base))

        def pinned_alias(data):
            rollback = self.channel(data, "alpha")["sources"][1]
            rollback["alias_tag"] = "alpha"

        self.reject(pinned_alias)

        def duplicate_id(data):
            data["channels"][0]["sources"][1]["id"] = "alpha-current"

        self.reject(duplicate_id)

        def duplicate_version(data):
            data["channels"][0]["sources"][1]["version"] = "1.1.0-alpha.6"
            data["channels"][0]["sources"][1]["release_tag"] = "v1.1.0-alpha.6"
            data["channels"][0]["sources"][1]["version_tag"] = "1.1.0-alpha.6"

        self.reject(duplicate_version)

        def alpha_stable(data):
            current(data).update(version="1.1.0", release_tag="v1.1.0", version_tag="1.1.0")

        self.reject(alpha_stable)

        def main_prerelease(data):
            item = self.channel(data, "main")
            item.clear()
            item.update(
                branch="main",
                status="active",
                sources=[
                    {
                        "id": "main-current",
                        "kind": "channel",
                        "release_tag": "v1.2.0-beta.1",
                        "version": "1.2.0-beta.1",
                        "source_sha": "b" * 40,
                        "alias_tag": "latest",
                        "version_tag": "1.2.0-beta.1",
                        "immutable_tag": "1.2.0-beta.1-" + "b" * 12,
                        "expected_digests": valid_expected_digests(),
                    }
                ],
            )

        self.reject(main_prerelease)


if __name__ == "__main__":
    unittest.main()
