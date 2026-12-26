// SPEC-0002 AC-38 and TASK-0435: the admin view of a server is part of the one
// server page `/servers/$serverId/*`; `/admin/servers/$serverId` redirects.
import { act, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DELETION_POLL_MS, INSTALL_POLL_MS } from "@/features/eggs/egg-queries";
import type { AdminServer, Server } from "@/lib/api";
import {
  makeAdminServer,
  makeEggRecord,
  makePaperDefinition,
  makeResourceServer,
  makeServer,
  makeUser,
  OWNER_PERMISSIONS,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const SETTINGS = `/servers/${SERVER_ID}/settings`;
const STARTUP = `/servers/${SERVER_ID}/startup`;

const OWNER = {
  id: "usr_01jd0000000000000000000001",
  username: "jonas",
  email: "jonas@example.com",
  email_verified: true,
  root_admin: true,
  suspended: false,
  suspended_at: null,
  setup_pending: false,
  has_password: true,
  mfa_enabled: true,
  roles: [],
  created_at: "2026-11-23T09:00:00Z",
};

/** The client copy of the server without the owner's reinstall, so reinstall is the admin's. */
function withoutClientReinstall(admin: AdminServer): Server {
  return {
    ...admin.server,
    access: "admin",
    effective_permissions: OWNER_PERMISSIONS.filter((key) => key !== "server.settings.reinstall"),
  };
}

beforeEach(() => {
  // The placement facts name the owner (admin.users.read).
  server.use(onGet("/api/application/users/{user_id}", () => json(OWNER)));
});

describe("one server page: the admin sections (AC-38, TASK-0435)", () => {
  // Task: TASK-0435 AC-01
  it.each([
    ["", "/settings", "server-admin"],
    ["?tab=overview", "/settings", "server-admin"],
    ["?tab=startup", "/startup", "server-startup"],
    ["?tab=ports", "/network", "server-ports"],
    ["?tab=databases", "/databases", "server-databases"],
    ["?tab=backups", "/backups", "server-backups"],
    ["?tab=lifecycle", "/settings", "server-lifecycle"],
  ])(
    "redirects /admin/servers/$serverId%s to the tab with the same sections",
    async (search, tab, hash) => {
      signIn();
      const admin = makeAdminServer();
      server.use(
        onGet("/api/application/servers/{server_id}", () => json(admin)),
        clientServerFor(admin),
      );
      const { router } = renderApp(`/admin/servers/${SERVER_ID}${search}`);
      await waitFor(() =>
        expect(router.state.location.pathname).toBe(`/servers/${SERVER_ID}${tab}`),
      );
      expect(router.state.location.hash).toBe(hash);
    },
  );

  // AC: SPEC-0002 AC-38
  it("shows install status, attempt, exit code, the escaped log tail and the truncation note", async () => {
    signIn();
    const admin = makeAdminServer();
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      clientServerFor(admin),
    );
    renderApp(SETTINGS);
    const install = await screen.findByRole("region", { name: "Install" });
    expect(install).toHaveTextContent("StateInstall failed");
    expect(install).toHaveTextContent("Exit code3");
    expect(install).toHaveTextContent("FailureThe install script failed.");
    // TASK-0293 AC-02: the attempt ID and the error code only behind a disclosure.
    const technical = within(install).getByText("Technical details").closest("details");
    expect(technical).not.toBeNull();
    expect(technical).not.toHaveAttribute("open");
    expect(technical).toHaveTextContent("Attemptcmd_01jd0000000000000000000009");
    expect(technical).toHaveTextContent("Error codeinstall_failed");
    const log = within(install).getByLabelText("Install log (last lines)");
    expect(log).toHaveAttribute("readonly");
    expect(log).toHaveValue("Downloading paper.jar\n<script>alert(1)</script>\nexit 3");
    expect(document.querySelector("main script")).toBeNull();
    expect(install).toHaveTextContent(/Only the last lines are kept; earlier output was cut off\./);
    // Task: TASK-0435 AC-01: the admin sections carry the quiet "Admin" tag.
    const group = screen.getByRole("region", { name: "Admin sections" });
    expect(within(group).getByText("Admin")).toBeInTheDocument();
    expect(group).toContainElement(install);
  });

  // AC: SPEC-0002 AC-38
  it("shows variables with hidden values only here, never in the URL or storage (S-13)", async () => {
    signIn();
    const admin = makeAdminServer();
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      clientServerFor(admin),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    const { queryClient, user } = renderApp(STARTUP);
    const variables = await screen.findByRole("region", { name: "Variables" });
    const rcon = await within(variables).findByLabelText("RCON password");
    expect(rcon).toHaveValue("EXAMPLE-hidden-value");
    expect(variables).toHaveTextContent("Owner access: Hidden · shown to admins only");
    const command = screen.getByRole("region", { name: "Image and command" });
    expect(within(command).getByRole("link", { name: "Open egg" })).toHaveAttribute(
      "href",
      `/admin/eggs/${PAPER_EGG_ID}`,
    );
    expect(within(command).getByText("Technical details").closest("details")).toHaveTextContent(
      `Egg ID${PAPER_EGG_ID}`,
    );
    expect(window.location.href).not.toContain("EXAMPLE-hidden-value");
    expect(JSON.stringify({ ...window.localStorage, ...window.sessionStorage })).not.toContain(
      "EXAMPLE-hidden-value",
    );
    // Page-local state only: never in the shared query cache, also not after leaving.
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE-hidden-value");
    await user.click(screen.getByRole("link", { name: "Overview" }));
    await screen.findAllByRole("link", { name: "Install and lifecycle (admin)" });
    expect(screen.queryByDisplayValue("EXAMPLE-hidden-value")).toBeNull();
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE-hidden-value");
  });

  // AC: SPEC-0002 AC-38
  it("reinstalls through the admin API after a confirmation and explains a 409", async () => {
    signIn();
    let answer: "server_installing" | "ok" = "server_installing";
    let reinstalls = 0;
    const admin = makeAdminServer({ install: { ...makeAdminServer().install, state: "failed" } });
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet("/api/client/servers/{server_id}", () => json(withoutClientReinstall(admin))),
      onPost("/api/application/servers/{server_id}/reinstall", () => {
        reinstalls += 1;
        return answer === "ok"
          ? json({ command_id: "cmd_01jd0000000000000000000010" }, 202)
          : problem(answer);
      }),
    );
    const { user } = renderApp(SETTINGS);
    const zone = await screen.findByRole("region", { name: "Danger zone" });
    await user.click(await within(zone).findByRole("button", { name: "Reinstall" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Reinstall Lobby?" });
    expect(dialog).toHaveTextContent("Files on the server are not deleted.");
    await user.click(within(dialog).getByRole("button", { name: "Reinstall" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("alert")).toHaveTextContent(
        "An install is already pending or running for this server.",
      ),
    );
    answer = "ok";
    await user.click(within(dialog).getByRole("button", { name: "Reinstall" }));
    expect(await screen.findByText("The reinstall was queued.")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(reinstalls).toBe(2);
  });

  // AC: SPEC-0002 AC-38
  it("disables the admin reinstall while an install is pending or running and keeps polling", async () => {
    // Only the polling interval is faked; Testing Library's waits keep real timeouts.
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    signIn();
    let calls = 0;
    const current = () =>
      makeAdminServer({
        install: { ...makeAdminServer().install, state: calls < 2 ? "running" : "succeeded" },
      });
    server.use(
      onGet("/api/application/servers/{server_id}", () => {
        calls += 1;
        return json(current());
      }),
      onGet("/api/client/servers/{server_id}", () => json(withoutClientReinstall(current()))),
    );
    renderApp(SETTINGS);
    const zone = await screen.findByRole("region", { name: "Danger zone" });
    expect(await within(zone).findByRole("button", { name: "Reinstall" })).toBeDisabled();
    await act(() => vi.advanceTimersByTimeAsync(INSTALL_POLL_MS));
    await waitFor(() =>
      expect(within(zone).getByRole("button", { name: "Reinstall" })).toBeEnabled(),
    );
    expect(calls).toBe(2);
    // Settled: no more polling.
    await act(() => vi.advanceTimersByTimeAsync(3 * INSTALL_POLL_MS));
    expect(calls).toBe(2);
  });

  it.each(["pending", "forced"] as const)(
    "follows a %s deletion until the server is gone (404)",
    async (state) => {
      vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
      signIn();
      let calls = 0;
      const admin = makeAdminServer({ deletion: { state, error_type: null } });
      server.use(
        onGet("/api/application/servers/{server_id}", () => {
          calls += 1;
          return calls < 4 ? json(admin) : problem("not_found");
        }),
        clientServerFor(admin),
      );
      renderApp(SETTINGS);
      // The client API hides the server (D32): the page reads it once itself,
      // then the admin sections do and follow the deletion.
      await waitFor(() => expect(calls).toBe(2));
      await screen.findByRole("heading", { level: 1, name: admin.server.name });
      await act(() => vi.advanceTimersByTimeAsync(DELETION_POLL_MS));
      await waitFor(() => expect(calls).toBe(3));
      await act(() => vi.advanceTimersByTimeAsync(DELETION_POLL_MS));
      expect(await screen.findByText("The server was deleted.")).toBeInTheDocument();
      expect(calls).toBe(4);
      // Gone: no more polling.
      await act(() => vi.advanceTimersByTimeAsync(3 * DELETION_POLL_MS));
      expect(calls).toBe(4);
    },
  );

  // AC: SPEC-0002 AC-38
  it("stops following a deletion once it failed", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    signIn();
    let calls = 0;
    const current = () =>
      makeAdminServer({
        deletion:
          calls < 3
            ? { state: "pending", error_type: null }
            : { state: "failed", error_type: "urn:halvo:problem:server_delete_timeout" },
      });
    server.use(
      onGet("/api/application/servers/{server_id}", () => {
        calls += 1;
        return json(current());
      }),
      clientServerFor(current),
    );
    renderApp(SETTINGS);
    // The page's own read and the first one of the admin sections (D32).
    await waitFor(() => expect(calls).toBe(2));
    expect(await screen.findAllByText("Being deleted")).not.toHaveLength(0);
    await act(() => vi.advanceTimersByTimeAsync(DELETION_POLL_MS));
    await waitFor(() => expect(calls).toBe(3));
    await act(() => vi.advanceTimersByTimeAsync(3 * DELETION_POLL_MS));
    expect(calls).toBe(3);
    // A root admin can retry from here.
    expect(screen.getByRole("button", { name: "Retry the deletion" })).toBeInTheDocument();
  });

  it.each([
    ["not_found", "This server does not exist."],
    ["forbidden", "You do not have permission to see the admin view of servers."],
    ["feature_unavailable", "This is not available yet."],
  ] as const)("explains %s in the admin sections", async (code, text) => {
    signIn();
    server.use(
      onGet("/api/application/servers/{server_id}", () => problem(code)),
      clientServerFor(makeAdminServer()),
    );
    renderApp(SETTINGS);
    const group = await screen.findByRole("region", { name: "Admin sections" });
    expect(await within(group).findByText(text)).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-38
  // Task: TASK-0435 AC-04
  it("does not ask the panel and shows no admin words without admin.servers.read", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    let adminCalls = 0;
    server.use(
      onGet("/api/application/servers/{server_id}", () => {
        adminCalls += 1;
        return problem("forbidden");
      }),
      onGet("/api/client/servers/{server_id}", () =>
        json(
          makeServer({
            access: "subuser",
            subuser_id: "sub_01jd0000000000000000000009",
            effective_permissions: ["server.details.read", "server.settings.rename"],
          }),
        ),
      ),
    );
    renderApp(SETTINGS);
    await screen.findByRole("region", { name: "About this server" });
    expect(screen.queryByRole("region", { name: "Admin sections" })).toBeNull();
    expect(screen.queryByText("Admin")).toBeNull();
    expect(screen.queryByText(/admin view|Lifecycle|External ID|Owner/i)).toBeNull();
    expect(adminCalls).toBe(0);
  });

  // Task: TASK-0435 AC-01
  it("links the overview's rail to the admin sections for admins only", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers/{server_id}", () => json(makeServer())),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    renderApp(`/servers/${SERVER_ID}`);
    // The rail renders once per layout (stacked and two columns); every copy links the same.
    const links = await screen.findAllByRole("link", { name: "Install and lifecycle (admin)" });
    for (const link of links) {
      expect(link).toHaveAttribute("href", `${SETTINGS}#server-install`);
    }
  });

  // TASK-0293 AC-01, TASK-0435 AC-05: placement and ownership in the settings tab.
  it("names node, owner, egg and install state without raw IDs", async () => {
    signIn();
    const admin = makeAdminServer();
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      clientServerFor(admin),
    );
    renderApp(SETTINGS);
    const facts = await screen.findByRole("region", { name: "Placement and ownership" });
    expect(await within(facts).findByRole("link", { name: "node-1" })).toHaveAttribute(
      "href",
      "/admin/nodes/node_01jd0000000000000000000001",
    );
    expect(await within(facts).findByRole("link", { name: "jonas" })).toHaveAttribute(
      "href",
      "/admin/users/usr_01jd0000000000000000000001",
    );
    expect(facts).toHaveTextContent("InstallationInstall failed");
    // No raw IDs in the facts (audit §3.2).
    expect(facts).not.toHaveTextContent("usr_01jd");
    expect(facts).not.toHaveTextContent("srv_01jd");
    // The lifecycle danger zone with transfer, suspension and deletion.
    const danger = document.querySelector("[data-danger-zone]");
    expect(danger).toHaveTextContent("Lifecycle");
    expect(within(danger as HTMLElement).getByRole("region", { name: "Transfer" })).toBeVisible();
    expect(
      within(danger as HTMLElement).getByRole("region", { name: "Status and deletion" }),
    ).toBeVisible();
  });

  // Task: TASK-0435 AC-01
  it("folds the admin sections on an admin's own server until asked, and remembers it", async () => {
    signIn();
    let adminCalls = 0;
    const admin = makeAdminServer();
    server.use(
      onGet("/api/application/servers/{server_id}", () => {
        adminCalls += 1;
        return json(admin);
      }),
      onGet("/api/client/servers/{server_id}", () => json(admin.server)),
    );
    const { user } = renderApp(SETTINGS);
    const group = await screen.findByRole("region", { name: "Admin sections" });
    const toggle = within(group).getByRole("switch", { name: "Show admin sections" });
    expect(toggle).not.toBeChecked();
    expect(within(group).queryByRole("region", { name: "Install" })).toBeNull();
    expect(adminCalls).toBe(0);
    await user.click(toggle);
    expect(await within(group).findByRole("region", { name: "Install" })).toBeInTheDocument();
    expect(adminCalls).toBe(1);
    // The owner's own form keeps name and description; the admin form adds owner and external ID.
    expect(screen.getByRole("form", { name: "Name and description" })).toBeInTheDocument();
    const ownership = within(group).getByRole("region", { name: "Owner and external ID" });
    expect(within(ownership).queryByLabelText("Name")).toBeNull();
    expect(within(ownership).getByLabelText("External ID")).toBeInTheDocument();
    // Another tab keeps the choice.
    await user.click(screen.getByRole("link", { name: "Startup" }));
    expect(await screen.findByRole("switch", { name: "Show admin sections" })).toBeChecked();
  });

  it("pins the save row of an admin section with unsaved changes", async () => {
    signIn();
    let saved = 0;
    const admin = makeAdminServer();
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      clientServerFor(admin),
      onPatch("/api/application/servers/{server_id}/details", () => {
        saved += 1;
        return problem("forbidden");
      }),
    );
    const { user } = renderApp(SETTINGS);
    const details = await screen.findByRole("region", { name: "Owner and external ID" });
    const external = within(details).getByRole("textbox", { name: "External ID" });
    await user.type(external, "billing-7");
    const row = details.querySelector("[data-save-row]");
    expect(row).toHaveAttribute("data-dirty", "true");
    expect(row).toHaveTextContent("Unsaved changes in this section");
    await user.clear(external);
    expect(row).not.toHaveAttribute("data-dirty");
    expect(saved).toBe(0);
  });

  // Task: TASK-0435 AC-05
  it("keeps the admin view for a delegated node admin without client access, widening nothing", async () => {
    const holder = makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false });
    const node = makeAdminServer().server.node_id;
    signIn(holder, [
      { permission: "admin.servers.read", scope: { all: false, node_ids: [node] } },
      { permission: "admin.servers.suspend", scope: { all: false, node_ids: [node] } },
    ]);
    const admin = makeAdminServer();
    let clientReads = 0;
    server.use(
      // Not theirs: the client API does not know the server for them (P-PERM-04).
      onGet("/api/client/servers/{server_id}", () => {
        clientReads += 1;
        return problem("not_found");
      }),
      onGet("/api/application/servers/{server_id}", () => json(admin)),
    );
    const { queryClient } = renderApp(`/admin/servers/${SERVER_ID}?tab=lifecycle`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    expect(await screen.findByRole("button", { name: "Suspend" })).toBeInTheDocument();
    // Only what the grants hold: no delete, no reinstall, no owner's forms.
    expect(screen.queryByRole("button", { name: "Delete server" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reinstall" })).toBeNull();
    expect(screen.queryByRole("form", { name: "Name and description" })).toBeNull();
    // The tab row offers the admin sections only (no console, files or schedules).
    const tabs = within(screen.getByRole("navigation", { name: "Server sections" }));
    expect(tabs.queryByRole("link", { name: "Files" })).toBeNull();
    expect(tabs.queryByRole("link", { name: "Schedules" })).toBeNull();
    expect(tabs.getByRole("link", { name: "Settings" })).toBeInTheDocument();
    expect(clientReads).toBeGreaterThan(0);
    // S-13: the frame keeps only the server, never the variable values.
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE-hidden-value");
  });
});

// TASK-0435 cross-review (2026-12-05): B1, B2, B3 and S1 as regression tests.
describe("one server page: review fixes", () => {
  // Task: TASK-0435 AC-05
  it("B1: the ownership form never undoes a name saved in the owner's form", async () => {
    signIn();
    const admin = makeAdminServer();
    let detailsBody: Record<string, unknown> | undefined;
    server.use(
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      clientServerFor(() => admin),
      onPatch("/api/client/servers/{server_id}/settings", async ({ request }) => {
        const body = await request.json();
        admin.server = { ...admin.server, ...(body.name !== undefined ? { name: body.name } : {}) };
        return json({ name: admin.server.name, description: admin.server.description ?? "" });
      }),
      onPatch("/api/application/servers/{server_id}/details", async ({ request }) => {
        detailsBody = (await request.json()) as Record<string, unknown>;
        if (typeof detailsBody.external_id === "string")
          admin.external_id = detailsBody.external_id;
        return json({
          id: SERVER_ID,
          name: admin.server.name,
          description: admin.server.description ?? "",
          external_id: admin.external_id ?? null,
          owner_id: admin.server.owner_id,
        });
      }),
    );
    const { user } = renderApp(SETTINGS);
    const ownership = await screen.findByRole("region", { name: "Owner and external ID" });
    const rename = screen.getByRole("form", { name: "Name and description" });
    await user.clear(within(rename).getByLabelText("Name"));
    await user.type(within(rename).getByLabelText("Name"), "Renamed Lobby");
    await user.click(within(rename).getByRole("button", { name: "Save" }));
    await screen.findByText("Settings saved.");
    const external = within(ownership).getByLabelText("External ID");
    await user.clear(external);
    await user.type(external, "new-external");
    await user.click(within(ownership).getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(detailsBody).toEqual({ external_id: "new-external" }));
    await within(ownership).findByText("Details saved.");
    await user.clear(external);
    await user.type(external, "next-external");
    await user.click(within(ownership).getByRole("button", { name: "Save details" }));
    await waitFor(() => expect(detailsBody?.external_id).toBe("next-external"));
    expect(detailsBody).toEqual({ external_id: "next-external" });
    expect(admin.server.name).toBe("Renamed Lobby");
  });

  // Task: TASK-0435 AC-02
  it.each([
    ["an old custom image", "ghcr.io/example/old:1", ["New image"], "New image"],
    ["labels the new egg orders differently", null, ["Java 17", "Java 21"], "Java 17"],
  ] as const)(
    "B2: an egg change sends the image the editor shows (%s)",
    async (_case, custom, images, shown) => {
      const OTHER = "egg_01jd0000000000000000000008";
      signIn();
      const admin = makeAdminServer({ custom_image: custom });
      admin.server = { ...admin.server, runtime_state: "offline", egg_id: PAPER_EGG_ID };
      server.use(
        onGet("/api/application/servers/{server_id}", () => json(admin)),
        clientServerFor(admin),
      );
      serveEggs([
        makeEggRecord({ id: PAPER_EGG_ID }),
        makeEggRecord({
          id: OTHER,
          definition: makePaperDefinition({
            name: "Other egg",
            images: images.map((label) => ({ label, ref: `ghcr.io/example/${label}:1` })),
          }),
        }),
      ]);
      let body: Record<string, unknown> | undefined;
      server.use(
        onPatch("/api/application/servers/{server_id}/startup", async ({ request }) => {
          body = (await request.json()) as Record<string, unknown>;
          return json({
            generation: 1,
            egg_id: OTHER,
            image_label: shown,
            custom_image: null,
            startup_label: "Default",
            reinstall_command_id: null,
          });
        }),
      );
      const { user } = renderApp(STARTUP);
      await user.selectOptions(await screen.findByLabelText("Egg", { exact: true }), OTHER);
      await waitFor(() =>
        expect(screen.getByLabelText("Image", { exact: true })).toHaveValue(shown),
      );
      await user.click(screen.getByRole("button", { name: "Save startup settings" }));
      await waitFor(() => expect(body).toBeDefined());
      expect(body).toMatchObject({ egg_id: OTHER, image_label: shown });
      expect(body).not.toHaveProperty("custom_image");
    },
  );

  // Task: TASK-0435 AC-05
  it("B3: a delegated node admin keeps the usage readings of the former admin page", async () => {
    const admin = makeAdminServer({ server: makeResourceServer() });
    signIn(makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false }), [
      { permission: "admin.servers.read", scope: { all: false, node_ids: [admin.server.node_id] } },
    ]);
    server.use(
      onGet("/api/client/servers/{server_id}", () => problem("not_found")),
      onGet("/api/application/servers/{server_id}", () => json(admin)),
    );
    const { queryClient } = renderApp(`/servers/${SERVER_ID}`);
    await screen.findByRole("heading", { level: 1, name: "Lobby" });
    await waitFor(() =>
      expect(document.querySelector("[data-usage-value=cpu]")).toHaveTextContent("182"),
    );
    // Still no server.* key: no console token was asked for, and S-13 holds.
    expect(serializedQueryCache(queryClient)).not.toContain("EXAMPLE-hidden-value");
  });

  it("S1: node facts follow the key on this server's node", async () => {
    const admin = makeAdminServer();
    const nodeA = admin.server.node_id;
    const nodeB = "node_01jd0000000000000000000002";
    admin.server = { ...admin.server, node_id: nodeB };
    signIn(makeUser({ id: "usr_01jd0000000000000000000007", root_admin: false }), [
      { permission: "admin.servers.read", scope: { all: false, node_ids: [nodeB] } },
      { permission: "admin.nodes.read", scope: { all: false, node_ids: [nodeA] } },
    ]);
    let nodeReads = 0;
    server.use(
      onGet("/api/client/servers/{server_id}", () => problem("not_found")),
      onGet("/api/application/servers/{server_id}", () => json(admin)),
      onGet("/api/application/nodes/{node_id}", () => {
        nodeReads += 1;
        return problem("forbidden");
      }),
    );
    renderApp(SETTINGS);
    const facts = await screen.findByRole("region", { name: "Placement and ownership" });
    expect(within(facts).queryByRole("link", { name: "Open node" })).toBeNull();
    expect(nodeReads).toBe(0);
  });
});
