// TASK-0322 (Jonas, 2026-12-01): the server pages have no header block under
// the breadcrumb any more. The breadcrumb's current item is the page's one
// <h1>; the tab bar stays where it was; badges follow only for what needs
// attention; the address and its alias are on the overview's rail.
import { act, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { INCIDENT_CALM_MS } from "@/components/incident-callout";
import {
  makeLastCommand,
  makeNode,
  makeResourceServer,
  makeServer,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function serve(overrides: Parameters<typeof makeServer>[0] = {}) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(
        makeServer({
          image_label: "Java 21",
          primary_allocation: {
            id: "alloc_01jd0000000000000000000001",
            ip: "203.0.113.5",
            port: 25565,
            alias: "play.example.com",
          },
          ...overrides,
        }),
      ),
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
  );
}

describe("server header (TASK-0322)", () => {
  // Task: TASK-0322 AC-01
  it("shows one server heading and shares its address with the list", async () => {
    signIn();
    serve();
    renderApp(`/servers/${SERVER_ID}`);
    const heading = await screen.findByRole("heading", { level: 1, name: "Lobby" });
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    const crumbs = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Back to servers" })).toHaveAttribute(
      "href",
      "/servers",
    );
    const header = screen.getByRole("region", { name: "State and controls" });
    expect(header).toContainElement(heading);
    expect(header.querySelector("[data-slot=server-thumb]")).toBeInTheDocument();
    expect(document.title).toMatch(/^Lobby · /);
    // The tab bar is unchanged: every section is a link in one navigation.
    const tabs = screen.getByRole("navigation", { name: "Server sections" });
    expect(within(tabs).getByRole("link", { name: "Settings" })).toBeInTheDocument();
    expect(screen.queryByText("Java 21")).toBeNull();
    expect(screen.queryByText("Owner")).toBeNull();
    expect(document.querySelector('[data-fact="primary-address"]')).toBeNull();
    const address = document.querySelector('[data-fact="game-address"]');
    expect(address).toHaveTextContent("203.0.113.5:25565");
    expect(address).toHaveTextContent("play.example.com");
    expect(header).toContainElement(address as HTMLElement);
  });

  // Task: TASK-0322 AC-01
  it("keeps the state and attention badges in the header outside the overview", async () => {
    signIn();
    serve({ suspended: true, config_pending_restart: true });
    renderApp(`/servers/${SERVER_ID}/settings`);
    const heading = await screen.findByRole("heading", { level: 1, name: "Lobby" });
    const badges = document.querySelector("[data-header-badges]");
    expect(badges).not.toBeNull();
    expect(heading.closest("section")).toContainElement(badges as HTMLElement);
    expect(badges?.querySelector("[data-state]")).not.toBeNull();
    expect(badges).toHaveTextContent("Suspended");
  });

  it.each([
    ["pending", "A restore is about to start"],
    ["running", "A backup is being restored"],
  ] as const)("names a %s restore once and says when power is back", async (state, phase) => {
    signIn();
    serve({ runtime_state: "offline", restore_state: state });
    renderApp(`/servers/${SERVER_ID}`);
    expect(await screen.findByText(phase)).toHaveAttribute("role", "status");
    const main = screen.getByRole("main");
    expect(main.textContent?.match(/is about to start|is being restored/g)).toHaveLength(1);
    const reason = screen.getByText(
      "Power actions are available again when the restore has finished.",
    );
    expect(reason).toHaveAttribute("role", "status");
    expect(screen.getByRole("button", { name: "Start" })).toHaveAccessibleDescription(
      reason.textContent ?? "",
    );
  });

  it("shows a running process and one recorded exit for code 143, without labeling it a crash", async () => {
    signIn();
    serve({
      runtime_state: "running",
      last_exit: { reason: "exited", exit_code: 143, occurred_at: "2026-12-25T18:54:00Z" },
    });
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    expect(document.querySelector("[data-header-badges] [data-state]")).toHaveTextContent(
      "Running",
    );
    expect(document.querySelector("[data-console-header]")).not.toHaveTextContent(
      /running|server state/i,
    );
    const exit = document.querySelectorAll("[data-last-exit]");
    expect(exit).toHaveLength(1);
    // One announced place for the process state.
    const states = Array.from(document.querySelectorAll('[aria-live], [role="status"]')).filter(
      (element) => element.textContent === "Running",
    );
    expect(states).toHaveLength(1);
    expect(exit[0]).toHaveTextContent(/Last exit: The process exited.*Exit code 143/);
    expect(exit[0]?.querySelector("time")).toHaveAttribute("datetime", "2026-12-25T18:54:00Z");
    expect(document.querySelector("[data-last-crash]")).toBeNull();
  });

  // The daemon records `restarted` before it tries the start: only a running
  // process that is younger than the crash proves it.
  it.each([
    ["offline", "2026-12-25T19:00:00Z", null, "Automatic restart scheduled", 1],
    ["starting", "2026-12-25T19:00:00Z", null, "Automatic restart scheduled", 1],
    ["running", "2026-12-25T18:54:00Z", null, "Automatic restart scheduled", 1],
    ["running", null, null, "Automatic restart scheduled", 1],
    ["running", "2026-12-25T19:00:00Z", null, "Restarted automatically", 2],
    // A person's start before the crash explains nothing; one after it may be the start.
    ["running", "2026-12-25T19:00:00Z", "2026-12-25T18:00:00Z", "Restarted automatically", 2],
    ["running", "2026-12-25T19:00:00Z", "2026-12-25T18:59:58Z", "Started again", 2],
  ] as const)(
    "after a crash at 18:54: %s, started %s, last start command %s: %s",
    async (runtime_state, started_at, commandAt, label, times) => {
      signIn();
      const applied = makeResourceServer().applied_resources;
      if (applied == null) throw new Error("Missing applied resources fixture");
      serve({
        runtime_state,
        last_command:
          commandAt === null
            ? null
            : makeLastCommand({ action: "start", status: "succeeded", created_at: commandAt }),
        last_crash: {
          at: "2026-12-25T18:54:00Z",
          exit_code: 143,
          oom: false,
          decision: "restarted",
        },
        last_exit: { reason: "exited", exit_code: 143, occurred_at: "2026-12-25T18:54:00Z" },
        applied_resources: {
          ...applied,
          container: started_at === null ? null : { id: "c0ffee0123456789", started_at },
        },
      });
      renderApp(`/servers/${SERVER_ID}`);
      await screen.findByRole("heading", { name: "Console" });
      // One line for both records of the same event.
      expect(document.querySelectorAll("[data-exit-history]")).toHaveLength(1);
      const row = document.querySelector<HTMLElement>("[data-exit-history]") as HTMLElement;
      for (const text of [
        "Automatic restart scheduled",
        "Restarted automatically",
        "Started again",
      ]) {
        if (text === label) expect(row).toHaveTextContent(text);
        else expect(row).not.toHaveTextContent(text);
      }
      expect(row).toHaveTextContent(/Last crash.*Exit code 143/);
      expect(row.querySelectorAll("time")).toHaveLength(times);
      expect(row.querySelector('time[datetime="2026-12-25T18:54:00Z"]')).not.toBeNull();
      expect(within(row).getByRole("link", { name: "Crash history" })).toHaveAttribute(
        "href",
        `/servers/${SERVER_ID}/activity?event=server%3Acrashed`,
      );
    },
  );

  it("keeps the crash history away from viewers without the activity permission", async () => {
    signIn(makeUser({ root_admin: false }));
    serve({
      access: "subuser",
      effective_permissions: ["server.details.read", "server.console.read"],
      last_crash: {
        at: "2026-12-25T18:54:00Z",
        exit_code: 1,
        oom: false,
        decision: "crash_locked",
      },
    });
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { name: "Console" });
    expect(document.querySelector("[data-exit-history]")).toHaveTextContent("Last crash");
    expect(screen.queryByRole("link", { name: "Crash history" })).toBeNull();
  });
});

