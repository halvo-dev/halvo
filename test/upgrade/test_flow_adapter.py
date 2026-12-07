import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("flow_adapter", Path(__file__).with_name("flow_adapter.py"))
adapter = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adapter)


class UpgradeCompositionTests(unittest.TestCase):
    def test_only_upgrade_composition_extends_both_prerequisite_limits(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            report = root / "report.md"
            args = root / "args.json"
            driver = root / "fake-driver"
            driver.write_text(f"#!{sys.executable}\nimport json, sys\nfrom pathlib import Path\n"
                              f"Path({str(args)!r}).write_text(json.dumps(sys.argv[1:]))\n"
                              f"Path({str(report)!r}).write_text('**Command → usable panel: 2m1s** (budget 1h); "
                              "**command → Paper TCP connected: 12m34s** (budget 1h, SPEC-0012 D59)\\n**Result: passed**')\n")
            driver.chmod(0o700)
            self.assertEqual(adapter.main([str(driver), "flow", "-report", str(report)]), 0)
            self.assertEqual(json.loads(args.read_text())[-4:], ["-budget", "1h", "-panel-budget", "1h"])
            measurement = json.loads((root / "upgrade-setup.json").read_text())
            self.assertEqual(measurement["install_to_panel"], "2m1s")
            self.assertEqual(measurement["install_to_paper"], "12m34s")
            self.assertEqual(measurement["nested_vm_gates"], {"panel": "120s", "paper_tcp_ceiling": "900s"})
            self.assertEqual(measurement["rc_vps_targets"], {"panel": "120s", "paper_tcp": "300s", "paper_tcp_release_blocker": False})
            self.assertFalse(measurement["claims_spec0012_ac09"])

    def test_callers_cannot_override_either_composition_limit(self):
        for flag in ("-budget", "--budget=3h", "-paper-ceiling", "--paper-ceiling=3h", "-panel-budget", "--panel-budget=3h"):
            with self.subTest(flag=flag), self.assertRaises(ValueError):
                adapter.main(["unused-driver", "flow", flag])

    def test_setup_timing_is_retained_without_claiming_install_acceptance(self):
        raw = ("## SPEC-0012 fresh-VM acceptance\n\n"
               "**Command → usable panel: 2m1s** (budget 1h0m0s); "
               "**command → Paper TCP connected: 12m34s** (budget 1h0m0s, SPEC-0012 D59)\n\n"
               "**Result: passed** in 20m\n| panel rollback | 2m | ok |\n")
        report, elapsed = adapter.upgrade_report(raw)
        self.assertEqual(elapsed, {"install_to_panel": "2m1s", "install_to_paper": "12m34s"})
        self.assertIn("SPEC-0012 AC-09 is not claimed", report)
        self.assertIn("120-second panel limit and 900-second Paper TCP regression ceiling", report)
        self.assertIn("300-second Paper target is not a release blocker", report)
        self.assertIn("install → usable panel took 2m1s", report)
        self.assertIn("install → Paper TCP connected took 12m34s", report)
        self.assertIn("**Upgrade-only result: passed**", report)
        self.assertIn("panel rollback | 2m | ok", report)
        self.assertNotIn("(budget 1h0m0s", report)

    def test_new_ceiling_evidence_retains_actual_time_without_an_rc_claim(self):
        raw = ("## SPEC-0012 nested-VM regression\n\n"
               "The panel has a hard 120-second gate; Paper has a 900-second regression ceiling.\n\n"
               "**Command → usable panel: 1m26s** (budget 1h0m0s, SPEC-0012 D60)\n\n"
               "**Command → Paper TCP connected: 11m39s** "
               "(RC VPS target 5m0s: MISSED; nested regression ceiling 1h0m0s: met, SPEC-0012 D60)\n"
               "**Result: passed**\n")
        report, elapsed = adapter.upgrade_report(raw)
        self.assertEqual(elapsed, {"install_to_panel": "1m26s", "install_to_paper": "11m39s"})
        self.assertIn("SPEC-0012 AC-09 is not claimed", report)
        self.assertIn("install → Paper TCP connected took 11m39s", report)
        self.assertNotIn("The panel has a hard 120-second gate;", report)
        self.assertNotIn("regression ceiling 1h0m0s", report)

    def test_failed_update_exit_is_not_hidden_by_composition(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            report = root / "report.md"
            driver = root / "fake-driver"
            driver.write_text("#!/bin/sh\nprintf '%s\\n' '**Result: failed**' > " + str(report) + "\nexit 23\n")
            driver.chmod(0o700)
            result = subprocess.run([sys.executable, str(Path(__file__).with_name("flow_adapter.py")),
                                     str(driver), "flow", "-report", str(report)], check=False)
            self.assertEqual(result.returncode, 23)
            self.assertIn("**Upgrade-only result: failed**", report.read_text())
            self.assertTrue((root / "upgrade-setup.json").exists())

    def test_timing_is_not_invented_for_early_failure(self):
        report, elapsed = adapter.upgrade_report("## fresh-VM\n**Result: failed**\n")
        self.assertEqual(elapsed, {"install_to_panel": None, "install_to_paper": None})
        self.assertIn("SPEC-0012 AC-09 is not claimed", report)


if __name__ == "__main__":
    unittest.main()
