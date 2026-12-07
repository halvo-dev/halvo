// TASK-0443 (review S1): the palette offers exactly the power actions the
// server page's PowerControls offers as enabled buttons, for every state,
// block and permission set.
import type { Permission } from "@halvo/permissions";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { powerActionsFor } from "@/components/command-palette/palette-model";
import { PowerControls } from "@/features/servers/power-controls";
import type { Server } from "@/lib/api";
import { makeServer, makeUser, OWNER_PERMISSIONS } from "@/mocks/fixtures";
import { signIn } from "@/test/app";
import { renderWithProviders } from "@/test/render";

const STATES: Partial<Server>[] = [
  { runtime_state: "running" },
  { runtime_state: "starting" },
  { runtime_state: "stopping" },
  { runtime_state: "offline" },
  { runtime_state: "unknown" },
  { runtime_state: "offline", install_state: "running" },
  { runtime_state: "offline", install_state: "failed" },
  { runtime_state: "running", restore_state: "running" },
  { runtime_state: "running", node_online: false },
  { runtime_state: "offline", provisioning: "pending" },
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

describe("palette power actions = PowerControls' enabled buttons", () => {
  for (const permissions of PERMISSION_SETS) {
    it.each(STATES)(`${permissions.name}: %o`, async (overrides) => {
      const user = signIn(makeUser({ root_admin: false }));
      const subject = makeServer({ ...overrides, effective_permissions: [...permissions.keys] });
      const { container } = renderWithProviders(<PowerControls server={subject} />);
      // Until the session loads nobody may do anything; every set here holds a power key.
      await waitFor(() => expect(screen.queryByText(/do not have permission/)).toBeNull());
      expect(container.querySelector("[data-power-toggle]")).not.toBeNull();
      const enabled = (["start", "restart", "stop"] as const).filter((action) => {
        const button = within(container).queryByRole("button", { name: LABEL[action] });
        return button !== null && !button.hasAttribute("disabled");
      });
      // Task: TASK-0443 AC-01
      expect(powerActionsFor(user, subject)).toEqual(enabled);
    });
  }
});