describe("node incident on the server page (TASK-0434)", () => {
  const silent = {
    node_online: false,
    node_last_seen_at: new Date(Date.now() - 14 * 60_000).toISOString(),
    runtime_state: "unknown" as const,
  };

  // Task: TASK-0434 AC-01
  it("shows one callout between the header and the tabs, with the node for its admins", async () => {
    signIn();
    serve(silent);
    network.use(
      onGet("/api/application/nodes/{node_id}", () =>
        // TASK-0455: the panel's open window (D36) confirms the outage at once.
        json(
          makeNode({
            name: "hel-01",
            status: "offline",
            last_seen_at: silent.node_last_seen_at,
            last_outage_started_at: silent.node_last_seen_at,
            last_outage_ended_at: null,
          }),
        ),
      ),
    );
    renderApp(`/servers/${SERVER_ID}`);
    const callout = await waitFor(() => {
      const found = document.querySelector("[data-incident]");
      expect(found).toHaveTextContent(/Node hel-01 has not responded for 14 minutes/);
      return found as HTMLElement;
    });
    expect(within(callout).getByRole("link", { name: "Open node hel-01" })).toBeVisible();
    expect(within(callout).getByText("How to fix this")).toBeVisible();
    const tabs = screen.getByRole("navigation", { name: "Server sections" });
    const heading = screen.getByRole("heading", { level: 1, name: "Lobby" });
    expect(
      heading.compareDocumentPosition(callout) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(callout.compareDocumentPosition(tabs) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  // Task: TASK-0434 AC-01
  // Task: TASK-0455 AC-02b
  it("asks an owner without node access to tell the operator", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    // TASK-0455 review B1/B1a: without the node's stored window only two
    // minutes of this page's own watch confirm the silence; the calm note
    // until then.
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
    serve({ ...silent, owner_id: "usr_01jd0000000000000000000002" });
    renderApp(`/servers/${SERVER_ID}`);
    await waitFor(() =>
      expect(document.querySelector("[data-incident=calm]")).toHaveTextContent(
        "The node of this server is not reporting right now",
      ),
    );
    expect(document.querySelector("[data-incident=node]")).toBeNull();
    await act(async () => {
      vi.advanceTimersByTime(INCIDENT_CALM_MS);
    });
    const callout = await waitFor(() => {
      const found = document.querySelector("[data-incident]");
      expect(found).toHaveTextContent(/The node of this server has not responded for/);
      return found as HTMLElement;
    });
    expect(callout).toHaveTextContent("Please let the operator of this panel know.");
    expect(within(callout).queryByRole("link")).toBeNull();
  });

  // Task: TASK-0434 AC-01
  it("leaves a node in maintenance to its own notice", async () => {
    signIn();
    serve({ ...silent, node_maintenance: true });
    renderApp(`/servers/${SERVER_ID}`);
    await screen.findByText("The node of this server is in maintenance");
    expect(document.querySelector("[data-incident]")).toBeNull();
  });
});

describe("recovery does not travel between servers (TASK-0434 review B1)", () => {
  // Task: TASK-0434 AC-02
  it("shows B's open incident after A recovered, not A's recovery line", async () => {
    const B_ID = "srv_01jd0000000000000000000002";
    const B_NODE = "node_01jd0000000000000000000002";
    let aOnline = false;
    const since = new Date(Date.now() - 14 * 60_000).toISOString();
    signIn();
    network.use(
      onGet("/api/client/servers/{server_id}", ({ params }) =>
        params.server_id === SERVER_ID
          ? json(
              makeServer({
                node_online: aOnline,
                node_last_seen_at: aOnline ? new Date().toISOString() : since,
                runtime_state: aOnline ? "offline" : "unknown",
              }),
            )
          : json(
              makeServer({
                id: B_ID,
                name: "Survival",
                node_id: B_NODE,
                node_online: false,
                node_last_seen_at: since,
                runtime_state: "unknown",
              }),
            ),
      ),
      onGet("/api/application/nodes/{node_id}", ({ params }) =>
        // TASK-0455: open windows confirm the outages; A's return stores the
        // finished window, the only source of its recovery line.
        json(
          makeNode({
            id: params.node_id,
            name: params.node_id === B_NODE ? "still-down-b" : "back-a",
            ...(params.node_id !== B_NODE && aOnline
              ? {
                  status: "online" as const,
                  last_seen_at: new Date().toISOString(),
                  last_outage_started_at: since,
                  last_outage_ended_at: new Date().toISOString(),
                }
              : {
                  status: "offline" as const,
                  last_seen_at: since,
                  last_outage_started_at: since,
                  last_outage_ended_at: null,
                }),
          }),
        ),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    const { router, queryClient } = renderApp(`/servers/${SERVER_ID}`);
    await waitFor(() =>
      expect(document.querySelector("[data-incident=node]")).toHaveTextContent("back-a"),
    );
    aOnline = true;
    await queryClient.invalidateQueries();
    await waitFor(() =>
      expect(document.querySelector("[data-incident=recovered]")).toHaveTextContent(
        "back-a is reachable again",
      ),
    );
    await router.navigate({ to: "/servers/$serverId", params: { serverId: B_ID } });
    await waitFor(() =>
      expect(document.querySelector("[data-incident=node]")).toHaveTextContent(
        "Node still-down-b has not responded for 14 minutes",
      ),
    );
    expect(document.querySelector("[data-incident=recovered]")).toBeNull();
    expect(screen.queryByText(/reachable again/)).toBeNull();
  });
});
