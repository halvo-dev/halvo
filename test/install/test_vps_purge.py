"""Fail-closed tests for the destructive VPS harness's snapshot comparator."""

import importlib.util
import copy
import gzip
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location("vps_purge", Path(__file__).with_name("vps-purge.py"))
PURGE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PURGE)


def valid_record():
    def container(name, server=""):
        return {"name": name, "server_id": server, "state": "running",
                "mount_targets": ["/var/lib/docker/" + name + "/merged", "/run/docker/netns/" + name]}

    owned = container("halvo-srv_example", "srv_example")
    foreign = container("foreign")
    panel_paths = (*PURGE.PANEL_PATHS, "/usr/bin/halvo", "/etc/halvo/credentials/database-url")
    node_paths = (*PURGE.NODE_PATHS, "/usr/bin/halvod")
    before = {"paths": {path: [1] for path in (*PURGE.MUST_SURVIVE, *panel_paths, *node_paths)},
              "containers": {"owned-id": owned, "foreign-id": foreign},
              "mounts": [target + " source fs rw" for target in (*owned["mount_targets"], *foreign["mount_targets"])],
              "roles": ["halvo|false|false"], "databases": ["halvo"],
              "tables": ["table inet halvo"], "networks": ["123 halvo"],
              "images": ["egg"], "users": ["halvo"], "groups": ["halvo"]}
    panel = copy.deepcopy(before)
    for path in panel_paths:
        panel["paths"].pop(path, None)
    panel["roles"], panel["databases"] = [], []
    after = copy.deepcopy(panel)
    for path in node_paths:
        after["paths"].pop(path, None)
    after["containers"].pop("owned-id")
    after["mounts"] = [row for row in after["mounts"] if row.split()[0] in foreign["mount_targets"]]
    after["tables"], after["networks"] = [], []
    return {
        "schema_version": 2, "before": before, "refused_snapshot": copy.deepcopy(before),
        "panel_snapshot": panel, "after": after, "rerun_snapshot": copy.deepcopy(after),
        "foreign_container_id": "foreign-id", "expected": {"package_paths": ["/usr/bin/halvo", "/usr/bin/halvod"],
            "panel_package_paths": ["/usr/bin/halvo"], "must_survive": list(PURGE.MUST_SURVIVE)},
        "outside_survived": True, "inside_unmounted": True, "fixture_contents_survived": True,
        "steps": [{"name": name, "exit": 1 if name == "node-first refused" else 0,
                   "stderr": "", "stdout": "Nothing left to purge\n"} for name in (
                       "node-first refused", "panel purge", "node purge", "panel re-run", "node re-run")],
    }


