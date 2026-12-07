// The SFTP side of the M3 suite (SPEC-0003 AC-44 to AC-46, TASK-0026).
//
// Runs tools/sftpclient (built by the global setup) against the daemon's
// SFTP listener. The connection details and the host key fingerprint come
// from what the web UI shows (SftpDetails), so a run proves the user can
// trust them. The password goes to the client's stdin, never into argv,
// the environment or a log (S-13); the client's stdout holds only result
// lines and is not logged, its stderr goes to artifacts/logs/sftp.log
// (scanned for secrets like every log).

import { spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync } from "node:fs";
import { join } from "node:path";
import { LOGS_DIR, SFTP_CLIENT, secretValue } from "./run-state.ts";

/** What a user needs to connect, as SftpDetails and the SFTP panel show it. */
export interface SftpTarget {
  host: string;
  port: number;
  username: string;
  fingerprint: string;
}

export type SftpOutcome =
  | "ok"
  | "usage"
  | "auth_failed"
  | "host_key_mismatch"
  | "operation_failed"
  | "connect_failed"
  | "killed";

/** Exit codes of tools/sftpclient (main.go). */
const OUTCOMES: Record<number, SftpOutcome> = {
  0: "ok",
  1: "usage",
  2: "auth_failed",
  3: "host_key_mismatch",
  4: "operation_failed",
  5: "connect_failed",
};

export function sftpOutcome(code: number | null): SftpOutcome {
  return code === null ? "killed" : (OUTCOMES[code] ?? "usage");
}

/** `host:port` for Go's net.Dial: an IPv6 literal in brackets (D37). */
export function sftpAddress(host: string, port: number): string {
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`invalid SFTP port ${port}`);
  }
  return host.includes(":") ? `[${host}]:${port}` : `${host}:${port}`;
}

export const FINGERPRINT = /^SHA256:[A-Za-z0-9+/]{43}$/;

/**
 * What the client logs in with: the label of a registered password (the
 * default form, a plain string) or, SPEC-0009 D22 (TASK-0089), the label of
 * a registered Ed25519 private key (PEM, harness/sshkey.ts). Either value
 * goes to the client's stdin only.
 */
export type SftpCredential = string | { password: string } | { key: string };

function credentialInput(credential: SftpCredential): {
  auth: "password" | "publickey";
  stdin: string;
} {
  if (typeof credential === "string") {
    return { auth: "password", stdin: `${secretValue(credential)}\n` };
  }
  if ("key" in credential) {
    return { auth: "publickey", stdin: secretValue(credential.key) };
  }
  return { auth: "password", stdin: `${secretValue(credential.password)}\n` };
}

export function clientArgs(
  target: SftpTarget,
  command: string,
  args: readonly string[],
  auth: "password" | "publickey" = "password",
): string[] {
  if (!FINGERPRINT.test(target.fingerprint)) {
    throw new Error("the SFTP host key fingerprint is not SHA256:<43 base64 characters>");
  }
  return [
    "-addr",
    sftpAddress(target.host, target.port),
    "-user",
    target.username,
    "-fingerprint",
    target.fingerprint,
    ...(auth === "publickey" ? ["-auth", "publickey"] : []),
    command,
    ...args,
  ];
}

export interface SftpEntry {
  type: string;
  size: number;
  mode: string;
  name: string;
}

/** The `entry <type> <size> <mode> <name>` lines of `ls`; names may contain spaces. */
export function parseEntries(lines: readonly string[]): SftpEntry[] {
  const entries: SftpEntry[] = [];
  for (const line of lines) {
    const m = /^entry (\S+) (\d+) ([0-7]{4}) (.+)$/.exec(line);
    if (m !== null) {
      entries.push({
        type: m[1] as string,
        size: Number(m[2]),
        mode: m[3] as string,
        name: m[4] as string,
      });
    }
  }
  return entries;
}

/** The `sha256 <hex> <bytes>` line of get, put and fill. */
export function parseDigest(lines: readonly string[]): { sha256: string; bytes: number } {
  for (const line of lines) {
    const m = /^sha256 ([0-9a-f]{64}) (\d+)$/.exec(line);
    if (m !== null) {
      return { sha256: m[1] as string, bytes: Number(m[2]) };
    }
  }
  throw new Error("the SFTP client printed no sha256 line");
}

