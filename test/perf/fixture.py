#!/usr/bin/env python3
"""Native-host fixture lifecycle. Only called by the opt-in Go driver.

All upstream software is executed as a black box. No host shell, global prune,
security override, server-response command line, or production state adoption.
"""
import argparse
import copy
import fcntl
import hashlib
import http.cookiejar
import importlib.util
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import ssl
import subprocess
import time
import tomllib
import traceback
import urllib.error
import urllib.request
import zipfile

LABEL = "io.halvo.benchmark"
HEX = re.compile(r"[a-f0-9]{64}")
UUID = re.compile(r"[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}")
NODE_ID = re.compile(r"node_[0-9a-z]{26}")
SERVER_ID = re.compile(r"srv_[0-9a-z]{26}")
EGG_ID = re.compile(r"egg_[0-9a-z]{26}")
IMPORT_ID = re.compile(r"eim_[0-9a-z]{26}")
ALLOCATION_ID = re.compile(r"alloc_[0-9a-z]{26}")
# D12: the Halvo bridge alias is the server ID with "_" replaced by "-".
BRIDGE_ALIAS = re.compile(r"srv-[0-9a-z]{26}")
# Every Docker client call targets the local daemon that systemctl restarts and
# whose /etc/docker/daemon.json and /proc entries this fixture reads.
LOCAL_DOCKER = "unix:///var/run/docker.sock"
DOCKER_CLIENT_ENV = ("DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH")
HOST_LOCK = "/run/lock/halvo-bench.lock"
BOT_JOIN_SPACING_MS = 5000  # Preserve Bukkit's default shared-IP connection throttle.


class DockerObjectMissing(RuntimeError):
    """A listed fixture container vanished before its inspect request."""


def get_profile(name):
    # This dict is written to the v1 manifest and must match the Go
    # collector's Profile struct exactly (it rejects unknown fields).
    values = {"gate": (2000, 40, 120, 1200, 3), "validation": (250, 5, 120, 180, 3),
              "smoke": (32, 2, 10, 60, 1), "absolute": (2000, 40, 120, 1200, 1)}
    if name not in values:
        raise RuntimeError("Unknown benchmark profile")
    return dict(zip(("name", "radius", "bots", "warmup_seconds", "measure_seconds", "repetitions"), (name, *values[name])))


def pregen_timeout_seconds(name):
    # Execution limit only, kept out of the manifest. A gate world (radius
    # 2000, about 63,000 chunks) took longer than 3,600 s on a four-vCPU KVM
    # host (40,799 chunks at the limit), so the gate allows four hours.
    values = {"gate": 14400, "absolute": 14400, "validation": 3600, "smoke": 3600}
    if name not in values:
        raise RuntimeError("Unknown benchmark profile")
    return values[name]


def halvo_only(profile):
    return profile in ("smoke", "absolute")


def profile_artifacts(artifacts, name):
    if not halvo_only(name):
        return artifacts
    excluded = {"wings", "panel", "php", "mariadb", "paper-egg", "velocity-egg"}
    return [item for item in artifacts if item["id"] not in excluded]


def benchmark_egg(raw, role, image):
    egg = json.loads(raw)
    egg["name"], egg["install"] = "Benchmark " + role, None
    images = [entry for entry in egg["images"] if entry.get("java_major") == 21]
    if len(images) != 1:
        raise RuntimeError("Benchmark requires exactly one Java 21 egg image")
    egg["images"] = images
    images[0]["ref"] = image
    return egg


def benchmark_jvm_flags(settings, role):
    flags = [settings["gc_flag"]]
    if role == "paper":
        # Paper 1.21 bundles spark without exposing it as a Bukkit dependency.
        # Select the pinned standalone plugin used by the benchmark probe.
        flags.append("-Dpaper.preferSparkPlugin=true")
    return flags


def local_env(env=None):
    """Environment for every child: no inherited Docker client target."""
    return {key: value for key, value in (os.environ if env is None else env).items() if key not in DOCKER_CLIENT_ENV}


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")
    path.chmod(0o600)


def checked_id(value, pattern=UUID):
    if not isinstance(value, str) or not pattern.fullmatch(value):
        raise RuntimeError("Untrusted fixture identifier")
    return value


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def wait_for(predicate, description, timeout=120):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = predicate()
        if value:
            return value
        time.sleep(0.25)
    raise RuntimeError("Timed out: " + description)


class API:
    def __init__(self, base, bearer=None, cafile=None):
        self.base = base
        self.bearer = bearer
        # Bearer clients keep no cookies: a Pelican session cookie would make
        # Laravel demand a CSRF token. Halvo's admin API is session-based.
        handlers = () if bearer else (urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()),)
        if cafile is not None:
            handlers += (urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=cafile)),)
        self.opener = urllib.request.build_opener(*handlers)

    def call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        headers = {"Accept": "application/json", "Content-Type": "application/json"}
        if self.bearer:
            headers["Authorization"] = "Bearer " + self.bearer
        else:
            headers["Origin"] = self.base
        request = urllib.request.Request(self.base + path, data=data, method=method, headers=headers)
        try:
            with self.opener.open(request, timeout=20) as response:
                payload = response.read(4 * 1024 * 1024 + 1)
                if len(payload) > 4 * 1024 * 1024:
                    raise RuntimeError("Oversized fixture API response")
                return json.loads(payload) if payload else None
        except urllib.error.HTTPError as error:
            # Never echo bodies or request headers: both can contain credentials.
            raise RuntimeError(f"Fixture API {method} {path}: HTTP {error.code}") from None

    def reachable(self, path):
        try:
            with self.opener.open(self.base + path, timeout=2) as response:
                response.read(1)
            return True
        except urllib.error.HTTPError as error:
            return error.code < 500
        except (urllib.error.URLError, TimeoutError):
            return False


