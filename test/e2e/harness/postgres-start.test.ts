// startPostgres with a fake docker (node --test, no stack).

import assert from "node:assert/strict";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { it } from "node:test";
import { startPostgres } from "./docker.ts";

/** Runs startPostgres against a docker that fails the first `failures` calls of `failing`. */
async function start(failing: "pull" | "up", failures: number) {
  const dir = mkdtempSync(join(tmpdir(), "halvo-fake-docker-"));
  const calls = join(dir, "calls");
  writeFileSync(calls, "");
  // compose --project-name P --file F <command>
  writeFileSync(
    join(dir, "docker"),
    `#!/bin/sh
echo "$6" >> "${calls}"
if [ "$6" = ${failing} ] && [ "$(grep -c "^${failing}$" "${calls}")" -le ${failures} ]; then exit 1; fi
if [ "$6" = port ]; then echo 127.0.0.1:15432; fi
`,
  );
  chmodSync(join(dir, "docker"), 0o755);
  const path = process.env["PATH"];
  process.env["PATH"] = `${dir}:${path}`;
  try {
    const outcome = await startPostgres("fake", "unused", 1).catch((error: Error) => error);
    return { outcome, calls: readFileSync(calls, "utf8").trim().split("\n") };
  } finally {
    process.env["PATH"] = path;
    rmSync(dir, { recursive: true });
  }
}

it("repeats a failed image download, at most three times", async () => {
  assert.deepEqual(await start("pull", 2), {
    outcome: "127.0.0.1:15432",
    calls: ["pull", "pull", "pull", "up", "port"],
  });
  const failed = await start("pull", 3);
  assert.match(String(failed.outcome), /docker compose failed \(exit 1\)/);
  assert.deepEqual(failed.calls, ["pull", "pull", "pull"]);
});

it("does not repeat a container that fails to start", async () => {
  const failed = await start("up", 1);
  assert.match(String(failed.outcome), /docker compose failed \(exit 1\)/);
  assert.deepEqual(failed.calls, ["pull", "up"]);
});
