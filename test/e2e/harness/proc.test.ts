// Unit tests of the harness's child processes (harness/proc.ts; node --test, no stack).

import assert from "node:assert/strict";
import { it } from "node:test";
import { capture, run } from "./proc.ts";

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

// Node can report the exit of a child before it has read the child's output:
// on Linux one signal collects every child that has ended, also one whose last
// lines still wait in the pipe. Here the second line always comes after that,
// because the child is gone for `kill -0` only once Node has collected it.
it("returns the whole output of a child, also what is read after its exit", async () => {
  const script = "(while kill -0 $$ 2>/dev/null; do :; done; echo late) & echo early";
  const out = await capture("sh", ["-c", script], { log: "proc-test.log", timeoutMs: 10_000 });
  assert.equal(out, "early\nlate\n");
});

it("rejects a command that cannot be started", async () => {
  await assert.rejects(
    capture("halvo-no-such-command", [], { log: "proc-test.log", timeoutMs: 10_000 }),
    /halvo-no-such-command could not be started/,
  );
});
