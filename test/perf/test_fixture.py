"""Offline tests of fixture safety and protocol helpers; no Docker is invoked."""
import argparse
import fcntl
import hashlib
import os
import importlib.util
import io
import json
from pathlib import Path
import socket
import subprocess
import tarfile
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, call, patch
from urllib.error import HTTPError
import zipfile

import fixture
import status_ping
from wings import bootstrap
from wings.fixture import memory_setting


class FixtureTests(unittest.TestCase):
    def xfs_fixture(self, tmp, dio=b"1\n"):
        calls = []

        def command(argv, **_kwargs):
            calls.append(list(argv))
            if argv[:2] == ["losetup", "--find"]:
                return b"/dev/loop7\n"
            if argv[:2] == ["losetup", "--list"]:
                return dio
            return b""
        item = fixture.Fixture.__new__(fixture.Fixture)
        item.work, item.config = Path(tmp), {"disk_mib": 1}
        item.mounts, item.loops = [], []
        item.command = command
        return item, calls

    def test_xfs_uses_an_owned_direct_io_loop_device(self):
        with tempfile.TemporaryDirectory() as tmp:
            item, calls = self.xfs_fixture(tmp)
            mount = item.xfs()
            image = str(Path(tmp) / "servers.xfs")
            self.assertEqual(calls[1], ["losetup", "--find", "--show", "--direct-io=on", "--", image])
            self.assertEqual(calls[2], ["losetup", "--list", "--noheadings", "--output", "DIO", "--", "/dev/loop7"])
            self.assertEqual(calls[3], ["mount", "-o", "prjquota", "--", "/dev/loop7", str(mount)])
            self.assertEqual((item.loops, item.mounts), (["/dev/loop7"], [mount]))

    def test_xfs_refuses_buffered_loop_and_keeps_it_for_cleanup(self):
        with tempfile.TemporaryDirectory() as tmp:
            item, calls = self.xfs_fixture(tmp, dio=b"0\n")
            with self.assertRaisesRegex(RuntimeError, "direct-I/O loop device"):
                item.xfs()
            self.assertEqual(item.loops, ["/dev/loop7"])
            self.assertFalse(any(c[0] == "mount" for c in calls))

    def test_cleanup_detaches_owned_loop_after_unmount(self):
        with tempfile.TemporaryDirectory() as tmp:
            item = fixture.Fixture.__new__(fixture.Fixture)
            item.args = argparse.Namespace(variant="wings-default")
            item.output = Path(tmp)
            item.children, item.containers, item.networks, item.created_users = [], [], [], []
            item.owned_bridges, item.owned_nft_table, item.docker_changed = [], False, False
            mount = Path(tmp) / "servers"
            item.mounts, item.loops = [mount], ["/dev/loop7"]
            calls = []
            item.command = lambda argv, **_kwargs: calls.append(list(argv)) or b""
            with patch.object(fixture.Path, "read_text", return_value=""):
                item.cleanup()
            self.assertIn(["umount", "--", str(mount)], calls)
            self.assertEqual(calls[-1], ["losetup", "--detach", "--", "/dev/loop7"])
            self.assertLess(calls.index(["umount", "--", str(mount)]), calls.index(calls[-1]))

    def test_wings_memory_discontinuities(self):
        for limit in (1024, 2048, 2049, 2253, 2355, 4096, 4097, 4506, 8192):
            memory = memory_setting(limit)
            percent = 115 if memory <= 2048 else 110 if memory <= 4096 else 105
            self.assertLessEqual(abs(memory * percent / 100 - limit), 1)

    def test_stopped_restart_policy_container_refuses_lifecycle(self):
        # A stopped container with RestartPolicy=always is invisible to `docker ps`
        # but would be started by the Docker restart; the real lifecycle refuses.
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp, all_containers=b"f" * 64 + b"\n") as host:
            item = host.fixture()
            with self.assertRaisesRegex(RuntimeError, "existing Docker containers"):
                fixture.run(item)
            self.assertIn(["docker", "--host", fixture.LOCAL_DOCKER, "ps", "--all", "--quiet"], host.calls)
            self.assertEqual(host.mutations(), [])
            self.assertIsNone(item.lock_fd)

    def test_remote_docker_target_refuses_before_host_changes(self):
        for env, context in (({"DOCKER_CONTEXT": "remote-empty"}, b"default"), ({"DOCKER_HOST": "tcp://203.0.113.7:2376"}, b"default"), ({}, b"remote-empty")):
            # The remote context is empty while the local host is busy: a client
            # call through it would wrongly see an idle host.
            with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp, all_containers=b"f" * 64, context=context, env=env) as host:
                with self.assertRaisesRegex(RuntimeError, "Docker context|DOCKER_HOST|DOCKER_CONTEXT"):
                    fixture.run(host.fixture())
                self.assertEqual(host.mutations(), [])
                self.assertFalse(any(c[:2] == ["docker", "--host"] for c in host.calls), host.calls)

    def test_docker_calls_are_pinned_to_the_local_socket(self):
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp, env={"DOCKER_HOST": fixture.LOCAL_DOCKER}) as host:
            item = host.fixture()
            item.command(["docker", "ps", "--all", "--quiet"])
            item.command(["nft", "list", "tables"])
            self.assertEqual(host.calls, [["docker", "--host", fixture.LOCAL_DOCKER, "ps", "--all", "--quiet"], ["nft", "list", "tables"]])
            self.assertTrue(all("DOCKER_HOST" not in env and "DOCKER_CONTEXT" not in env for env in host.envs))

    def test_parallel_run_refused_without_mutation(self):
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp) as host:
            holder = os.open(fixture.HOST_LOCK, os.O_RDWR | os.O_CREAT, 0o600)
            try:
                fcntl.flock(holder, fcntl.LOCK_EX | fcntl.LOCK_NB)
                with self.assertRaisesRegex(RuntimeError, "host lock"):
                    fixture.run(host.fixture())
                self.assertEqual(host.calls, [])
            finally:
                os.close(holder)
            # Released after the first run's cleanup: a later run may lock again.
            item = host.fixture()
            item.lock()
            item.unlock()

    def test_halvod_bridge_and_firewall_cleaned_after_failure_at_every_stage(self):
        with tempfile.TemporaryDirectory() as tmp:
            total = halvo_stage_run(Path(tmp) / "count", None)[0]
            self.assertGreater(total, 10)
            for stage in range(total):
                operations, cleanup_calls = halvo_stage_run(Path(tmp) / str(stage), stage)
                self.assertIn(["docker", "network", "rm", "--", "a" * 64], cleanup_calls, stage)
                self.assertIn(["nft", "delete", "table", "inet", "halvo"], cleanup_calls, stage)
                self.assertIn(["docker", "ps", "--all", "--quiet", "--no-trunc", "--filter", "label=halvo.server_id"], cleanup_calls, stage)
                self.assertIn(["docker", "rm", "--force", "--volumes", "--", "c" * 64], cleanup_calls, stage)

    def test_halvo_fixture_uses_only_its_own_panel_configuration(self):
        inherited = {
            "CREDENTIALS_DIRECTORY": "/host/credentials",
            "HALVO_DATABASE_OWNER_URL": "inherited-owner-configuration",
            "HALVOD_REGISTRY_AUTH_FILE": "inherited-registry-configuration",
        }
        with tempfile.TemporaryDirectory() as tmp, patch.dict(fixture.os.environ, inherited):
            root = Path(tmp) / "fixture"
            halvo_calls = []
            halvo_stage_run(root, None, halvo_calls=halvo_calls)
            self.assertEqual([argv[:3] for argv, _ in halvo_calls], [
                ("/opt/halvo", "migrate", "--env-file="),
                ("/opt/halvo", "user", "create"),
                ("/opt/halvo", "serve", "--env-file="),
                ("/opt/halvod", "enroll", "--env-file="),
                ("/opt/halvod", "run", "--env-file="),
            ])
            for argv, env in halvo_calls:
                self.assertEqual(argv.count("--env-file="), 1)
                self.assertEqual(env["CREDENTIALS_DIRECTORY"], str(root / "credentials"))
                self.assertNotIn("HALVO_DATABASE_OWNER_URL", env)
                self.assertNotIn("HALVOD_REGISTRY_AUTH_FILE", env)
            credentials = root / "credentials"
            self.assertEqual(credentials.stat().st_mode & 0o777, 0o700)
            self.assertEqual(list(credentials.iterdir()), [])

    def test_panel_migration_retries_postgres_readiness_and_fails_once_on_migration_error(self):
        item = fixture.Fixture.__new__(fixture.Fixture)
        item.command = Mock(side_effect=[
            RuntimeError("Fixture command docker exec exited 2"), b"",
            RuntimeError("Fixture command halvo exited 1"),
        ])
        migrate = ["/opt/halvo", "migrate", "--env-file="]
        with patch.object(fixture.time, "sleep") as sleep:
            with self.assertRaisesRegex(RuntimeError, r"Panel migration failed.*halvo exited 1"):
                item.migrate_panel("b" * 64, migrate, {})
        self.assertEqual([call.args[0][:2] for call in item.command.call_args_list],
                         [["docker", "exec"], ["docker", "exec"], ["/opt/halvo", "migrate"]])
        self.assertIn("127.0.0.1", item.command.call_args_list[0].args[0])
        self.assertLessEqual(item.command.call_args.kwargs["timeout"], 120)
        sleep.assert_called_once()

    def test_panel_migration_readiness_timeout_has_safe_last_error(self):
        item = fixture.Fixture.__new__(fixture.Fixture)
        failure = subprocess.CompletedProcess([], 2, b"", b"postgres://user:fixture-secret@localhost")
        with patch.object(fixture.subprocess, "run", return_value=failure) as run, \
                patch.object(fixture.time, "monotonic", side_effect=[0, 0, 0, 120]), patch.object(fixture.time, "sleep"):
            with self.assertRaises(RuntimeError) as error:
                item.migrate_panel("b" * 64, ["/opt/halvo", "migrate"], {})
        self.assertEqual(str(error.exception), "Timed out waiting for fixture PostgreSQL: Fixture command docker exec exited 2")
        self.assertEqual(run.call_count, 1)

    def test_symlink_write_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp) / "server"
            directory.mkdir()
            (directory / "plugins").symlink_to(Path(tmp), target_is_directory=True)
            item = fixture.Fixture.__new__(fixture.Fixture)
            with self.assertRaisesRegex(RuntimeError, "Symlink"):
                item.own_file(directory, "plugins/plugin.jar", b"data")
            self.assertFalse((Path(tmp) / "plugin.jar").exists())

    def test_identifiers_and_backend_addresses(self):
        for prefix, pattern in (("node", fixture.NODE_ID), ("srv", fixture.SERVER_ID), ("egg", fixture.EGG_ID), ("eim", fixture.IMPORT_ID)):
            self.assertEqual(fixture.checked_id(prefix + "_" + "0" * 26, pattern), prefix + "_" + "0" * 26)
            with self.assertRaises(RuntimeError):
                fixture.checked_id("00000000-0000-0000-0000-000000000000", pattern)
        for value in ("--force", "../production", "not-a-uuid"):
            with self.assertRaises(RuntimeError):
                fixture.checked_id(value)
        self.assertEqual(fixture.Fixture.endpoint("172.29.0.2:25565"), ("172.29.0.2", 25565))
        # The D12 bridge address is the server alias, passed to Velocity unchanged.
        alias = "srv-" + "0a" * 13
        self.assertEqual(fixture.Fixture.endpoint(alias + ":25565"), (alias, 25565))
        for value in ("host.example:25565", "srv_" + "0a" * 13 + ":25565", "srv-" + "0a" * 12 + ":25565", "srv-" + "0A" * 13 + ":25565", "127.0.0.1:22", "127.0.0.1:99999", "25565", None):
            with self.assertRaises((ValueError, RuntimeError)):
                fixture.Fixture.endpoint(value)

    def test_d12_alias_resolves_on_the_halvo_bridge_only(self):
        alias = "srv-" + "0a" * 13
        item = fixture.Fixture.__new__(fixture.Fixture)
        networks = {"halvo": {"Aliases": [alias], "IPAddress": "172.30.0.5"}, "bridge": {"Aliases": [], "IPAddress": "172.17.0.2"}}
        item.inspect = lambda container: {"NetworkSettings": {"Networks": networks}}
        self.assertEqual(item.bridge_ip("c" * 64, alias), "172.30.0.5")
        networks["halvo"] = {"DNSNames": ["other", alias], "IPAddress": "172.30.0.6"}
        self.assertEqual(item.bridge_ip("c" * 64, alias), "172.30.0.6")
        for bad in ({"Aliases": ["srv-" + "0b" * 13], "IPAddress": "172.30.0.5"}, {"Aliases": [alias], "IPAddress": "$(id)"}, None):
            if bad is None:
                networks.pop("halvo", None)
            else:
                networks["halvo"] = bad
            with self.assertRaises((RuntimeError, ValueError)):
                item.bridge_ip("c" * 64, alias)

    def test_status_ping_names_the_velocity_address(self):
        listener = socket.socket()
        listener.bind(("127.0.0.1", 0))
        listener.listen(1)
        seen = {}

        def serve():
            connection, _ = listener.accept()
            with connection:
                length = status_ping.read_varint(connection)
                handshake = status_ping.read_exact(connection, length)
                seen["handshake"] = handshake
                status_ping.read_exact(connection, status_ping.read_varint(connection))
                status_ping.packet(connection, b"\0" + status_ping.varint(2) + b"{}")
                pong = status_ping.read_exact(connection, status_ping.read_varint(connection))
                status_ping.packet(connection, pong)
        thread = threading.Thread(target=serve)
        thread.start()
        with listener:
            status_ping.status_ping("127.0.0.1", listener.getsockname()[1], "srv-" + "0a" * 13)
        thread.join(5)
        self.assertIn(("srv-" + "0a" * 13).encode(), seen["handshake"])
        self.assertNotIn(b"127.0.0.1", seen["handshake"])

    def test_status_varint_bounds_and_eof(self):
        for value in (0, 1, 127, 128, 772, 65536):
            left, right = socket.socketpair()
            with left, right:
                left.sendall(status_ping.varint(value))
                self.assertEqual(status_ping.read_varint(right), value)
        left, right = socket.socketpair()
        with left, right:
            left.sendall(b"\x80" * 5)
            with self.assertRaisesRegex(RuntimeError, "Oversized"):
                status_ping.read_varint(right)

    def test_upstream_archive_inventory_detects_renamed_content(self):
        spec = importlib.util.spec_from_file_location("fixture_check", Path(__file__).with_name("check-fixtures.py"))
        check = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(check)
        source = b"class UpstreamFixture {}\n"
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "upstream.tar.gz"
            with tarfile.open(path, "w:gz") as archive:
                info = tarfile.TarInfo("vendor/original.java")
                info.size = len(source)
                archive.addfile(info, io.BytesIO(source))
            self.assertEqual(check.inventory(path)[hashlib.sha256(source).hexdigest()], "vendor/original.java")

    def test_wings_seeds_verified_velocity_default_before_first_start(self):
        config = b'bind = "0.0.0.0:25577"\n'
        jar = io.BytesIO()
        with zipfile.ZipFile(jar, "w") as archive:
            archive.writestr("default-velocity.toml", config)
        jar_bytes = jar.getvalue()
        with tempfile.TemporaryDirectory() as tmp, FakeHost(tmp) as host:
            (host.root / "artifacts.lock").write_text(json.dumps({
                "artifacts": [{"id": "velocity", "sha256": hashlib.sha256(jar_bytes).hexdigest()}],
            }))
            downloads = host.root / "downloads"
            downloads.mkdir()
            (downloads / "paper").write_bytes(b"paper")
            (downloads / "velocity").write_bytes(jar_bytes)
            item = host.fixture()
            item.paper_dir = host.work / "paper"
            item.velocity_dir = host.work / "velocity"
            item.own_file = Mock()

            def first_launch():
                item.own_file.assert_any_call(item.velocity_dir, "velocity.toml", config)
                raise StageFailure

            with patch.object(item, "launch_games", side_effect=first_launch):
                with self.assertRaises(StageFailure):
                    item.start_games()

            (downloads / "velocity").write_bytes(jar_bytes + b"tampered")
            item.own_file.reset_mock()
            with patch.object(item, "launch_games") as launch_games:
                with self.assertRaisesRegex(RuntimeError, "Unverified artifact: velocity"):
                    item.start_games()
            launch_games.assert_not_called()
            self.assertNotIn("velocity.toml", [call.args[1] for call in item.own_file.call_args_list])

    def test_halvo_network_settings_are_written_through_client_startup_api(self):
        item = fixture.Fixture.__new__(fixture.Fixture)
        item.paper_id = "srv_" + "1" * 26
        item.velocity_id = "srv_" + "2" * 26
        item.api = Mock()
        item.set_halvo_network_modes()
        self.assertEqual(item.api.call.call_args_list, [
            call("PATCH", f"/api/client/servers/{item.paper_id}/startup", {"variables": {"ONLINE_MODE": "false"}}),
            call("PATCH", f"/api/client/servers/{item.velocity_id}/startup", {"variables": {"FORWARDING_MODE": "none"}}),
        ])

    def test_effective_network_config_evidence_requires_the_same_modes_for_every_variant(self):
        with tempfile.TemporaryDirectory() as tmp:
            item = fixture.Fixture.__new__(fixture.Fixture)
            item.paper_dir, item.velocity_dir, item.output = (Path(tmp) / name for name in ("paper", "velocity", "output"))
            for directory in (item.paper_dir, item.velocity_dir, item.output):
                directory.mkdir()
            item.args = SimpleNamespace(profile="gate")
            paper = item.paper_dir / "server.properties"
            velocity = item.velocity_dir / "velocity.toml"
            evidence = item.output / "effective-network-config.json"
            for paper_mode, max_players, velocity_mode, expected_error in (
                ("true", "50", "none", "Paper online-mode"),
                ("false", "50", "modern", "Velocity forwarding mode"),
                ("false", "20", "none", "Paper max-players"),
                ("false", None, "none", "Paper max-players"),
                ("false", "50", "NONE", None),
                ("false", "50", "none", None),
            ):
                with self.subTest(paper_mode=paper_mode, max_players=max_players, velocity_mode=velocity_mode):
                    paper.write_text(f"online-mode={paper_mode}\n" + (f"max-players={max_players}\n" if max_players else ""))
                    velocity.write_text(f'player-info-forwarding-mode = "{velocity_mode}"\n')
                    if expected_error:
                        with self.assertRaisesRegex(RuntimeError, expected_error):
                            item.verify_network_modes()
                        self.assertFalse(evidence.exists())
                    else:
                        item.verify_network_modes()
                        self.assertEqual(json.loads(evidence.read_text()), {
                            "paper_online_mode": False, "paper_max_players": 50, "velocity_forwarding_mode": "none",
                        })

    def test_pelican_bootstrap_parses_forms_as_data(self):
        key = "papp_" + "A1" * 21 + "b"
        snapshot = json.dumps({"memo": {"name": "App\\Filament\\Admin\\Resources\\ApiKeys\\Pages\\CreateApiKey"}, "data": {"data": [{"permissions_all": "0", "permissions_node": "0", "memo": None}, {"s": "arr"}]}})
        document = ('<meta name="csrf-token" content="csrf-value"><div data-update-uri="/livewire-x/update"></div>'
                    f"<div wire:snapshot='{snapshot}'></div>"
                    f"<span x-on:click=\"if (isStandalone) {{ copy('{key}', 'Copied', 2000, 'Could not copy') }} else {{ window.navigator.clipboard.writeText('{key}') }}\"></span>"
                    "<span x-on:click=\"window.navigator.clipboard.writeText('$(touch /tmp/pwned) and other text')\"></span>")
        page = bootstrap.Page(document)
        self.assertEqual(page.csrf, "csrf-value")
        self.assertEqual(page.update_uri, "/livewire-x/update")
        self.assertEqual(bootstrap.component(page, "CreateApiKey"), snapshot)
        with self.assertRaisesRegex(RuntimeError, "layout changed"):
            bootstrap.component(page, "Login")
        self.assertEqual({v for v in bootstrap.copy_values(page) if bootstrap.APPLICATION_KEY.fullmatch(v)}, {key})

    def test_pelican_bootstrap_key_creation_and_session_scope(self):
        forms = bootstrap.Forms("http://172.31.254.1:40000")
        for url in ("http://evil.example/login", "//evil.example/x"):
            with self.assertRaisesRegex(RuntimeError, "off-host"):
                forms.url(url)
        with self.assertRaisesRegex(RuntimeError, "client API"):
            forms.client_call("POST", "/api/application/servers", {})
        snapshot = json.dumps({"memo": {"name": "CreateApiKey"}, "data": {"data": [{"permissions_all": "0", "permissions_node": "0", "memo": None}, {"s": "arr"}]}})
        old, new = "papp_" + "a" * 43, "papp_" + "b" * 43
        listings = iter(({old}, {old, new}))
        calls = []
        forms.application_keys = lambda: next(listings)
        forms.get = lambda path: bootstrap.Page(f"<div wire:snapshot='{snapshot}'></div>")
        forms.call = lambda snap, method, updates: calls.append((method, updates)) or {"components": [{"effects": {"redirect": "/admin/api-keys"}}]}
        self.assertEqual(forms.application_key("halvo-benchmark"), new)
        self.assertEqual(calls, [("create", {"data.permissions_all": 3, "data.permissions_node": 3, "data.memo": "halvo-benchmark"})])
        listings = iter(({old}, {old}))
        with self.assertRaisesRegex(RuntimeError, "uniquely"):
            forms.application_key("halvo-benchmark")

    def test_pelican_waits_for_installation(self):
        forms = bootstrap.Forms("http://172.31.254.1:40000")
        path = "/api/client/servers/00000000-0000-0000-0000-000000000001"
        with patch.object(forms, "client_call", side_effect=[
            {"attributes": {"status": "installing"}},
            {"attributes": {"status": None}},
        ]) as client_call, patch.object(bootstrap.time, "sleep") as sleep:
            forms.wait_until_installed(path, "Paper")
        self.assertEqual(client_call.call_count, 2)
        self.assertTrue(all(call.args == ("GET", path) for call in client_call.call_args_list))
        sleep.assert_called_once()

    def test_pelican_installation_timeout_names_last_status(self):
        forms = bootstrap.Forms("http://172.31.254.1:40000")
        clock = Mock(side_effect=[0, 0, 0, 1])
        with patch.object(forms, "client_call", return_value={"attributes": {"status": "installing"}}), \
                patch.object(bootstrap.time, "monotonic", clock), patch.object(bootstrap.time, "sleep"):
            with self.assertRaisesRegex(RuntimeError, "Timed out waiting for Pelican Paper installation.*installing"):
                forms.wait_until_installed("/api/client/servers/server", "Paper", timeout=1)

    def test_pelican_installation_rejects_unexpected_status(self):
        forms = bootstrap.Forms("http://172.31.254.1:40000")
        for attributes, reason in (({"status": "install_failed"}, "install_failed"), ({}, "missing status")):
            with self.subTest(attributes=attributes), patch.object(forms, "client_call", return_value={"attributes": attributes}), \
                    patch.object(bootstrap.time, "sleep") as sleep:
                with self.assertRaisesRegex(RuntimeError, reason):
                    forms.wait_until_installed("/api/client/servers/server", "Velocity")
                sleep.assert_not_called()

    def test_pelican_bootstrap_errors_only_include_safe_fields(self):
        forms = bootstrap.Forms("http://172.31.254.1:40000")
        detail = "This server has not yet completed its installation process, please try again later."
        code = "ServerStateConflictException"
        proof_key = "papp_" + "Z" * 43
        url = forms.url("/api/client/servers/server/power")
        for response_detail in (detail, "Unexpected credential " + proof_key):
            with self.subTest(detail_is_safe=response_detail == detail):
                body = {"errors": [{"code": code, "detail": response_detail, "meta": {"token": proof_key}}]}
                response = HTTPError(url, 409, "Conflict", {"Set-Cookie": proof_key}, io.BytesIO(json.dumps(body).encode()))
                with patch.object(forms.opener, "open", side_effect=response):
                    with self.assertRaises(RuntimeError) as error:
                        forms.read(url)
                expected = f"Pelican bootstrap HTTP 409 {code}"
                if response_detail == detail:
                    expected += f": {detail}"
                self.assertEqual(str(error.exception), expected)

    def test_bearer_api_client_keeps_no_session(self):
        bearer = fixture.API("http://172.31.254.1:40000", "papp_" + "a" * 43)
        session = fixture.API("http://127.0.0.1:40001")
        self.assertFalse(any(isinstance(h, fixture.urllib.request.HTTPCookieProcessor) for h in bearer.opener.handlers))
        self.assertTrue(any(isinstance(h, fixture.urllib.request.HTTPCookieProcessor) for h in session.opener.handlers))