class Fixture:
    def __init__(self, args):
        self.args = args
        self.root, self.work, self.output = (Path(x).resolve() for x in (args.root, args.work, args.output))
        self.config = json.loads(Path(args.config).read_text())
        self.artifacts = profile_artifacts(json.loads((self.root / "artifacts.lock").read_text())["artifacts"], getattr(args, "profile", "validation"))
        self.pins = {x["id"]: x for x in self.artifacts}
        self.settings = json.loads((self.root / "eggs/benchmark.json").read_text())
        self.route_bytes = (self.root / "bots/route.json").read_bytes()
        self.route = json.loads(self.route_bytes)
        self.children, self.containers, self.networks, self.mounts, self.loops = [], [], [], [], []
        self.defaults = {}
        self.docker_original = None
        self.docker_changed = False
        # Bridges and the firewall table a variant's daemon creates. They are
        # recorded before that daemon starts; preflight proved them absent.
        self.owned_bridges = []
        self.owned_nft_table = False
        self.lock_fd = None
        self.created_users = []
        self.server_ids = []
        self.services_log = self.work / "services.log"

    def lock(self):
        """Exclusive per-host lock, held from preflight until after cleanup."""
        fd = os.open(HOST_LOCK, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            os.close(fd)
            raise RuntimeError("Safety refusal: another benchmark run holds the host lock") from None
        self.lock_fd = fd

    def unlock(self):
        if self.lock_fd is not None:
            fcntl.flock(self.lock_fd, fcntl.LOCK_UN)
            os.close(self.lock_fd)
            self.lock_fd = None

    def check_docker_target(self):
        """Refuse a remote or non-default Docker client target before any host change."""
        host = os.environ.get("DOCKER_HOST")
        if host is not None and host != LOCAL_DOCKER:
            raise RuntimeError("Safety refusal: DOCKER_HOST is not the local daemon socket")
        if os.environ.get("DOCKER_CONTEXT") not in (None, "", "default"):
            raise RuntimeError("Safety refusal: DOCKER_CONTEXT selects a non-default Docker context")
        # The configured current context (docker config) is checked unpinned.
        if self.command(["docker", "context", "show"], pin=False).strip() != b"default":
            raise RuntimeError("Safety refusal: the current Docker context is not the local default")

    def preflight(self):
        p = get_profile(getattr(self.args, "profile", "validation"))
        if halvo_only(p["name"]) and (self.args.variant != "halvod-default" or self.args.repetition != 1):
            raise RuntimeError(f"{p['name']} requires one halvod-default run")
        if not self.args.i_own_this_host or Path("/var/lib/halvod/node.json").exists():
            raise RuntimeError("Safety refusal: host ownership/production state")
        if os.geteuid() != 0:
            raise RuntimeError("Run the benchmark as root on a disposable native Linux host")
        if self.work.parent != self.root / "work" or self.output.parent.parent != self.root / "results" or self.output.parent.name != self.args.batch:
            raise RuntimeError("Fixture directories must be owned benchmark children")
        for path in (self.work, self.output):
            if (path / ".halvo-benchmark").read_text() != self.args.id:
                raise RuntimeError("Fixture ownership marker mismatch")
        if self.config["version"] != 1 or self.route["seed"] != self.settings["seed"]:
            raise RuntimeError("Configuration/route version or seed mismatch")
        for artifact in self.artifacts:
            if "image" not in artifact:
                path = self.root / "downloads" / artifact["id"]
                if hashlib.sha256(path.read_bytes()).hexdigest() != artifact["sha256"]:
                    raise RuntimeError("Unverified artifact: " + artifact["id"])
        if self.args.variant != "wings-default":
            for field in ("halvo_binary", "halvod_binary", "paper_egg", "velocity_egg"):
                if not Path(self.config[field]).is_file():
                    raise RuntimeError("Missing merged Halvo fixture input: " + field)
            if not (self.root / "bin/backup/restic").is_file():
                raise RuntimeError("Prepare the pinned restic runtime under test/perf/bin/backup first")
        self.host_preflight()

    def host_preflight(self):
        """Read-only host checks, also usable before any fixture download."""
        if not self.args.i_own_this_host or Path("/var/lib/halvod/node.json").exists():
            raise RuntimeError("Safety refusal: host ownership/production state")
        if os.geteuid() != 0:
            raise RuntimeError("Run the benchmark as root on a disposable native Linux host")
        self.check_docker_target()
        # Docker restart and remap affect the entire host. Never disrupt unrelated
        # services: a stopped container with a restart policy would be started by
        # the Docker restart, so any existing container refuses the run.
        if self.command(["docker", "ps", "--all", "--quiet"]).strip():
            raise RuntimeError("Safety refusal: existing Docker containers (running or stopped); use an isolated benchmark VM")
        for name in ("halvo", "pelican_nw"):
            found = self.command(["docker", "network", "ls", "--quiet", "--filter", "name=^" + name + "$"])
            if found.strip():
                raise RuntimeError("Safety refusal: existing game-server bridge " + name)
        if self.command(["nft", "list", "tables"]).find(b"table inet halvo") >= 0:
            raise RuntimeError("Safety refusal: existing Halvo firewall table")

    @staticmethod
    def pinned(argv, pin=True):
        if pin and argv and argv[0] == "docker":
            return ["docker", "--host", LOCAL_DOCKER, *argv[1:]]
        return list(argv)

    def command(self, argv, *, data=None, env=None, timeout=180, pin=True):
        argv = self.pinned(argv, pin)
        try:
            process = subprocess.run(argv, input=data, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=local_env(env), timeout=timeout, check=False)
        except subprocess.TimeoutExpired:
            raise RuntimeError(f"Fixture command {Path(argv[0]).name} timed out") from None
        if process.returncode:
            operation = (" " + argv[3]) if argv[0] == "docker" and pin else ""
            if operation == " inspect" and b"no such object:" in process.stderr.lower():
                raise DockerObjectMissing("Listed fixture container no longer exists")
            raise RuntimeError(f"Fixture command {Path(argv[0]).name}{operation} exited {process.returncode}")
        return process.stdout

    def start(self, argv, *, env=None, data=None, output=None):
        stream = open(output or self.services_log, "ab")
        error_stream = open(self.services_log, "ab")
        process = subprocess.Popen(self.pinned(argv), stdin=subprocess.PIPE if data is not None else subprocess.DEVNULL, stdout=stream, stderr=error_stream, env=local_env(env))
        stream.close()
        error_stream.close()
        if data is not None:
            process.stdin.write(data)
            process.stdin.close()
        self.children.append(process)
        return process

    def image(self, name):
        return self.pins[name]["image"]

    def docker_run(self, name, image, options=(), command=(), env=None):
        # Names and options originate in this source/configuration, never from a panel.
        container = self.command(["docker", "run", "--detach", "--label", LABEL + "=" + self.args.id, "--name", "halvo-bench-" + self.args.id + "-" + name, *options, image, *command], env=env).decode().strip()
        checked_id(container, HEX)
        self.containers.append(container)
        return container

    def inspect(self, container):
        checked_id(container, HEX)
        return json.loads(self.command(["docker", "inspect", "--", container]))[0]

    def restart_docker(self):
        self.command(["systemctl", "restart", "docker"], timeout=120)
        wait_for(lambda: self.command(["docker", "info", "--format", "{{.ServerVersion}}"]), "Docker restart")

    def configure_docker(self):
        path = Path("/etc/docker/daemon.json")
        self.docker_original = path.read_bytes() if path.exists() else b""
        config = json.loads(self.docker_original or b"{}")
        config["userland-proxy"] = self.args.variant == "wings-default"
        if self.args.variant == "wings-default":
            config.pop("userns-remap", None)
        else:
            config["userns-remap"] = config.get("userns-remap") or "default"
        # Crash recovery keeps the original host bytes in the private workspace.
        (self.work / "docker-original.json").write_bytes(self.docker_original)
        (self.work / "docker-original.json").chmod(0o600)
        write_json(path, config)
        self.docker_changed = True
        self.restart_docker()
        # Docker uses separate image stores with/without userns-remap.
        for artifact in self.artifacts:
            if "image" in artifact:
                self.command(["docker", "pull", "--", artifact["image"]], timeout=900)

    def network(self, name, subnet=None):
        options = ["--label", LABEL + "=" + self.args.id]
        if subnet:
            options += ["--subnet", subnet]
        network = self.command(["docker", "network", "create", *options, "--", name]).decode().strip()
        self.networks.append(checked_id(network, HEX))
        return name

    def xfs(self):
        image, mount = self.work / "servers.xfs", self.work / "servers"
        mount.mkdir()
        with image.open("xb") as stream:
            stream.truncate((self.config["disk_mib"] * 2 + 4096) * 1024 * 1024)
        self.command(["mkfs.xfs", "-f", "--", str(image)])
        # Direct I/O keeps the backing image out of the page cache. A buffered
        # loop charges a second copy of every world write to Paper's memory
        # cgroup, which production project quotas (ADR-0034) never do.
        device = self.command(["losetup", "--find", "--show", "--direct-io=on", "--", str(image)]).decode().strip()
        if not re.fullmatch(r"/dev/loop[0-9]{1,4}", device):
            raise RuntimeError("Fixture loop device was not created uniquely")
        self.loops.append(device)
        dio = self.command(["losetup", "--list", "--noheadings", "--output", "DIO", "--", device]).decode().strip()
        if dio != "1":
            raise RuntimeError("Benchmark requires a direct-I/O loop device for the XFS test filesystem")
        self.command(["mount", "-o", "prjquota", "--", device, str(mount)])
        self.mounts.append(mount)
        # mkfs creates a 0755 filesystem root; quota.Detect requires root:0700.
        mount.chmod(0o700)
        return mount

    def game_container(self, server_id, label):
        checked_id(server_id, UUID if self.args.variant == "wings-default" else SERVER_ID)
        if server_id not in self.server_ids:
            raise RuntimeError("Server ID does not belong to this fixture")
        if label == "name=^":
            label += server_id + "$"
        else:
            label += server_id
        ids = self.command(["docker", "ps", "--all", "--quiet", "--no-trunc", "--filter", label]).decode().split()
        running = []
        for value in ids:
            container = checked_id(value, HEX)
            try:
                info = self.inspect(container)
            except DockerObjectMissing:
                # halvod removes completed fixup tasks asynchronously. A list
                # snapshot can include one that vanished before inspect.
                continue
            if container not in self.containers:
                self.containers.append(container)
            if info["Config"].get("Labels", {}).get("halvo.role") in ("installer", "fixup"):
                continue
            if info["State"]["Running"]:
                running.append(container)
        if len(running) > 1:
            raise RuntimeError("Multiple game containers for one fixture server")
        return running[0] if running else None

    def stdin_command(self, container, command):
        checked_id(container, HEX)
        if "\n" in command or "\r" in command:
            raise RuntimeError("Invalid fixture console command")
        with socket.socket(socket.AF_UNIX) as connection:
            connection.settimeout(5)
            connection.connect("/var/run/docker.sock")
            request = f"POST /containers/{container}/attach?stream=1&stdin=1&stdout=0&stderr=0 HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n"
            connection.sendall(request.encode("ascii"))
            header = bytearray()
            while not header.endswith(b"\r\n\r\n"):
                byte = connection.recv(1)
                if not byte:
                    raise RuntimeError("Docker attach closed before upgrade")
                header.extend(byte)
                if len(header) > 8192:
                    raise RuntimeError("Invalid Docker attach response")
            if not (header.startswith(b"HTTP/1.1 101") or header.startswith(b"HTTP/1.1 200")):
                raise RuntimeError("Docker attach refused")
            connection.sendall((command + "\n").encode("utf8"))
            connection.shutdown(socket.SHUT_WR)

    def logs(self, container):
        checked_id(container, HEX)
        return self.command(["docker", "logs", "--", container]).decode(errors="replace")

    def ready(self, container, paper):
        needle = "Done (" if paper else "Done ("
        return needle in self.logs(container)

    def own_file(self, directory, relative, content):
        path = directory / relative
        # Refuse a symlink in any existing parent or at the final path.
        for item in (path, *path.parents):
            if item == directory.parent:
                break
            if item.is_symlink():
                raise RuntimeError("Symlink in fixture write path")
        path.parent.mkdir(parents=True, exist_ok=True)
        if isinstance(content, bytes):
            path.write_bytes(content)
        else:
            path.write_text(content)
        owner = directory.stat()
        for item in (path, path.parent):
            os.chown(item, owner.st_uid, owner.st_gid)
        path.chmod(0o644)

    def configure_games(self, paper, velocity, backend):
        for role, directory in (("paper", paper), ("velocity", velocity)):
            self.own_file(directory, "server.jar", (self.root / "downloads" / role).read_bytes())
        props = dict(self.settings["server_properties"])
        props["server-port"] = str(self.settings["paper_port"])
        original = self.defaults.get("paper/server.properties", "")
        for key, value in sorted(props.items()):
            pattern = r"(?m)^" + re.escape(key) + r"=.*$"
            if re.search(pattern, original):
                original = re.sub(pattern, key + "=" + value, original)
            else:
                original += key + "=" + value + "\n"
        self.own_file(paper, "server.properties", original)
        self.own_file(paper, "eula.txt", "eula=true\n")
        for name in ("chunky", "spark"):
            self.own_file(paper, "plugins/" + name + ".jar", (self.root / "downloads" / name).read_bytes())
        self.own_file(paper, "plugins/HalvoBenchProbe.jar", (self.root / "plugin/build/HalvoBenchProbe.jar").read_bytes())
        self.own_file(paper, "plugins/HalvoBenchProbe/config.yml", json.dumps({"spawn": self.route["spawn"], "bots": get_profile(self.args.profile)["bots"]}))
        velocity_config = self.defaults["velocity/velocity.toml"]
        for key, value in (("bind", f'"0.0.0.0:{self.settings["velocity_port"]}"'), ("online-mode", "false"), ("force-key-authentication", "false"), ("player-info-forwarding-mode", '"NONE"'), ("login-ratelimit", "0")):
            pattern = r"(?m)^" + re.escape(key) + r"\s*=.*$"
            if not re.search(pattern, velocity_config):
                raise RuntimeError("Upstream Velocity configuration changed: " + key)
            velocity_config = re.sub(pattern, key + " = " + value, velocity_config)
        velocity_config = re.sub(r"(?ms)^\[servers\].*?(?=^\[|\Z)", f'[servers]\nlobby = "{backend}"\ntry = ["lobby"]\n\n', velocity_config)
        # Generated upstream examples name several servers. Those names no
        # longer exist in the benchmark's single-backend topology.
        velocity_config = re.sub(r"(?ms)^\[forced-hosts\].*?(?=^\[|\Z)", '[forced-hosts]\n\n', velocity_config)
        self.own_file(velocity, "velocity.toml", velocity_config)

    def migrate_panel(self, postgres, argv, env):
        deadline = time.monotonic() + 120
        last_error = "readiness probe did not run"
        # The temporary server used by initdb listens on a Unix socket only.
        # Wait for the final PostgreSQL process to accept TCP connections.
        probe = ["docker", "exec", "--", postgres, "pg_isready", "-h", "127.0.0.1", "-U", "halvo", "-d", "halvo", "-t", "1"]
        while (remaining := deadline - time.monotonic()) > 0:
            try:
                self.command(probe, timeout=min(2, remaining))
            except RuntimeError as error:
                # command reports only the executable and exit status, never stderr.
                last_error = str(error)
                time.sleep(min(0.25, max(0, deadline - time.monotonic())))
                continue
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise RuntimeError("Timed out before panel migration: PostgreSQL became ready at the deadline")
            try:
                self.command(argv, env=env, timeout=remaining)
            except RuntimeError as error:
                raise RuntimeError(f"Panel migration failed after PostgreSQL became ready: {error}") from None
            return
        raise RuntimeError(f"Timed out waiting for fixture PostgreSQL: {last_error}")

    def halvo_setup(self):
        cfg = self.config
        # halvod creates the bridge and the nftables table when it starts. Their
        # absence was proven in preflight, so ownership is recorded before any
        # bootstrap stage: cleanup removes them whichever stage fails.
        self.owned_bridges.append("halvo")
        self.owned_nft_table = True
        servers = self.xfs()
        password = os.urandom(32).hex()
        env = {**os.environ, "POSTGRES_PASSWORD": password}
        port = free_port()
        postgres = self.docker_run("postgres", self.image("postgres"), ("--env", "POSTGRES_PASSWORD", "--env", "POSTGRES_USER=halvo", "--env", "POSTGRES_DB=halvo", "--publish", f"127.0.0.1:{port}:5432", "--tmpfs", "/var/lib/postgresql"), env=env)
        panel_port, daemon_port, sftp_port = free_port(), free_port(), free_port()
        # Session cookies are Secure, including in --dev. Use a locally trusted
        # fixture certificate rather than weakening cookies or TLS verification.
        cert, key = self.work / "panel-cert.pem", self.work / "panel-key.pem"
        self.command(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", str(key), "-out", str(cert)])
        panel_url = f"https://127.0.0.1:{panel_port}"
        # An explicit empty directory also prevents the panel CLI from falling
        # back to the installed owner credential when it runs as root.
        credentials = self.work / "credentials"
        credentials.mkdir(mode=0o700)
        isolated_env = {key: value for key, value in os.environ.items() if not key.startswith(("HALVO_", "HALVOD_"))}
        isolated_env["CREDENTIALS_DIRECTORY"] = str(credentials)
        daemon_env = {**isolated_env, "SSL_CERT_FILE": str(cert)}
        env = {**isolated_env, "HALVO_DATABASE_URL": f"postgres://halvo:{password}@127.0.0.1:{port}/halvo?sslmode=disable", "HALVO_PUBLIC_URL": panel_url}
        self.migrate_panel(postgres, [cfg["halvo_binary"], "migrate", "--env-file=", "--master-key-file", str(self.work / "master.key"), "--dev"], env)
        admin_password = os.urandom(32).hex()
        self.command([cfg["halvo_binary"], "user", "create", "--env-file=", "--username", "benchmark-admin", "--email", "benchmark@example.test", "--root-admin", "--dev"], data=(admin_password + "\n").encode(), env=env)
        self.start([cfg["halvo_binary"], "serve", "--env-file=", "--listen", f"127.0.0.1:{panel_port}", "--master-key-file", str(self.work / "master.key"), "--tls-cert", str(cert), "--tls-key", str(key), "--log-dir", str(self.work / "panel-logs"), "--dev"], env=env)
        self.api = API(panel_url, cafile=cert)
        wait_for(lambda: self.api.reachable("/api/client/session"), "Halvo panel")
        self.api.call("POST", "/api/client/auth/login", {"identifier": "benchmark-admin", "password": admin_password})
        created = self.api.call("POST", "/api/application/nodes", {"name": "Benchmark", "public_url": f"http://127.0.0.1:{daemon_port}"})
        node_id = checked_id(created["node"]["id"], NODE_ID)
        # Never execute enrollment.command from the response. Enrollment is HTTP with a
        # generated daemon identity, using the native tool's typed --token input only.
        self.command([cfg["halvod_binary"], "enroll", "--env-file=", "--state-dir", str(self.work / "state"), "--panel", panel_url, "--token", created["enrollment"]["token"], "--dev"], env=daemon_env)
        self.start([cfg["halvod_binary"], "run", "--env-file=", "--state-dir", str(self.work / "state"), "--servers-dir", str(servers), "--volume-dir", str(self.work / "volumes"), "--backups-dir", str(self.work / "backups"), "--restic-path", str(self.root / "bin/backup/restic"), "--install-log-dir", str(self.work / "install-logs"), "--listen", f"127.0.0.1:{daemon_port}", "--sftp-listen", f"127.0.0.1:{sftp_port}", "--allowed-image", self.image("yolks"), "--dev"], env=daemon_env)
        wait_for(lambda: self.api.call("GET", "/api/application/nodes/" + node_id)["status"] == "online", "Halvo node enrollment")
        facts = self.api.call("GET", "/api/application/nodes/" + node_id)
        if facts.get("disk_quota_mode") != "project_quota" or facts.get("userns_remap") is not True or facts.get("userland_proxy") != "disabled":
            raise RuntimeError("Halvo variant requires project quotas, userns-remap and disabled userland-proxy")
        created_servers = []
        for role in ("paper", "velocity"):
            raw = Path(cfg[role + "_egg"]).read_text()
            self.defaults["halvo-default-" + role + "-egg"] = raw
            egg = benchmark_egg(raw, role, self.image("yolks"))
            preview = self.api.call("POST", "/api/application/egg-imports", {"source_kind": "content", "content": json.dumps(egg), "url": None})
            if preview["error_count"]:
                raise RuntimeError("Default benchmark egg failed frozen-contract validation")
            saved = self.api.call("POST", "/api/application/egg-imports/" + checked_id(preview["id"], IMPORT_ID) + "/confirm", {"definition": None, "expected_version": None, "target_egg_id": None})
            memory = cfg["memory_mib"] if role == "paper" else 1024
            variables = [{"env_name": v["env_name"], "value": "true" if v["env_name"] == "MINECRAFT_EULA" else v["default"]} for v in egg["variables"]]
            if role == "velocity":
                paper_detail = self.api.call("GET", "/api/application/servers/" + created_servers[0][0])["server"]
                for variable in variables:
                    if variable["env_name"] == "BACKEND_ADDRESS":
                        variable["value"] = paper_detail["bridge_address"]
            cpu = {"mode": "shared", "dedicated_cores": None}
            if role == "paper" and self.args.variant == "halvod-dedicated":
                cpu = {"mode": "dedicated", "dedicated_cores": cfg["cpu_percent"] // 100}
            body = {"name": "Benchmark " + role, "node_id": node_id, "egg": "egg_id", "egg_id": checked_id(saved["id"], EGG_ID), "skip_install": True, "variables": variables,
                    "limits": {"memory_mib": memory, "cpu_percent": cfg["cpu_percent"] if role == "paper" else 100, "disk_mib": cfg["disk_mib"]}, "cpu": cpu,
                    "jvm": {"mode": "auto", "profile": None, "extra_flags": benchmark_jvm_flags(self.settings, role)}, "container_port": self.settings[role + "_port"]}
            if role == "velocity":
                # Since SPEC-0005, a server without allocations has no host
                # ports. Publish only the proxy; Paper stays on its D12 alias.
                body["allocations"] = self.proxy_allocation(node_id)
            server_id = checked_id(self.api.call("POST", "/api/application/servers", body)["id"], SERVER_ID)
            self.server_ids.append(server_id)
            wait_for(lambda: self.api.call("GET", "/api/application/servers/" + server_id)["server"]["provisioning"] == "ready", "server ready")
            directory = servers / server_id / "data"
            wait_for(directory.is_dir, "server directory")
            created_servers.append((server_id, directory))
        self.paper_id, self.paper_dir = created_servers[0]
        self.velocity_id, self.velocity_dir = created_servers[1]
        paper = self.api.call("GET", "/api/application/servers/" + self.paper_id)["server"]
        self.backend = self.endpoint(paper["bridge_address"])
        if self.backend[0] != "srv-" + self.paper_id[4:]:
            raise RuntimeError("bridge_address is not the Paper server's D12 alias")
        self.proxy_host, self.proxy_port = "127.0.0.1", 0
        self.power = lambda server, action: self.api.call("POST", "/api/client/servers/" + server + "/power", {"action": action})
        self.lookup = lambda server: self.game_container(server, "label=halvo.server_id=")

    def proxy_allocation(self, node_id):
        port = free_port()
        path = "/api/application/nodes/" + checked_id(node_id, NODE_ID) + "/allocations"
        self.api.call("POST", path, {"ip": "127.0.0.1", "ports": [str(port)], "alias": None})
        matches = [item for item in self.api.call("GET", path + "?limit=100")["data"] if item["ip"] == "127.0.0.1" and item["port"] == port]
        if len(matches) != 1:
            raise RuntimeError("Proxy loopback allocation was not created uniquely")
        return {"primary_id": checked_id(matches[0]["id"], ALLOCATION_ID), "additional_ids": []}

    @staticmethod
    def endpoint(value):
        """An IP literal (Wings allocation) or a D12 alias, never another name."""
        if not isinstance(value, str) or ":" not in value:
            raise RuntimeError("Invalid backend address")
        host, port = value.rsplit(":", 1)
        if not BRIDGE_ALIAS.fullmatch(host):
            host = str(ipaddress.ip_address(host.strip("[]")))
        port = int(port)
        if port < 1024 or port > 65535:
            raise RuntimeError("Invalid backend port")
        return host, port

    def bridge_ip(self, container, alias):
        """Resolve a D12 alias the way Docker's embedded DNS does on the Halvo bridge.

        The sampler enters only Velocity's network namespace, so the host
        resolver would not see Docker's DNS; the address comes from the alias
        that Docker registered for our own Paper container on that network.
        """
        network = self.inspect(container)["NetworkSettings"]["Networks"].get("halvo") or {}
        if alias not in (network.get("Aliases") or []) and alias not in (network.get("DNSNames") or []):
            raise RuntimeError("D12 alias is not registered for the Paper container on the Halvo bridge")
        return str(ipaddress.ip_address(network.get("IPAddress") or ""))

    def cgroup(self, container):
        info = self.inspect(container)
        pid = int(info["State"]["Pid"])
        if pid <= 1:
            raise RuntimeError("Game container is not running")
        entries = Path(f"/proc/{pid}/cgroup").read_text().splitlines()
        path = next((x[3:] for x in entries if x.startswith("0::")), None)
        if not path or ".." in Path(path).parts:
            raise RuntimeError("Missing cgroup v2 path")
        root = Path("/sys/fs/cgroup") / path.lstrip("/")
        values = {}
        for name in ("cpu.stat", "memory.events"):
            text = (root / name).read_text()
            for line in text.splitlines():
                key, value = line.split()
                values[key] = int(value)
        return {"periods": values["nr_periods"], "throttled_periods": values["nr_throttled"], "throttled_us": values["throttled_usec"], "oom_kills": values["oom_kill"]}

    def start_games(self):
        # Generate and capture pristine upstream configuration before applying
        # benchmark patches. Discard the bootstrap world before pre-generation.
        for role, directory in (("paper", self.paper_dir), ("velocity", self.velocity_dir)):
            artifact = (self.root / "downloads" / role).read_bytes()
            if role == "velocity" and self.args.variant == "wings-default":
                # Wings can leave a partial TOML before Velocity has generated
                # its defaults. Seed the stock resource before Wings patches it.
                if hashlib.sha256(artifact).hexdigest() != self.pins["velocity"]["sha256"]:
                    raise RuntimeError("Unverified artifact: velocity")
                limit = 64 * 1024
                with zipfile.ZipFile(io.BytesIO(artifact)) as jar, jar.open("default-velocity.toml") as stream:
                    config = stream.read(limit + 1)
                if not config or len(config) > limit:
                    raise RuntimeError("Invalid size for stock Velocity configuration")
                self.own_file(directory, "velocity.toml", config)
            self.own_file(directory, "server.jar", artifact)
            self.own_file(directory, "logs/.halvo-benchmark", "")
        self.own_file(self.paper_dir, "eula.txt", "eula=true\n")
        self.own_file(self.paper_dir, "server.properties", "server-port=25565\n")
        self.launch_games()
        for role, directory in (("paper", self.paper_dir), ("velocity", self.velocity_dir)):
            for relative in ("server.properties", "velocity.toml", "config/paper-global.yml", "config/paper-world-defaults.yml", "spigot.yml", "bukkit.yml"):
                path = directory / relative
                if path.is_file() and not path.is_symlink():
                    self.defaults[role + "/" + relative] = path.read_text()
        for server, container in ((self.velocity_id, self.velocity), (self.paper_id, self.paper)):
            self.power(server, "stop")
            wait_for(lambda: not self.inspect(container)["State"]["Running"], "bootstrap server stop")
        for world in ("world", "world_nether", "world_the_end"):
            path = self.paper_dir / world
            if path.is_symlink():
                raise RuntimeError("Refusing symlink world reset")
            if path.is_dir():
                shutil.rmtree(path)
        # A D12 alias reaches Velocity unchanged; Docker's embedded DNS resolves it.
        backend_host = "[" + self.backend[0] + "]" if ":" in self.backend[0] else self.backend[0]
        backend = f"{backend_host}:{self.backend[1]}"
        self.configure_games(self.paper_dir, self.velocity_dir, backend)
        if self.args.variant != "wings-default":
            self.set_halvo_network_modes()
        self.launch_games()
        self.verify_network_modes()

    def set_halvo_network_modes(self):
        # halvod reapplies egg variables on start, after the file patches.
        self.api.call("PATCH", f"/api/client/servers/{self.paper_id}/startup", {"variables": {"ONLINE_MODE": "false"}})
        self.api.call("PATCH", f"/api/client/servers/{self.velocity_id}/startup", {"variables": {"FORWARDING_MODE": "none"}})

    def verify_network_modes(self):
        effective = []
        limit = 64 * 1024
        for path in (self.paper_dir / "server.properties", self.velocity_dir / "velocity.toml"):
            fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
            with os.fdopen(fd, "rb") as stream:
                data = stream.read(limit + 1)
            if len(data) > limit:
                raise RuntimeError("Oversized effective benchmark server configuration")
            effective.append(data.decode("utf-8"))
        online = re.findall(r"(?m)^[ \t]*online-mode[ \t]*=[ \t]*([^\r\n]*?)[ \t]*\r?$", effective[0])
        if online != ["false"]:
            raise RuntimeError("Benchmark requires effective Paper online-mode=false")
        # Paper's stock limit is 20; the gate profile joins 40 bots.
        players = re.findall(r"(?m)^[ \t]*max-players[ \t]*=[ \t]*([0-9]{1,6})[ \t]*\r?$", effective[0])
        bots = get_profile(self.args.profile)["bots"]
        if len(players) != 1 or int(players[0]) < bots:
            raise RuntimeError("Benchmark requires effective Paper max-players of at least the profile's bots")
        try:
            forwarding = tomllib.loads(effective[1]).get("player-info-forwarding-mode")
        except tomllib.TOMLDecodeError:
            raise RuntimeError("Invalid effective Velocity configuration") from None
        if not isinstance(forwarding, str) or forwarding.lower() != "none":
            raise RuntimeError("Benchmark requires effective Velocity forwarding mode none")
        write_json(self.output / "effective-network-config.json", {
            "paper_online_mode": False, "paper_max_players": int(players[0]), "velocity_forwarding_mode": forwarding.lower(),
        })

    def launch_games(self):
        self.power(self.paper_id, "start")
        self.paper = wait_for(lambda: self.lookup(self.paper_id), "Paper container")
        wait_for(lambda: self.ready(self.paper, True), "Paper startup", timeout=300)
        self.power(self.velocity_id, "start")
        self.velocity = wait_for(lambda: self.lookup(self.velocity_id), "Velocity container")
        wait_for(lambda: self.ready(self.velocity, False), "Velocity startup", timeout=120)
        self.memory_limits = {
            "paper_bytes": int(self.inspect(self.paper)["HostConfig"]["Memory"]),
            "velocity_bytes": int(self.inspect(self.velocity)["HostConfig"]["Memory"]),
        }
        for role, budget in (("paper", self.config["memory_mib"]), ("velocity", 1024)):
            actual = self.memory_limits[role + "_bytes"]
            if actual <= 0 or abs(actual - budget * 1024 * 1024) > 1024 * 1024:
                raise RuntimeError("D43 equal-container-RAM check failed")
        ports = self.inspect(self.velocity)["NetworkSettings"]["Ports"]
        binding = ports[str(self.settings["velocity_port"]) + "/tcp"][0]
        self.proxy_port = int(binding["HostPort"])
        if self.proxy_port < 1024 or self.proxy_port > 65535:
            raise RuntimeError("Invalid proxy port")
        if self.args.variant != "wings-default":
            self.proxy_host = "127.0.0.1"

    def measure(self):
        profile = get_profile(self.args.profile)
        for command in ("chunky world world", "chunky center 0 0", "chunky radius " + str(profile["radius"]), "halvobench pregen"):
            self.stdin_command(self.paper, command)
        start = time.monotonic()
        self.stdin_command(self.paper, "chunky start")
        match = wait_for(lambda: re.search(r"(?:Task finished|Task completed).*?([0-9,]+)\s+chunks", self.logs(self.paper), re.IGNORECASE), "Chunky pre-generation", timeout=pregen_timeout_seconds(profile["name"]))
        duration, chunks = time.monotonic() - start, int(match.group(1).replace(",", ""))
        self.stdin_command(self.paper, "halvobench idle")
        jdk = self.command(["docker", "exec", "--", self.paper, "java", "--version"]).decode()
        join_budget = max(120, (profile["bots"] - 1) * BOT_JOIN_SPACING_MS // 1000 + 60)
        bots = self.start(["node", str(self.root / "bots/runner.ts"), self.proxy_host, str(self.proxy_port), str(profile["bots"]), str(join_budget + profile["warmup_seconds"] + profile["measure_seconds"] + 30), str(self.root / "bots/route.json"), str(BOT_JOIN_SPACING_MS)], output=self.output / "bots.jsonl")
        def joined():
            path = self.output / "bots.jsonl"
            if bots.poll() is not None:
                raise RuntimeError("Bot runner exited before warm-up")
            if not path.exists():
                return False
            for line in reversed(path.read_text().splitlines()):
                record = json.loads(line)
                if record["kind"] == "population":
                    return record["connected"] * 100 >= profile["bots"] * 95
            return False
        wait_for(joined, "planned bot population before warm-up", timeout=join_budget)
        time.sleep(profile["warmup_seconds"])
        bot_start_ns = time.monotonic_ns()
        self.stdin_command(self.paper, "halvobench bots")
        probe_path = self.paper_dir / "plugins/HalvoBenchProbe/probe.jsonl"
        wait_for(lambda: probe_path.exists() and '"phase":"bots"' in probe_path.read_text(), "measurement phase acknowledgement")
        before_paper, before_velocity = self.cgroup(self.paper), self.cgroup(self.velocity)
        ping_host = self.bridge_ip(self.paper, self.backend[0]) if BRIDGE_ALIAS.fullmatch(self.backend[0]) else self.backend[0]
        ping_config = {"pid": int(self.inspect(self.velocity)["State"]["Pid"]), "host": ping_host, "server_address": self.backend[0], "port": self.backend[1], "seconds": profile["measure_seconds"]}
        ping = self.start(["python3", str(self.root / "status_ping.py")], data=json.dumps(ping_config).encode(), output=self.output / "status-ping.jsonl")
        time.sleep(profile["measure_seconds"] + 0.2)
        if bots.poll() is not None:
            raise RuntimeError("Bot runner exited before measurement finished")
        after_paper, after_velocity = self.cgroup(self.paper), self.cgroup(self.velocity)
        bot_end_ns = time.monotonic_ns()
        self.stdin_command(self.paper, "halvobench idle")
        bots.terminate()
        bots.wait(timeout=15)
        if ping.wait(timeout=10) != 0:
            raise RuntimeError("Status sampler failed")
        self.power(self.velocity_id, "stop")
        self.power(self.paper_id, "stop")
        wait_for(lambda: not self.inspect(self.paper)["State"]["Running"], "Paper stop")
        for source, target in ((self.paper_dir / "plugins/HalvoBenchProbe/probe.jsonl", "probe.jsonl"), (self.paper_dir / "logs/gc.log", "gc.log")):
            shutil.copyfile(source, self.output / target)
        phase = [json.loads(line) for line in (self.output / "probe.jsonl").read_text().splitlines() if '"kind":"phase"' in line]
        gc_start = next(x["ms"] / 1000 for x in phase if x["phase"] == "bots")
        gc_end = next(x["ms"] / 1000 for x in phase if x["phase"] == "idle" and x["ms"] / 1000 >= gc_start)
        inventory = (self.root / "downloads/jdk-packages.tsv").read_text()
        if not halvo_only(self.args.profile):
            for role in ("paper-egg", "velocity-egg"):
                self.defaults[role] = (self.root / "downloads" / role).read_text()
        bot_manifests = {name: (self.root / "bots" / name).read_text() for name in ("package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml")}
        manifest = {"version": 1, "batch": self.args.batch, "sequence": self.args.sequence, "bot_manifests": bot_manifests, "bot_lock_sha256": hashlib.sha256(bot_manifests["pnpm-lock.yaml"].encode()).hexdigest(), "id": self.args.id, "variant": self.args.variant, "repetition": self.args.repetition, "profile": profile, "seed": self.settings["seed"], "route_sha256": hashlib.sha256(self.route_bytes).hexdigest(), "artifacts": self.artifacts,
                    "kernel": self.command(["uname", "-srvm"]).decode().strip(), "docker": self.command(["docker", "version", "--format", "{{.Server.Version}}"] ).decode().strip(), "jdk": jdk, "upstream_defaults": self.defaults,
                    "container_ram_mib": self.config["memory_mib"], "cpu_percent": self.config["cpu_percent"], "jdk_os_package_inventory": inventory}
        measurement = {"bot_start_ns": bot_start_ns, "bot_end_ns": bot_end_ns,"manifest": manifest, "paper_before": before_paper, "paper_after": after_paper, "velocity_before": before_velocity, "velocity_after": after_velocity, "docker_oom_kills": sum(int(self.inspect(x)["State"]["OOMKilled"]) for x in (self.paper, self.velocity)), "pregen_seconds": duration, "generated_chunks": chunks, "gc_start_seconds": gc_start, "gc_end_seconds": gc_end}
        if self.args.profile == "absolute":
            measurement["memory_limits"] = self.memory_limits
        write_json(self.output / "measurement.json", measurement)

    def cleanup(self):
        failures = []
        for process in reversed(self.children):
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=30)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=10)
        if self.args.variant != "wings-default" and "halvo" in self.owned_bridges:
            # Preflight proved that no container existed, so every halvod server
            # container (any halvo.server_id) was created during this run, even
            # one whose server ID never reached the fixture.
            try:
                owned = self.command(["docker", "ps", "--all", "--quiet", "--no-trunc", "--filter", "label=halvo.server_id"]).decode().split()
                for value in owned:
                    container = checked_id(value, HEX)
                    if container not in self.containers:
                        self.containers.append(container)
            except RuntimeError as error:
                failures.append(str(error))
        for container in reversed(self.containers):
            try:
                checked_id(container, HEX)
                if not self.command(["docker", "ps", "--all", "--quiet", "--filter", "id=" + container]).strip():
                    continue
                self.command(["docker", "rm", "--force", "--volumes", "--", container])
            except RuntimeError as error:
                failures.append(str(error))
        for name in self.owned_bridges:
            try:
                for value in self.command(["docker", "network", "ls", "--quiet", "--no-trunc", "--filter", "name=^" + name + "$"]).decode().split():
                    network = checked_id(value, HEX)
                    if network not in self.networks:
                        self.networks.append(network)
            except RuntimeError as error:
                failures.append(str(error))
        for network in reversed(self.networks):
            try:
                checked_id(network, HEX)
                if not self.command(["docker", "network", "ls", "--quiet", "--filter", "id=" + network]).strip():
                    continue
                self.command(["docker", "network", "rm", "--", network])
            except RuntimeError as error:
                failures.append(str(error))
        if self.owned_nft_table:
            try:
                if self.command(["nft", "list", "tables"]).find(b"table inet halvo") >= 0:
                    self.command(["nft", "delete", "table", "inet", "halvo"])
            except RuntimeError as error:
                failures.append(str(error))
        for name in self.created_users:
            try:
                if not re.fullmatch(r"[a-z][a-z0-9_-]{0,31}", name):
                    raise RuntimeError("Invalid fixture system user")
                # Only a user that did not exist before this fixture started Wings.
                self.command(["userdel", "--", name])
            except RuntimeError as error:
                failures.append(str(error))
        for mount in reversed(self.mounts):
            try:
                nested = []
                for line in Path("/proc/self/mountinfo").read_text().splitlines():
                    target = Path(re.sub(r"\\([0-7]{3})", lambda m: chr(int(m.group(1), 8)), line.split()[4]))
                    if target != mount and mount in target.parents:
                        nested.append(target)
                for target in sorted(nested, key=lambda p: len(p.parts), reverse=True):
                    self.command(["umount", "--", str(target)])
                self.command(["umount", "--", str(mount)])
            except RuntimeError as error:
                failures.append(str(error))
        for device in reversed(self.loops):
            try:
                self.command(["losetup", "--detach", device])
            except RuntimeError as error:
                failures.append(str(error))
        if self.docker_changed:
            path = Path("/etc/docker/daemon.json")
            if self.docker_original:
                path.write_bytes(self.docker_original)
            else:
                path.unlink()
            try:
                self.restart_docker()
            except RuntimeError as error:
                failures.append(str(error))
        if failures:
            write_json(self.output / "cleanup-errors.json", failures)
            raise RuntimeError("Fixture cleanup failed; retained private workspace for recovery")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--i-own-this-host", action="store_true")
    for name in ("root", "work", "output", "config", "variant", "profile", "id", "batch"):
        parser.add_argument("--" + name, required=True)
    parser.add_argument("--repetition", type=int, required=True)
    parser.add_argument("--sequence", type=int, required=True)
    parser.add_argument("--wings-paper-memory", type=int, required=True)
    parser.add_argument("--wings-velocity-memory", type=int, required=True)
    args = parser.parse_args()
    run(Fixture(args))


def run(fixture):
    """Lock, preflight, set up, measure and always clean up; never adopt state."""
    fixture.lock()
    try:
        fixture.preflight()

        def interrupted(_signum, _frame):
            raise RuntimeError("Benchmark interrupted")
        signal.signal(signal.SIGTERM, interrupted)
        signal.signal(signal.SIGINT, interrupted)
        try:
            fixture.configure_docker()
            if fixture.args.variant == "wings-default":
                spec = importlib.util.spec_from_file_location("wings_fixture", fixture.root / "wings/fixture.py")
                module = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(module)
                module.setup(fixture)
            else:
                fixture.halvo_setup()
            fixture.start_games()
            fixture.measure()
        except Exception as error:
            # Frame identities give diagnostics without recording argv, local
            # variables, API bodies or credential-bearing subprocess output.
            frames = [f"{Path(frame.filename).name}:{frame.lineno}:{frame.name}" for frame in traceback.extract_tb(error.__traceback__)]
            write_json(fixture.output / "failure.json", {"valid": False, "reason": str(error), "frames": frames})
            raise
        finally:
            fixture.cleanup()
    finally:
        fixture.unlock()

if __name__ == "__main__":
    main()
