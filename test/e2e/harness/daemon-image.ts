// The suite of the daemon image (`task e2e:daemon-image`, SPEC-0017 D14,
// TASK-0771): panel and node from the two Compose recipes of deploy/compose, on
// the machine that runs the tests.
//
// The recipe of the daemon binds /etc/halvo, /var/lib/halvod and the
// directories of Docker, and the daemon owns the bridge and the firewall table
// of the host. So the suite needs a machine nobody uses afterwards, refuses one
// that has a Halvo already, and removes nothing at the end.

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type APIRequestContext, request } from "@playwright/test";
import { capture, run, type Service, start } from "./proc.ts";
import { redactTree, scanTree } from "./redact.ts";
import { ARTIFACTS_DIR, readSecrets, REPO_ROOT, RUN_DIR_ENV } from "./run-state.ts";
import { waitFor } from "./wait.ts";

export const DISPOSABLE_ENV = "HALVO_E2E_DISPOSABLE_HOST";
export const PANEL_IMAGE = process.env.HALVO_E2E_PANEL_IMAGE ?? "halvo-panel:e2e";
export const DAEMON_IMAGE = process.env.HALVO_E2E_DAEMON_IMAGE ?? "halvod:e2e";
export const PANEL_DIR = "/opt/halvo-panel";
export const NODE_DIR = "/opt/halvod";

/** Global setup: a private run directory for the secrets; the teardown redacts and scans the logs. */
export default function setup(): () => void {
  const dir = mkdtempSync(join(tmpdir(), "halvo-e2e-image-"));
  process.env[RUN_DIR_ENV] = dir;
  rmSync(ARTIFACTS_DIR, { recursive: true, force: true });
  return () => {
    const secrets = readSecrets(dir);
    redactTree(ARTIFACTS_DIR, secrets);
    const findings = scanTree(ARTIFACTS_DIR, secrets);
    rmSync(dir, { recursive: true, force: true });
    if (findings.length > 0) {
      throw new Error(
        `secrets in the artifacts: ${findings.map((f) => `${f.label} in ${f.where}`).join(", ")}`,
      );
    }
  };
}

const LOG = "daemon-image.log";

// --norc: with a socket as stdin bash takes itself for a remote shell and reads
// the startup files of the machine.
const ROOT_BASH = ["-n", "bash", "--norc", "-euo", "pipefail", "-c"];

/** Runs a fixed bash script as root. Values come as arguments or on stdin, never in the script. */
export function root(script: string, args: string[] = [], stdin?: string): Promise<void> {
  return run("sudo", [...ROOT_BASH, script, "bash", ...args], {
    log: LOG,
    timeoutMs: 5 * 60_000,
    ...(stdin === undefined ? {} : { stdin }),
  });
}

/** Like `root`, and returns stdout, which reaches no log. */
export async function rootOutput(script: string, args: string[] = []): Promise<string> {
  const argv = [...ROOT_BASH, script, "bash", ...args];
  return (await capture("sudo", argv, { log: LOG, timeoutMs: 5 * 60_000 })).trim();
}

export async function checkDisposableHost(): Promise<void> {
  if (process.platform !== "linux" || process.env[DISPOSABLE_ENV] !== "1") {
    throw new Error(
      `this suite changes the machine it runs on: use a Linux machine you throw away and set ${DISPOSABLE_ENV}=1`,
    );
  }
  await root(
    'for path in "$@"; do if [ -e "$path" ]; then echo "$path exists" >&2; exit 1; fi; done',
    ["/etc/halvo", "/var/lib/halvod", PANEL_DIR, NODE_DIR],
  );
}

/** The address of the machine in its network, the source of its default route. */
export async function hostAddress(): Promise<string> {
  const routes = JSON.parse(await rootOutput("ip -4 -j route get 192.0.2.1")) as Array<{
    prefsrc?: string;
  }>;
  const address = routes[0]?.prefsrc;
  if (address === undefined) throw new Error("the machine has no IPv4 default route");
  return address;
}

/** deploy/compose/README.md: the panel and its PostgreSQL. */
export async function startPanel(url: string): Promise<void> {
  await root(
    `install -d -m 0755 "$2"
    cp "$1/compose.yaml" "$1/init.sh" "$1/postgres-init.sh" "$2/"
    cd "$2"
    ./init.sh
    printf 'HALVO_IMAGE=%s\\nHALVO_PUBLIC_URL=%s\\n' "$3" "$4" > .env
    docker compose up -d --quiet-pull`,
    [join(REPO_ROOT, "deploy", "compose"), PANEL_DIR, PANEL_IMAGE, url],
  );
}

