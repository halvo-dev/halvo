import hashlib
import json
from pathlib import Path
import tempfile
import unittest

import evidence
from unittest.mock import patch
from evidence import PACKAGE, TEST, free_space_error, results, write_evidence


class EvidenceTests(unittest.TestCase):
    def test_successful_report_uses_real_json_result(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            work = root / "work"
            log = (json.dumps({"Package": PACKAGE, "Test": TEST, "Action": "pass"}) + "\n").encode()
            work.with_name(work.name + ".evidence.log").write_bytes(log)
            code, path = write_evidence(root / "evidence", work, "a" * 40,
                                        "2026-11-28T12:34:56.000000Z", "end", 0, "command")
            self.assertEqual(code, 0)
            self.assertIn("- Commit: `" + "a" * 40 + "`", path.read_text())
            self.assertIn("- Exit code: 0", path.read_text())
            self.assertEqual(path.with_suffix(".results.tsv").read_text(),
                             f"# file or package\ttest\tstatus\n{PACKAGE}\t{TEST}\tpass\n")

    def test_results_require_the_acceptance_tests_json_outcome(self):
        def event(name, action):
            return json.dumps({"Package": PACKAGE, "Test": name, "Action": action}).encode() + b"\n"
        self.assertEqual(results(b"build output\n{not JSON\n" + event("TestOther", "pass")), "")
        for status in ("pass", "fail", "skip"):
            self.assertEqual(results(event(TEST, "run") + event(TEST, status)),
                             f"{PACKAGE}\t{TEST}\t{status}\n")

    def test_report_retains_failure_hash_and_the_last_2000_lines(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            work = root / "work.with-dot"
            log = b"omitted first line\n" + b"retained\tline  \n" * 2000
            work.with_name(work.name + ".evidence.log").write_bytes(log)
            for exit_code in (0, 7):
                code, path = write_evidence(root / "evidence", work, "a" * 40,
                                            "2026-11-28T12:34:56.000000Z", "end", exit_code, "command")
                text = path.read_text()
                self.assertEqual(code, exit_code or 1, "missing test results must never pass")
                self.assertIn(f"- Exit code: {code}", text)
                self.assertIn(hashlib.sha256(log).hexdigest(), text)
                self.assertNotIn("omitted first line", text)
                self.assertEqual(text.count("    retained        line\n"), 2000)
                self.assertEqual(path.with_suffix(".results.tsv").read_text(),
                                 "# file or package\ttest\tstatus\n")

    def test_free_space_check_fails_early_below_the_need(self):
        # Task: TASK-0316 AC-02
        with tempfile.TemporaryDirectory() as directory:
            self.assertIsNone(free_space_error(directory, {"HALVO_FRESH_VM_MIN_FREE_MIB": "1"}))
            error = free_space_error(directory, {"HALVO_FRESH_VM_MIN_FREE_MIB": str(2**40)})
            self.assertIn("MiB free on the file system of", error)
            self.assertIn("fresh-vm.sh prune", error)
            self.assertIn("must be a number", free_space_error(directory, {"HALVO_FRESH_VM_MIN_FREE_MIB": "6G"}))


class InternalNotesTests(unittest.TestCase):
    """Task: TASK-0324 AC-01: where the D24 fresh-vm record goes."""

    def test_evidence_dir_root_internal_notes_and_public_mode(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(evidence.os.environ, {"HALVO_INTERNAL_DIR": ""}):
            root = Path(tmp)
            dest, private = evidence.evidence_dir(root, "fresh-vm")
            self.assertFalse(private)
            self.assertFalse(dest.is_relative_to(root))
            self.assertTrue(dest.is_dir())
            dest.rmdir()
            (root / "internal-notes").mkdir()
            self.assertEqual(evidence.evidence_dir(root, "fresh-vm"), (root / "internal-notes/docs/release/evidence" / "fresh-vm", True))
            (root / "docs/release/evidence").mkdir(parents=True)
            self.assertEqual(evidence.evidence_dir(root, "fresh-vm"), (root / "docs/release/evidence" / "fresh-vm", True))


if __name__ == "__main__":
    unittest.main()
