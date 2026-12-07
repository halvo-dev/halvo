// The full CI matrices of the TASK-0349 planner (tools/release/ci-plan.sh).
// Non-draft runs use the first assignment of each variable; drafts narrow it.
// Wiring tests check these full matrices and that the job reads them from
// the planner, never a copy of the matrix in ci.yml (TASK-0350).

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { REPO_ROOT } from "./run-state.ts";

const PLAN = "tools/release/ci-plan.sh";

/** The full (non-draft) value of one planner output, parsed as JSON. */
export function fullPlan(name: string, root: string = REPO_ROOT): unknown {
  const text = readFileSync(join(root, PLAN), "utf8");
  const m = new RegExp(`^${name}='([^']*)'$`, "m").exec(text);
  assert.ok(m?.[1] !== undefined, `${PLAN} assigns ${name}`);
  return JSON.parse(m[1]) as unknown;
}
