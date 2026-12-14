"""Pelican black-box reference, never an implementation of its internals.

Only the pinned upstream images/binary, the documented artisan CLI, the public
admin web forms (as an administrator would use them) and the application/client
REST APIs are used. No upstream source is copied, linked, imported or executed
outside its own container, and no PHP is injected into the Panel.
"""
import importlib.util
import json
import os
from pathlib import Path
import pwd

from fixture import API, benchmark_jvm_flags, checked_id, free_port, wait_for


def memory_setting(limit):
    candidates = []
    for low, high, percent in ((1, 2048, 115), (2049, 4096, 110), (4097, 1 << 30, 105)):
        for candidate in (min(high, limit * 100 // percent), max(low, limit * 100 // percent + 1)):
            if low <= candidate <= high:
                candidates.append((abs(candidate * percent / 100 - limit), candidate))
    distance, result = min(candidates)
    if distance > 1:
        raise RuntimeError("Wings memory cannot satisfy D43")
    return result


def setup(f):
    network = f.network("halvo-bench-" + f.args.id + "-panel", "172.31.254.0/24")
    host = "172.31.254.1"
    password = os.urandom(32).hex()
    env = {**os.environ, "MARIADB_PASSWORD": password, "MARIADB_ROOT_PASSWORD": os.urandom(32).hex()}
    f.docker_run("mariadb", f.image("mariadb"), ("--network", network, "--network-alias", "database", "--env", "MARIADB_PASSWORD", "--env", "MARIADB_ROOT_PASSWORD", "--env", "MARIADB_DATABASE=panel", "--env", "MARIADB_USER=panel", "--tmpfs", "/var/lib/mysql"), env=env)
    port = free_port()
    panel_url = f"http://{host}:{port}"
    env = {**os.environ, "APP_KEY": "base64:" + __import__("base64").b64encode(os.urandom(32)).decode(), "DB_PASSWORD": password}
    # Keep the image's stock anonymous data volumes: Docker initializes their
    # directory layout and ownership, unlike an empty host bind mount.
    panel = f.docker_run("panel", f.image("php"), ("--network", network, "--publish", f"{host}:{port}:{port}", "--env", "APP_KEY", "--env", "DB_PASSWORD", "--env", "APP_URL=" + panel_url, "--env", "APP_INSTALLED=true", "--env", "DB_CONNECTION=mysql", "--env", "DB_HOST=database", "--env", "DB_PORT=3306", "--env", "DB_DATABASE=panel", "--env", "DB_USERNAME=panel", "--env", "CACHE_STORE=file", "--env", "SESSION_DRIVER=file", "--env", "QUEUE_CONNECTION=database"), env=env)

    def migrate():
        try:
            f.command(["docker", "exec", "--", panel, "php", "artisan", "migrate", "--force", "--no-interaction"])
            return True
        except RuntimeError:
            return False
    wait_for(migrate, "Pelican database migrations", timeout=180)
    admin_password = os.urandom(32).hex()
    # artisan reads the password from argv; it exists only for this disposable,
    # network-isolated fixture and never reaches a log, manifest or result.
    f.command(["docker", "exec", "--", panel, "php", "artisan", "p:user:make", "--email=benchmark@example.test", "--username=benchmark-admin", "--password=" + admin_password, "--admin=1", "--no-interaction"])
    forms = bootstrap().Forms(panel_url)
    wait_for(lambda: forms.reachable("/login"), "Pelican login page", timeout=180)
    forms.login("benchmark-admin", admin_password)
    # The application key is created through the public admin form and lives
    # only in memory, like the session; neither is written anywhere.
    f.api = API(panel_url, forms.application_key("halvo-benchmark"))
    wait_for(lambda: f.api.reachable("/api/application/nodes"), "Pelican application API")
    users = f.api.call("GET", "/api/application/users?filter%5Bemail%5D=benchmark%40example.test")["data"]
    if len(users) != 1:
        raise RuntimeError("Pelican benchmark admin not found")
    user_id = int(users[0]["attributes"]["id"])
    node = f.api.call("POST", "/api/application/nodes", {"name": "Benchmark", "fqdn": host, "scheme": "http", "behind_proxy": False, "public": True, "memory": f.config["memory_mib"] + 2048, "memory_overallocate": 0, "disk": f.config["disk_mib"] * 2 + 2048, "disk_overallocate": 0, "cpu": f.config["cpu_percent"] + 100, "cpu_overallocate": 0, "upload_size": 100, "daemon_listen": 18080, "daemon_connect": 18080, "daemon_sftp": 12022, "daemon_base": str(f.work / "servers"), "maintenance_mode": False})["attributes"]
    node_id = int(node["id"])
    if node_id <= 0:
        raise RuntimeError("Invalid Pelican node ID")
    f.api.call("POST", f"/api/application/nodes/{node_id}/allocations", {"ip": host, "ports": ["25565", "25577"]})
    configuration = f.api.call("GET", f"/api/application/nodes/{node_id}/configuration")
    f.defaults["wings-node-config"] = json.dumps({key: value for key, value in configuration.items() if key not in ("token", "token_id", "uuid", "remote")}, sort_keys=True)
    # Isolated paths and listeners are the only Wings config overrides. Its CPU,
    # memory multiplier, container settings and JVM startup remain upstream defaults.
    configuration.setdefault("api", {}).update({"host": host, "port": 18080})
    configuration.setdefault("system", {}).update({"root_directory": str(f.work / "wings"), "log_directory": str(f.work / "wings/logs"), "data": str(f.work / "servers"), "archive_directory": str(f.work / "wings/archives"), "backup_directory": str(f.work / "wings/backups"), "tmp_directory": str(f.work / "wings/tmp")})
    path = f.work / "wings-config.json"
    path.write_text(json.dumps(configuration))  # JSON is a strict subset of YAML.
    path.chmod(0o600)
    # Wings creates its system user on boot; remove it afterwards only if this
    # fixture caused it to exist.
    f.created_users.extend(name for name in ("pelican",) if not user_exists(name))
    # Wings creates pelican_nw on boot; preflight proved it absent, so it is
    # owned before Wings starts and removed whichever later stage fails.
    f.owned_bridges.append("pelican_nw")
    f.start([str(f.root / "downloads/wings"), "--config", str(path)])
    # The node config is secret and remains private in work/, never results/.
    wait_for(lambda: f.command(["docker", "network", "ls", "--quiet", "--no-trunc", "--filter", "name=^pelican_nw$"]).decode().strip(), "Wings bridge")
    allocations = f.api.call("GET", f"/api/application/nodes/{node_id}/allocations")["data"]
    allocations = {int(x["attributes"]["port"]): int(x["attributes"]["id"]) for x in allocations}
    servers = []
    for role in ("paper", "velocity"):
        raw = (f.root / "downloads" / (role + "-egg")).read_text()
        egg = json.loads(raw)
        # The import endpoint takes the egg document itself as the request body.
        imported = f.api.call("POST", "/api/application/eggs/import", egg)["attributes"]
        startup = egg["startup"]
        if " -jar " not in startup:
            raise RuntimeError("Stock JVM startup no longer contains -jar; review the benchmark fixture")
        startup = startup.replace(" -jar ", " " + " ".join(benchmark_jvm_flags(f.settings, role)) + " -jar ", 1)
        environment = {x["env_variable"]: x["default_value"] for x in egg["variables"]}
        environment.update({"SERVER_JARFILE": "server.jar", "MINECRAFT_VERSION": "1.21.8", "BUILD_NUMBER": "60" if role == "paper" else "563"})
        budget = f.config["memory_mib"] if role == "paper" else 1024
        memory = f.args.wings_paper_memory if role == "paper" else f.args.wings_velocity_memory
        if memory != memory_setting(budget):
            raise RuntimeError("Go driver and fixture disagree on the Wings memory plan")
        body = {"name": "Benchmark " + role, "user": user_id, "egg": int(imported["id"]), "docker_image": f.image("yolks"), "startup": startup,
                "environment": environment, "limits": {"memory": memory, "swap": 0, "disk": f.config["disk_mib"], "io": 500, "cpu": f.config["cpu_percent"] if role == "paper" else 100}, "feature_limits": {"databases": 0, "allocations": 1, "backups": 0},
                "allocation": {"default": str(allocations[f.settings[role + "_port"]])}, "skip_scripts": True, "start_on_completion": False}
        server = f.api.call("POST", "/api/application/servers", body)["attributes"]
        server_id = checked_id(server["uuid"])
        f.server_ids.append(server_id)
        directory = f.work / "servers" / server_id
        wait_for(directory.is_dir, "Wings server directory")
        servers.append((server_id, directory))
    (f.paper_id, f.paper_dir), (f.velocity_id, f.velocity_dir) = servers
    # A server directory appears before Wings acknowledges installation, even
    # with skip_scripts. Pelican rejects power until the client status is null.
    forms.wait_until_installed("/api/client/servers/" + f.paper_id, "Paper")
    forms.wait_until_installed("/api/client/servers/" + f.velocity_id, "Velocity")
    f.backend = (host, f.settings["paper_port"])
    f.proxy_host, f.proxy_port = host, f.settings["velocity_port"]
    # Power actions use the client API with the admin's web session, exactly as
    # the Panel's own frontend does; application keys are refused there.
    f.power = lambda server, action: forms.client_call("POST", "/api/client/servers/" + server + "/power", {"signal": action})
    f.lookup = lambda server: f.game_container(server, "name=^")


def bootstrap():
    spec = importlib.util.spec_from_file_location("halvo_bench_pelican_forms", Path(__file__).with_name("bootstrap.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def user_exists(name):
    try:
        pwd.getpwnam(name)
        return True
    except KeyError:
        return False
