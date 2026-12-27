// SPEC-0013 D10–D12, D34 (TASK-0125 AC 1, negative case 1): the egg feature
// notices and dialogs on the server page, driven by the console WebSocket.
import type { ServerFeatureDetectedFeature } from "@halvo/ws-types";
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Server } from "@/lib/api";
import { daemonPreflight, daemonProblem, onDaemonPut } from "@/mocks/daemon-http";
import {
  makeConsoleToken,
  makeEntry,
  makeFilesToken,
  makeServer,
  makeServerStartup,
  makeStartupVariable,
  makeUser,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

async function openServer(
  serverOverrides: Partial<Server> = {},
  {
    root = true,
    eulaExists = false,
    grants = [],
  }: { root?: boolean; eulaExists?: boolean; grants?: AdminGrants["grants"] } = {},
) {
  signIn(
    root ? makeUser() : makeUser({ root_admin: false, id: "usr_01jd0000000000000000000005" }),
    grants,
  );
  const powers: unknown[] = [];
  const patches: unknown[] = [];
  const puts: { path: string | null; mode: string | null; body: string }[] = [];
  const tokens: string[] = [];
  server.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(makeServer({ runtime_state: "offline", ...serverOverrides })),
    ),
    onPost("/api/client/servers/{server_id}/console-token", () => json(makeConsoleToken())),
    onPost("/api/client/servers/{server_id}/power", async ({ request }) => {
      powers.push(await request.json());
      return json({ command_id: "cmd_01jd0000000000000000000001" }, 202);
    }),
    onGet("/api/client/servers/{server_id}/startup", () =>
      json(
        makeServerStartup({
          variables: [
            makeStartupVariable({ env_name: "STEAM_ACC", name: "Steam token", value: "" }),
          ],
        }),
      ),
    ),
    onPatch("/api/client/servers/{server_id}/startup", async ({ request }) => {
      patches.push(await request.json());
      return json({ generation: 2, image_label: "Java 17" });
    }),
    onPost("/api/client/servers/{server_id}/files-token", async ({ request }) => {
      const { access } = await request.json();
      tokens.push(access);
      return json(makeFilesToken({ access }));
    }),
    daemonPreflight(),
    onDaemonPut("/api/servers/{server_id}/fs/content", async ({ request }) => {
      const url = new URL(request.url);
      const put = {
        path: url.searchParams.get("path"),
        mode: url.searchParams.get("mode"),
        body: await request.text(),
      };
      puts.push(put);
      if (put.mode === "replace") {
        return eulaExists ? json(makeEntry({ name: "eula.txt" })) : daemonProblem("not_found");
      }
      if (eulaExists) return daemonProblem("file_exists");
      return json(makeEntry({ name: "eula.txt" }), 201);
    }),
  );
  const app = renderApp(`/servers/${SERVER_ID}`);
  await screen.findByRole("heading", { name: "Console" });
  await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(0));
  const ws = FakeWebSocket.latest();
  act(() => {
    ws.open();
    ws.receive({
      type: "auth_ok",
      expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
      perms: [],
    });
    ws.receive({ type: "status", state: "offline" });
    ws.receive({ type: "output", lines: ["<b>Invalid server login token</b>"] });
  });
  const detect = (feature: ServerFeatureDetectedFeature) =>
    act(() => ws.receive({ type: "feature_detected", feature }));
  /** Drops the connection and lets the socket reconnect (1 s backoff), up to the first status. */
  const reconnect = async (state: "offline" | "running") => {
    const before = FakeWebSocket.instances.length;
    act(() => FakeWebSocket.latest().serverClose(1006));
    await waitFor(() => expect(FakeWebSocket.instances.length).toBeGreaterThan(before), {
      timeout: 5_000,
    });
    const next = FakeWebSocket.latest();
    act(() => {
      next.open();
      next.receive({
        type: "auth_ok",
        expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
        perms: [],
      });
      next.receive({ type: "status", state });
    });
    return next;
  };
  return { ...app, ws, detect, reconnect, powers, patches, puts, tokens };
}

function notice(feature: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(`[data-feature="${feature}"]`);
  if (element === null) throw new Error(`no notice for ${feature}`);
  return element;
}