class PurgeDiffTest(unittest.TestCase):
    def test_complete_record_passes(self):
        record = valid_record()
        PURGE.validate_record(record)
        self.assertTrue(record["passed"], record)

    def test_unrelated_docker_mounts_cannot_hide_behind_directory_prefixes(self):
        before = valid_record()["before"]
        after = copy.deepcopy(before)
        after["containers"].pop("owned-id")
        extra = "/var/lib/docker/other/merged source fs rw"
        before["mounts"].append(extra)
        after["mounts"] = [row for row in after["mounts"] if "foreign" in row]
        diff = PURGE.compare(before, after)
        self.assertEqual(diff["unexpected"], [{"category": "mounts", "action": "removed", "value": extra}])
        # A mount is not permitted merely because its owner stopped; its ID must be removed.
        after["containers"]["owned-id"] = copy.deepcopy(before["containers"]["owned-id"])
        after["containers"]["owned-id"]["state"] = "exited"
        self.assertGreater(len(PURGE.compare(before, after)["unexpected"]), 1)

    def test_foreign_container_state_and_each_mount_must_survive(self):
        for mutation in ("stopped", "overlay gone", "netns gone", "removed"):
            with self.subTest(mutation=mutation):
                record = valid_record()
                after = record["after"]
                if mutation == "stopped":
                    after["containers"]["foreign-id"]["state"] = "exited"
                elif mutation == "removed":
                    after["containers"].pop("foreign-id")
                else:
                    index = 0 if mutation == "overlay gone" else 1
                    target = after["containers"]["foreign-id"]["mount_targets"][index]
                    after["mounts"] = [row for row in after["mounts"] if row.split()[0] != target]
                PURGE.validate_record(record)
                self.assertFalse(record["passed"])
                self.assertFalse(record["foreign_after_purge"])

    def test_panel_phase_rejects_node_data_config_container_and_mount_changes(self):
        for path in ("/var/lib/halvod/node.json", "/etc/halvo/halvod.env", "/etc/halvo/halvod-tls"):
            record = valid_record()
            record["panel_snapshot"]["paths"].pop(path)
            PURGE.validate_record(record)
            self.assertFalse(record["passed"])
            self.assertTrue(record["panel_diff"]["unexpected"])
        record = valid_record()
        record["panel_snapshot"]["containers"].pop("owned-id")
        record["panel_snapshot"]["mounts"] = []
        PURGE.validate_record(record)
        self.assertFalse(record["passed"])
        self.assertTrue(record["panel_diff"]["unexpected"])

    def test_docker_markers_stay_with_the_node_and_go_with_it(self):
        for path in ("/var/lib/halvod/.docker-installed-by-halvo", "/var/lib/halvod/.docker-configured-by-halvo"):
            with self.subTest(path=path):
                record = valid_record()
                record["panel_snapshot"]["paths"].pop(path)
                PURGE.validate_record(record)
                self.assertFalse(record["passed"])
                self.assertEqual([row["value"] for row in record["panel_diff"]["unexpected"]], [path])
                record = valid_record()
                record["after"]["paths"][path] = record["rerun_snapshot"]["paths"][path] = [1]
                PURGE.validate_record(record)
                self.assertFalse(record["passed"])
                self.assertEqual(record["remaining_owned_paths"], [path])

    def test_documented_survivors_cannot_be_removed_or_changed(self):
        for path in (PURGE.REGISTRY_AUTH, PURGE.OPERATOR_FILE):
            for change in ("removed", "changed"):
                with self.subTest(path=path, change=change):
                    record = valid_record()
                    if change == "removed":
                        record["after"]["paths"].pop(path)
                    else:
                        record["after"]["paths"][path] = [2]
                    PURGE.validate_record(record)
                    self.assertFalse(record["passed"])
                    self.assertFalse(record["preserved_paths"][path])

    def test_recheck_uses_saved_post_rerun_snapshot(self):
        record = valid_record()
        PURGE.validate_record(record)
        record["rerun_snapshot"]["paths"]["/root/unexpected"] = [1]
        record["rerun_diff"] = {"changes": [], "unexpected": []}
        PURGE.validate_record(record)
        self.assertFalse(record["passed"])
        self.assertTrue(record["rerun_diff"]["unexpected"])

    def test_outside_roots_and_documented_logs_have_phase_boundaries(self):
        for root in ("/usr/local", "/home", "/root", "/opt", "/srv", "/var/log"):
            path = root + "/foreign"
            self.assertTrue(PURGE.compare({"paths": {path: [1]}}, {"paths": {}})["unexpected"])
        path = "/var/log/halvo-node-install.log"
        self.assertTrue(PURGE.compare({"paths": {path: [1]}}, {"paths": {}}, panel_only=True)["unexpected"])
        self.assertFalse(PURGE.compare({"paths": {path: [1]}}, {"paths": {}})["unexpected"])

    def test_historical_schema_cannot_claim_complete_new_validation(self):
        record = {"passed": True}
        PURGE.validate_record(record)
        self.assertFalse(record["passed"])
        self.assertFalse(record["validation_complete"])

    def test_compressed_recheck_preserves_quiet_failure(self):
        record = valid_record()
        record["steps"][-1]["stdout"] += "extra status\n"
        with tempfile.TemporaryDirectory() as root:
            source = Path(root, "purge.json.gz")
            output = Path(root, "rechecked.json")
            data = gzip.compress(json.dumps(record).encode(), mtime=0)
            source.write_bytes(data)
            result = subprocess.run([sys.executable, "-B", SPEC.origin, "--recheck", str(source),
                                     "--output", str(output)], capture_output=True, check=False)
            self.assertEqual(result.returncode, 1)
            checked = json.loads(output.read_text())
            self.assertFalse(checked["passed"])
            self.assertFalse(checked["rerun_quiet"])
            self.assertTrue(checked["validation_complete"])
            self.assertEqual(checked["diff"]["unexpected"], [])
            self.assertEqual(checked["rechecked_from"], source.name)
            self.assertEqual(source.read_bytes(), data)

    def test_running_without_an_explicit_action_is_refused(self):
        result = subprocess.run([sys.executable, "-B", SPEC.origin], capture_output=True, check=False)
        self.assertEqual(result.returncode, 2)

    def test_node_rerun_status_noise_fails_quiet_requirement(self):
        rows = [{"name": name, "exit": 0, "stderr": "", "stdout": "nothing left to purge\n"}
                for name in ("panel re-run", "node re-run")]
        self.assertTrue(PURGE.quiet_reruns(rows))
        rows[1]["stdout"] += "halvod.service is not installed: nothing to stop\npurge the halvod package: done\n"
        self.assertFalse(PURGE.quiet_reruns(rows))

    def test_inventory_detects_writes_without_opening_files(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root, "secret-config")
            path.write_text("never open this file during inventory")
            with patch("builtins.open", side_effect=AssertionError("file contents read")):
                before = PURGE.inventory(root)
                os.utime(path, ns=(1, 1))
                after = PURGE.inventory(root)
            self.assertEqual(len(PURGE.compare({"paths": before}, {"paths": after})["unexpected"]), 1)

    def test_outside_removal_and_addition_fail(self):
        before = {"paths": {"/etc/ssh": [1], "/etc/halvo/halvo.env": [2]}}
        after = {"paths": {"/etc/new-file": [1]}}
        value = PURGE.compare(before, after)
        self.assertEqual(len(value["changes"]), 3)
        self.assertEqual(len(value["unexpected"]), 2)

    def test_prefix_boundary_and_metadata_change_fail(self):
        before = {"paths": {"/var/lib/halvod-foreign": [1], "/etc/hosts": [1]}}
        after = {"paths": {"/etc/hosts": [2]}}
        self.assertEqual(len(PURGE.compare(before, after)["unexpected"]), 2)

    def test_refusal_permits_no_removals(self):
        before = {"paths": {"/etc/halvo/halvo.env": [1]}}
        self.assertEqual(len(PURGE.compare(before, {"paths": {}}, refused=True)["unexpected"]), 1)

    def test_halvo_unit_links_and_credential_mount_are_owned(self):
        before = {"paths": {PURGE.UNIT_LINKS[2]: [1], "/etc/systemd/system/foreign.service": [1]},
                  "mounts": ["/run/credentials/halvo.service none tmpfs ro",
                             "/run/credentials/foreign.service none tmpfs ro"]}
        result = PURGE.compare(before, {"paths": {}, "mounts": []})
        self.assertEqual(len(result["changes"]), 4)
        self.assertEqual(len(result["unexpected"]), 2)

    def test_exact_resource_names_only(self):
        before = {"roles": ["halvo|f|f", "halvo_other|f|f"],
                  "tables": ["table inet halvo", "table inet unrelated"],
                  "networks": ["123 halvo", "456 halvo-foreign"], "images": ["egg"]}
        after = {key: [] for key in before}
        self.assertEqual(len(PURGE.compare(before, after)["unexpected"]), 4)


if __name__ == "__main__":
    unittest.main()
