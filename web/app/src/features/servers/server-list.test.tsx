import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ServerActivityEvent } from "@/features/activity/activity-model";
import type { Server } from "@/lib/api";
import { clearMaintenance } from "@/lib/maintenance";
import {
  FIXED_NOW,
  makeLastCommand,
  makeResourceServer,
  makeServer,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";
import { pagedNodes } from "@/test/nodes";

describe("/servers (AC-46)", () => {
  // AC: SPEC-0001 AC-46
  it("shows the empty state, with the create link for admins", async () => {
    signIn();
    server.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/servers");
    expect(await screen.findByRole("heading", { name: "No servers yet" })).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: /Create (a )?server/ }).length).toBeGreaterThan(0);
  });

  // AC: SPEC-0001 AC-46
  it("hides the create actions from normal users (they are still checked by the panel)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    server.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/servers");
    await screen.findByRole("heading", { name: "No servers yet" });
    expect(screen.queryByRole("link", { name: /Create/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Nodes" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0001 AC-46
  it("shows a busy skeleton with an announced loading status", async () => {
    signIn();
    server.use(onGet("/api/client/servers", () => new Promise<never>(() => {})));
    const { container } = renderApp("/servers");
    expect(await screen.findByText("Loading servers…")).toHaveAttribute("role", "status");
    expect(container.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(screen.queryByRole("heading", { name: "No servers yet" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0001 AC-46
  it("shows the error state and recovers with retry", async () => {
    signIn();
    let fail = true;
    server.use(
      onGet("/api/client/servers", () =>
        fail ? problem("internal") : json({ data: [makeServer()], next_cursor: null }),
      ),
    );
    const { user } = renderApp("/servers");

    expect(await screen.findByRole("alert")).toHaveTextContent("Servers could not be loaded");
    fail = false;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
  });

  // TASK-0298 (§3.5): under the maintenance notice the list does not blame the connection.
  it("says the list comes back after the update during maintenance", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => problem("maintenance", { retryAfterSeconds: 300 })),
    );
    const { container } = renderApp("/servers");
    expect(await screen.findByText("The server list is back after the update")).toBeVisible();
    expect(container.querySelector("[data-notice=maintenance]")).not.toBeNull();
    expect(screen.queryByText(/Check your connection/)).not.toBeInTheDocument();
    clearMaintenance();
  });

  // AC: SPEC-0001 AC-46
  it("shows the filled list with states and pages with the opaque cursor", async () => {
    signIn();
    const cursors: (string | null)[] = [];
    server.use(
      onGet("/api/client/servers", ({ request }) => {
        const url = new URL(request.url);
        cursors.push(url.searchParams.get("cursor"));
        expect(url.searchParams.get("limit")).toBe("25");
        return url.searchParams.get("cursor") === null
          ? json({
              data: [
                makeServer({ runtime_state: "running" }),
                makeServer({
                  id: "srv_01jd0000000000000000000002",
                  name: "Survival",
                  provisioning: "pending",
                }),
              ],
              next_cursor: "opaque-cursor-1",
            })
          : json({
              data: [makeServer({ id: "srv_01jd0000000000000000000003", name: "Creative" })],
              next_cursor: null,
            });
      }),
    );
    const { user } = renderApp("/servers");

    const lobby = (await screen.findByRole("link", { name: "Lobby" })).closest("tr");
    expect(lobby).not.toBeNull();
    // The state shows in its column.
    expect(within(lobby as HTMLElement).getAllByText("Running").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Setting up").length).toBeGreaterThan(0);

    await user.click(screen.getByRole("button", { name: "Load more servers" }));
    expect(await screen.findByRole("link", { name: "Creative" })).toBeInTheDocument();
    expect(cursors).toEqual([null, "opaque-cursor-1"]);
    expect(screen.queryByRole("button", { name: "Load more servers" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0001 AC-46
  it("renders the German empty state", async () => {
    signIn();
    server.use(onGet("/api/client/servers", () => json({ data: [], next_cursor: null })));
    renderApp("/servers", { locale: "de" });
    expect(await screen.findByRole("heading", { name: "Noch keine Server" })).toBeInTheDocument();
  });
});

describe("/servers one layout (TASK-0278, TASK-0432)", () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["Date"] });
    vi.setSystemTime(new Date(FIXED_NOW));
    window.localStorage.clear();
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  const lobby = makeResourceServer({
    primary_allocation: { id: "alloc_1", ip: "203.0.113.5", port: 25565, alias: null },
  });
  const survival = makeServer({ id: "srv_01jd0000000000000000000002", name: "Survival" });

  function rowOf(name: string): HTMLElement {
    const row = screen.getByRole("link", { name }).closest("tr");
    expect(row).not.toBeNull();
    return row as HTMLElement;
  }

  // Alpenglow: the server first (with its address), then the state and the
  // values; "Usage" is the one value of a narrow table.
  const HEADS = ["Server", "Status", "Node", "CPU", "Memory", "Disk", "Uptime", "Usage", "Actions"];

  function heads(container: HTMLElement): string[] {
    return [...container.querySelectorAll("thead th")].map((head) => head.textContent ?? "");
  }

  // Task: TASK-0432 AC-01
  // Task: TASK-0278 AC-01, AC-02, AC-03
  it("shows few servers as roomy rows of the one server table", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby, survival], next_cursor: null })),
    );
    const { container } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    expect(container.querySelector("[data-server-card]")).toBeNull();
    expect(screen.getByRole("table", { name: "Servers" })).toHaveAttribute(
      "data-server-table",
      "roomy",
    );
    expect(heads(container)).toEqual(HEADS);
    const row = within(rowOf("Lobby"));
    expect(row.getAllByText("203.0.113.5:25565").length).toBeGreaterThan(0);
    expect(
      row.getAllByRole("button", { name: "Copy the address of Lobby: 203.0.113.5:25565" }).length,
    ).toBeGreaterThan(0);
    expect(row.getByText("29 min")).toHaveAttribute("datetime", "2026-11-23T09:31:00Z");
    expect(row.getByText("/ 400%")).toBeInTheDocument();
    expect(row.getAllByText("/ 8 GiB").length).toBeGreaterThan(0);
    expect(row.getByText("/ 20 GiB")).toBeInTheDocument();
    expect(container.querySelector('tr [data-slot="server-thumb"]')).not.toBeNull();
  });

  it("keeps the uptime in the facts line for tables that hide its column", async () => {
    signIn();
    const stopped = makeServer({
      id: "srv_01jd0000000000000000000003",
      name: "Lab",
      runtime_state: "offline",
    });
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby, stopped], next_cursor: null })),
    );
    renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const fact = within(rowOf("Lobby")).getByText("Running for 29 min");
    expect(fact).toHaveAttribute("datetime", "2026-11-23T09:31:00Z");
    // Never beside the column (@container queries: checked in the browser, e2e).
    expect(fact.closest("[data-row-uptime]")).toHaveClass("@min-[76rem]/servers:hidden");
    expect(rowOf("Lab").querySelector("[data-row-uptime]")).toBeNull();
  });

  // Task: TASK-0432 AC-01
  it("keeps the same columns and order for more servers, in compact rows", async () => {
    signIn();
    const many = [0, 1, 2, 3].map((index) =>
      makeResourceServer({ id: `srv_01jd000000000000000000000${index}`, name: `Server ${index}` }),
    );
    server.use(onGet("/api/client/servers", () => json({ data: many, next_cursor: null })));
    const { container } = renderApp("/servers");
    await screen.findByRole("link", { name: "Server 2" });
    expect(screen.getByRole("table", { name: "Servers" })).toHaveAttribute(
      "data-server-table",
      "compact",
    );
    expect(heads(container)).toEqual(HEADS);
    expect(container.querySelectorAll("tr [data-meter]").length).toBeGreaterThan(0);
  });

  // Alpenglow: one, or twelve servers with a long name: the same table, the
  // address on its own line only while the rows are roomy.
  it.each([1, 12])("lists %i server(s) in the one table, long names in full", async (count) => {
    signIn();
    const long = "Survival-Weltenbummler-Hauptserver-mit-einem-wirklich-sehr-langen-Namen";
    const data = Array.from({ length: count }, (_, index) =>
      makeServer({
        id: `srv_01jd00000000000000000000${String(index + 10)}`,
        name: index === 0 ? long : `Server ${index}`,
      }),
    );
    server.use(onGet("/api/client/servers", () => json({ data, next_cursor: null })));
    const { container } = renderApp("/servers");
    expect(await screen.findByRole("link", { name: long })).toHaveTextContent(long);
    expect(container.querySelectorAll("[data-server-row]")).toHaveLength(count);
    expect(screen.getByRole("table", { name: "Servers" })).toHaveAttribute(
      "data-server-table",
      count === 1 ? "roomy" : "compact",
    );
  });

  it("says why a row has no address to copy, and offers none in its menu", async () => {
    signIn();
    const at = (ip: string) => ({ id: `alloc_${ip}`, ip, port: 25565, alias: null });
    const data = [
      makeServer({ name: "Wildcard", primary_allocation: at("0.0.0.0") }),
      makeServer({
        id: "srv_01jd0000000000000000000002",
        name: "Unassigned",
        primary_allocation: null,
      }),
      makeServer({
        id: "srv_01jd0000000000000000000003",
        name: "Six",
        primary_allocation: at("2001:db8::5"),
      }),
    ];
    server.use(onGet("/api/client/servers", () => json({ data, next_cursor: null })));
    const { user } = renderApp("/servers");
    await screen.findByRole("link", { name: "Wildcard" });
    expect(within(rowOf("Wildcard")).getByText("No public address set")).toBeInTheDocument();
    expect(rowOf("Wildcard")).not.toHaveTextContent("0.0.0.0");
    expect(within(rowOf("Unassigned")).getByText("No address assigned")).toBeInTheDocument();
    expect(
      within(rowOf("Six")).getByRole("button", {
        name: "Copy the address of Six: [2001:db8::5]:25565",
      }),
    ).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "More actions for Wildcard" }));
    expect(await screen.findByRole("menuitem", { name: "Open console" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Copy address" })).toBeNull();
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "More actions for Six" }));
    // The menu also names the address, for the rows that are too narrow for it.
    expect(await screen.findByRole("group", { name: "[2001:db8::5]:25565" })).toBeVisible();
    await user.click(await screen.findByRole("menuitem", { name: "Copy address" }));
    expect(await window.navigator.clipboard.readText()).toBe("[2001:db8::5]:25565");
  });

  it("names the usage value nearest to its limit, and the age of an old report", async () => {
    signIn();
    const resources = lobby.resources;
    if (resources === null || resources === undefined) throw new Error("fixture without a report");
    const data = [
      { ...lobby, resources: { ...resources, disk_used_bytes: lobby.limits.disk_mib * 2 ** 20 } },
      {
        ...lobby,
        id: "srv_01jd0000000000000000000002",
        name: "Quiet",
        resources: { ...resources, sampled_at: "2026-11-23T09:40:00Z" },
      },
      makeServer({
        id: "srv_01jd0000000000000000000003",
        name: "Stopped",
        runtime_state: "offline",
      }),
    ];
    server.use(onGet("/api/client/servers", () => json({ data, next_cursor: null })));
    renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const usage = (name: string, id: string) =>
      rowOf(name).querySelector(`td > [data-usage="${id}"]`);
    // The disk is full, so a narrow table shows the disk; otherwise the memory.
    expect(usage("Lobby", "critical")).toHaveTextContent(/^Disk/);
    expect(usage("Quiet", "critical")).toHaveTextContent(/^Memory/);
    expect(usage("Quiet", "memory")).toHaveTextContent("20 min old");
    expect(usage("Lobby", "memory")).not.toHaveTextContent("old");
    // Never a zero for a stopped server: a dash with the reason.
    expect(usage("Stopped", "cpu")).toHaveTextContent(/^—Offline/);
  });

  // Task: TASK-0432 AC-01
  it("draws the loading table with the same heads as the loaded one", async () => {
    signIn();
    server.use(onGet("/api/client/servers", () => new Promise<never>(() => {})));
    const { container } = renderApp("/servers");
    expect(await screen.findByText("Loading servers…")).toHaveAttribute("role", "status");
    expect(container.querySelector('[data-server-table="skeleton"]')).not.toBeNull();
    expect(heads(container)).toEqual(HEADS);
    expect(container.querySelector('[data-summary-strip="loading"]')).not.toBeNull();
  });

  // Task: TASK-0432 AC-02
  // Task: TASK-0278 AC-02
  it("offers console, power and files by permission, in the group and the row menu", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () =>
        json({
          data: [
            lobby,
            makeServer({
              id: "srv_01jd0000000000000000000002",
              name: "Survival",
              effective_permissions: ["server.details.read", "server.console.read"],
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const survivalActions = within(screen.getByRole("group", { name: "Actions for Survival" }));
    expect(survivalActions.getByRole("link", { name: "Console" })).toBeInTheDocument();
    expect(survivalActions.queryByRole("button", { name: "Start" })).not.toBeInTheDocument();
    expect(survivalActions.queryByRole("link", { name: "Files" })).not.toBeInTheDocument();
    const lobbyActions = within(screen.getByRole("group", { name: "Actions for Lobby" }));
    expect(lobbyActions.getByRole("link", { name: "Files" })).toBeInTheDocument();
    expect(lobbyActions.getByRole("button", { name: "Stop" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "More actions for Lobby" }));
    expect(await screen.findByRole("menuitem", { name: "Open console" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Stop" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Open files" })).toBeInTheDocument();
  });

  // Task: TASK-0432 AC-02
  it("keeps the focus on the pending power button and says what happened", async () => {
    signIn();
    const sent: unknown[] = [];
    let stopped = false;
    let answer: (() => void) | undefined;
    server.use(
      onGet("/api/client/servers", () =>
        json({
          data: [
            stopped ? makeResourceServer({ runtime_state: "offline", resources: null }) : lobby,
          ],
          next_cursor: null,
        }),
      ),
      onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
        sent.push(await request.json());
        await new Promise<void>((resolve) => {
          answer = resolve;
        });
        stopped = true;
        return json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
      }),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const stop = within(screen.getByRole("group", { name: "Actions for Lobby" })).getByRole(
      "button",
      { name: "Stop" },
    );
    await user.click(stop);
    await waitFor(() => expect(sent).toEqual([{ action: "stop" }]));
    expect(stop).toHaveAttribute("aria-disabled", "true");
    expect(stop).not.toBeDisabled();
    expect(stop).toHaveFocus();
    const status = rowOf("Lobby").querySelector("[data-power-status]");
    expect(status).toHaveAttribute("role", "status");
    expect(status).toHaveTextContent("Sending the stop command …");
    // A second press while pending sends nothing.
    await user.click(stop);
    answer?.();
    await waitFor(() => expect(within(rowOf("Lobby")).getByText("Stopped.")).toBeInTheDocument());
    expect(sent).toHaveLength(1);
    expect(document.activeElement).not.toBe(document.body);
  });

  // Task: TASK-0643 AC-01
  // Task: TASK-0643 AC-02
  it("offers Stop beside Start in the row menu while a server may restart by itself", async () => {
    signIn();
    const at = "2026-11-27T08:15:00Z";
    const id = "cmd_01jd0000000000000000000009";
    let command: Server["last_command"] = null;
    const crashed = () =>
      makeResourceServer({
        name: "Crashed",
        runtime_state: "offline",
        resources: null,
        last_crash: { at, exit_code: 1, oom: false, decision: "restarted" },
        last_exit: { reason: "exited", exit_code: 1, occurred_at: at },
        last_command: command,
      });
    const sent: unknown[] = [];
    server.use(
      onGet("/api/client/servers", () => json({ data: [crashed()], next_cursor: null })),
      onGet("/api/client/servers/{server_id}", () => json(crashed())),
      onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
        sent.push(await request.json());
        command = makeLastCommand({ id, action: "stop", status: "accepted" });
        return json({ command_id: id }, 202);
      }),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("link", { name: "Crashed" });
    const trigger = screen.getByRole("button", { name: "More actions for Crashed" });
    await user.click(trigger);
    expect(await screen.findByRole("menuitem", { name: "Start" })).toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "Stop" }));
    // The server was offline before: only the command's result ends the wait.
    await within(rowOf("Crashed")).findByText("Stop command sent …");
    expect(sent).toEqual([{ action: "stop" }]);
    await waitFor(() => expect(trigger).toHaveFocus());
    command = makeLastCommand({ id, action: "stop", status: "succeeded" });
    await waitFor(
      () => expect(within(rowOf("Crashed")).getByText("Stopped.")).toBeInTheDocument(),
      { timeout: 8_000 },
    );
    await user.click(trigger);
    await screen.findByRole("menuitem", { name: "Start" });
    expect(screen.queryByRole("menuitem", { name: "Stop" })).toBeNull();
  }, 15_000);

  // Task: TASK-0432 AC-02
  for (const { action, permission, before, during, after, label, done } of [
    {
      action: "start",
      permission: "server.power.start",
      before: "offline",
      during: "starting",
      after: "running",
      label: "Start",
      done: "Running now.",
    },
    {
      action: "stop",
      permission: "server.power.stop",
      before: "running",
      during: "stopping",
      after: "offline",
      label: "Stop",
      done: "Stopped.",
    },
  ] as const) {
    it(`keeps a ${action}-only toggle while followed, then moves the focus to the row menu`, async () => {
      signIn();
      let state: Server["runtime_state"] = before;
      const shared = () =>
        makeResourceServer({
          name: "Shared",
          access: "subuser",
          runtime_state: state,
          resources: state === "running" ? (lobby.resources ?? null) : null,
          effective_permissions: ["server.details.read", "server.console.read", permission],
        });
      server.use(
        onGet("/api/client/servers", () => json({ data: [shared()], next_cursor: null })),
        onGet("/api/client/servers/{server_id}", () => json(shared())),
        onPost("/api/client/servers/{server_id}/power", () => {
          state = during;
          return json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
        }),
      );
      const { user } = renderApp("/servers");
      await screen.findByRole("link", { name: "Shared" });
      const group = () => within(screen.getByRole("group", { name: "Actions for Shared" }));
      const toggle = group().getByRole("button", { name: label });
      await user.click(toggle);
      // The new state offers the other action, which the viewer may not take:
      // the toggle stays, disabled, named after the running command.
      await waitFor(() =>
        expect(rowOf("Shared").querySelector("[data-state]")).toHaveAttribute("data-state", during),
      );
      expect(toggle).toBeInTheDocument();
      expect(toggle).toHaveAttribute("aria-disabled", "true");
      expect(toggle).toHaveAccessibleName(action === "start" ? "Starting…" : "Stopping…");
      expect(toggle).toHaveFocus();

      state = after;
      await waitFor(() => expect(within(rowOf("Shared")).getByText(done)).toBeInTheDocument(), {
        timeout: 8_000,
      });
      await waitFor(() => expect(toggle).not.toBeInTheDocument());
      expect(screen.getByRole("button", { name: "More actions for Shared" })).toHaveFocus();
      expect(document.activeElement).not.toBe(document.body);
    }, 15_000);
  }

  // Task: TASK-0432 AC-02
  it("shows the quick actions as a line of the row on touch screens", async () => {
    signIn();
    vi.stubGlobal(
      "matchMedia",
      vi.fn((query: string) => ({
        matches: query === "(pointer: coarse)",
        media: query,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
      })),
    );
    server.use(onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })));
    const { container } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const place = container.querySelector('[data-quick-actions-place="row"]');
    expect(place).not.toBeNull();
    expect(
      within(place as HTMLElement).getByRole("group", { name: "Actions for Lobby" }),
    ).toBeInTheDocument();
    expect(container.querySelector('[data-quick-actions-place="float"]')).toBeNull();
    vi.unstubAllGlobals();
  });

  // Task: TASK-0432 AC-02
  it("shows a refused power command as an alert line in the row", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onPost("/api/client/servers/{server_id}/power", () => problem("node_offline")),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    await user.click(
      within(screen.getByRole("group", { name: "Actions for Lobby" })).getByRole("button", {
        name: "Stop",
      }),
    );
    expect(await within(rowOf("Lobby")).findByRole("alert")).toHaveTextContent(/node/i);
  });

  // Task: TASK-0432 AC-03
  it("turns advisories into one flag and one muted line, ownership into muted text", async () => {
    signIn();
    const flagged = makeResourceServer({
      restart_required: true,
      restart_required_fields: ["memory", "jvm"],
      limits: {
        ...lobby.limits,
        unlimited: { disk: true, cpu: false },
      },
    });
    const shared = makeServer({
      id: "srv_01jd0000000000000000000002",
      name: "Survival",
      access: "subuser",
      limits: { ...lobby.limits, unlimited: { disk: true, cpu: false } },
    });
    server.use(
      onGet("/api/client/servers", () => json({ data: [flagged, shared], next_cursor: null })),
    );
    const { container } = renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const lobbyRow = rowOf("Lobby");
    expect(lobbyRow.querySelectorAll("[data-row-flag]")).toHaveLength(1);
    expect(lobbyRow.querySelector("[data-advisories]")).toHaveTextContent(
      "Restart required: RAM, JVM settings · Unlimited disk",
    );
    expect(container.querySelector("[data-badge]")).toBeNull();
    const survivalRow = rowOf("Survival");
    expect(survivalRow.querySelector("[data-row-meta]")).toHaveTextContent("Subuser");
    // TASK-0484: the access is its own element, apart from the egg and node names.
    expect(survivalRow.querySelector('[data-row-access="subuser"]')).toHaveTextContent(/^Subuser$/);
    expect(lobbyRow.querySelector('[data-row-access="owner"]')).toHaveTextContent(/^Owner$/);
    // The unlimited warning addresses whoever sets the limits, not a subuser.
    expect(survivalRow.querySelector("[data-advisories]")).toBeNull();
  });

  it("names one advisory in short, counts several, and has the full text in the row menu", async () => {
    signIn();
    const limits = { ...lobby.limits, unlimited: { disk: true, cpu: false } };
    const servers = [
      makeResourceServer({ limits, restart_required: true, restart_required_fields: ["memory"] }),
      makeServer({ id: "srv_01jd0000000000000000000002", name: "Survival", limits }),
      makeServer({
        id: "srv_01jd0000000000000000000003",
        name: "Creative",
        limits,
        suspended: true,
      }),
    ];
    server.use(onGet("/api/client/servers", () => json({ data: servers, next_cursor: null })));
    renderApp("/servers");
    await screen.findByRole("link", { name: "Lobby" });
    const short = (name: string) => rowOf(name).querySelector("[data-advisories-short]");
    expect(short("Lobby")).toHaveTextContent(/^2 notices$/);
    expect(short("Survival")).toHaveTextContent(/^No disk limit$/);
    // A severe reason is never only a number.
    expect(short("Creative")).toHaveTextContent(/^Suspended \+1$/);
    // Screen readers get the reasons in full, not the short line.
    expect(short("Lobby")).toHaveAttribute("aria-hidden", "true");
    expect(rowOf("Lobby").querySelector("[data-advisories]")).toHaveTextContent(
      "Restart required: RAM · Unlimited disk — only the node reserve protects the host",
    );
    await userEvent
      .setup()
      .click(within(rowOf("Lobby")).getByRole("button", { name: "More actions for Lobby" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByText("Restart required: RAM")).toBeInTheDocument();
    expect(
      within(menu).getByText("Unlimited disk — only the node reserve protects the host"),
    ).toBeInTheDocument();
  });

  // Task: TASK-0432 AC-04
  it("shows every state column and the usage totals as numbers to an owner", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby, survival], next_cursor: null })),
    );
    const { container } = renderApp("/servers");
    await screen.findByRole("region", { name: "Summary" });
    const value = (key: string) => container.querySelector(`[data-summary="${key}"] dd`);
    for (const tone of ["running", "starting", "installing", "error", "offline"]) {
      expect(value(tone)).not.toBeNull();
    }
    expect(value("running")).toHaveTextContent("1");
    expect(value("installing")).toHaveTextContent("0");
    expect(value("installing")).toHaveAttribute("data-zero");
    expect(value("memory")).toHaveTextContent("5 GiB/ 9 GiB");
    expect(container.querySelector("[data-summary-strip]")).not.toHaveTextContent(/allocated/);
  });

  // Task: TASK-0432 AC-04
  it("shows a dash and 'no live values' when no server reports memory", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [{ ...survival }], next_cursor: null })),
    );
    const { container } = renderApp("/servers");
    await screen.findByRole("region", { name: "Summary" });
    expect(container.querySelector('[data-summary="memory"]')).toHaveTextContent("—no live values");
  });

  // Task: TASK-0432 AC-04
  it("leaves the allocation totals out for a subuser", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () =>
        json({ data: [makeResourceServer({ access: "subuser" })], next_cursor: null }),
      ),
    );
    const { container } = renderApp("/servers");
    await screen.findByRole("region", { name: "Summary" });
    expect(container.querySelector('[data-summary="running"]')).not.toBeNull();
    expect(container.querySelector('[data-summary="memory"]')).toBeNull();
    expect(container.querySelector('[data-summary="disk"]')).toBeNull();
  });

  // Task: TASK-0278 AC-04
  it("shows the recent activity of the servers and a tip in the rail", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({
          data: [
            {
              id: 7,
              occurred_at: "2026-11-23T09:50:00Z",
              event: "server:power.start",
              actor: { kind: "user", id: "owner", name: null },
              subjects: [{ type: "server", id: lobby.id, name: "Lobby" }],
              properties: {},
              ip: null,
              batch_id: null,
              reported_by_node: false,
            } satisfies ServerActivityEvent,
          ],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/servers");
    const rail = within(await screen.findByRole("complementary", { name: "About these servers" }));
    expect(await rail.findByRole("list", { name: "Recent activity" })).toHaveTextContent(
      "Server owner",
    );
    expect(rail.getByRole("region", { name: "Tip" })).toHaveTextContent("SFTP");
    // Task: TASK-0442 AC-04
    // The SFTP connection lives in Settings > About this server, not on the files page.
    expect(rail.getByRole("region", { name: "Tip" })).toHaveTextContent(
      "Settings under About this server",
    );
    expect(rail.getByRole("link", { name: "Open the SFTP connection" })).toHaveAttribute(
      "href",
      "/servers/srv_01jd0000000000000000000001/settings",
    );
  });

  // Task: TASK-0432 AC-05
  it("promotes SFTP only with the SFTP permission", async () => {
    signIn();
    const noSftp = {
      ...lobby,
      effective_permissions: (lobby.effective_permissions ?? []).filter(
        (permission) => permission !== "server.files.sftp",
      ),
    };
    server.use(
      onGet("/api/client/servers", () => json({ data: [noSftp], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    renderApp("/servers");
    const rail = within(await screen.findByRole("complementary", { name: "About these servers" }));
    expect(rail.getByRole("region", { name: "Tip" })).not.toHaveTextContent("SFTP");
  });

  // Task: TASK-0432 AC-05
  it("dismisses the tip for this user, keeps the focus in the rail and remembers it", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    const first = renderApp("/servers");
    const rail = await screen.findByRole("complementary", { name: "About these servers" });
    await first.user.click(within(rail).getByRole("button", { name: "Dismiss tip" }));
    expect(within(rail).queryByRole("region", { name: "Tip" })).not.toBeInTheDocument();
    expect(rail).toHaveFocus();
    first.unmount();

    renderApp("/servers");
    const again = await screen.findByRole("complementary", { name: "About these servers" });
    expect(within(again).queryByRole("region", { name: "Tip" })).not.toBeInTheDocument();
  });

  // Task: TASK-0432 AC-05
  it("still dismisses the tip when the browser storage throws", async () => {
    signIn();
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    const { user } = renderApp("/servers");
    const rail = await screen.findByRole("complementary", { name: "About these servers" });
    await user.click(within(rail).getByRole("button", { name: "Dismiss tip" }));
    expect(within(rail).queryByRole("region", { name: "Tip" })).not.toBeInTheDocument();
  });

  // Task: TASK-0432 AC-05
  it("ignores a malformed dismissed-tips value instead of breaking the list", async () => {
    signIn();
    window.localStorage.setItem(
      "halvo.tips.dismissed",
      JSON.stringify({ usr_01jd0000000000000000000001: 42, other: [7, "servers-sftp"] }),
    );
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () =>
        json({ data: [], next_cursor: null }),
      ),
    );
    const { user } = renderApp("/servers");
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    const rail = await screen.findByRole("complementary", { name: "About these servers" });
    await user.click(within(rail).getByRole("button", { name: "Dismiss tip" }));
    expect(within(rail).queryByRole("region", { name: "Tip" })).not.toBeInTheDocument();
  });

  // Task: TASK-0432 AC-01
  it("draws the remembered shape while loading: roomy rows and the usage part", async () => {
    signIn();
    window.localStorage.setItem(
      "halvo.list-shape",
      JSON.stringify({
        "servers:usr_01jd0000000000000000000001": { rows: 2, roomy: true, usage: false },
      }),
    );
    server.use(onGet("/api/client/servers", () => new Promise<never>(() => {})));
    const { container } = renderApp("/servers");
    await screen.findByText("Loading servers…");
    expect(container.querySelectorAll("[data-skeleton-row]")).toHaveLength(2);
    expect(container.querySelector('[data-summary="memory"]')).toBeNull();
    window.localStorage.setItem("halvo.list-shape", "not json");
  });

  // Task: TASK-0278 AC-04
  it("shows an error with retry when the activity fails", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [lobby], next_cursor: null })),
      onGet("/api/client/servers/{server_id}/activity", () => problem("internal")),
    );
    renderApp("/servers");
    const rail = within(await screen.findByRole("complementary", { name: "About these servers" }));
    expect(await rail.findByRole("alert")).toHaveTextContent(/activity|error|went wrong/i);
    expect(rail.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});

// The node list pages. Every reader that pages it on its own asks for the same
// page again: the list keeps one reader and hands the names to its rows.
describe("/servers reads the node list once", () => {
  it("asks for each page of nodes exactly once, however many rows name one", async () => {
    signIn();
    const cursors: (string | null)[] = [];
    const nodes = pagedNodes(cursors);
    server.use(
      nodes.handler,
      onGet("/api/client/servers", () =>
        json({
          data: ["1", "2", "3", "4"].map((id) =>
            makeServer({
              id: `srv_01jd000000000000000000000${id}`,
              name: `Server ${id}`,
              node_id: "node_01jd0000000000000000000003",
            }),
          ),
          next_cursor: null,
        }),
      ),
    );
    renderApp("/servers");
    expect(await screen.findAllByRole("link", { name: /^Server \d$/ })).toHaveLength(4);
    // Every row is mounted before the first page of nodes arrives.
    nodes.release();
    const rows = await screen.findAllByRole("row", { name: /node-3/ });
    expect(rows).toHaveLength(4);
    expect(cursors).toEqual([null, "page-2", "page-3"]);
  });
});