function openLog(): number {
  mkdirSync(LOGS_DIR, { recursive: true });
  return openSync(join(LOGS_DIR, "sftp.log"), "a", 0o600);
}

interface Running {
  lines: string[];
  onLine: (fn: (line: string) => void) => void;
  exited: Promise<number | null>;
  kill: () => void;
}

function spawnClient(
  target: SftpTarget,
  credential: SftpCredential,
  command: string,
  args: readonly string[],
): Running {
  const input = credentialInput(credential);
  const fd = openLog();
  const child = spawn(SFTP_CLIENT, clientArgs(target, command, args, input.auth), {
    stdio: ["pipe", "pipe", fd],
    shell: false,
  });
  const lines: string[] = [];
  const listeners: Array<(line: string) => void> = [];
  let partial = "";
  child.stdout?.setEncoding("utf8");
  child.stdout?.on("data", (chunk: string) => {
    partial += chunk;
    let i = partial.indexOf("\n");
    while (i !== -1) {
      const line = partial.slice(0, i);
      partial = partial.slice(i + 1);
      lines.push(line);
      for (const fn of listeners) {
        fn(line);
      }
      i = partial.indexOf("\n");
    }
  });
  const exited = new Promise<number | null>((resolve) => {
    child.on("error", () => resolve(1));
    child.on("close", (code) => {
      closeSync(fd);
      resolve(code);
    });
  });
  child.stdin?.end(input.stdin);
  return {
    lines,
    onLine: (fn) => listeners.push(fn),
    exited,
    kill: () => child.kill("SIGTERM"),
  };
}

export interface SftpResult {
  outcome: SftpOutcome;
  lines: string[];
}

/** Runs one client command with the password (or key) registered under `credential`. */
export async function sftp(
  target: SftpTarget,
  credential: SftpCredential,
  command: string,
  args: readonly string[] = [],
  timeoutMs = 120_000,
): Promise<SftpResult> {
  const c = spawnClient(target, credential, command, args);
  let timer: NodeJS.Timeout | undefined;
  const timeout = new Promise<null>((resolve) => {
    timer = setTimeout(() => {
      c.kill();
      resolve(null);
    }, timeoutMs);
  });
  const code = await Promise.race([c.exited, timeout]);
  clearTimeout(timer);
  return { outcome: sftpOutcome(code), lines: c.lines };
}

/** Like sftp(), but fails unless the command succeeded. */
export async function sftpOK(
  target: SftpTarget,
  credential: SftpCredential,
  command: string,
  args: readonly string[] = [],
): Promise<string[]> {
  const r = await sftp(target, credential, command, args);
  if (r.outcome !== "ok") {
    throw new Error(`sftp ${command} failed: ${r.outcome} (see artifacts/logs/sftp.log)`);
  }
  return r.lines;
}

/** An open SFTP session (`hold`) and when the server ended it (AC-46). */
export interface HeldSession {
  /** Resolves once the session is active (one round trip done). */
  ready: Promise<void>;
  /** Resolves with Date.now() when the client saw the server close the session. */
  closed: Promise<number>;
  stop: () => Promise<void>;
}

export function holdSession(target: SftpTarget, credential: SftpCredential): HeldSession {
  const c = spawnClient(target, credential, "hold", []);
  let readyResolve: () => void = () => undefined;
  let closedResolve: (at: number) => void = () => undefined;
  const ready = new Promise<void>((resolve, reject) => {
    readyResolve = resolve;
    void c.exited.then((code) =>
      reject(new Error(`the SFTP session ended before it was ready: ${sftpOutcome(code)}`)),
    );
  });
  const closed = new Promise<number>((resolve, reject) => {
    closedResolve = resolve;
    void c.exited.then((code) => {
      if (code !== 0) {
        reject(new Error(`the SFTP hold ended without a server close: ${sftpOutcome(code)}`));
      }
    });
  });
  // Swallow the rejections nobody waits for (e.g. ready after closed).
  ready.catch(() => undefined);
  closed.catch(() => undefined);
  c.onLine((line) => {
    if (line === "ready") {
      readyResolve();
    } else if (line === "closed") {
      closedResolve(Date.now());
    }
  });
  return {
    ready,
    closed,
    stop: async () => {
      c.kill();
      await c.exited;
    },
  };
}
