// TASK-0443 (review S1): the palette offers exactly the power actions the
// server page's PowerControls offers as enabled buttons and menu items, for every state,
// block and permission set.
import type { Permission } from "@halvo/permissions";
import { createRootRoute, createRouter, RouterContextProvider } from "@tanstack/react-router";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { powerActionsFor } from "@/components/command-palette/palette-model";
import { PowerControls } from "@/features/servers/power-controls";
import type { Server } from "@/lib/api";
import { makeLastCommand, makeServer, makeUser, OWNER_PERMISSIONS } from "@/mocks/fixtures";
import { signIn } from "@/test/app";
import { renderWithProviders } from "@/test/render";

/** Offline after a crash that the node decided to restart. */
const CRASHED: Partial<Server> = {
  runtime_state: "offline",
  last_crash: { at: "2026-11-27T08:15:00Z", exit_code: 1, oom: false, decision: "restarted" },
  last_exit: { reason: "exited", exit_code: 1, occurred_at: "2026-11-27T08:15:00Z" },
};
const STOPPED_SINCE: Partial<Server> = {
  ...CRASHED,
  last_command: makeLastCommand({ action: "stop", status: "succeeded" }),
};

const STATES: Partial<Server>[] = [
  { runtime_state: "running" },
  { runtime_state: "starting" },
  { runtime_state: "starting", last_command: makeLastCommand({ status: "accepted" }) },
  { runtime_state: "stopping" },
  { runtime_state: "offline" },
  { runtime_state: "unknown" },
  { runtime_state: "offline", install_state: "running" },
  { runtime_state: "offline", install_state: "failed" },
  { runtime_state: "running", restore_state: "running" },
  { runtime_state: "running", node_online: false },
  { runtime_state: "offline", provisioning: "pending" },
  CRASHED,
  STOPPED_SINCE,
];

const PERMISSION_SETS: { name: string; keys: readonly Permission[] }[] = [
  { name: "owner", keys: OWNER_PERMISSIONS },
  {
    name: "start only",
    keys: ["server.details.read", "server.power.start"],
  },
  {
    name: "stop and restart",
    keys: ["server.details.read", "server.power.stop", "server.power.restart"],
  },
];

const LABEL = { start: "Start", stop: "Stop", restart: "Restart" } as const;

/** The menu holds links. */
const router = createRouter({ routeTree: createRootRoute() });

describe("palette power actions = PowerControls' enabled buttons", () => {
  for (const permissions of PERMISSION_SETS) {
    it.each(STATES)(`${permissions.name}: %o`, async (overrides) => {
      const user = signIn(makeUser({ root_admin: false }));
      const subject = makeServer({ ...overrides, effective_permissions: [...permissions.keys] });
      const { container } = renderWithProviders(
        <RouterContextProvider router={router}>
          <PowerControls server={subject} overview />
        </RouterContextProvider>,
      );
      // Until the session loads nobody may do anything, and the overview says so;
      // every set here holds a power key.
      await waitFor(() => expect(screen.queryByText(/do not have permission/)).toBeNull());
      expect(container.querySelector("[data-power-toggle]")).not.toBeNull();
      // While a server is offline, Restart is in the menu beside Start.
      const menu = within(container).queryByRole("button", { name: "More server actions" });
      const available = (element: HTMLElement | null) =>
        element !== null &&
        !element.hasAttribute("disabled") &&
        element.getAttribute("aria-disabled") !== "true";
      const inRow = (["start", "restart", "stop"] as const).filter((action) =>
        available(within(container).queryByRole("button", { name: LABEL[action] })),
      );
      if (menu !== null) {
        await userEvent.click(menu);
        await screen.findByRole("menu");
      }
      const restartInMenu = available(screen.queryByRole("menuitem", { name: LABEL.restart }));
      const enabled = (["start", "restart", "stop"] as const).filter(
        (action) => inRow.includes(action) || (action === "restart" && restartInMenu),
      );
      // Task: TASK-0443 AC-01
      expect(powerActionsFor(user, subject)).toEqual(enabled);
    });
  }
});

// Task: TASK-0643 AC-01
describe("Stop in the palette while a server may restart by itself", () => {
  const offered = (overrides: Partial<Server>, permissions: readonly Permission[]) =>
    powerActionsFor(
      makeUser({ root_admin: false }),
      makeServer({ ...overrides, effective_permissions: [...permissions] }),
    );

  it("is offered after a crash until a stop has succeeded", () => {
    expect(offered(CRASHED, OWNER_PERMISSIONS)).toEqual(["start", "restart", "stop"]);
    expect(offered(STOPPED_SINCE, OWNER_PERMISSIONS)).toEqual(["start", "restart"]);
  });

  it("needs server.power.stop", () => {
    expect(offered(CRASHED, ["server.power.start"])).toEqual(["start"]);
  });
});
