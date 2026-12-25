"""Cheap deterministic checks of the gate's input and failure accounting."""

import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("upgrade_gate", Path(__file__).with_name("run.py"))
gate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate)


class StartPointTests(unittest.TestCase):
    def parse(self, text):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "start-points.txt"
            path.write_text(text)
            return gate.start_points(path)

    def test_committed_list_starts_with_the_first_published_version(self):
        """Task: TASK-0518 AC-01: the committed list holds no dev-build start point."""
        self.assertEqual(gate.start_points(Path(__file__).with_name("start-points.txt"))[:1],
                         [("v1.0.0-beta.1", "52aa34bd439bc2dd52754869adbd0b14a4ab59b9")])
        self.assertEqual(gate.REINSTALL_REQUIRED, {})

    def test_dev_builds_short_shas_and_duplicates_are_refused(self):
        """Task: TASK-0518 AC-01: only published versions are start points."""
        valid = "v1.0.0-beta.1 " + "a" * 40 + "\n"
        for bad in ("M1/TASK-0011 96256de2835b593e4b3474a4e46f70183c886ced\n", "1.0.0-beta.1 " + "a" * 40 + "\n",
                    "v1.0 " + "a" * 40 + "\n", "v1.0.0-beta.01 " + "a" * 40 + "\n", "v1.0.0+build " + "a" * 40 + "\n",
                    "v1.0.0-beta.1 abc1234\n", "v1.0.0-beta.1\n", valid * 2, valid + "v1.0.0-beta.2 " + "a" * 40 + "\n"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                self.parse(bad)

    def test_published_versions_and_comments(self):
        self.assertEqual(self.parse("# published\n\nv1.0.0-beta.1 " + "a" * 40 + "\nv1.0.0-rc.1 " + "b" * 40 + "\nv1.0.0 " + "c" * 40 + "\n"),
                         [("v1.0.0-beta.1", "a" * 40), ("v1.0.0-rc.1", "b" * 40), ("v1.0.0", "c" * 40)])
        self.assertEqual(self.parse(""), [])

    def test_published_start_needs_its_release_tag(self):
        """Task: TASK-0518 AC-01: a listed version without its local tag fails before any build."""
        runner = gate.Gate.__new__(gate.Gate)
        runner.commit = "c" * 40
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            return subprocess.CompletedProcess(args, 0, stdout="d" * 40 + "\n")
        runner.run = run
        with self.assertRaisesRegex(RuntimeError, "release tag missing"):
            runner.published("v1.0.0-beta.1", "a" * 40, Path("fixture"))
        self.assertEqual(calls, [["git", "rev-parse", "--verify", "--quiet", "refs/tags/v1.0.0-beta.1^{commit}"]])

    def test_no_published_start_point_is_recorded(self):
        """Task: TASK-0518 AC-01: before the first published version the gate says so."""
        with tempfile.TemporaryDirectory() as directory:
            runner = gate.Gate.__new__(gate.Gate)
            runner.log = Path(directory) / "run.log"
            runner.results, runner.rows = [], []
            runner.no_published_start()
            self.assertEqual(runner.results, [(gate.PACKAGE, "NoPublishedStartPoint", "pass")])
            self.assertEqual(runner.rows[0][2], "no published start point")
            self.assertIn("no published start point exists yet", runner.summary())

    def test_daemon_journal_steps_are_compared_by_persisted_value(self):
        self.assertEqual(gate.migration_phases('// Phases of the migration.\nconst (\n Detected = "detected"\n Done = "done"\n)\n'),
                         {"Detected": "detected", "Done": "done"})
        with self.assertRaises(ValueError):
            gate.migration_phases('const NotAMigration = "done"')

    def test_unknown_historical_failures_cannot_be_reinstall_passes(self):
        runner = gate.Gate.__new__(gate.Gate)
        runner.rows, runner.results = [], []
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        runner.log = Path(directory.name) / "run.log"
        with self.assertRaises(RuntimeError):
            runner.unsupported("v1.0.0-beta.1", "b" * 40, "network unavailable")
        with patch.dict(gate.REINSTALL_REQUIRED, {"a" * 40: "reviewed diagnostic"}):
            with self.assertRaises(RuntimeError):
                runner.unsupported("v1.0.0-beta.1", "a" * 40, "disk full")
            runner.unsupported("v1.0.0-beta.1", "a" * 40, "exited 1: reviewed diagnostic")
        self.assertEqual([row[2] for row in runner.rows], ["reinstall required"])

    def test_scenario_results_are_machine_readable_events(self):
        with tempfile.TemporaryDirectory() as directory:
            runner = gate.Gate.__new__(gate.Gate)
            runner.log = Path(directory) / "run.log"
            runner.results = []
            runner.record("Published/v1.0.0-beta.1", "pass")
            event = json.loads(runner.log.read_text())
            self.assertEqual(runner.results, [(event["Package"], event["Test"], event["Action"])])

    def test_compatibility_test_must_run_and_pass(self):
        name = "TestOldDaemonRefusedUntilUpgraded"
        for action in (None, "skip", "pass"):
            with self.subTest(action=action):
                runner = gate.Gate.__new__(gate.Gate)
                runner.results = []
                stdout = ""
                if action:
                    stdout = json.dumps({"Package": gate.PACKAGE, "Test": name, "Action": action})
                with patch.object(runner, "run", return_value=subprocess.CompletedProcess([], 0, stdout)):
                    if action == "pass":
                        runner.go_tests(["./test/upgrade"], required=name)
                        self.assertEqual(runner.results, [(gate.PACKAGE, name, "pass")])
                    else:
                        with self.assertRaisesRegex(RuntimeError, f"{name} must run and pass"):
                            runner.go_tests(["./test/upgrade"], required=name)

    def test_report_is_whitespace_clean_without_changing_raw_log_hash(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            runner = gate.Gate.__new__(gate.Gate)
            runner.work = root / "work"
            runner.work.mkdir()
            runner.log = runner.work / "upgrade.log"
            raw = ("omitted\n" * 2000 + " \tretained\tvalue  \n\t \n").encode()
            runner.log.write_bytes(raw)
            runner.started = "2026-11-27T00:00:00Z"
            runner.commit = "a" * 40
            runner.results, runner.rows = [], []
            # The private tree has the release evidence (TASK-0324).
            (root / "docs/release/evidence").mkdir(parents=True)
            with patch.object(gate, "ROOT", root):
                runner.evidence(0)
            report = next((root / "docs/release/evidence/upgrade").glob("*.md")).read_text()
            self.assertIn(hashlib.sha256(raw).hexdigest(), report)
            self.assertEqual(runner.log.read_bytes(), raw)
            self.assertIn("retained", report)
            self.assertNotIn("\t", report)
            self.assertTrue(all(line == line.rstrip() for line in report.splitlines()))
            excerpt = report.split("unchanged full log bytes.\n\n", 1)[1]
            self.assertEqual(len(excerpt.splitlines()), 2000)


class InternalNotesTests(unittest.TestCase):
    """Task: TASK-0324 AC-01: where the D24 upgrade record goes."""

    def test_evidence_dir_root_internal_notes_and_public_mode(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(gate.os.environ, {"HALVO_INTERNAL_DIR": ""}):
            root = Path(tmp)
            dest, private = gate.evidence_dir(root, "upgrade")
            self.assertFalse(private)
            self.assertFalse(dest.is_relative_to(root))
            self.assertTrue(dest.is_dir())
            dest.rmdir()
            (root / "internal-notes").mkdir()
            self.assertEqual(gate.evidence_dir(root, "upgrade"), (root / "internal-notes/docs/release/evidence" / "upgrade", True))
            (root / "docs/release/evidence").mkdir(parents=True)
            self.assertEqual(gate.evidence_dir(root, "upgrade"), (root / "docs/release/evidence" / "upgrade", True))


if __name__ == "__main__":
    unittest.main()
