import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import {
  isServerSettling,
  LOST_COMMAND_MAX_POLL_MS,
  powerBlocks,
  SERVER_POLL_MS,
  serverPollInterval,
} from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { makeLastCommand, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

/** Serves a sequence of server states: each GET returns the next one (the last repeats). */
function serveServer(states: Server[]) {
  let index = 0;
  server.use(
    onGet("/api/client/servers/{server_id}", () => {
      const current = states[Math.min(index, states.length - 1)];
      index += 1;
      return current === undefined ? problem("not_found") : json(current);
    }),
    // The console is not under test here.
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
  return () => index;
}

describe("power rules (SPEC-0001 § State machine, panel side)", () => {
  it.each([
    [{ node_online: false }, { start: "node_offline", stop: "node_offline" }],
    [{ provisioning: "pending" }, { start: "provisioning_pending", stop: "provisioning_pending" }],
    [{ provisioning: "failed" }, { start: "provisioning_failed", stop: "provisioning_failed" }],
    [{ runtime_state: "stopping" }, { start: "stopping" }],
    [{ runtime_state: "unknown" }, {}],
    [{ runtime_state: "offline" }, {}],
    [{ runtime_state: "starting" }, {}],
    [{ runtime_state: "running" }, {}],
  ] as const)("%o → %o", (overrides, expected) => {
    // start and stop only; restart and kill have their own table (SPEC-0005 D31).
    const { start, stop } = powerBlocks(makeServer(overrides as Partial<Server>));
    expect({ start, stop }).toEqual(expected);
  });
});

describe("isServerSettling (refetch until state or command changes)", () => {
  it.each([
    [{ last_command: makeLastCommand({ status: "pending" }) }, true],
    [{ last_command: makeLastCommand({ status: "sent" }) }, true],
    [{ last_command: makeLastCommand({ status: "accepted" }) }, true],
    [{ last_command: makeLastCommand({ status: "succeeded" }) }, false],
    [{ last_command: makeLastCommand({ status: "failed" }) }, false],
    [{ last_command: makeLastCommand({ status: "expired" }) }, false],
    [{ provisioning: "pending" }, true],
    [{ runtime_state: "starting" }, true],
    [{ runtime_state: "stopping" }, true],
    [{ runtime_state: "running" }, false],
  ] as const)("%o → %s", (overrides, expected) => {
    expect(isServerSettling(makeServer(overrides as Partial<Server>))).toBe(expected);
  });
});

describe("serverPollInterval (S3: command_lost is provisional, D18)", () => {
  const lostAt = "2026-11-23T10:00:00Z";
  const lost = makeServer({
    last_command: makeLastCommand({
      status: "failed",
      error_type: "urn:halvo:problem:command_lost",
      completed_at: lostAt,
    }),
  });
  const at = (seconds: number) => Date.parse(lostAt) + seconds * 1000;

  it("keeps polling a lost command with a bounded backoff", () => {
    expect(serverPollInterval(lost, at(0))).toBe(2 * SERVER_POLL_MS);
    expect(serverPollInterval(lost, at(20))).toBe(10_000);
    expect(serverPollInterval(lost, at(60))).toBe(LOST_COMMAND_MAX_POLL_MS);
    expect(serverPollInterval(lost, at(3600))).toBe(LOST_COMMAND_MAX_POLL_MS);
  });

  it.each([
    ["urn:halvo:problem:start_timeout", "failed"],
    [null, "succeeded"],
    ["urn:halvo:problem:command_expired", "expired"],
  ] as const)("stops for a final result (%s, %s)", (errorType, status) => {
    const server = makeServer({
      last_command: makeLastCommand({ status, error_type: errorType, completed_at: lostAt }),
    });
    expect(serverPollInterval(server, at(0))).toBe(false);
  });

  it("polls fast while something is in flight", () => {
    expect(serverPollInterval(makeServer({ runtime_state: "starting" }), at(0))).toBe(
      SERVER_POLL_MS,
    );
  });
});

describe("PowerControls (AC-46)", () => {
  // AC: SPEC-0001 AC-46
  it("starts the server and shows last_command until it resolves, refetching meanwhile", async () => {
    // Only the polling interval is faked; Testing Library's waits keep real timeouts.
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    signIn();
    const pending = makeLastCommand({ status: "pending" });
    const polls = serveServer([
      makeServer({ runtime_state: "offline" }),
      makeServer({ runtime_state: "offline", last_command: pending }),
      makeServer({ runtime_state: "offline", last_command: { ...pending, status: "sent" } }),
      makeServer({ runtime_state: "starting", last_command: { ...pending, status: "accepted" } }),
      makeServer({
        runtime_state: "running",
        last_command: { ...pending, status: "succeeded", completed_at: "2026-11-23T10:00:05Z" },
      }),
    ]);
    let action: string | undefined;
    server.use(
      onPost("/api/client/servers/{server_id}/power", async ({ request, params }) => {
        expect(params.server_id).toBe(SERVER_ID);
        action = (await request.json()).action;
        return json({ command_id: pending.id }, 202);
      }),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const tick = () => act(() => vi.advanceTimersByTimeAsync(SERVER_POLL_MS));

    const start = await screen.findByRole("button", { name: "Start" });
    await act(async () => start.click());
    await waitFor(() => expect(action).toBe("start"));
    expect(await screen.findByText("Last command: Start, waiting to be sent.")).toBeInTheDocument();
    await tick();
    expect(await screen.findByText("Last command: Start, sent to the node.")).toBeInTheDocument();
    await tick();
    expect(
      await screen.findByText("Last command: Start, accepted by the node."),
    ).toBeInTheDocument();
    expect(screen.getAllByText("Starting").length).toBeGreaterThan(0);
    await tick();
    // Task: TASK-0433 AC-04 (the page that sent the command names the state it reached)
    expect(await screen.findByText("The server is running.")).toBeInTheDocument();
    expect(screen.getAllByText("Running").length).toBeGreaterThan(0);

    // Settled: the page stops polling.
    const settled = polls();
    await tick();
    await tick();
    expect(polls()).toBe(settled);
  });

  // AC: SPEC-0001 AC-46
  it("keeps refreshing after command_lost and shows a late success (S3)", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    signIn();
    const command = makeLastCommand({
      status: "failed",
      error_type: "urn:halvo:problem:command_lost",
      completed_at: new Date().toISOString(),
    });
    const polls = serveServer([
      makeServer({ runtime_state: "offline", last_command: command }),
      makeServer({ runtime_state: "offline", last_command: command }),
      makeServer({
        runtime_state: "running",
        last_command: { ...command, status: "succeeded", error_type: null },
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    const tick = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

    const lost = await screen.findByText("Last command: Start, failed.");
    expect(lost.closest("p")).toHaveTextContent("Still checking for a late result.");
    // Nothing is in flight, yet the page keeps polling, at the backoff (3 s), not every 1.5 s.
    await tick(SERVER_POLL_MS);
    expect(polls()).toBe(1);
    await tick(SERVER_POLL_MS);
    await waitFor(() => expect(polls()).toBe(2));
    await tick(2 * SERVER_POLL_MS);
    await waitFor(() => expect(polls()).toBe(3));
    expect(await screen.findByText("Last command: Start, succeeded.")).toBeInTheDocument();
    expect(screen.getAllByText("Running").length).toBeGreaterThan(0);

    // Final now: polling stops.
    await tick(LOST_COMMAND_MAX_POLL_MS * 2);
    expect(polls()).toBe(3);
  });

  it.each([
    ["start_timeout", "The server did not report that it was ready in time."],
    ["command_lost", "The node did not report a result for the command."],
    ["process_exited", "The server process exited while starting."],
  ])("shows a failed command with its error type (%s)", async (code, text) => {
    signIn();
    serveServer([
      makeServer({
        last_command: makeLastCommand({
          status: "failed",
          error_type: `urn:halvo:problem:${code}`,
          completed_at: "2026-11-23T10:00:30Z",
        }),
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    const status = await screen.findByText("Last command: Start, failed.");
    const line = status.closest("p") as HTMLElement;
    expect(line).toHaveTextContent(text);
    expect(line).toHaveTextContent(`(${code})`);
    expect(line).toHaveAttribute("data-command-status", "failed");
  });

  // AC: SPEC-0001 AC-46
  // TASK-0298 (P-02): Start/Stop is one toggle; a stopping server offers Stop
  // (start is not possible yet, and the reason says when it is).
  it("offers stop (not start) while stopping and says when start is possible again", async () => {
    signIn();
    serveServer([makeServer({ runtime_state: "stopping" })]);
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByRole("button", { name: "Stop" })).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Start" })).not.toBeInTheDocument();
    expect(
      screen.getByText("The server is stopping. You can start it again when it is offline."),
    ).toBeVisible();
  });

  it.each([
    ["offline", ["Start"], ["Stop"]],
    ["starting", ["Stop"], ["Start"]],
    ["running", ["Stop"], ["Start"]],
    ["unknown", ["Start", "Stop"], []],
  ] as const)("the power toggle of a %s server offers %o", async (state, shown, hidden) => {
    signIn();
    serveServer([makeServer({ runtime_state: state })]);
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    const more = await screen.findByRole("button", { name: "More power actions" });
    for (const name of shown) expect(screen.getByRole("button", { name })).toBeInTheDocument();
    for (const name of hidden) {
      expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
    }
    // Restart stays reachable: beside Stop, or in the menu while offline.
    if (state === "offline") {
      expect(screen.queryByRole("button", { name: "Restart" })).not.toBeInTheDocument();
      await user.click(more);
      expect(await screen.findByRole("menuitem", { name: "Restart" })).toBeInTheDocument();
    } else {
      expect(screen.getByRole("button", { name: "Restart" })).toBeInTheDocument();
    }
  });

  it.each([
    ["pending", "The server is still being set up on the node."],
    ["failed", "Setting up the server failed: The node does not allow this server image."],
  ] as const)("disables both while provisioning is %s", async (provisioning, text) => {
    signIn();
    serveServer([
      makeServer({
        provisioning,
        provisioning_error_type:
          provisioning === "failed" ? "urn:halvo:problem:image_not_allowed" : null,
        runtime_state: "unknown",
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByRole("button", { name: "Start" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Stop" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Stop" })).toHaveAccessibleDescription(text);
  });

  // AC: SPEC-0001 AC-46
  it("a normal owner whose node is offline sees both disabled with node_last_seen_at (D20)", async () => {
    const owner = signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    serveServer([
      makeServer({
        owner_id: owner.id,
        node_online: false,
        node_last_seen_at: "2026-11-23T08:12:00Z",
        runtime_state: "unknown",
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    const start = await screen.findByRole("button", { name: "Start" });
    expect(start).toBeDisabled();
    expect(screen.getByRole("button", { name: "Stop" })).toBeDisabled();
    expect(start).toHaveAccessibleDescription(/^The node is offline \(last seen .*2026.*\)\./);
  });

  // AC: SPEC-0001 AC-46
  it("hides power buttons from a subuser without the power keys (D43)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serveServer([
      makeServer({
        access: "subuser",
        effective_permissions: ["server.details.read", "server.console.read"],
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    expect(
      await screen.findByText("You do not have permission to start or stop this server."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start" })).not.toBeInTheDocument();
  });

  // Audit J-14: the owner (server.settings.reinstall) recovers a failed install without an admin.
  it("tells an owner after a failed install that they can reinstall it under Settings", async () => {
    const owner = signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    serveServer([
      makeServer({
        owner_id: owner.id,
        runtime_state: "offline",
        install_state: "failed",
        install_error_type: "urn:halvo:problem:install_failed",
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    const start = await screen.findByRole("button", { name: "Start" });
    expect(start).toBeDisabled();
    expect(start).toHaveAccessibleDescription(/You can reinstall it under Settings\.$/);
    expect(start).not.toHaveAccessibleDescription(/An admin can reinstall it/);
  });

  it("tells a subuser without the reinstall key whom to ask after a failed install (J-14)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
    serveServer([
      makeServer({
        access: "subuser",
        effective_permissions: ["server.details.read", "server.power.start", "server.power.stop"],
        runtime_state: "offline",
        install_state: "failed",
        install_error_type: "urn:halvo:problem:install_failed",
      }),
    ]);
    renderApp(`/servers/${SERVER_ID}`);
    const start = await screen.findByRole("button", { name: "Start" });
    expect(start).toHaveAccessibleDescription(
      /Ask the server owner or an admin to reinstall it\.$/,
    );
  });

  it.each([
    ["node_offline", "The node is offline."],
    ["server_not_ready", "The server is not set up yet."],
    ["server_busy", "The server is busy stopping. Start it again when it is offline."],
    ["forbidden", "You do not have permission to do this."],
    ["not_found", "The server no longer exists or you cannot access it."],
  ] as const)("shows a %s answer from the panel inline", async (code, text) => {
    signIn();
    serveServer([makeServer({ runtime_state: "running" })]);
    server.use(onPost("/api/client/servers/{server_id}/power", () => problem(code)));
    const { user } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Stop" }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(text));
  });

  // AC: SPEC-0001 AC-46
  it("shows the 404 page for a server the caller cannot see", async () => {
    signIn();
    server.use(onGet("/api/client/servers/{server_id}", () => problem("not_found")));
    renderApp(`/servers/${SERVER_ID}`);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Server not found" }),
    ).toBeInTheDocument();
  });
});

describe("power status line matches the command ID (Task: TASK-0433 AC-04)", () => {
  const OLD = makeLastCommand({
    id: "cmd_01jd00000000000000000000a1",
    status: "succeeded",
    completed_at: "2026-11-23T09:00:00Z",
  });
  const NEW_ID = "cmd_01jd00000000000000000000b2";

  function acceptStart() {
    server.use(
      onPost("/api/client/servers/{server_id}/power", () => json({ command_id: NEW_ID }, 202)),
    );
  }

  it("an older succeeded start of the same action is not ours", async () => {
    signIn();
    serveServer([makeServer({ runtime_state: "offline", last_command: OLD })]);
    acceptStart();
    renderApp(`/servers/${SERVER_ID}`);
    const start = await screen.findByRole("button", { name: "Start" });
    await act(async () => start.click());
    // The resource still shows the old (succeeded) start: ours was only sent.
    expect(
      await screen.findByText("Start command sent. Waiting for the server…"),
    ).toBeInTheDocument();
    expect(screen.queryByText("The server is running.")).not.toBeInTheDocument();
  });

  it("a newer command from elsewhere takes over the line", async () => {
    signIn();
    serveServer([
      makeServer({ runtime_state: "offline", last_command: OLD }),
      makeServer({
        runtime_state: "offline",
        last_command: makeLastCommand({
          id: "cmd_01jd00000000000000000000c3",
          action: "stop",
          status: "sent",
        }),
      }),
    ]);
    acceptStart();
    renderApp(`/servers/${SERVER_ID}`);
    const start = await screen.findByRole("button", { name: "Start" });
    await act(async () => start.click());
    expect(await screen.findByText("Last command: Stop, sent to the node.")).toBeInTheDocument();
    expect(
      screen.queryByText("Start command sent. Waiting for the server…"),
    ).not.toBeInTheDocument();
  });
});

describe("what a viewer without power permissions sees", () => {
  // Review G3 finding 1: the ID or SFTP menu keeps the controls mounted, but the
  // last power command belongs to whoever may use power actions.
  it.each([["server.details.read"], ["server.files.sftp"]] as const)(
    "keeps the last power command hidden with only %s",
    async (permission) => {
      signIn(makeUser({ id: "usr_01jd0000000000000000000003", root_admin: false }));
      serveServer([
        makeServer({
          access: "subuser",
          effective_permissions: [permission],
          last_command: makeLastCommand({
            action: "restart",
            status: "failed",
            error_type: "urn:halvo:problem:start_timeout",
          }),
        }),
      ]);
      const { container } = renderApp(`/servers/${SERVER_ID}`);
      await screen.findByText("You do not have permission to start or stop this server.");
      expect(container.querySelector("[data-command-status]")).toBeNull();
      expect(container).not.toHaveTextContent("Last command");
    },
  );
});

describe("one power request per server, across the tabs (review G3 finding 2)", () => {
  /** Holds every power POST until `answer` is called; counts them. */
  function holdPower() {
    const sent: string[] = [];
    const waiting: ((refused: boolean) => void)[] = [];
    server.use(
      onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
        sent.push(((await request.json()) as { action: string }).action);
        const refused = await new Promise<boolean>((resolve) => waiting.push(resolve));
        return refused
          ? problem("node_offline")
          : json({ command_id: "cmd_01jd00000000000000000000b2" }, 202);
      }),
    );
    const answer = (refused = false) => {
      for (const run of waiting.splice(0)) run(refused);
    };
    return { sent, answer };
  }

  const toSettings = (router: ReturnType<typeof renderApp>["router"]) =>
    act(() =>
      router.navigate({ to: "/servers/$serverId/settings", params: { serverId: SERVER_ID } }),
    );

  async function kill(user: ReturnType<typeof userEvent.setup>) {
    await user.click(await screen.findByRole("button", { name: "More power actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Kill" }));
    await user.click(await screen.findByRole("button", { name: "Kill now" }));
  }

  it.each([
    ["stop", "running", "Stop"],
    ["restart", "running", "Restart"],
    ["start", "offline", "Start"],
  ] as const)("%s", async (action, state, name) => {
    signIn();
    serveServer([makeServer({ runtime_state: state })]);
    const power = holdPower();
    const user = userEvent.setup();
    const { router } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name }));
    await waitFor(() => expect(power.sent).toEqual([action]));

    await toSettings(router);
    const header = await screen.findByRole("region", { name: "State and controls" });
    const toggle = within(header)
      .getAllByRole("button")
      .filter((button) => /^(Start|Stop|Restart)/.test(button.textContent ?? ""));
    expect(toggle.length).toBeGreaterThan(0);
    for (const button of toggle) {
      expect(button).toHaveAttribute("aria-disabled", "true");
      await user.click(button);
    }
    expect(power.sent).toEqual([action]);

    // A refusal is said on the tab that is open now, and the button works again.
    act(() => power.answer(true));
    await waitFor(() =>
      expect(within(header).getByRole("button", { name })).not.toHaveAttribute("aria-disabled"),
    );
    expect(within(header).getByRole("alert")).toBeInTheDocument();
    await user.click(within(header).getByRole("button", { name }));
    await waitFor(() => expect(power.sent).toEqual([action, action]));
    act(() => power.answer());
  });

  it("kill", async () => {
    signIn();
    serveServer([makeServer({ runtime_state: "running" })]);
    const power = holdPower();
    const user = userEvent.setup();
    const { router } = renderApp(`/servers/${SERVER_ID}`);
    await kill(user);
    await waitFor(() => expect(power.sent).toEqual(["kill"]));
    await toSettings(router);
    await user.click(await screen.findByRole("button", { name: "More power actions" }));
    expect(await screen.findByRole("menuitem", { name: "Kill" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.keyboard("{Escape}");
    await user.click(await screen.findByRole("button", { name: "Stop" }));
    expect(power.sent).toEqual(["kill"]);
    act(() => power.answer());
  });

  it("the server list and the server page share it", async () => {
    signIn();
    const row = makeServer({ runtime_state: "running" });
    serveServer([row]);
    server.use(onGet("/api/client/servers", () => json({ data: [row], next_cursor: null })));
    const power = holdPower();
    const user = userEvent.setup();
    const { router } = renderApp("/servers");
    const group = await screen.findByRole("group", { name: `Actions for ${row.name}` });
    await user.click(within(group).getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(power.sent).toEqual(["stop"]));
    await toSettings(router);
    const header = await screen.findByRole("region", { name: "State and controls" });
    await user.click(within(header).getByRole("button", { name: /^Stop/ }));
    expect(power.sent).toEqual(["stop"]);
    act(() => power.answer());
  });

  it("another server keeps its own buttons", async () => {
    signIn();
    const other = "srv_01jd0000000000000000000002";
    server.use(
      onGet("/api/client/servers/{server_id}", ({ params }) =>
        json(makeServer({ id: String(params.server_id), runtime_state: "running" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    const power = holdPower();
    const user = userEvent.setup();
    const { router } = renderApp(`/servers/${SERVER_ID}`);
    await user.click(await screen.findByRole("button", { name: "Stop" }));
    await waitFor(() => expect(power.sent).toEqual(["stop"]));
    await act(() =>
      router.navigate({ to: "/servers/$serverId/settings", params: { serverId: other } }),
    );
    const stop = await screen.findByRole("button", { name: "Stop" });
    expect(stop).not.toHaveAttribute("aria-disabled");
    await user.click(stop);
    await waitFor(() => expect(power.sent).toEqual(["stop", "stop"]));
    act(() => power.answer());
  });
});
