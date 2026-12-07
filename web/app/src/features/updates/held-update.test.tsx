// TASK-0329: a panel run held after a failed stability watch (TASK-0317) has
// its own state "Update held: needs your decision" in a warning tone with the
// two commands, instead of "Rollback failed". A real rollback failure keeps
// its state.

import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import {
  HELD_KEEP_COMMAND,
  HELD_RESTORE_COMMAND,
  heldRun,
  isRunHeld,
  rollbackFailedRun,
  runBadge,
  stepProgress,
} from "@/features/updates/update-model";
import { json, onGet } from "@/mocks/http";
import { makeUpdateOverview, makeUpdateRun } from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

/** As the helper's hold writes it: rollback_failed at check, never at rollback. */
const HELD = makeUpdateRun({
  id: "upd_01jd0000000000000000000005",
  state: "rollback_failed",
  step: "check",
  failed_step: "check",
  error_code: "internal",
  detail:
    "watch failed\nnot rolled back: this update changed the database schema; 1.1.0 stays installed",
});

/** A rollback that ran and failed reaches step rollback first. */
const ROLLBACK_FAILED = makeUpdateRun({
  id: "upd_01jd0000000000000000000004",
  state: "rollback_failed",
  step: "rollback",
  failed_step: "migrate",
  error_code: "internal",
  detail: "pg_restore: error",
});

describe("held update model", () => {
  // Task: TASK-0329 AC-01
  it("recognises a held run only at check of a panel run", () => {
    expect(isRunHeld(HELD)).toBe(true);
    // Interrupted in check and recovered: failed_step may be unset.
    expect(isRunHeld({ ...HELD, failed_step: null })).toBe(true);
    // A failed watch whose rollback then failed went through step rollback.
    expect(isRunHeld({ ...HELD, step: "rollback" })).toBe(false);
    expect(isRunHeld(ROLLBACK_FAILED)).toBe(false);
    expect(isRunHeld({ ...HELD, state: "rolled_back" })).toBe(false);
    expect(isRunHeld({ ...HELD, target: "node" })).toBe(false);
  });

  // Task: TASK-0329 AC-01
  // Task: TASK-0329 AC-02
  it("labels a held run as a decision in a warning tone and keeps a real rollback failure", () => {
    const held = runBadge(HELD);
    expect(held.key).toBe("held");
    expect(held.tone).toBe("warn");
    expect(held.label.message).toBe("Update held: needs your decision");
    const failed = runBadge(ROLLBACK_FAILED);
    expect(failed.key).toBe("rollback_failed");
    expect(failed.tone).toBe("bad");
  });

  // Task: TASK-0329 AC-02
  it("lists no rollback step for a held run and marks the watch as failed", () => {
    const steps = stepProgress(HELD);
    expect(steps.some((row) => row.step === "rollback")).toBe(false);
    expect(steps.find((row) => row.step === "check")?.progress).toBe("failed");
    expect(steps.find((row) => row.step === "maintenance_off")?.progress).toBe("done");
    expect(stepProgress(ROLLBACK_FAILED).at(-1)).toEqual({ step: "rollback", progress: "failed" });
  });

  // Task: TASK-0329 AC-02
  it("keeps held runs out of the failed-rollback notice", () => {
    const heldOnly = makeUpdateOverview({ runs: [HELD] });
    expect(heldRun(heldOnly)).toBe(HELD);
    expect(rollbackFailedRun(heldOnly)).toBeUndefined();
    const both = makeUpdateOverview({ runs: [HELD, ROLLBACK_FAILED] });
    expect(rollbackFailedRun(both)).toBe(ROLLBACK_FAILED);
  });
});

describe("held update UI", () => {
  // Task: TASK-0329 AC-01
  // Task: TASK-0329 AC-02
  it("shows the run as held with both commands and the guide, not as a failed rollback", async () => {
    signIn();
    network.use(onGet("/api/application/updates/runs/{run_id}", () => json(HELD)));
    const { container } = renderApp(`/admin/updates/runs/${HELD.id}`);
    const outcome = await screen.findByText("Update held: needs your decision", {
      selector: "[data-slot=callout-title]",
    });
    expect(outcome).toBeVisible();
    expect(screen.queryByText("The update and its rollback failed.")).toBeNull();
    expect(container.querySelector("[data-run-state]")).toHaveAttribute("data-run-state", "held");
    const callout = container.querySelector("[data-outcome=held]");
    expect(callout).not.toBeNull();
    expect(callout?.className).toContain("bg-warning-soft");
    expect(callout?.className).not.toContain("danger");
    const keep = container.querySelector("[data-held-command=keep] code");
    const restore = container.querySelector("[data-held-command=restore] code");
    expect(keep?.textContent).toBe(HELD_KEEP_COMMAND);
    expect(restore?.textContent).toBe(HELD_RESTORE_COMMAND);
    expect(
      screen.getByRole("button", { name: "Copy the command to keep version 1.1.0" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Copy the command to go back to version 1.0.0" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: /Held updates in the operator guide/ }),
    ).toHaveAttribute("href", expect.stringContaining("docs/operator/updates.md#"));
    expect(container.querySelector('[data-step="rollback"]')).toBeNull();
  });

  // Task: TASK-0329 AC-02
  it("keeps the failed-rollback state for a real rollback failure", async () => {
    signIn();
    network.use(onGet("/api/application/updates/runs/{run_id}", () => json(ROLLBACK_FAILED)));
    const { container } = renderApp(`/admin/updates/runs/${ROLLBACK_FAILED.id}`);
    expect(await screen.findByText("The update and its rollback failed.")).toBeVisible();
    expect(container.querySelector("[data-outcome=held]")).toBeNull();
    expect(container.querySelector("[data-run-state]")).toHaveAttribute(
      "data-run-state",
      "rollback_failed",
    );
  });

  // Task: TASK-0329 AC-01
  it("shows the held notice on the update page and a warning banner elsewhere", async () => {
    signIn();
    const overview = makeUpdateOverview({ maintenance: true, runs: [HELD] });
    network.use(
      onGet("/api/application/updates", () => json(overview)),
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
    );
    const page = renderApp("/admin/updates");
    const notice = await waitForNotice(page.container);
    expect(within(notice).getByRole("link", { name: "Open the update run" })).toHaveAttribute(
      "href",
      `/admin/updates/runs/${HELD.id}`,
    );
    expect(page.container.querySelector("[data-notice=rollback-failed]")).toBeNull();
    page.unmount();

    renderApp("/admin/eggs");
    const banner = await screen.findByRole("complementary", { name: "Update notice" });
    expect(banner).toHaveAttribute("data-banner", "update-held");
    expect(
      within(banner).getByText(
        "An update is held and needs your decision. Maintenance mode is on.",
      ),
    ).toBeVisible();
  });
});

async function waitForNotice(container: HTMLElement): Promise<HTMLElement> {
  await screen.findByText("Show the two ways out");
  const notice = container.querySelector<HTMLElement>("[data-notice=update-held]");
  if (notice === null) throw new Error("held notice missing");
  return notice;
}