describe("egg feature notices (D11, D34)", () => {
  // AC: SPEC-0013 AC-06
  it("shows a notice per detected feature, idempotently, and opens no dialog by itself (T-E01)", async () => {
    const { detect } = await openServer();
    detect("eula");
    detect("eula");
    detect("pid_limit");
    expect(await screen.findByText("The Minecraft EULA needs to be accepted")).toBeInTheDocument();
    expect(document.querySelectorAll("[data-feature]")).toHaveLength(2);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    // The console line stays text: no element from its markup.
    expect(document.querySelector("b")).toBeNull();
  });

  // AC: SPEC-0013 AC-06
  it("drops an unknown feature id", async () => {
    const { ws } = await openServer();
    act(() => ws.receive({ type: "feature_detected", feature: "format_disk" } as never));
    expect(document.querySelectorAll("[data-feature]")).toHaveLength(0);
  });

  // AC: SPEC-0013 AC-06
  it("keeps a hidden notice hidden on a resend and clears every notice at the next start", async () => {
    const { detect, ws, user } = await openServer();
    detect("pid_limit");
    await user.click(
      within(await waitFor(() => notice("pid_limit"))).getByRole("button", {
        name: "Hide until the next start",
      }),
    );
    expect(document.querySelector('[data-feature="pid_limit"]')).toBeNull();
    // D34: a reconnect resends the set after the backlog.
    detect("pid_limit");
    expect(document.querySelector('[data-feature="pid_limit"]')).toBeNull();
    detect("eula");
    await waitFor(() => notice("eula"));
    act(() => ws.receive({ type: "status", state: "starting" }));
    await waitFor(() => expect(document.querySelectorAll("[data-feature]")).toHaveLength(0));
    detect("pid_limit");
    await waitFor(() => notice("pid_limit"));
  });
});