class FakeHost:
    """subprocess.run stand-in for the real lifecycle. Unpinned Docker calls see
    an empty (remote) daemon; calls pinned to the local socket see this host."""
    MUTATING = ("systemctl", "mkfs.xfs", "losetup", "mount", "umount", "userdel")

    def __init__(self, tmp, all_containers=b"", context=b"default", env=None):
        self.root = Path(tmp)
        self.all_containers, self.context = all_containers, context
        self.env = env or {}
        self.calls, self.envs = [], []

    def __enter__(self):
        for path, value in (("artifacts.lock", {"artifacts": []}), ("eggs/benchmark.json", {"seed": 1}), ("bots/route.json", {"seed": 1}), ("config.json", {"version": 1})):
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(json.dumps(value))
        self.work = self.root / "work/bench-test"
        self.output = self.root / "results/batch/bench-test"
        for path in (self.work, self.output):
            path.mkdir(parents=True)
            (path / ".halvo-benchmark").write_text("bench-test")
        self.patches = [patch.object(fixture.subprocess, "run", self.run), patch.object(fixture.os, "geteuid", return_value=0),
                        patch.object(fixture, "HOST_LOCK", str(self.root / "host.lock")), patch.dict(fixture.os.environ, self.env)]
        for item in ("DOCKER_HOST", "DOCKER_CONTEXT"):
            if item not in self.env:
                self.patches.append(patch.dict(fixture.os.environ, {item: ""}))
        for item in self.patches:
            item.start()
        for item in ("DOCKER_HOST", "DOCKER_CONTEXT"):
            if item not in self.env:
                fixture.os.environ.pop(item, None)
        return self

    def __exit__(self, *exc):
        for item in reversed(self.patches):
            item.stop()

    def fixture(self):
        args = argparse.Namespace(i_own_this_host=True, id="bench-test", batch="batch", variant="wings-default", root=str(self.root), work=str(self.work), output=str(self.output), config=str(self.root / "config.json"))
        return fixture.Fixture(args)

    def run(self, argv, input=None, stdout=None, stderr=None, env=None, timeout=None, check=False):
        self.calls.append(list(argv))
        self.envs.append(dict(env or {}))
        local = argv[:3] == ["docker", "--host", fixture.LOCAL_DOCKER]
        rest = argv[3:] if local else argv[1:]
        output = b""
        if argv[0] == "docker" and rest[:2] == ["context", "show"]:
            output = self.context + b"\n"
        elif local and rest[:3] == ["ps", "--all", "--quiet"]:
            output = self.all_containers
        return subprocess.CompletedProcess(argv, 0, output, b"")

    def mutations(self):
        mutating = [c for c in self.calls if c[0] in self.MUTATING]
        docker = [c for c in self.calls if c[0] == "docker" and any(word in c for word in ("run", "pull", "create", "rm", "restart"))]
        return mutating + docker


