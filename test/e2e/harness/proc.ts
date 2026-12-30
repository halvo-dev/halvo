// Child processes of the harness: never through a shell, output only into
// log files under artifacts/logs (scanned for secrets), secrets only via
// stdin or 0600 files (TASK-0011 negative case 1, S-12, S-13).

import { type ChildProcess, spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync } from "node:fs";
import { join } from "node:path";
import { LOGS_DIR } from "./run-state.ts";

export interface RunOptions {
  cwd?: string;
  env?: NodeJS.ProcessEnv;
  /** Written to stdin, then stdin is closed. */
  stdin?: string;
  /** Log file name under artifacts/logs. */
  log: string;
  timeoutMs: number;
}

function openLog(name: string): number {
  mkdirSync(LOGS_DIR, { recursive: true });
  return openSync(join(LOGS_DIR, name), "a", 0o600);
}

/** Runs a command to completion; rejects on a non-zero exit, a signal or the timeout. */
export function run(command: string, args: readonly string[], opts: RunOptions): Promise<void> {
  const fd = openLog(opts.log);
  return new Promise((resolvePromise, reject) => {
    const child = spawn(command, args, {
      cwd: opts.cwd,
      env: opts.env ?? process.env,
      stdio: ["pipe", fd, fd],
      shell: false,
    });
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      reject(
        new Error(
          `${command} ${args[0] ?? ""} timed out after ${opts.timeoutMs} ms (log: ${opts.log})`,
        ),
      );
    }, opts.timeoutMs);
    child.on("error", (err) => {
      clearTimeout(timer);
      closeSync(fd);
      reject(new Error(`${command} could not be started: ${err.message}`));
    });
    child.on("exit", (code, signal) => {
      clearTimeout(timer);
      closeSync(fd);
      if (code === 0) {
        resolvePromise();
      } else {
        reject(
          new Error(
            `${command} ${args[0] ?? ""} failed (exit ${code ?? signal}); see artifacts/logs/${opts.log}`,
          ),
        );
      }
    });
    // TASK-0264: a child that exits without reading stdin (`sudo cp` in the
    // teardown's copyInstallLogs) closes the pipe first; the EPIPE on this
    // stream is not a failure of the command, whose exit code decides above.
    // Without a listener the error crashed the whole Playwright run.
    child.stdin?.on("error", (err: NodeJS.ErrnoException) => {
      if (err.code !== "EPIPE") reject(err);
    });
    child.stdin?.end(opts.stdin ?? "");
  });
}

/** Repeats `action` until it succeeds; the last of `attempts` failures is thrown. */
export async function withRetries<T>(
  attempts: number,
  delayMs: number,
  action: () => Promise<T>,
): Promise<T> {
  for (let attempt = 1; ; attempt++) {
    try {
      return await action();
    } catch (error) {
      if (attempt >= attempts) {
        throw error;
      }
      const reason = error instanceof Error ? error.message : String(error);
      console.warn(`attempt ${attempt} of ${attempts} failed, trying again: ${reason}`);
      await new Promise((done) => setTimeout(done, delayMs * attempt));
    }
  }
}

/** Runs a command and returns its stdout (for short, secret-free answers such as `docker compose port`). */
export function capture(
  command: string,
  args: readonly string[],
  opts: Omit<RunOptions, "stdin">,
): Promise<string> {
  const fd = openLog(opts.log);
  return new Promise((resolvePromise, reject) => {
    const child = spawn(command, args, {
      cwd: opts.cwd,
      env: opts.env ?? process.env,
      stdio: ["ignore", "pipe", fd],
      shell: false,
    });
    let out = "";
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk: string) => {
      out += chunk;
    });
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      reject(new Error(`${command} ${args[0] ?? ""} timed out after ${opts.timeoutMs} ms`));
    }, opts.timeoutMs);
    child.on("error", (err) => {
      clearTimeout(timer);
      reject(new Error(`${command} could not be started: ${err.message}`));
    });
    // Not "exit": output can still wait in the pipe then. "close" also comes
    // after "error".
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      closeSync(fd);
      if (code === 0) {
        resolvePromise(out);
      } else {
        reject(
          new Error(
            `${command} ${args[0] ?? ""} failed (exit ${code ?? signal}); see artifacts/logs/${opts.log}`,
          ),
        );
      }
    });
  });
}

export interface Service {
  child: ChildProcess;
  /** Resolves with the exit code (or signal name) once the process has exited. */
  exited: Promise<number | string>;
}

/** Starts a long-running process (panel, daemon) with its output in a log file. */
export function start(
  command: string,
  args: readonly string[],
  opts: Omit<RunOptions, "stdin" | "timeoutMs">,
): Service {
  const fd = openLog(opts.log);
  const child = spawn(command, args, {
    cwd: opts.cwd,
    env: opts.env ?? process.env,
    stdio: ["ignore", fd, fd],
    shell: false,
  });
  const exited = new Promise<number | string>((resolvePromise) => {
    child.on("exit", (code, signal) => {
      closeSync(fd);
      resolvePromise(code ?? signal ?? "unknown");
    });
    child.on("error", () => {
      resolvePromise("spawn-error");
    });
  });
  return { child, exited };
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

/** Stops a process by PID: SIGTERM, then SIGKILL after the grace period. */
export async function stopPid(pid: number, graceMs = 15_000): Promise<void> {
  if (!alive(pid)) {
    return;
  }
  process.kill(pid, "SIGTERM");
  const deadline = Date.now() + graceMs;
  while (alive(pid) && Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 100));
  }
  if (alive(pid)) {
    process.kill(pid, "SIGKILL");
  }
}