/** docs/operator/docker-daemon.md, "Install the node", steps 2 to 4. */
export async function prepareNode(address: string): Promise<void> {
  await root(
    `install -d -m 0755 /etc/halvo
    install -d -m 0700 /etc/halvo/halvod-tls /var/lib/halvod
    mkdir -p /etc/docker /etc/containerd /var/lib/containerd
    touch /etc/subuid /etc/subgid
    umask 077
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 \
      -subj '/CN=Halvo node' -addext "subjectAltName=IP:$1" \
      -keyout /etc/halvo/halvod-tls/halvod.key -out /etc/halvo/halvod-tls/halvod.crt
    printf '%s\\n' HALVOD_TLS_CERT=/etc/halvo/halvod-tls/halvod.crt \
      HALVOD_TLS_KEY=/etc/halvo/halvod-tls/halvod.key HALVOD_TIMEZONE=Europe/Berlin > /etc/halvo/halvod.env
    umask 022
    mkdir -p "$3"
    cp "$2/compose.yaml" "$3/"
    printf 'HALVOD_IMAGE=%s\\n' "$4" > "$3/.env"`,
    [address, join(REPO_ROOT, "deploy", "compose", "daemon"), NODE_DIR, DAEMON_IMAGE],
  );
}

/** Steps 5 and 6: enroll in a container of the recipe, then start it. */
export async function enrollNode(panel: string, token: string, fingerprint: string): Promise<void> {
  const file = "/root/halvo-token";
  await root('umask 077; cat > "$1"', [file], `${token}\n`);
  await root(
    `cd "$1"
    docker compose run --rm -T -v "$2:$2:ro" halvod \
      enroll --panel "$3" --token-file "$2" --fingerprint "$4" < /dev/null
    rm "$2"
    docker compose up -d`,
    [NODE_DIR, file, panel, fingerprint],
  );
}

/** The panel's API with one session. */
export class Api {
  readonly #context: APIRequestContext;

  private constructor(context: APIRequestContext) {
    this.#context = context;
  }

  static async open(url: string): Promise<Api> {
    return new Api(
      await request.newContext({
        baseURL: url,
        // The panel of the recipe makes its own certificate; `halvod enroll`
        // checks it against the fingerprint.
        ignoreHTTPSErrors: true,
        extraHTTPHeaders: { Origin: url },
      }),
    );
  }

  async call<T>(method: string, path: string, data?: unknown): Promise<T> {
    const res = await this.#context.fetch(path, {
      method,
      ...(data === undefined ? {} : { data }),
    });
    const body = await res.text();
    if (!res.ok()) throw new Error(`${method} ${path}: ${res.status()} ${body.slice(0, 2000)}`);
    return (body === "" ? undefined : JSON.parse(body)) as T;
  }

  close(): Promise<void> {
    return this.#context.dispose();
  }
}

export type Reach = "open" | "closed";

// The shell prints the answer itself, so a probe that could not run is an
// error and never "closed".
const PROBE =
  'if timeout 5 bash -c \'exec 3<>"/dev/tcp/$0/$1"\' "$0" "$1" 2>/dev/null; then echo open; else echo closed; fi';

function reach(answer: string): Reach {
  const text = answer.trim();
  if (text !== "open" && text !== "closed") throw new Error(`unexpected probe answer: ${text}`);
  return text;
}

/** Opens a TCP connection from the machine itself. */
export async function fromHost(host: string, port: number): Promise<Reach> {
  return reach(
    await capture("bash", ["-c", PROBE, host, String(port)], { log: LOG, timeoutMs: 30_000 }),
  );
}

/** Opens a TCP connection from inside a running container. */
export async function fromContainer(name: string, host: string, port: number): Promise<Reach> {
  return reach(
    await capture("docker", ["exec", name, "bash", "-c", PROBE, host, String(port)], {
      log: LOG,
      timeoutMs: 30_000,
    }),
  );
}

export async function inspect<T>(name: string): Promise<T> {
  const out = await capture("docker", ["inspect", name], { log: LOG, timeoutMs: 30_000 });
  return (JSON.parse(out) as T[])[0] as T;
}

/** The container of a service of the panel recipe. */
export function panelContainer(service: string): Promise<string> {
  return rootOutput('cd "$1"; docker compose ps --quiet "$2"', [PANEL_DIR, service]);
}

export const METADATA = { host: "169.254.169.254", port: 80 };
const METADATA_NETNS = "halvo-metadata";

/**
 * A metadata service for a machine without one: a network namespace behind a
 * veth pair that has the address and accepts connections. Without something
 * that answers, "closed" would say nothing about the firewall.
 */
export async function startMetadata(): Promise<Service> {
  await root(
    `ip netns add "$1"
    ip link add halvo-meta type veth peer name eth0 netns "$1"
    ip addr add 169.254.169.253/30 dev halvo-meta
    ip link set halvo-meta up
    ip -n "$1" addr add "$2/30" dev eth0
    ip -n "$1" link set eth0 up`,
    [METADATA_NETNS, METADATA.host],
  );
  const server = `require("node:net").createServer((s) => s.destroy()).listen(${METADATA.port})`;
  const service = start(
    "sudo",
    ["-n", "ip", "netns", "exec", METADATA_NETNS, process.execPath, "-e", server],
    { log: LOG },
  );
  await waitFor(
    "the stand-in of the metadata service",
    async () => (await fromHost(METADATA.host, METADATA.port)) === "open",
    { timeoutMs: 30_000 },
  );
  return service;
}

export async function stopMetadata(service: Service): Promise<void> {
  await root('ip netns pids "$1" | xargs -r kill; ip netns del "$1"', [METADATA_NETNS]);
  await service.exited;
}
