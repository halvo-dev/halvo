// Docker side of the harness: the PostgreSQL service from deploy/dev and
// cleanup of the containers the daemon created during the run.

import { usernsRemapFrom } from "./datafs.ts";
import { capture, run, withRetries } from "./proc.ts";
import { COMPOSE_FILE, REPO_ROOT } from "./run-state.ts";

export const POSTGRES_PASSWORD_ENV = "HALVO_DEV_POSTGRES_PASSWORD";

function composeArgs(project: string, ...rest: string[]): string[] {
  return ["compose", "--project-name", project, "--file", COMPOSE_FILE, ...rest];
}

/** Starts PostgreSQL and returns its loopback address (`127.0.0.1:<port>`). */
export async function startPostgres(
  project: string,
  password: string,
  retryDelayMs = 5_000,
): Promise<string> {
  // The password reaches compose only through its environment.
  const env = { ...process.env, [POSTGRES_PASSWORD_ENV]: password };
  // Only the download is repeated: Docker Hub answers 502 now and then. A
  // container that does not start must fail the run at once.
  await withRetries(3, retryDelayMs, () =>
    run("docker", composeArgs(project, "pull", "--policy", "missing", "postgres"), {
      cwd: REPO_ROOT,
      env,
      log: "compose.log",
      timeoutMs: 180_000,
    }),
  );
  await run(
    "docker",
    composeArgs(project, "up", "--detach", "--wait", "--wait-timeout", "120", "postgres"),
    {
      cwd: REPO_ROOT,
      env,
      log: "compose.log",
      timeoutMs: 180_000,
    },
  );
  const out = await capture("docker", composeArgs(project, "port", "postgres", "5432"), {
    cwd: REPO_ROOT,
    env,
    log: "compose.log",
    timeoutMs: 30_000,
  });
  const address = out.trim();
  if (!/^127\.0\.0\.1:\d+$/.test(address)) {
    throw new Error(`PostgreSQL is not published on loopback only: ${address}`);
  }
  return address;
}

export async function stopPostgres(project: string): Promise<void> {
  await run(
    "docker",
    composeArgs(project, "down", "--volumes", "--remove-orphans", "--timeout", "10"),
    {
      cwd: REPO_ROOT,
      // compose requires the variable to be set even for `down`; the value is irrelevant here.
      env: { ...process.env, [POSTGRES_PASSWORD_ENV]: "teardown-placeholder" },
      log: "compose.log",
      timeoutMs: 120_000,
    },
  );
}

/**
 * Removes every container labelled `halvo.server_id` that was created since
 * the run started (the daemon keeps them running on shutdown by design).
 * Older containers on a developer machine are left alone.
 */
export async function removeServerContainers(since: Date): Promise<number> {
  const ids = (
    await capture(
      "docker",
      ["ps", "--all", "--quiet", "--no-trunc", "--filter", "label=halvo.server_id"],
      {
        log: "docker-cleanup.log",
        timeoutMs: 30_000,
      },
    )
  )
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "");
  if (ids.length === 0) {
    return 0;
  }
  const created = await capture("docker", ["inspect", "--format", "{{.Id}} {{.Created}}", ...ids], {
    log: "docker-cleanup.log",
    timeoutMs: 30_000,
  });
  const ours = created
    .split("\n")
    .map((line) => line.trim().split(" "))
    .filter(
      ([id, at]) =>
        id !== undefined && at !== undefined && new Date(at).getTime() >= since.getTime() - 1_000,
    )
    .map(([id]) => id as string);
  if (ours.length > 0) {
    await run("docker", ["rm", "--force", "--volumes", ...ours], {
      log: "docker-cleanup.log",
      timeoutMs: 60_000,
    });
  }
  return ours.length;
}

/** Whether the Docker engine runs with userns-remap (ADR-0028; SPEC-0004 D3). */
export async function dockerUsernsRemap(): Promise<boolean> {
  const out = await capture("docker", ["info", "--format", "{{json .SecurityOptions}}"], {
    log: "node-check.log",
    timeoutMs: 30_000,
  });
  const options: unknown = JSON.parse(out.trim());
  if (!Array.isArray(options) || !options.every((o) => typeof o === "string")) {
    throw new Error(`unexpected docker info security options: ${out.trim()}`);
  }
  return usernsRemapFrom(options);
}