class StageFailure(RuntimeError):
    pass


class FakeHalvoAPI:
    def __init__(self, ops):
        self.ops = ops

    def reachable(self, path):
        self.ops()
        return True

    def call(self, method, path, body=None):
        self.ops()
        if method == "POST" and path == "/api/application/nodes":
            return {"node": {"id": "node_" + "0" * 26}, "enrollment": {"token": "enrollment-token"}}
        if path.startswith("/api/application/nodes/"):
            # Online, but without the facts the variant requires: the last stage fails.
            return {"status": "online", "disk_quota_mode": "none", "userns_remap": False, "userland_proxy": "enabled"}
        return {}


def halvo_stage_run(tmp, fail_at, *, halvo_calls=None):
    """Run halvo_setup with every host/API operation faked, failing at one stage,
    then run the real cleanup against a host where halvod left its bridge,
    firewall table and a server container."""
    tmp.mkdir(parents=True)
    count = [0]

    def ops(*_args, **_kwargs):
        if halvo_calls is not None and _args and _args[0][0] in ("/opt/halvo", "/opt/halvod"):
            halvo_calls.append((tuple(_args[0]), _kwargs["env"]))
        if count[0] == fail_at:
            count[0] += 1
            raise StageFailure("injected failure")
        count[0] += 1
        return b""
    item = fixture.Fixture.__new__(fixture.Fixture)
    item.args = argparse.Namespace(variant="halvod-default", id="bench-test")
    item.config = {"halvo_binary": "/opt/halvo", "halvod_binary": "/opt/halvod", "memory_mib": 4096, "cpu_percent": 200, "disk_mib": 8192}
    item.work, item.output = tmp, tmp
    item.root = tmp
    item.pins = {"postgres": {"image": "postgres@sha256:" + "0" * 64}, "yolks": {"image": "yolks@sha256:" + "0" * 64}}
    item.children, item.containers, item.networks, item.mounts, item.loops, item.server_ids, item.created_users = [], [], [], [], [], [], []
    item.owned_bridges, item.owned_nft_table, item.docker_changed, item.defaults = [], False, False, {}
    item.xfs = lambda: ops() or tmp / "servers"
    item.docker_run = lambda *a, **k: ops() and "" or "b" * 64
    item.command = ops
    item.start = ops
    with patch.object(fixture, "API", lambda *a, **k: FakeHalvoAPI(ops)), \
            patch.object(fixture, "wait_for", lambda predicate, description, timeout=0: predicate() or True), \
            patch.object(fixture.time, "sleep"):
        try:
            item.halvo_setup()
        except (StageFailure, RuntimeError):
            pass
        else:
            raise AssertionError("halvo_setup did not fail")
    operations = count[0]
    calls = []

    def host(argv, **_kwargs):
        calls.append(list(argv))
        if argv[:2] == ["docker", "network"] and argv[2] == "ls":
            return b"a" * 64 + b"\n"
        if argv[:2] == ["docker", "ps"] and "label=halvo.server_id" in argv:
            return b"c" * 64 + b"\n"
        if argv[:2] == ["docker", "ps"]:
            return b"present\n"
        if argv[:3] == ["nft", "list", "tables"]:
            return b"table inet halvo\n"
        return b""
    item.command = host
    item.cleanup()
    return operations, calls


if __name__ == "__main__":
    unittest.main()
