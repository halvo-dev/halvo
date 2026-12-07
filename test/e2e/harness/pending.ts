// Pending E2E steps (SPEC-0004 D71, SPEC-0005 D38).
//
// An integration task (TASK-0036 for SPEC-0004, TASK-0046 for SPEC-0005)
// starts after its contracts and completes after the implementation tasks.
// Its flows are written against the frozen contracts now; a step that needs
// code of a task that is not merged yet is marked pending with that task and
// the reason, through Playwright's fixme (reported as skipped, never as
// passed). Nothing else is ever skipped.
//
// When a task merges, its entries are removed from WAITS_FOR and from the
// specs. HALVO_E2E_RUN_PENDING=1 runs the pending steps anyway, to try them
// against a branch before that.

import { test } from "@playwright/test";

export const RUN_PENDING_ENV = "HALVO_E2E_RUN_PENDING";

/**
 * What each unmerged owner provides for its pending steps. All SPEC-0004 to
 * SPEC-0010 owners have merged (SPEC-0010: TASK-0092, TASK-0093 and TASK-0179
 * last, TASK-0096 round 2); their flows remain unconditional. No step is
 * pending; a later integration task adds its unmerged owners here.
 */
export const WAITS_FOR = {} as const satisfies Record<string, string>;

export type PendingTask = keyof typeof WAITS_FOR;

/** The fixme description of a pending step: the tasks it waits for and why. */
export function pendingReason(tasks: readonly PendingTask[], what: string): string {
  if (tasks.length === 0) {
    throw new Error("a pending step names at least one task");
  }
  const needs = tasks.map((t) => `${t} (${WAITS_FOR[t]})`).join("; ");
  return `pending on ${tasks.join(", ")}: ${what}. Needs ${needs}`;
}

export function runPending(env: NodeJS.ProcessEnv = process.env): boolean {
  return env[RUN_PENDING_ENV] === "1";
}

/**
 * Marks the current test pending until `tasks` are merged (call it first in
 * the test body). With HALVO_E2E_RUN_PENDING=1 the test runs.
 */
export function pendingUntil(tasks: readonly PendingTask[], what: string): void {
  test.fixme(!runPending(), pendingReason(tasks, what));
}
