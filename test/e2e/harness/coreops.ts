// SPEC-0005 (TASK-0046): fixtures of the core-operations flows that are not
// network helpers: the lifecycle test egg, built at run time from the native
// test-server egg (test/eggs is owned by other tasks), and the subuser
// permission sets.

import { execFile } from "node:child_process";
import { readEggFixture } from "./eggs.ts";
import { rootArgv } from "./node.ts";
import { capture } from "./proc.ts";
import type { RunState } from "./run-state.ts";

/** A `write` variable the owner changes on the startup page (AC-38); its value is in argv. */
export const MOTD_VAR = "HALVO_E2E_CORE_MOTD";
/** A hidden variable; its value is in argv and must never reach a non-privileged session (AC-39). */
export const HIDDEN_VAR = "HALVO_E2E_CORE_HIDDEN";

const stringVariable = (
  env: string,
  name: string,
  userAccess: "hidden" | "read" | "write",
  defaultValue: string,
  max: number,
) => ({
  env_name: env,
  name,
  description: `SPEC-0005 E2E variable (${userAccess}).`,
  default: defaultValue,
  user_access: userAccess,
  rules: {
    type: "string",
    required: false,
    min_length: null,
    max_length: max,
    patterns: [],
    minimum: null,
    maximum: null,
    true_value: null,
    false_value: null,
    values: [],
  },
});

/**
 * The `halvo.egg/v1` lifecycle egg: the native test-server egg with a write
 * variable and a hidden variable, each rendered into its own argv element
 * after the program (SPEC-0002 D57: argv[0] stays a constant).
 */
export function lifecycleTestEgg(name: string): Record<string, unknown> {
  const egg = JSON.parse(readEggFixture("halvo-test-server.egg.json")) as Record<string, unknown>;
  const startup = egg.startup as Array<{ label: string; argv: string[] }>;
  return {
    ...egg,
    name,
    description:
      "Lifecycle test egg of the SPEC-0005 E2E flows, derived from the native test-server egg.",
    startup: startup.map((s) => ({
      ...s,
      argv: [
        ...s.argv.slice(0, 1),
        `motd={{var.${MOTD_VAR}}}`,
        `hidden={{var.${HIDDEN_VAR}}}`,
        "halvo-e2e-core",
      ],
    })),
    variables: [
      stringVariable(MOTD_VAR, "Message of the day", "write", "first", 64),
      stringVariable(HIDDEN_VAR, "Hidden core value", "hidden", "", 64),
    ],
  };
}

/** AC-37: what the owner grants the subuser, and the reduced set. */
export const SUBUSER_GRANT = ["server.console.read", "server.files.read", "server.files.sftp"];
export const SUBUSER_REDUCED = ["server.console.read", "server.files.sftp"];

/** AC-38: the subuser of the lifecycle server may only rename it. */
export const RENAME_GRANT = ["server.settings.rename"];

/** The nodes' loopback address of the network flow and its allocations (AC-36). */
export const NET_IP = "127.0.0.2";
export const NET_PORTS = { start: 25565, end: 25570 };

/** IDs of every container (server, installer, fixup) Docker still has for a server. */
export async function serverContainers(serverId: string): Promise<string[]> {
  const out = await capture(
    "docker",
    ["ps", "--all", "--quiet", "--filter", `label=halvo.server_id=${serverId}`],
    { log: "core-ops-docker.log", timeoutMs: 30_000 },
  );
  return out.split("\n").filter((l) => l.trim() !== "");
}

/** The node's data directory of a server (`--servers-dir`/<id>, as halvod lays it out). */
export const serverDataDir = (state: RunState, serverId: string) =>
  `${state.daemonDirs.servers}/${serverId}`;

/** Whether `path` exists on the node, checked as root (sudo or the node container); no shell. */
export function existsOnNode(state: RunState, path: string): Promise<boolean> {
  const [program, argv] = rootArgv(state.node, "test", ["-e", path]);
  return new Promise((resolve, reject) => {
    execFile(program, argv, { timeout: 30_000 }, (err) => {
      if (err === null) {
        resolve(true);
      } else if ((err as { code?: unknown }).code === 1) {
        resolve(false);
      } else {
        reject(new Error(`test -e on the node failed: ${err.message}`));
      }
    });
  });
}