describe("egg feature dialogs (D12)", () => {
  // AC: SPEC-0013 AC-06
  it("EULA: writes eula=true (create after not_found) and starts the stopped server", async () => {
    const { detect, user, puts, powers } = await openServer();
    detect("eula");
    await user.click(
      within(await waitFor(() => notice("eula"))).getByRole("button", { name: "Review" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "The Minecraft EULA needs to be accepted",
    });
    expect(within(dialog).getByRole("link", { name: /Read the Minecraft EULA/ })).toHaveAttribute(
      "href",
      "https://aka.ms/MinecraftEULA",
    );
    await user.click(
      within(dialog).getByRole("button", { name: "I accept the EULA, start the server" }),
    );
    await waitFor(() => expect(powers).toEqual([{ action: "start" }]));
    expect(puts.map((put) => [put.path, put.mode, put.body])).toEqual([
      ["eula.txt", "replace", "eula=true\n"],
      ["eula.txt", "create", "eula=true\n"],
    ]);
    expect(
      await screen.findByText("The EULA was accepted and the server is starting."),
    ).toBeInTheDocument();
    expect(document.querySelector('[data-feature="eula"]')).toBeNull();
  });

  // AC: SPEC-0013 AC-06
  it("Java version: switches the image label and restarts a running server", async () => {
    const { detect, ws, user, patches, powers } = await openServer({ runtime_state: "running" });
    act(() => ws.receive({ type: "status", state: "running" }));
    detect("java_version");
    await user.click(
      within(await waitFor(() => notice("java_version"))).getByRole("button", { name: "Review" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Java 21 (current)")).toBeChecked();
    await user.click(within(dialog).getByLabelText("Java 17"));
    await user.click(within(dialog).getByRole("button", { name: "Switch the image and restart" }));
    await waitFor(() => expect(powers).toEqual([{ action: "restart" }]));
    expect(patches).toEqual([{ image_label: "Java 17" }]);
  });

  // AC: SPEC-0013 AC-06
  it("GSLT: sets the write variable STEAM_ACC", async () => {
    const { detect, user, patches, powers } = await openServer();
    detect("gsl_token");
    await user.click(
      within(await waitFor(() => notice("gsl_token"))).getByRole("button", { name: "Review" }),
    );
    const dialog = await screen.findByRole("dialog");
    await user.click(
      await within(dialog).findByRole("button", { name: "Save the token and start" }),
    );
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Enter the token.");
    expect(patches).toEqual([]);
    await user.type(within(dialog).getByLabelText("Steam token"), "EXAMPLE-TOKEN");
    await user.click(within(dialog).getByRole("button", { name: "Save the token and start" }));
    await waitFor(() => expect(powers).toEqual([{ action: "start" }]));
    expect(patches).toEqual([{ variables: { STEAM_ACC: "EXAMPLE-TOKEN" } }]);
  });

  // AC: SPEC-0013 AC-06
  it("PID limit and disk space: information, with the admin link for admins", async () => {
    const { detect, user } = await openServer({
      resources: null,
      limits: { memory_mib: 1024, cpu_percent: 100, disk_mib: 2048 },
    });
    detect("pid_limit");
    detect("steam_disk_space");
    await user.click(
      within(await waitFor(() => notice("pid_limit"))).getByRole("button", { name: "Review" }),
    );
    const pid = await screen.findByRole("dialog");
    expect(within(pid).getByText(/a server may run at once is limited/)).toBeInTheDocument();
    expect(within(pid).getByRole("link", { name: "Open the server's resources" })).toHaveAttribute(
      "href",
      `/admin/servers/${SERVER_ID}`,
    );
    await user.click(within(pid).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(within(notice("steam_disk_space")).getByRole("button", { name: "Review" }));
    const disk = await screen.findByRole("dialog");
    expect(within(disk).getByText("The current disk usage is not known yet.")).toBeInTheDocument();
  });

  // Task: TASK-0592 AC-01
  it.each([
    [2048, "This server may run at most 2,048 processes and threads at once."],
    [undefined, "The number of processes and threads a server may run at once is limited."],
  ])(
    "PID limit: names the server's own limit (%s) and no number without one",
    async (pids, text) => {
      // A normal user: the limit of the node is not known to them.
      const { detect, user } = await openServer(
        {
          access: "subuser",
          effective_permissions: ["server.console.read"],
          limits: {
            memory_mib: 1024,
            cpu_percent: 100,
            disk_mib: 2048,
            ...(pids !== undefined ? { pids } : {}),
          },
        },
        { root: false },
      );
      detect("pid_limit");
      await user.click(
        within(await waitFor(() => notice("pid_limit"))).getByRole("button", { name: "Review" }),
      );
      const dialog = await screen.findByRole("dialog", {
        name: "The server reached its process limit",
      });
      expect(dialog).toHaveTextContent(text);
      if (pids === undefined) expect(dialog).not.toHaveTextContent(/\d/);
    },
  );

  // AC: SPEC-0013 AC-06
  it("without the permissions every dialog explains whom to ask and sends nothing", async () => {
    const { detect, user, puts, patches, powers } = await openServer(
      { access: "subuser", effective_permissions: ["server.console.read"] },
      { root: false },
    );
    const asks: [ServerFeatureDetectedFeature, RegExp][] = [
      ["eula", /You cannot change files of this server/],
      ["java_version", /You cannot change the image of this server/],
      ["gsl_token", /You cannot change the startup variables of this server/],
      ["pid_limit", /Only an admin can change the limits/],
      ["steam_disk_space", /Only an admin can change the limits/],
    ];
    for (const [feature, ask] of asks) {
      detect(feature);
      await user.click(
        within(await waitFor(() => notice(feature))).getByRole("button", { name: "Review" }),
      );
      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByText(ask)).toBeInTheDocument();
      expect(
        within(dialog)
          .getAllByRole("button")
          .map((button) => button.textContent),
      ).toEqual(["Close"]);
      await user.click(within(dialog).getByRole("button", { name: "Close" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    }
    expect([puts, patches, powers]).toEqual([[], [], []]);
  });
});

describe("a reconnect (D34, review M1)", () => {
  // AC: SPEC-0013 AC-06
  it("drops the old start's notices and closes their dialog; the daemon's resend brings back what is current", async () => {
    const { detect, reconnect, user, powers } = await openServer();
    detect("eula");
    await user.click(
      within(await waitFor(() => notice("eula"))).getByRole("button", { name: "Review" }),
    );
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    // The server restarted while the socket was down; the new start has no feature.
    const next = await reconnect("running");
    await waitFor(() => expect(document.querySelectorAll("[data-feature]")).toHaveLength(0));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // rv0125 N1: focus lands on the notice area, not on the page body.
    await waitFor(() =>
      expect(document.activeElement).toBe(document.querySelector("[data-feature-area]")),
    );
    expect(powers).toEqual([]);
    act(() => next.receive({ type: "feature_detected", feature: "pid_limit" }));
    await waitFor(() => notice("pid_limit"));
    expect(document.querySelector('[data-feature="eula"]')).toBeNull();
  });

  // AC: SPEC-0013 AC-06
  it("keeps a hidden notice hidden for the same state and forgets it when the state changed", async () => {
    const { detect, reconnect, user } = await openServer();
    detect("pid_limit");
    await user.click(
      within(await waitFor(() => notice("pid_limit"))).getByRole("button", {
        name: "Hide until the next start",
      }),
    );
    let next = await reconnect("offline");
    act(() => next.receive({ type: "feature_detected", feature: "pid_limit" }));
    expect(document.querySelector('[data-feature="pid_limit"]')).toBeNull();
    next = await reconnect("running");
    act(() => next.receive({ type: "feature_detected", feature: "pid_limit" }));
    await waitFor(() => notice("pid_limit"));
  });
});

describe("EULA permissions (review M2)", () => {
  function member(permissions: NonNullable<Server["effective_permissions"]>) {
    return {
      access: "subuser" as const,
      effective_permissions: ["server.console.read", ...permissions],
    };
  }

  async function openEula(...args: Parameters<typeof openServer>) {
    const opened = await openServer(...args);
    opened.detect("eula");
    await opened.user.click(
      within(await waitFor(() => notice("eula"))).getByRole("button", { name: "Review" }),
    );
    return { ...opened, dialog: await screen.findByRole("dialog") };
  }

  // AC: SPEC-0013 AC-06
  it("asks without server.files.read, even with update, and requests no token", async () => {
    const { dialog, tokens, puts } = await openEula(
      member(["server.files.update", "server.files.create"]),
      { root: false },
    );
    expect(within(dialog).getByText(/You cannot change files of this server/)).toBeInTheDocument();
    expect(within(dialog).queryByRole("button", { name: /I accept the EULA/ })).toBeNull();
    expect([tokens, puts]).toEqual([[], []]);
  });

  // AC: SPEC-0013 AC-06
  it("with read and update only, never creates eula.txt and explains a missing file", async () => {
    const { dialog, user, puts, powers } = await openEula(
      member(["server.files.read", "server.files.update"]),
      { root: false },
    );
    await user.click(within(dialog).getByRole("button", { name: /I accept the EULA/ }));
    expect(
      await within(dialog).findByText(/eula\.txt does not exist yet, and you cannot create files/),
    ).toBeInTheDocument();
    expect(puts.map((put) => put.mode)).toEqual(["replace"]);
    expect(powers).toEqual([]);
    expect(within(dialog).queryByRole("button", { name: /I accept the EULA/ })).toBeNull();
  });

  // AC: SPEC-0013 AC-06
  it("with read and create only, creates a missing eula.txt and explains an existing one", async () => {
    const created = await openEula(member(["server.files.read", "server.files.create"]), {
      root: false,
    });
    await created.user.click(
      within(created.dialog).getByRole("button", { name: "I accept the EULA" }),
    );
    expect(
      await screen.findByText("The EULA was accepted. It applies at the next start of the server."),
    ).toBeInTheDocument();
    expect(created.puts.map((put) => put.mode)).toEqual(["create"]);
  });

  // AC: SPEC-0013 AC-06
  it("with read and create only, asks when eula.txt already exists", async () => {
    const { dialog, user, puts } = await openEula(
      member(["server.files.read", "server.files.create"]),
      { root: false, eulaExists: true },
    );
    await user.click(within(dialog).getByRole("button", { name: "I accept the EULA" }));
    expect(
      await within(dialog).findByText(
        /eula\.txt already exists, and you cannot change existing files/,
      ),
    ).toBeInTheDocument();
    expect(puts.map((put) => put.mode)).toEqual(["create"]);
  });

  // AC: SPEC-0013 AC-06
  it("names a start for a stopped server and a restart for a running one (review L1)", async () => {
    const { detect, ws, user } = await openServer();
    detect("gsl_token");
    await user.click(
      within(await waitFor(() => notice("gsl_token"))).getByRole("button", { name: "Review" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(
      await within(dialog).findByRole("button", { name: "Save the token and start" }),
    ).toBeInTheDocument();
    act(() => ws.receive({ type: "status", state: "running" }));
    expect(
      await within(dialog).findByRole("button", { name: "Save the token and restart" }),
    ).toBeInTheDocument();
  });
});

describe("Hytale sign-in (D35, T-E02)", () => {
  const VERIFY = "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=";
  const NAME = "Weltenbummler";
  type Opened = Awaited<ReturnType<typeof openServer>>;
  const detectCode = ({ ws }: Pick<Opened, "ws">, code?: string) =>
    act(() =>
      ws.receive({
        type: "feature_detected",
        feature: "hytale_oauth",
        ...(code === undefined ? {} : { params: { user_code: code } }),
      }),
    );
  async function openDialog({ user }: Opened) {
    await user.click(
      within(await waitFor(() => notice("hytale_oauth"))).getByRole("button", { name: "Review" }),
    );
    return await screen.findByRole("dialog");
  }
  const code = () => document.querySelector("[data-user-code]")?.textContent;
  const subuser = (...permissions: NonNullable<Server["effective_permissions"]>) => ({
    name: NAME,
    access: "subuser" as const,
    effective_permissions: ["server.console.read" as const, ...permissions],
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  // Task: TASK-0572 AC-01
  // AC: SPEC-0013 AC-10
  it.each([
    ["the owner", { name: NAME, access: "owner" as const }, false],
    ["a root admin on their own server", { name: NAME, access: "owner" as const }, true],
    ["a subuser with console commands", subuser("server.console.command"), false],
  ])("shows the code, copy and the constant link to %s", async (_who, overrides, root) => {
    const opened = await openServer(overrides, { root });
    detectCode(opened, "ABCD-EFGH");
    expect(
      await screen.findByText("The server is waiting for a Hytale account sign-in."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent("ABCD-EFGH");
    const dialog = await openDialog(opened);
    expect(dialog).toHaveTextContent(NAME);
    expect(within(dialog).getByRole("status", { name: "Sign-in code" })).toHaveTextContent(
      "ABCD-EFGH",
    );
    const link = within(dialog).getByRole("link", { name: /Open the Hytale page/ });
    expect(link).toHaveAttribute("href", `${VERIFY}ABCD-EFGH`);
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    await opened.user.click(within(dialog).getByRole("button", { name: "Copy code" }));
    expect(await within(dialog).findByText("Copied")).toBeInTheDocument();
    expect(await navigator.clipboard.readText()).toBe("ABCD-EFGH");
    await opened.user.click(within(dialog).getByRole("button", { name: "Later" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // "Later" keeps the notice.
    expect(within(notice("hytale_oauth")).getByRole("button", { name: "Review" })).toHaveFocus();
  });

  // Task: TASK-0572 AC-01
  // AC: SPEC-0013 AC-10
  it.each([
    ["a read-only subuser", subuser(), false],
    ["a root admin on a tenant's server", { access: "admin" as const }, true],
    // A tenant can add anyone as a subuser by email, without their consent.
    ["a root admin added as a subuser", subuser("server.console.command"), true],
    ["a caller the panel did not describe", { access: undefined }, true],
  ])("shows %s the notice only", async (_who, overrides, root) => {
    const opened = await openServer(overrides as Partial<Server>, { root });
    detectCode(opened, "ABCD-EFGH");
    const element = await waitFor(() => notice("hytale_oauth"));
    expect(element).toHaveTextContent(/waiting for its operator to sign in to Hytale/);
    expect(within(element).queryByRole("button", { name: "Review" })).toBeNull();
    expect(within(element).queryByRole("link")).toBeNull();
    expect(document.documentElement.outerHTML).not.toContain("ABCD-EFGH");
  });

  // Task: TASK-0572 AC-01
  it("shows an admin role holder added as a subuser the notice only", async () => {
    const opened = await openServer(subuser("server.console.command"), {
      root: false,
      grants: [{ permission: "admin.servers.read", scope: { all: true, node_ids: [] } }],
    });
    detectCode(opened, "ABCD-EFGH");
    const element = await waitFor(() => notice("hytale_oauth"));
    expect(element).toHaveTextContent(/waiting for its operator to sign in to Hytale/);
    expect(within(element).queryByRole("button", { name: "Review" })).toBeNull();
    expect(document.documentElement.outerHTML).not.toContain("ABCD-EFGH");
  });

  // Task: TASK-0572 AC-01
  it("keeps the notice hidden for a viewer without the sign-in until the next start", async () => {
    const opened = await openServer(subuser(), { root: false });
    detectCode(opened, "AAAA-1111");
    await waitFor(() => notice("hytale_oauth"));
    await opened.user.click(screen.getByRole("button", { name: "Hide until the next start" }));
    detectCode(opened, "BBBB-2222");
    detectCode(opened, "CCCC-3333");
    expect(document.querySelector("[data-feature]")).toBeNull();
    act(() => opened.ws.receive({ type: "status", state: "starting" }));
    detectCode(opened, "DDDD-4444");
    await waitFor(() => notice("hytale_oauth"));
  });

  // Task: TASK-0572 AC-01
  it("replaces the code in the open dialog and shows a hidden notice for a new code only", async () => {
    const opened = await openServer({ access: "owner" });
    detectCode(opened, "AAAA-1111");
    const dialog = await openDialog(opened);
    detectCode(opened, "BBBB-2222");
    expect(code()).toBe("BBBB-2222");
    expect(within(dialog).getByRole("link")).toHaveAttribute("href", `${VERIFY}BBBB-2222`);
    await opened.user.click(within(dialog).getByRole("button", { name: "Later" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // The button says what brings the notice back.
    expect(screen.queryByRole("button", { name: "Hide until the next start" })).toBeNull();
    await opened.user.click(screen.getByRole("button", { name: "Hide until the next code" }));
    expect(document.querySelector("[data-feature]")).toBeNull();
    // The daemon resends the latest code to every new connection.
    const next = await opened.reconnect("offline");
    detectCode({ ws: next }, "BBBB-2222");
    expect(document.querySelector("[data-feature]")).toBeNull();
    detectCode({ ws: next }, "CCCC-3333");
    await waitFor(() => notice("hytale_oauth"));
  });

  // Task: TASK-0572 AC-01
  it("drops the code with the next start, after which an event without a code explains itself", async () => {
    const opened = await openServer({ access: "owner" });
    detectCode(opened, "ABCD-EFGH");
    await openDialog(opened);
    act(() => opened.ws.receive({ type: "status", state: "starting" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(document.querySelector("[data-feature]")).toBeNull();
    detectCode(opened);
    const dialog = await openDialog(opened);
    expect(dialog).toHaveTextContent(/its code did not arrive/);
    expect(within(dialog).queryByRole("link")).toBeNull();
    expect(code()).toBeUndefined();
  });

  // Task: TASK-0572 AC-01
  it("drops the notice and the code 15 minutes after it arrived", async () => {
    const opened = await openServer({ access: "owner" });
    vi.useFakeTimers();
    detectCode(opened, "ABCD-EFGH");
    act(() => vi.advanceTimersByTime(15 * 60_000 - 1));
    expect(document.querySelector('[data-feature="hytale_oauth"]')).not.toBeNull();
    act(() => vi.advanceTimersByTime(1));
    expect(document.querySelector('[data-feature="hytale_oauth"]')).toBeNull();
  });

  // Task: TASK-0572 AC-02
  it("sends the code nowhere and logs nothing", async () => {
    const written: unknown[] = [];
    for (const method of ["log", "info", "warn", "error", "debug"] as const) {
      vi.spyOn(console, method).mockImplementation((...args) => void written.push(args));
    }
    const requests: string[] = [];
    const record = async ({ request }: { request: Request }) => {
      const copy = request.clone();
      requests.push(`${copy.url} ${await copy.text()}`);
    };
    const opened = await openServer({ access: "owner" });
    server.events.on("request:start", record);
    try {
      detectCode(opened, "ABCD-EFGH");
      const dialog = await openDialog(opened);
      await opened.user.click(within(dialog).getByRole("button", { name: "Copy code" }));
      await opened.user.click(within(dialog).getByRole("button", { name: "Later" }));
    } finally {
      server.events.removeListener("request:start", record);
    }
    const stored = JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href]);
    for (const text of [
      JSON.stringify(written),
      requests.join("\n"),
      stored,
      opened.ws.sent.join("\n"),
    ]) {
      expect(text).not.toContain("ABCD-EFGH");
    }
  });
});
