// SPEC-0008 AC-14 (server activity, audit log), D4, P-UI-14, T-B07: the server
// activity page with its event filter and the D4 projection, and the admin
// audit log with its filters, every state and the permission gates.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ServerActivityEvent } from "@/features/activity/activity-model";
import { mockAuditLog, mockServerActivity } from "@/mocks/activity-webhooks";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/activity`;
const player = makeUser({
  id: "usr_01jd0000000000000000000002",
  username: "player",
  root_admin: false,
});

function serveServer(permissions: string[] = ["server.details.read", "server.activity.read"]) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ access: "subuser", effective_permissions: permissions as never })),
    ),
  );
}

function serveActivity(events: ServerActivityEvent[], requests: URLSearchParams[] = []) {
  network.use(
    onGet("/api/client/servers/{server_id}/activity", ({ request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const event = params.get("event");
      const matching = event === null ? events : events.filter((item) => item.event === event);
      const start = Number(params.get("cursor") ?? "0");
      const limit = Number(params.get("limit"));
      return json({
        data: matching.slice(start, start + limit),
        next_cursor: start + limit < matching.length ? String(start + limit) : null,
      });
    }),
  );
  return requests;
}

describe("server activity (D4, AC-14)", () => {
  // Task: TASK-0438 AC-01
  it("names subusers by e-mail when the viewer may read the subusers, never by ID", async () => {
    signIn(player);
    serveServer(["server.details.read", "server.activity.read", "server.subusers.read"]);
    network.use(
      onGet("/api/client/servers/{server_id}/subusers", () =>
        json({
          data: [
            {
              id: "sub_01jd0000000000000000000002",
              email: "mia@example.com",
              permissions: [],
              created_at: "2026-11-01T10:00:00Z",
              updated_at: "2026-11-01T10:00:00Z",
            },
          ],
        }),
      ),
    );
    serveActivity(mockServerActivity(SERVER_ID));
    const { user } = renderApp(PAGE);
    const list = await screen.findByRole("list", { name: "Activity of Lobby" });
    await waitFor(() =>
      expect(within(list).getAllByRole("article")[0]).toHaveTextContent(
        "mia@example.com uploaded 23 files over SFTP",
      ),
    );
    expect(list).not.toHaveTextContent("sub_01jd");
    // The ID stays in the details.
    const [sftp] = within(list).getAllByRole("article") as [HTMLElement];
    await user.click(within(sftp).getByRole("button", { name: /^Details:/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(within(details).getAllByText("sub_01jd0000000000000000000002").length).toBeGreaterThan(
      0,
    );
    // Times in the list: the clock time without seconds; the full stamp in the title.
    // Task: TASK-0438 AC-02
    const time = within(sftp).getByText(/^\d{1,2}:\d{2}(\s[AP]M)?$/u, { selector: "time" });
    expect(time).toHaveAttribute("datetime", "2026-11-24T10:05:00Z");
    expect(time.getAttribute("title")).toMatch(/:\d{2}:\d{2}/u);
  });

  // AC: SPEC-0008 AC-14
  it("shows membership IDs and the owner marker, never usr_ IDs, and node-reported events", async () => {
    signIn(player);
    serveServer();
    serveActivity(mockServerActivity(SERVER_ID));
    const { user } = renderApp(PAGE);
    const list = await screen.findByRole("list", { name: "Activity of Lobby" });
    const items = within(list).getAllByRole("article");
    expect(items.length).toBe(50);
    const [sftp, crash] = items as [HTMLElement, HTMLElement];
    // TASK-0286, TASK-0438: plain sentences; a subuser the viewer cannot look
    // up reads "Unknown subuser", its sub_ ID is raw data.
    // Task: TASK-0438 AC-01
    expect(sftp).toHaveTextContent("Unknown subuser uploaded 23 files over SFTP");
    expect(crash).toHaveTextContent("Lobby crashed · out of memory");
    expect(list).not.toHaveTextContent("sub_01jd");
    expect(within(list).getAllByText("Server owner").length).toBeGreaterThan(0);
    expect(list.textContent).not.toContain("usr_");
    await user.click(within(sftp).getByRole("button", { name: /^Details:/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(within(details).getAllByText("sub_01jd0000000000000000000002").length).toBeGreaterThan(
      0,
    );
    expect(within(details).getByText("(reported by the node)")).toBeInTheDocument();
    // No IP is sent in the server projection for a subuser (D4).
    expect(within(details).queryByText("IP address")).not.toBeInTheDocument();
    expect(details.textContent).not.toContain("usr_");
    await user.click(within(crash).getByRole("button", { name: /^Details:/ }));
    expect(within(details).getByText("Node Frankfurt-1")).toBeInTheDocument();
    expect(within(details).getByText("oom_killed")).toBeInTheDocument();
    expect(within(details).getByText("server:crashed")).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("renders recorded paths as text, never as markup (T-B07)", async () => {
    signIn(player);
    serveServer();
    serveActivity(mockServerActivity(SERVER_ID));
    const { container, user } = renderApp(PAGE);
    const list = await screen.findByRole("list", { name: "Activity of Lobby" });
    const sftp = within(list).getAllByRole("article")[0] as HTMLElement;
    await user.click(within(sftp).getByRole("button", { name: /^Details:/ }));
    expect(screen.getByText(/<img src=x onerror=alert\(1\)>\.yml/)).toBeInTheDocument();
    // The header shows the server's own picture; the markup added no element.
    expect(container.querySelector("img:not([data-slot=server-thumb])")).toBeNull();
    expect(container.querySelector("[onerror]")).toBeNull();
  });

  // AC: SPEC-0008 AC-14
  it("filters by event through the URL and the panel's event parameter", async () => {
    signIn(player);
    serveServer();
    const requests = serveActivity(mockServerActivity(SERVER_ID));
    const { user, router } = renderApp(PAGE);
    await screen.findByRole("list", { name: "Activity of Lobby" });
    await user.selectOptions(screen.getByLabelText("Event"), "server:crashed");
    await waitFor(() => expect(router.state.location.search).toEqual({ event: "server:crashed" }));
    const list = await screen.findByRole("list", { name: "Activity of Lobby" });
    await waitFor(() => expect(within(list).getAllByRole("article")).toHaveLength(1));
    expect(requests.at(-1)?.get("event")).toBe("server:crashed");
  });

  // AC: SPEC-0008 AC-14
  it("ignores an unknown event in the URL", async () => {
    signIn(player);
    serveServer();
    const requests = serveActivity(mockServerActivity(SERVER_ID));
    renderApp(`${PAGE}?event=server%3Aevil`);
    await screen.findByRole("list", { name: "Activity of Lobby" });
    expect(requests.every((params) => params.get("event") === null)).toBe(true);
  });

  // AC: SPEC-0008 AC-14
  it("loads older events and focuses the first new one", async () => {
    signIn(player);
    serveServer();
    const requests = serveActivity(mockServerActivity(SERVER_ID));
    const { user } = renderApp(PAGE);
    await screen.findByRole("list", { name: "Activity of Lobby" });
    await user.click(screen.getByRole("button", { name: "Load older activity" }));
    await waitFor(() => expect(screen.getAllByRole("article")).toHaveLength(62));
    expect(requests.at(-1)?.get("cursor")).toBe("50");
    const firstNew = screen.getAllByRole("article")[50] as HTMLElement;
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(firstNew).getByRole("button", { name: /^Details:/ }),
      ),
    );
    expect(screen.queryByRole("button", { name: "Load older activity" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("shows the empty, filtered-empty and error states", async () => {
    signIn(player);
    serveServer();
    serveActivity([]);
    const first = renderApp(PAGE);
    expect(await screen.findByText(/No activity recorded yet/)).toBeInTheDocument();
    first.unmount();

    renderApp(`${PAGE}?event=server%3Acrashed`);
    expect(await screen.findByText(/No events of this kind yet/)).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("offers a retry when the list fails", async () => {
    signIn(player);
    serveServer();
    network.use(onGet("/api/client/servers/{server_id}/activity", () => problem("internal")));
    const { user } = renderApp(PAGE);
    expect(await screen.findByText("The activity could not be loaded")).toBeInTheDocument();
    serveActivity(mockServerActivity(SERVER_ID));
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("list", { name: "Activity of Lobby" })).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("hides the tab and explains the missing permission", async () => {
    signIn(player);
    serveServer(["server.details.read"]);
    renderApp(PAGE);
    expect(
      await screen.findByText("You do not have permission to see the activity of this server."),
    ).toBeInTheDocument();
    const tabs = screen.getByRole("navigation", { name: "Server sections" });
    expect(within(tabs).queryByRole("link", { name: "Activity" })).not.toBeInTheDocument();
    expect(within(tabs).queryByRole("link", { name: "Webhooks" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("shows the Activity and Webhooks tabs with the permissions", async () => {
    signIn(player);
    serveServer(["server.details.read", "server.activity.read", "server.webhooks.read"]);
    serveActivity([]);
    renderApp(PAGE);
    const tabs = await screen.findByRole("navigation", { name: "Server sections" });
    await waitFor(() =>
      expect(within(tabs).getByRole("link", { name: "Activity" })).toBeInTheDocument(),
    );
    expect(within(tabs).getByRole("link", { name: "Webhooks" })).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("uses German sentences, not event keys", async () => {
    signIn(player);
    serveServer();
    serveActivity(mockServerActivity(SERVER_ID).slice(1, 2));
    renderApp(PAGE, { locale: "de" });
    const list = await screen.findByRole("list", { name: "Aktivität von Lobby" });
    expect(list).toHaveTextContent("Lobby ist abgestürzt · Arbeitsspeicher erschöpft");
    expect(list).not.toHaveTextContent("server:crashed");
  });
});

describe("admin audit log (D4, AC-14)", () => {
  function serveAudit(requests: URLSearchParams[] = []) {
    network.use(
      onGet("/api/application/activity", ({ request }) => {
        const params = new URL(request.url).searchParams;
        requests.push(params);
        const event = params.get("event");
        const all = mockAuditLog().filter((item) => event === null || item.event === event);
        return json({ data: all.slice(0, Number(params.get("limit"))), next_cursor: null });
      }),
    );
    return requests;
  }

  // AC: SPEC-0008 AC-14
  it("lists admin, account and server events with IPs", async () => {
    signIn();
    serveAudit();
    const { user } = renderApp("/admin/activity");
    const list = await screen.findByRole("list", { name: "Audit log" });
    expect(within(list).getAllByRole("article").length).toBeGreaterThan(4);
    // Failed sign-ins: four from one address collapse, the fifth address stays apart.
    const run = list.querySelector("[data-run]") as HTMLElement;
    expect(run).toHaveAttribute("data-run", "4");
    expect(run).toHaveTextContent("Sign-in as player failed");
    expect(within(run).getByText("2001:db8:85a3::8a2e:370:7334")).toBeInTheDocument();
    expect(within(list).getByText("198.51.100.23")).toBeInTheDocument();
    const settings = within(list).getAllByRole("article")[0] as HTMLElement;
    expect(settings).toHaveTextContent("admin changed the panel settings");
    await user.click(within(settings).getByRole("button", { name: /^Details:/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(
      within(details).getByText("mail.host, mail.port, activity.retention_days"),
    ).toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Audit log" })).toBeInTheDocument();
    // TASK-0253: Webhooks sits in the closed "Access" group until it is opened.
    fireEvent.click(within(nav).getByRole("button", { name: "Access" }));
    expect(await within(nav).findByRole("link", { name: "Webhooks" })).toBeInTheDocument();
  });

  // AC: SPEC-0008 AC-14
  it("applies the filter chips, the ID search and the period, and sends them to the panel", async () => {
    signIn();
    const requests = serveAudit();
    const { user, router } = renderApp("/admin/activity");
    await screen.findByRole("list", { name: "Audit log" });
    await user.selectOptions(screen.getByRole("combobox", { name: "Area" }), "admin");
    await user.selectOptions(
      screen.getByRole("combobox", { name: "Event" }),
      "admin:settings.update",
    );
    await user.type(screen.getByLabelText("Search by ID"), "usr_01jd0000000000000000000001");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await user.click(screen.getByRole("button", { name: /^Period/ }));
    await user.type(await screen.findByLabelText("From"), "2026-11-24T08:00");
    await user.click(screen.getByRole("button", { name: "Apply period" }));
    await waitFor(() =>
      expect(router.state.location.search).toMatchObject({
        scope: "admin",
        event: "admin:settings.update",
        actor_id: "usr_01jd0000000000000000000001",
      }),
    );
    await waitFor(() => expect(requests.at(-1)?.get("since")).not.toBeNull());
    const last = requests.at(-1);
    expect(last?.get("event")).toBe("admin:settings.update");
    expect(last?.get("scope")).toBe("admin");
    expect(last?.get("actor_id")).toBe("usr_01jd0000000000000000000001");
    // The account fixture uses Europe/Berlin, independently of the runner's zone.
    expect(last?.get("since")).toBe("2026-11-24T07:00:00.000Z");
    // The ID filter shows as a removable chip.
    const chips = screen.getByRole("list", { name: "Active ID filters" });
    expect(chips).toHaveTextContent("usr_01jd0000000000000000000001");
    await user.click(screen.getAllByRole("button", { name: "Reset filters" })[0] as HTMLElement);
    await waitFor(() => expect(router.state.location.search).toEqual({}));
  });

  // AC: SPEC-0008 AC-14
  it("routes a server ID from the search to server_id and other IDs to the subject", async () => {
    signIn();
    const requests = serveAudit();
    const { user, router } = renderApp("/admin/activity");
    await screen.findByRole("list", { name: "Audit log" });
    await user.type(screen.getByLabelText("Search by ID"), "srv_01jd0000000000000000000001");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ server_id: "srv_01jd0000000000000000000001" }),
    );
    await user.type(screen.getByLabelText("Search by ID"), "bkp_01jd0000000000000000000001");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() =>
      expect(requests.at(-1)?.get("subject_id")).toBe("bkp_01jd0000000000000000000001"),
    );
    expect(requests.at(-1)?.get("server_id")).toBe("srv_01jd0000000000000000000001");
    await user.click(
      screen.getByRole("button", {
        name: "Remove the filter Server srv_01jd0000000000000000000001",
      }),
    );
    await waitFor(() =>
      expect(router.state.location.search).toEqual({
        subject_id: "bkp_01jd0000000000000000000001",
      }),
    );
  });

  // AC: SPEC-0008 AC-14
  it("drops URL values outside the contract: the test-only event, long IDs, years past 9999 (L2)", async () => {
    signIn();
    const requests = serveAudit();
    const longId = `usr_0${"a".repeat(25)}`.replace("usr_", `${"u".repeat(40)}_`);
    renderApp(
      `/admin/activity?event=halvo%3Awebhook.test&actor_id=${longId}&since=%2B010000-01-01T00%3A00%3A00Z&until=2026-11-24T10%3A00%3A00Z`,
    );
    await screen.findByRole("list", { name: "Audit log" });
    const last = requests.at(-1);
    expect(last?.get("event")).toBeNull();
    expect(last?.get("actor_id")).toBeNull();
    expect(last?.get("since")).toBeNull();
    expect(last?.get("until")).toBe("2026-11-24T10:00:00.000Z");
  });

  // AC: SPEC-0008 AC-14
  it("refuses a year past 9999 at the date field", async () => {
    signIn();
    const requests = serveAudit();
    const { user } = renderApp("/admin/activity");
    await screen.findByRole("list", { name: "Audit log" });
    const before = requests.length;
    await user.click(screen.getByRole("button", { name: /^Period/ }));
    const from = await screen.findByLabelText("From");
    // A five-digit year is a valid datetime-local value in HTML, but not an RFC 3339 date-time.
    fireEvent.change(from, { target: { value: "10000-01-01T00:00" } });
    expect(from).toHaveValue("10000-01-01T00:00");
    await user.click(screen.getByRole("button", { name: "Apply period" }));
    expect(from).toHaveFocus();
    expect(from).toHaveAccessibleDescription("Enter a date with a year from 0000 to 9999.");
    expect(requests.length).toBe(before);
  });

  // AC: SPEC-0008 AC-14
  it("refuses a malformed ID at the field and focuses it", async () => {
    signIn();
    const requests = serveAudit();
    const { user } = renderApp("/admin/activity");
    await screen.findByRole("list", { name: "Audit log" });
    const before = requests.length;
    const search = screen.getByLabelText("Search by ID");
    await user.type(search, "lobby");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(search).toHaveAttribute("aria-invalid", "true");
    expect(search).toHaveFocus();
    expect(screen.getByText(/Enter a full ID such as srv_01jd/)).toBeInTheDocument();
    // The advanced filters validate each ID field the same way.
    await user.click(screen.getByRole("button", { name: /^Advanced/ }));
    await user.type(await screen.findByLabelText("Server ID"), "lobby");
    await user.click(screen.getByRole("button", { name: "Apply filters" }));
    const field = screen.getByLabelText("Server ID");
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(field).toHaveFocus();
    expect(screen.getByText(/Enter a full server ID/)).toBeInTheDocument();
    expect(requests.length).toBe(before);
  });

  // AC: SPEC-0008 AC-14
  it("shows the filtered-empty state and hides the page without permission", async () => {
    signIn();
    network.use(onGet("/api/application/activity", () => json({ data: [], next_cursor: null })));
    const first = renderApp("/admin/activity?scope=admin");
    expect(await screen.findByText(/No entries match these filters/)).toBeInTheDocument();
    first.unmount();

    signIn(player);
    renderApp("/admin/activity");
    expect(
      await screen.findByText("You do not have permission to read the audit log."),
    ).toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).queryByRole("link", { name: "Audit log" })).not.toBeInTheDocument();
  });
});
