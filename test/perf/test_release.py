"""Offline regression tests for the release benchmark entry points."""
import argparse
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import re
from pathlib import Path
import ssl
import subprocess
import tempfile
import threading
import unittest
from unittest.mock import patch

import fixture
import release
from test_fixture import FakeHost


class ReleaseTests(unittest.TestCase):
    def test_pinned_spark_is_selected_for_paper_in_every_variant(self):
        flags = fixture.benchmark_jvm_flags({"gc_flag": "-Xlog:gc"}, "paper")
        self.assertEqual(flags, ["-Xlog:gc", "-Dpaper.preferSparkPlugin=true"])
        self.assertEqual(fixture.benchmark_jvm_flags({"gc_flag": "-Xlog:gc"}, "velocity"), ["-Xlog:gc"])

    def test_new_java25_defaults_still_select_the_pinned_java21_image(self):
        raw = json.dumps({"name": "Paper", "install": {}, "images": [{"label": "Java 25", "java_major": 25, "ref": "new"}, {"label": "Java 21", "java_major": 21, "ref": "old"}]})
        egg = fixture.benchmark_egg(raw, "paper", "pinned-java21")
        self.assertEqual(egg["images"], [{"label": "Java 21", "java_major": 21, "ref": "pinned-java21"}])
        self.assertIsNone(egg["install"])
        self.assertEqual(json.loads(raw)["images"][0]["java_major"], 25)

    def test_single_backend_removes_upstream_forced_hosts(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "downloads").mkdir()
            (root / "plugin/build").mkdir(parents=True)
            for name in ("paper", "velocity", "chunky", "spark"):
                (root / "downloads" / name).write_bytes(b"fixture")
            (root / "plugin/build/HalvoBenchProbe.jar").write_bytes(b"probe")
            item = fixture.Fixture.__new__(fixture.Fixture)
            item.root, item.args = root, argparse.Namespace(profile="smoke")
            item.settings = {"server_properties": {}, "paper_port": 25565, "velocity_port": 25577}
            item.route = {"spawn": {"x": 0, "y": 100, "z": 0, "spacing": 2}}
            item.defaults = {"velocity/velocity.toml": 'bind = "0.0.0.0:25577"\nonline-mode = true\nforce-key-authentication = true\nplayer-info-forwarding-mode = "none"\nlogin-ratelimit = 3000\n[servers]\nlobby = "127.0.0.1:30000"\ntry = ["lobby"]\n[forced-hosts]\n"games.example.test" = ["removed-server"]\n[advanced]\ncompression-threshold = 256\n'}
            writes = {}
            item.own_file = lambda directory, relative, content: writes.update({relative: content})
            item.configure_games(root / "paper", root / "velocity", "srv-" + "0" * 26 + ":25565")
            self.assertNotIn("removed-server", writes["velocity.toml"])
            self.assertIn('[servers]\nlobby = "srv-', writes["velocity.toml"])
            self.assertIn("[advanced]", writes["velocity.toml"])

    def test_velocity_gets_a_published_loopback_allocation(self):
        calls = []
        class API:
            def call(self, method, path, body=None):
                calls.append((method, path, body))
                if method == "POST":
                    return {"created": 1, "skipped": 0}
                return {"data": [{"id": "alloc_" + "0" * 26, "ip": "127.0.0.1", "port": 41000}]}
        item = fixture.Fixture.__new__(fixture.Fixture)
        item.api = API()
        with patch.object(fixture, "free_port", return_value=41000):
            selection = item.proxy_allocation("node_" + "0" * 26)
        self.assertEqual(selection, {"primary_id": "alloc_" + "0" * 26, "additional_ids": []})
        self.assertEqual(calls[0][2], {"ip": "127.0.0.1", "ports": ["41000"], "alias": None})

    def test_container_lookup_survives_removed_fixup_between_list_and_inspect(self):
        item = fixture.Fixture.__new__(fixture.Fixture)
        item.args = argparse.Namespace(variant="halvod-default")
        server, helper, game = "srv_" + "0" * 26, "a" * 64, "b" * 64
        item.server_ids, item.containers = [server], []
        def docker(argv, **_kwargs):
            if argv[3] == "ps":
                return subprocess.CompletedProcess(argv, 0, (helper + "\n" + game + "\n").encode(), b"")
            if argv[-1] == helper:
                return subprocess.CompletedProcess(argv, 1, b"[]", b"Error: No such object: removed fixup")
            return subprocess.CompletedProcess(argv, 0, json.dumps([{"Config": {"Labels": {}}, "State": {"Running": True}}]).encode(), b"")
        with patch.object(fixture.subprocess, "run", docker):
            self.assertEqual(item.game_container(server, "label=halvo.server_id="), game)
        self.assertEqual(item.containers, [game])

    def test_xfs_fixture_root_has_required_private_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            item = fixture.Fixture.__new__(fixture.Fixture)
            item.work = Path(tmp)
            item.config = {"disk_mib": 4096}
            item.mounts, item.loops = [], []
            item.command = lambda argv, **_kwargs: {"--find": b"/dev/loop0\n", "--list": b"1\n"}.get(argv[1], b"") if argv[0] == "losetup" else b""
            mount = item.xfs()
            self.assertEqual(mount.stat().st_mode & 0o777, 0o700)

    def test_evidence_can_be_regenerated_but_dirty_source_refuses(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def git(*args):
                subprocess.run(["git", *args], cwd=root, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            git("init")
            (root / ".gitignore").write_text("/test/perf/results/\n")
            source = root / "README.md"
            source.write_text("committed source\n")
            git("add", ".")
            git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "fixture")
            evidence = root / "docs/release/evidence/perf-smoke/previous.md"
            evidence.parent.mkdir(parents=True)
            evidence.write_text("previous failed run\n")
            with patch.object(release, "ROOT", root), patch.object(release, "BENCH", root / "test/perf"):
                runner = release.Runner("smoke", root / "config.json")
                runner.log.close()
                source.write_text("uncommitted change\n")
                with self.assertRaisesRegex(RuntimeError, "Commit the source"):
                    release.Runner("smoke", root / "config.json")

    def test_halvo_https_session_keeps_secure_cookie_and_verifies_certificate(self):
        with tempfile.TemporaryDirectory() as tmp:
            cert, key = Path(tmp) / "cert.pem", Path(tmp) / "key.pem"
            subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", str(key), "-out", str(cert)], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

            class Handler(BaseHTTPRequestHandler):
                def do_POST(self):
                    self.send_response(200)
                    self.send_header("Set-Cookie", "__Host-halvo_session=fixture; Secure; HttpOnly; Path=/; SameSite=Lax")
                    self.end_headers()
                    self.wfile.write(b'{"state":"full"}')

                def do_GET(self):
                    self.send_response(200 if self.headers.get("Cookie") == "__Host-halvo_session=fixture" else 401)
                    self.end_headers()
                    self.wfile.write(b'{"authenticated":true}')

                def log_message(self, *_args):
                    pass

            server = HTTPServer(("127.0.0.1", 0), Handler)
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(cert, key)
            server.socket = context.wrap_socket(server.socket, server_side=True)
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                url = "https://127.0.0.1:" + str(server.server_port)
                api = fixture.API(url, cafile=cert)
                self.assertEqual(api.call("POST", "/login")["state"], "full")
                self.assertTrue(api.call("GET", "/nodes")["authenticated"])
                with self.assertRaises(fixture.urllib.error.URLError):
                    fixture.API(url).call("GET", "/nodes")
            finally:
                server.shutdown()
                thread.join()
                server.server_close()

    def test_smoke_profile_matches_driver_and_skips_pelican(self):
        self.assertEqual(fixture.get_profile("smoke"), {"name": "smoke", "radius": 32, "bots": 2, "warmup_seconds": 10, "measure_seconds": 60, "repetitions": 1})
        self.assertEqual(fixture.pregen_timeout_seconds("gate"), 14400)
        self.assertEqual(fixture.pregen_timeout_seconds("validation"), 3600)
        self.assertEqual(fixture.pregen_timeout_seconds("smoke"), 3600)
        self.assertEqual(fixture.get_profile("absolute"),
                         {"name": "absolute", "radius": 2000, "bots": 40, "warmup_seconds": 120,
                          "measure_seconds": 1200, "repetitions": 1})
        # The manifest profile must keep exactly the Go collector's fields.
        go = (Path(__file__).resolve().parent / "harness/metrics.go").read_text()
        struct = go[go.index("type Profile struct"):]
        go_fields = set(re.findall(r'json:"([a-z_]+)"', struct[:struct.index("}")]))
        for name in ("gate", "validation", "smoke", "absolute"):
            self.assertEqual(set(fixture.get_profile(name)), go_fields)
        artifacts = json.loads((release.BENCH / "artifacts.lock").read_text())["artifacts"]
        selected = fixture.profile_artifacts(artifacts, "smoke")
        self.assertEqual(len(selected), len(artifacts) - 6)
        self.assertFalse({"wings", "panel", "php", "mariadb", "paper-egg", "velocity-egg"} & {a["id"] for a in selected})
        self.assertEqual(fixture.profile_artifacts(artifacts, "absolute"), selected)
        self.assertEqual(fixture.profile_artifacts(artifacts, "gate"), artifacts)

    def test_smoke_direct_fixture_rejects_wrong_variant_and_repetition(self):
        for variant, repetition in (("wings-default", 1), ("all", 1), ("halvod-default", 2)):
            item = fixture.Fixture.__new__(fixture.Fixture)
            item.args = argparse.Namespace(profile="smoke", variant=variant, repetition=repetition)
            with self.assertRaisesRegex(RuntimeError, "one halvod-default"):
                item.preflight()

    def test_preflight_host_only_reads_without_download_or_restart(self):
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp) as host:
            item = host.fixture()
            item.lock()
            try:
                item.host_preflight()
            finally:
                item.unlock()
            self.assertEqual(host.mutations(), [])
            self.assertTrue(any("ps" in c for c in host.calls))
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp, all_containers=b"f" * 64) as host:
            with self.assertRaisesRegex(RuntimeError, "existing Docker containers"):
                host.fixture().host_preflight()
            self.assertEqual(host.mutations(), [])


    def test_absolute_report_round_trips_through_criterion_four(self):
        candidate = "a" * 40
        run = {
            "variant": "halvod-default", "valid": True, "healthy_ticks": 95, "measured_ticks": 100,
            "manifest": {"profile": fixture.get_profile("absolute"), "seed": 731993, "artifacts": [],
                         "cpu_percent": 200, "container_ram_mib": 4096},
            "memory_limits": {"paper_bytes": 4096 << 20, "velocity_bytes": 1024 << 20},
            "paper_cgroup": {"oom_kills": 0}, "velocity_cgroup": {"oom_kills": 0},
            "docker_oom_kills": 0, "mspt": {"p99_ms": 50},
        }
        cases = {
            "valid": (("valid",), False, "D70 load valid"),
            "paper": (("memory_limits", "paper_bytes"), (4097 << 20) + 1, "Memory limit matches L"),
            "velocity": (("memory_limits", "velocity_bytes"), 0, "Memory limit matches L"),
            "paper-oom": (("paper_cgroup", "oom_kills"), 1, "OOM kills"),
            "velocity-oom": (("velocity_cgroup", "oom_kills"), 1, "OOM kills"),
            "docker-oom": (("docker_oom_kills",), 1, "OOM kills"),
            "p99": (("mspt", "p99_ms"), 50.0000001, "MSPT p99"),
            "p99-zero": (("mspt", "p99_ms"), 0, "MSPT p99"),
        }
        with tempfile.TemporaryDirectory() as tmp:
            dest = Path(tmp)
            path = dest / "perf.md"
            path.write_text((release.ROOT / "docs/release/perf.md").read_text())

            def write(row, error=""):
                return release.write_absolute(path, {"profile": "absolute", "runs": [row]}, "",
                                              candidate, {"Start UTC": "fixed"}, error)

            self.assertTrue(write(run))
            good = path.read_text()
            parser_input = {"pass": [good, ""], "wrong-candidate": [good.replace(candidate, "b" * 40), "candidate commit"]}
            parser_input["variant"] = [good.replace("- Variant: halvod-default", "- Variant: wings-default"), "Variant"]
            parser_input["bots"] = [good.replace("- Bots: 40", "- Bots: 2"), "Bots"]
            self.assertFalse(write(run, "fixture cleanup failed"))
            parser_input["cleanup"] = [path.read_text(), "no passing absolute smoke"]
            for name, (keys, value, diagnostic) in cases.items():
                with self.subTest(name=name):
                    bad = deepcopy(run)
                    if len(keys) == 1:
                        bad[keys[0]] = value
                    else:
                        bad[keys[0]][keys[1]] = value
                    self.assertFalse(write(bad))
                    output = path.read_text()
                    self.assertIn("**Release gate: FAIL (absolute smoke).**", output)
                    # Verify the reader rejects the value even if a report claims PASS.
                    parser_input[name] = [output.replace("**Release gate: FAIL", "**Release gate: PASS"), diagnostic]

            payload = dest / "reports.json"
            payload.write_text(json.dumps(parser_input))
            overlay = dest / "overlay.json"
            # Go's overlay adds the test to package main without editing releasecheck.
            virtual_test = release.ROOT / "tools/releasecheck/perf_writer_test.go"
            source = release.BENCH / "testdata/perf_writer_test.go"
            overlay.write_text(json.dumps({"Replace": {str(virtual_test): str(source)}}))
            proc = subprocess.run(["go", "test", "-overlay", str(overlay), "-run", "^TestPerfWriterOutput$", "./tools/releasecheck"],
                                  cwd=release.ROOT, env={**release.os.environ, "HALVO_PERF_WRITER_REPORTS": str(payload)},
                                  capture_output=True, text=True, check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)


class InternalNotesTests(unittest.TestCase):
    """Task: TASK-0324 AC-01: where the D24 perf-smoke record goes."""

    def test_evidence_dir_root_internal_notes_and_public_mode(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(release.os.environ, {"HALVO_INTERNAL_DIR": ""}):
            root = Path(tmp)
            dest, private = release.evidence_dir(root, "perf-smoke")
            self.assertFalse(private)
            self.assertFalse(dest.is_relative_to(root))
            self.assertTrue(dest.is_dir())
            dest.rmdir()
            (root / "internal-notes").mkdir()
            self.assertEqual(release.evidence_dir(root, "perf-smoke"), (root / "internal-notes/docs/release/evidence" / "perf-smoke", True))
            (root / "docs/release/evidence").mkdir(parents=True)
            self.assertEqual(release.evidence_dir(root, "perf-smoke"), (root / "docs/release/evidence" / "perf-smoke", True))


if __name__ == "__main__":
    unittest.main()
