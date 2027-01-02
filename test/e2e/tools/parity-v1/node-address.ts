// TASK-0609: a node with a certificate, reached at two addresses, and a
// stranger that answers TLS at a third. The run's daemon speaks cleartext on
// loopback, and the panel checks no such address (safehttp), so
// parity-v1-admin-node-address.spec.ts starts it again with a certificate.
// With --dev it stays on loopback; a relay on a private address of the node
// stands in front of it, as a router does for a node at home. Relay, stranger
// and certificate are those of the second node (tools/nodenet). They run where
// the daemon runs: the firewall of macOS keeps connections from a program of
// this machine that listens on anything but loopback.

import { connect } from "node:net";
import { networkInterfaces } from "node:os";
import { join } from "node:path";
import { expect } from "@playwright/test";
import { freePort } from "../../harness/free-port.ts";
import { NODENET_NAME } from "../../harness/node.ts";
import { capture, run, start } from "../../harness/proc.ts";
import { REPO_ROOT, readState, runDir } from "../../harness/run-state.ts";

const LOG = "node-address.log";
/** In the node container of macOS; in sudo mode the node reads the run directory. */
const CONTAINER_DIR = "/etc/halvo-e2e-address";

export interface AddressTools {
  /** A private address of the node that the panel and the browser reach. */
  host: string;
  /** The certificate for loopback and `host`, as files on the node. */
  tls: { cert: string; key: string };
  /** A second address of the node: a relay to its port on loopback. */
  relay: (port: number) => Promise<string>;
  /** Another machine as far as the panel can tell: TLS with a certificate of its own. */
  stranger: () => Promise<string>;
}

const isPrivate = (ip: string) => /^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(ip);

const answers = (host: string, port: number) =>
  new Promise<boolean>((resolve) => {
    const socket = connect({ host, port, timeout: 1000 });
    const end = (ok: boolean) => {
      socket.destroy();
      resolve(ok);
    };
    socket.on("connect", () => end(true));
    socket.on("timeout", () => end(false));
    socket.on("error", () => end(false));
  });

/** Builds nodenet for the machine where the containers run; its path on this one. */
export async function buildNodenet(): Promise<string> {
  const built = join(runDir(), NODENET_NAME);
  const target =
    readState().node.container === undefined
      ? {}
      : {
          GOOS: "linux",
          GOARCH: (
            await capture("docker", ["version", "-f", "{{.Server.Arch}}"], {
              log: LOG,
              timeoutMs: 30_000,
            })
          ).trim(),
        };
  await run("go", ["build", "-trimpath", "-o", built, "./test/e2e/tools/nodenet"], {
    cwd: REPO_ROOT,
    env: { ...process.env, ...target, CGO_ENABLED: "0" },
    log: LOG,
    timeoutMs: 3 * 60_000,
  });
  return built;
}

/** Builds nodenet for the node, puts it there and makes the certificate. */
export async function addressTools(): Promise<AddressTools> {
  const { container } = readState().node;
  const exec = (command: string, args: string[]): [string, string[]] =>
    container === undefined ? [command, args] : ["docker", ["exec", container, command, ...args]];
  const ask = async (command: string, args: string[]) =>
    (await capture(command, args, { log: LOG, timeoutMs: 30_000 })).trim();

  const built = await buildNodenet();
  const dir = container === undefined ? runDir() : CONTAINER_DIR;
  if (container !== undefined) {
    await ask(...exec("install", ["-d", "-m", "0700", dir]));
    await ask("docker", ["cp", built, `${container}:${dir}/${NODENET_NAME}`]);
  }
  const nodenet = join(dir, NODENET_NAME);

  const addresses =
    container === undefined
      ? Object.values(networkInterfaces()).flatMap((all) =>
          (all ?? []).filter((a) => !a.internal).map((a) => a.address),
        )
      : (await ask(...exec("hostname", ["-I"]))).split(/\s+/);
  const host = addresses.find(isPrivate);
  if (host === undefined) throw new Error("the node has no private IPv4 address");
  await ask(
    ...exec(nodenet, ["cert", "-dir", dir, "-name", "data", "-ip", "127.0.0.1", "-ip", host]),
  );

  /** Runs until the teardown removes the container, or with this process in sudo mode. */
  const serve = async (kind: "relay" | "decoy", args: string[]) => {
    const port = await freePort();
    const service = start(
      ...exec(nodenet, [
        ...[kind, "-listen", `${host}:${port}`, "-control", `${dir}/${kind}-${port}.sock`],
        ...args,
      ]),
      { log: LOG },
    );
    process.once("exit", () => service.child.kill());
    await expect
      .poll(() => answers(host, port), { message: `the ${kind} answers`, timeout: 15_000 })
      .toBe(true);
    return `https://${host}:${port}`;
  };
  return {
    host,
    tls: { cert: join(dir, "data.crt"), key: join(dir, "data.key") },
    relay: (port) => serve("relay", ["-connect", `127.0.0.1:${port}`]),
    stranger: () => serve("decoy", []),
  };
}
