"""Cheap deterministic checks of the gate's input and failure accounting."""

import hashlib
import importlib.util
import json
from pathlib import Path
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

    def test_confirmed_list_has_every_gate(self):
        points = gate.start_points(Path(__file__).with_name("start-points.txt"))
        self.assertEqual(len(points), 14)
        self.assertEqual([p[0].split("/")[1] for p in points], [
            "TASK-0011", "TASK-0013", "TASK-0027", "TASK-0036", "TASK-0046", "TASK-0059", "TASK-0066",
            "TASK-0075", "TASK-0089", "TASK-0096", "TASK-0110", "TASK-0119", "TASK-0126", "TASK-0138",
        ])

    def test_tags_short_shas_duplicates_and_empty_list_are_refused(self):
        valid = "M1/TASK-0011 " + "a" * 40 + "\n"
        for bad in ("", "# nothing\n", "M1/TASK-0011 dev-m1\n", "M1/TASK-0011 abc1234\n", valid * 2,
                    valid + "M1/TASK-0013 " + "a" * 40 + "\n"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                self.parse(bad)

    def test_comments_are_allowed(self):
        self.assertEqual(self.parse("# coordinator confirmed\n\nM1/TASK-0011 " + "a" * 40 + "\n"),
                         [("M1/TASK-0011", "a" * 40)])

    def test_daemon_journal_steps_are_compared_by_persisted_value(self):
        self.assertEqual(gate.migration_phases('// Phases of the migration.\nconst (\n Detected = "detected"\n Done = "done"\n)\n'),
                         {"Detected": "detected", "Done": "done"})
        with self.assertRaises(ValueError):
            gate.migration_phases('const NotAMigration = "done"')

    def test_unknown_historical_failures_cannot_be_reinstall_passes(self):
        runner = gate.Gate.__new__(gate.Gate)
        runner.rows = []
        with self.assertRaises(RuntimeError):
            runner.unsupported("M2/TASK-0027", "b" * 40, "network unavailable")
        with self.assertRaises(RuntimeError):
            runner.unsupported("M1/TASK-0011", next(iter(gate.REINSTALL_REQUIRED)), "disk full")
        self.assertEqual(runner.rows, [])

    def test_scenario_results_are_machine_readable_events(self):
        with tempfile.TemporaryDirectory() as directory:
            runner = gate.Gate.__new__(gate.Gate)
            runner.log = Path(directory) / "run.log"
            runner.results = []
            runner.record("Historical/M1-TASK-0013", "pass")
            event = json.loads(runner.log.read_text())
            self.assertEqual(runner.results, [(event["Package"], event["Test"], event["Action"])])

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
