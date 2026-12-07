// Unit tests of the harness's child processes (harness/proc.ts; node --test, no stack).

import assert from "node:assert/strict";
import { it } from "node:test";
import { run } from "./proc.ts";

// TASK-0264: in the halvo-root dry run the teardown's `sudo cp` exited before
// reading stdin; the unhandled EPIPE crashed Playwright after every test had
// passed. The exit code decides, the closed pipe does not.
it("ignores EPIPE from a child that exits without reading stdin", async () => {
  const input = "x".repeat(4 * 1024 * 1024);
  for (let i = 0; i < 5; i++) {
    await run("true", [], { log: "proc-test.log", timeoutMs: 10_000, stdin: input });
  }
  await assert.rejects(
    run("false", [], { log: "proc-test.log", timeoutMs: 10_000, stdin: input }),
    /false {2}failed \(exit 1\)/,
  );
});
