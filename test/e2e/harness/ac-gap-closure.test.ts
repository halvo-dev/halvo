// Empty-list guard after the fresh-VM D24 acceptance was wired (TASK-0214).
// The byte-hash pins of the three archived criteria were removed by TASK-0350.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { it } from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../../../", import.meta.url));
const read = (path: string) => readFileSync(join(root, path), "utf8");

function checkExceptions(text: string): void {
  const lines = text.split(/\r?\n/).filter((line) => line.trim() && !line.startsWith("#"));
  assert.deepEqual(lines, ["static: []", "results: []"]);
}

// SPEC-0015 D35 (TASK-0350): the live `go run ./tools/accheck` run here
// repeated `task lint`'s static accheck in every E2E job; it is gone, and
// this test keeps the exception-list rule.
// AC: SPEC-0015 AC-02
it("keeps both AC exception lists empty", () => {
  checkExceptions(read("test/ac-gaps.yaml"));
});

it("rejects static, duplicated, missing-list or results-mode exceptions", () => {
  const current = read("test/ac-gaps.yaml");
  for (const changed of [
    current.replace("static: []", "static:\n  - SPEC-0012 AC-09"),
    current.replace("static: []\n", ""),
    current.replace("static: []", "static:\n  - SPEC-0012 AC-09\n  - SPEC-0012 AC-09"),
    current.replace("results: []", "results:\n  - SPEC-0012 AC-09"),
  ]) {
    assert.throws(() => checkExceptions(changed), assert.AssertionError);
  }
});
