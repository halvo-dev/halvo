// SPEC-0004 AC-53 (TASK-0034): the resource edit dialog on the admin server
// page — only changed parts are sent, 422/409 mapping, pending state with a
// spinner, failure message, restart-required badge and keyboard use.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AdminServer, Schemas, Server } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import { makeAdminServer, makeResourceNode, makeResourceServer } from "@/mocks/fixtures";
import { json, onGet, onPatch, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function admin(overrides: Partial<Server> = {}): AdminServer {
  return makeAdminServer({
    server: makeResourceServer(overrides),
    jvm: { mode: "auto", profile: null, extra_flags: [] },
  });
}

function serve(first: AdminServer, after?: AdminServer) {
  let calls = 0;
  server.use(
    onGet("/api/application/servers/{server_id}", () => {
      calls += 1;
      return json(calls === 1 || after === undefined ? first : after);
    }),
    // TASK-0435: the merged server page reads the server through the client API too.
    clientServerFor(() => (calls <= 1 || after === undefined ? first : after)),
    onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
  );
}

const ACCEPTED = { command_id: "cmd_01jd0000000000000000000009" };

/** Answers with 202 ResourceUpdateAccepted, or with the problem `answer` returns. */
function capture(answer?: () => ReturnType<typeof problem>) {
  const bodies: Schemas["ServerResourcesUpdate"][] = [];
  server.use(
    onPatch("/api/application/servers/{server_id}/resources", async ({ request }) => {
      bodies.push(await request.json());
      return answer === undefined ? json(ACCEPTED, 202) : answer();
    }),
  );
  return bodies;
}

async function openDialog(user: ReturnType<typeof renderApp>["user"]) {
  await user.click(await screen.findByRole("button", { name: "Edit resources" }));
  return screen.findByRole("dialog", { name: "Resources of Lobby" });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("resource edit dialog (SPEC-0004 AC-53)", () => {
  // AC: SPEC-0004 AC-53
  it("sends only the changed limits with expected_generation and shows the pending state", async () => {
    signIn();
    serve(
      admin(),
      admin({
        pending_resource_update: {
          command_id: "cmd_01jd0000000000000000000009",
          state: "pending",
          error_type: null,
          requested_at: "2026-11-23T10:00:00Z",
          finished_at: null,
        },
      }),
    );
    const bodies = capture();
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    expect(ram).toHaveValue(8192);
    await user.clear(ram);
    await user.type(ram, "12288");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));

    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      expected_generation: 3,
      limits: { memory_mib: 12_288, cpu_percent: 400, disk_mib: 20_480 },
      cpu: null,
      jvm: null,
      confirm_unlimited_cpu_contention: false,
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(await screen.findByText("Applying the new resources on the node…")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit resources" })).toBeDisabled();
    expect(screen.getByText(/A resource change is still open/)).toBeInTheDocument();
  });

  // AC: SPEC-0004 AC-53
  it("sends CPU mode and JVM changes as their own parts", async () => {
    signIn();
    serve(admin());
    const bodies = capture();
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const mode = within(dialog).getByLabelText("CPU mode");
    await waitFor(() =>
      expect(within(mode).getByRole("option", { name: "Dedicated cores" })).toBeEnabled(),
    );
    await user.selectOptions(mode, "dedicated");
    const cores = within(dialog).getByLabelText("Dedicated cores");
    await user.clear(cores);
    await user.type(cores, "2");
    await user.selectOptions(within(dialog).getByLabelText("JVM mode"), "off");
    await user.type(within(dialog).getByLabelText("Extra JVM flags"), "-Xmx4G");
    await user.click(
      within(dialog).getByLabelText(
        "I accept that servers with unlimited CPU and dedicated cores compete on this node",
      ),
    );
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({
      expected_generation: 3,
      limits: { memory_mib: 8192, cpu_percent: 200, disk_mib: 20_480 },
      cpu: { mode: "dedicated", dedicated_cores: 2 },
      jvm: { mode: "off", profile: null, extra_flags: ["-Xmx4G"] },
      confirm_unlimited_cpu_contention: true,
    });
  });

  // AC: SPEC-0004 AC-53
  it("says when nothing changed and sends nothing", async () => {
    signIn();
    serve(admin());
    const bodies = capture();
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(await within(dialog).findByText("Nothing was changed.")).toBeInTheDocument();
    expect(bodies).toHaveLength(0);
  });

  it.each([
    ["/limits/disk_mib", "Disk (MiB)"],
    ["/jvm/extra_flags/1", "Extra JVM flags"],
    ["/limits/unlimited/disk", "Unlimited disk"],
  ] as const)("maps the 422 pointer %s", async (pointer, label) => {
    signIn();
    serve(admin());
    capture(() =>
      problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const disk = within(dialog).getByLabelText("Disk (MiB)");
    await user.clear(disk);
    await user.type(disk, "30000");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    const field = within(dialog).getByLabelText(label);
    await waitFor(() => expect(field).toHaveAttribute("aria-invalid", "true"));
    await waitFor(() => expect(field).toHaveFocus());
  });

  it.each([
    ["server_busy", "Another resource change of this server is still open."],
    ["conflict", /The server was changed in the meantime/],
    ["node_offline", "The node is offline. Change the resources when it is back online."],
    ["not_implemented", "This is not available on this panel yet."],
    // Task: TASK-0745 AC-02
    ["feature_unavailable", /daemon is too old for these limits.*nothing was saved/],
  ] as const)("shows %s as a form error", async (code, text) => {
    signIn();
    serve(admin());
    capture(() => problem(code));
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "4096");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(await within(dialog).findByText(text)).toBeInTheDocument();
  });

  // Task: TASK-0745 AC-01
  it("takes up to 1 TiB of memory", async () => {
    signIn();
    serve(admin());
    const bodies = capture();
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "1048577");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(ram).toHaveAccessibleDescription("Enter a whole number from 128 to 1,048,576."),
    );
    expect(bodies).toHaveLength(0);
    await user.clear(ram);
    await user.type(ram, "1048576");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.limits?.memory_mib).toBe(1_048_576);
  });

  // AC: SPEC-0004 AC-53
  it("puts node_capacity_exceeded on RAM and disk_allocation_exceeded on disk", async () => {
    signIn();
    serve(admin());
    let code: "node_capacity_exceeded" | "disk_allocation_exceeded" = "node_capacity_exceeded";
    capture(() => problem(code));
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    const ram = within(dialog).getByLabelText("RAM (container, MiB)");
    await user.clear(ram);
    await user.type(ram, "60000");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(ram).toHaveAccessibleDescription(
        "The node does not have enough memory left to allocate.",
      ),
    );
    code = "disk_allocation_exceeded";
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(within(dialog).getByLabelText("Disk (MiB)")).toHaveAccessibleDescription(
        "The node does not have enough disk space left to allocate.",
      ),
    );
  });

  // AC: SPEC-0004 AC-53
  it("locks the limits of an unlimited server without admin.servers.unlimited and hides the flags", async () => {
    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((user, permission, target) =>
      permission === "admin.servers.unlimited" ? false : real(user, permission, target),
    );
    signIn();
    serve(
      admin({
        limits: {
          memory_mib: 8192,
          cpu_percent: 400,
          disk_mib: 20_480,
          unlimited: { disk: true, cpu: false },
        },
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const dialog = await openDialog(user);
    expect(within(dialog).queryByLabelText("Unlimited disk")).not.toBeInTheDocument();
    expect(within(dialog).getByLabelText("RAM (container, MiB)")).toBeDisabled();
    expect(dialog).toHaveTextContent(/Changing its limits, CPU mode or cores needs the permission/);
    // m1: CPU mode and cores are locked too, so no cpu part without limits is sent.
    expect(within(dialog).getByLabelText("CPU mode")).toBeDisabled();
  });

  // AC: SPEC-0004 AC-53
  it("shows a failed update, restart required and the JVM settings on the admin page", async () => {
    signIn();
    serve(
      admin({
        restart_required: true,
        restart_required_fields: ["cpuset"],
        pending_resource_update: {
          command_id: "cmd_01jd0000000000000000000009",
          state: "failed",
          error_type: "urn:halvo:problem:resource_update_timeout",
          requested_at: "2026-11-23T09:58:00Z",
          finished_at: "2026-11-23T09:59:00Z",
        },
      }),
    );
    renderApp(`/servers/${SERVER_ID}/startup`);
    const region = await screen.findByRole("region", { name: "Resources and limits" });
    expect(region).toHaveTextContent("The last resource change failed");
    expect(region).toHaveTextContent(
      "Changing the resources took too long; the changes were rolled back.",
    );
    expect(screen.getAllByText("Restart required: CPU cores").length).toBeGreaterThan(0);
    expect(region).toHaveTextContent("Automatic");
    expect(within(region).getByRole("button", { name: "Edit resources" })).toBeEnabled();
  });

  // Task: TASK-0748 AC-03
  it.each([
    ["cpu_cores_unavailable", "Not enough free CPU cores on the node"],
    ["disk_allocation_exceeded", "The node does not have enough disk space left to allocate."],
  ])(
    "shows an admin a late change that does not fit and lets them change it: %s",
    async (code, reason) => {
      signIn();
      serve(
        admin({
          pending_resource_update: {
            command_id: "cmd_01jd0000000000000000000009",
            state: "drift",
            error_type: `urn:halvo:problem:${code}`,
            requested_at: "2026-11-23T09:58:00Z",
            finished_at: "2026-11-23T10:58:00Z",
          },
        }),
      );
      renderApp(`/servers/${SERVER_ID}/startup`);
      const region = await screen.findByRole("region", { name: "Resources and limits" });
      expect(region).toHaveTextContent("The last resource change does not fit on the node");
      expect(region).toHaveTextContent(reason);
      expect(within(region).getByRole("button", { name: "Edit resources" })).toBeEnabled();
    },
  );

  // AC: SPEC-0004 AC-37
  // AC: SPEC-0004 AC-53
  it("is keyboard operable: focus order, Escape closes and focus returns (AC-37 W)", async () => {
    signIn();
    serve(admin());
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const trigger = await screen.findByRole("button", { name: "Edit resources" });
    trigger.focus();
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog", { name: "Resources of Lobby" });
    const mode = within(dialog).getByLabelText("CPU mode");
    mode.focus();
    await user.tab();
    expect(within(dialog).getByLabelText("RAM (container, MiB)")).toHaveFocus();
    await user.tab();
    expect(within(dialog).getByLabelText("CPU (%)")).toHaveFocus();
    await user.tab();
    expect(within(dialog).getByLabelText("Disk (MiB)")).toHaveFocus();
    await user.tab();
    expect(within(dialog).getByLabelText("Unlimited disk")).toHaveFocus();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(trigger).toHaveFocus());
  });
});
