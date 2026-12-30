// TASK-0596 AC-01: the settings of a node's daemon show what the node did with
// the last change and why, keep unsaved edits through every refresh, and offer
// only what the viewer may change.
import { act, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Node, Schemas } from "@/lib/api";
import { makeResourceNode, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { deferred } from "@/test/deferred";
import { server as network } from "@/test/msw";
import { serveAdminServers } from "@/test/servers";

type Settings = Schemas["NodeDaemonSettings"];
type Row = Schemas["NodeDaemonSettingRow"];
type Update = Schemas["NodeDaemonSettingsUpdate"];

const ID = "node_01jd0000000000000000000001";
const PAGE = `/admin/nodes/${ID}?tab=settings`;
const scope = { all: true, node_ids: [] };
const MANAGER: AdminGrants["grants"] = [
  { permission: "admin.nodes.read", scope },
  { permission: "admin.nodes.manage", scope },
];

const row = (name: string, value: string | null, more: Partial<Row> = {}): Row => ({
  name,
  value,
  source: "default",
  scope: "panel",
  locked: false,
  env_key: `HALVOD_${name.toUpperCase()}`,
  ...more,
});

const NONE: Settings["configured"] = {
  listen: null,
  sftp_listen: null,
  log_level: null,
  log_max_size_mib: null,
  log_max_file: null,
  installer_memory_mib: null,
  timezone: null,
  cpu_burst: null,
  disk_check_interval_seconds: null,
  search_skip: null,
  pull_timeout_seconds: null,
  pull_max_bytes: null,
  trusted_proxies: null,
  edge: null,
  extra_origins: null,
};

function makeSettings(more: Partial<Settings> = {}): Settings {
  return {
    configured: NONE,
    effective: [
      row("listen", ":8443"),
      row("timezone", "Europe/Vienna"),
      row("installer_memory_mib", "1024m"),
      row("pull_max_bytes", "10737418240"),
      row("trusted_proxies", "", { scope: "root" }),
      row("tls_acme_challenge", "http-01", {
        source: "env",
        scope: "local",
        locked: true,
        env_key: "HALVOD_TLS_ACME_CHALLENGE",
      }),
      row("node_key", null, { source: "env", scope: "local", locked: true }),
    ],
    status: "applied",
    rejected_fields: [],
    open_listeners: [],
    ...more,
  };
}

/** The panel's answers; `state` changes between two polls. */
function serve(initial: Settings, node: Partial<Node> = {}) {
  const state = {
    settings: initial,
    node: makeResourceNode({ id: ID, ...node }),
    bodies: [] as Update[],
    refuse: undefined as (() => ReturnType<typeof problem>) | undefined,
  };
  serveAdminServers([]);
  network.use(
    onGet("/api/application/nodes/{node_id}", () => json(state.node)),
    onGet("/api/application/nodes/{node_id}/daemon-settings", () => json(state.settings)),
    onPatch("/api/application/nodes/{node_id}/daemon-settings", async ({ request }) => {
      const body = await request.json();
      state.bodies.push(body);
      const refusal = state.refuse?.();
      if (refusal !== undefined) return refusal;
      state.settings = {
        ...state.settings,
        status: "pending",
        rejected_fields: [],
        configured: { ...state.settings.configured, ...body },
      };
      return json(state.settings);
    }),
  );
  return state;
}

const section = async () => {
  await screen.findByRole("region", { name: "Containers and logs" });
  return within(screen.getByRole("region", { name: "Daemon" }));
};
const inMinutes = (minutes: number) => new Date(Date.now() + minutes * 60_000).toISOString();
const stateOf = () => document.querySelector<HTMLElement>("[data-daemon-state]");

afterEach(() => {
  vi.restoreAllMocks();
});

describe("the state of a change", () => {
  // Task: TASK-0596 AC-01
  it("goes from pending to applied by itself and announces both", async () => {
    signIn();
    const state = serve(makeSettings());
    const { user } = renderApp(PAGE);
    const daemon = await section();
    expect(stateOf()).toHaveTextContent("In force");
    const memory = daemon.getByLabelText("Memory for installations (MiB)");
    await user.type(memory, "2048");
    await user.click(daemon.getByRole("button", { name: "Save containers and logs" }));
    await waitFor(() => expect(stateOf()).toHaveTextContent("The node is applying the change"));
    expect(stateOf()).toHaveAttribute("role", "status");
    expect(state.bodies).toEqual([{ installer_memory_mib: 2048 }]);
    // Until the node answers, its old value counts.
    expect(document.querySelector("[data-in-force=installer_memory_mib]")).toHaveTextContent(
      /In force on the node: 1024$/,
    );
    state.settings = { ...state.settings, status: "applied" };
    // The page polls; nothing is clicked.
    await waitFor(() => expect(stateOf()).toHaveTextContent("In force"));
    expect(memory).toHaveValue(2048);
    expect(document.querySelector("[data-in-force=installer_memory_mib]")).toBeNull();
  });

  // The node answers for a change before it reports the values in force.
  // Task: TASK-0596 AC-01
  it("asks on after the answer until the node reports the new value", async () => {
    signIn();
    const configured = { ...NONE, installer_memory_mib: 2048 };
    const state = serve(makeSettings({ configured, status: "pending" }));
    renderApp(PAGE);
    await section();
    const reported = () => document.querySelector("[data-daemon-value=installer_memory_mib]");
    state.settings = { ...state.settings, status: "applied" };
    await waitFor(() => expect(stateOf()).toHaveTextContent("In force"));
    expect(reported()).toHaveTextContent("1024");
    state.settings = {
      ...state.settings,
      effective: [row("installer_memory_mib", "2048m", { source: "remote" })],
    };
    await waitFor(() => expect(reported()).toHaveTextContent("2048"));
  });

  // Task: TASK-0596 AC-01
  it("names every refused field with its reason, above and at the field", async () => {
    signIn();
    serve(
      makeSettings({
        status: "rejected",
        configured: { ...NONE, timezone: "Mars/Olympus" },
        rejected_fields: [
          { field: "timezone", code: "daemon_timezone_unknown" },
          { field: "upload_limit_mib", code: "daemon_setting_out_of_range" },
        ],
      }),
    );
    const { user } = renderApp(PAGE);
    const daemon = await section();
    const notice = stateOf();
    expect(notice).toHaveTextContent("The node refused the change");
    expect(notice).toHaveTextContent("It keeps all its previous values.");
    expect(notice?.querySelector("[data-rejected-field=timezone]")).toHaveTextContent(
      "Time zone of the servers: The node does not know this time zone.",
    );
    expect(notice?.querySelector("[data-rejected-field=upload_limit_mib]")).toHaveTextContent(
      "upload_limit_mib: The node cannot use this value",
    );
    const zone = daemon.getByRole("combobox", { name: "Time zone of the servers" });
    expect(zone).toHaveValue("Mars/Olympus");
    expect(zone).toHaveAttribute("aria-invalid", "true");
    expect(zone).toHaveAccessibleDescription(/Refused by the node: The node does not know/);
    expect(zone).toHaveAccessibleDescription(/In force on the node: Europe\/Vienna/);
    // The refusal belongs to the saved value, not to a new one.
    await user.type(zone, "x");
    expect(zone).toHaveAttribute("aria-invalid", "false");
    expect(document.querySelector("[data-rejected=timezone]")).toBeNull();
  });

  // Task: TASK-0596 AC-01
  it("says why a change was taken back and refreshes the node's address", async () => {
    signIn();
    const state = serve(
      makeSettings({ status: "pending", configured: { ...NONE, listen: ":9443" } }),
      { public_url: "https://node.example.com:9443" },
    );
    const { queryClient } = renderApp(PAGE);
    await section();
    // In the header of the page and in the settings.
    expect(await screen.findAllByText(/node\.example\.com:9443/)).toHaveLength(2);
    state.settings = {
      ...state.settings,
      status: "rolled_back",
      configured: { ...NONE, listen: ":9443", installer_memory_mib: 1024 },
    };
    state.node = { ...state.node, public_url: "https://node.example.com:8443" };
    await act(() =>
      queryClient.refetchQueries({ queryKey: ["nodes", "detail", ID, "daemon-settings"] }),
    );
    await waitFor(() => expect(stateOf()).toHaveTextContent("The change was taken back"));
    expect(stateOf()).toHaveTextContent("could not reach the panel for five minutes");
    expect(await screen.findAllByText(/node\.example\.com:8443/)).toHaveLength(2);
    // Every save sends all values: the ones not in force have to be corrected first.
    expect(stateOf()).toHaveTextContent("First correct the values that were not applied.");
    expect(
      [...document.querySelectorAll("[data-not-applied]")].map((item) => item.textContent),
    ).toEqual(["Address for console and files: :9443"]);
  });

  // Task: TASK-0596 AC-01
  it.each(["rejected", "rolled_back"] as const)(
    "takes back the word 'Saved' when the change ends as %s",
    async (status) => {
      signIn();
      const state = serve(makeSettings());
      const { user } = renderApp(PAGE);
      const daemon = await section();
      await user.type(daemon.getByLabelText("Memory for installations (MiB)"), "2048");
      await user.click(daemon.getByRole("button", { name: "Save containers and logs" }));
      const saved = await daemon.findByText(/^Saved\./);
      state.settings = { ...state.settings, status };
      await waitFor(() => expect(stateOf()).toHaveAttribute("data-daemon-state", status));
      expect(saved).toBeEmptyDOMElement();
    },
  );

  // Task: TASK-0596 AC-01
  it("does not lose a saved change to a refresh that was sent before it", async () => {
    signIn();
    const state = serve(makeSettings());
    const { user, queryClient } = renderApp(PAGE);
    const daemon = await section();
    await user.type(daemon.getByLabelText("Memory for installations (MiB)"), "2048");
    const held = deferred();
    const asked = deferred();
    network.use(
      http.get(
        `*/api/application/nodes/${ID}/daemon-settings`,
        async () => {
          asked.resolve();
          await held.promise;
          return HttpResponse.json(makeSettings());
        },
        { once: true },
      ),
    );
    void queryClient.refetchQueries({ queryKey: ["nodes", "detail", ID, "daemon-settings"] });
    await asked.promise;
    await user.click(daemon.getByRole("button", { name: "Save containers and logs" }));
    await waitFor(() => expect(stateOf()).toHaveAttribute("data-daemon-state", "pending"));
    held.resolve();
    state.settings = {
      ...state.settings,
      status: "rejected",
      rejected_fields: [{ field: "installer_memory_mib", code: "daemon_setting_out_of_range" }],
    };
    await waitFor(() => expect(stateOf()).toHaveAttribute("data-daemon-state", "rejected"));
  });

  // Task: TASK-0596 AC-01
  it("shows a lost connection while a change is open as a state of its own", async () => {
    signIn();
    const state = serve(makeSettings({ status: "pending" }));
    renderApp(PAGE);
    await section();
    expect(stateOf()).toHaveAttribute("data-daemon-state", "pending");
    state.node = { ...state.node, status: "offline" };
    await waitFor(() => expect(stateOf()).toHaveAttribute("data-daemon-state", "disconnected"));
    expect(stateOf()).toHaveTextContent("returns to its previous values after five minutes");
  });

  it("keeps the last known state when a refresh fails", async () => {
    signIn();
    serve(makeSettings());
    const { queryClient } = renderApp(PAGE);
    await section();
    network.use(
      onGet("/api/application/nodes/{node_id}/daemon-settings", () => problem("internal")),
    );
    await act(() =>
      queryClient.refetchQueries({ queryKey: ["nodes", "detail", ID, "daemon-settings"] }),
    );
    expect(await screen.findByText(/this is the last known one/)).toBeInTheDocument();
    expect(stateOf()).toHaveTextContent("In force");
  });

  it("names the previous address while it is still open", async () => {
    signIn();
    serve(
      makeSettings({
        open_listeners: [
          { field: "listen", address: ":8443", closes_at: inMinutes(10) },
          // Its time is over; the panel is not asked again only for that.
          { field: "sftp_listen", address: ":2022", closes_at: inMinutes(-1) },
        ],
      }),
    );
    renderApp(PAGE);
    await section();
    expect(document.querySelector("[data-open-listener=listen]")).toHaveTextContent(
      /^The previous address :8443 stays open until/,
    );
    expect(document.querySelector("[data-open-listener=sftp_listen]")).toBeNull();
  });
});

describe("editing", () => {
  // Task: TASK-0596 AC-01
  it("keeps unsaved edits when the state refreshes", async () => {
    signIn();
    const state = serve(makeSettings({ status: "pending" }));
    const { user, queryClient } = renderApp(PAGE);
    const daemon = await section();
    const files = daemon.getByLabelText("Console log files per server");
    await user.type(files, "7");
    state.settings = makeSettings({
      status: "applied",
      configured: { ...NONE, log_max_file: 2, log_max_size_mib: 50 },
    });
    await act(() =>
      queryClient.refetchQueries({ queryKey: ["nodes", "detail", ID, "daemon-settings"] }),
    );
    await waitFor(() => expect(stateOf()).toHaveTextContent("In force"));
    expect(files).toHaveValue(7);
    // A field nobody touched follows the panel.
    expect(daemon.getByLabelText("Size of a console log file (MiB)")).toHaveValue(50);
    await user.click(daemon.getByRole("button", { name: "Save containers and logs" }));
    await waitFor(() => expect(state.bodies).toEqual([{ log_max_file: 7 }]));
  });

  it("sends an emptied field as null and off as an empty address", async () => {
    signIn();
    const state = serve(makeSettings({ configured: { ...NONE, listen: ":9443" } }));
    const { user } = renderApp(PAGE);
    const daemon = await section();
    await user.clear(daemon.getByRole("combobox", { name: "Address for console and files" }));
    await user.selectOptions(daemon.getByLabelText("Address for SFTP"), "SFTP off");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    await waitFor(() => expect(state.bodies).toEqual([{ listen: null, sftp_listen: "" }]));
  });

  it("stops a wrong value before the request and focuses it", async () => {
    signIn();
    const state = serve(makeSettings());
    const { user } = renderApp(PAGE);
    const daemon = await section();
    const listen = daemon.getByRole("combobox", { name: "Address for console and files" });
    await user.type(listen, ":2022{Escape}");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    expect(listen).toHaveAccessibleDescription(/Console and SFTP need two different ports/);
    expect(listen).toHaveFocus();
    expect(state.bodies).toEqual([]);
  });

  it("compares the port with the one set on the node", async () => {
    signIn();
    const settings = makeSettings();
    const state = serve({
      ...settings,
      effective: [
        ...(settings.effective ?? []),
        row("sftp_listen", ":2222", { source: "env", locked: true }),
      ],
    });
    const { user } = renderApp(PAGE);
    const daemon = await section();
    const listen = daemon.getByRole("combobox", { name: "Address for console and files" });
    await user.type(listen, ":2222{Escape}");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    expect(listen).toHaveAccessibleDescription(/Console and SFTP need two different ports/);
    expect(state.bodies).toEqual([]);
    // The default of SFTP is free on this node.
    await user.clear(listen);
    await user.type(listen, ":2022{Escape}");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    await waitFor(() => expect(state.bodies).toEqual([{ listen: ":2022" }]));
  });

  it("focuses the field of the message, not an earlier one the node refused", async () => {
    signIn();
    const state = serve(
      makeSettings({
        status: "rejected",
        configured: { ...NONE, listen: ":9443" },
        rejected_fields: [{ field: "listen", code: "daemon_port_in_use" }],
      }),
    );
    const { user } = renderApp(PAGE);
    const daemon = await section();
    await user.selectOptions(daemon.getByLabelText("Address for SFTP"), "Own address");
    const sftp = daemon.getByRole("combobox", { name: "SFTP address with port" });
    await user.type(sftp, "2222{Escape}");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    await waitFor(() => expect(sftp).toHaveFocus());
    expect(sftp).toHaveAccessibleDescription(/Enter a port such as :8443/);
    expect(state.bodies).toEqual([]);
  });

  it("puts a refusal of the panel at its field", async () => {
    signIn();
    const state = serve(makeSettings());
    state.refuse = () =>
      problem("daemon_port_in_use", {
        errors: [{ pointer: "/listen", code: "daemon_port_in_use" }],
      });
    const { user } = renderApp(PAGE);
    const daemon = await section();
    const listen = daemon.getByRole("combobox", { name: "Address for console and files" });
    await user.type(listen, ":25565{Escape}");
    await user.click(daemon.getByRole("button", { name: "Save addresses" }));
    await waitFor(() =>
      expect(listen).toHaveAccessibleDescription(/This port is already in use on the node/),
    );
    expect(listen).toHaveValue(":25565");
    await waitFor(() => expect(listen).toHaveFocus());
  });

  it("shows a field the operator set on the node with its key and without a control", async () => {
    signIn();
    const settings = makeSettings();
    serve({
      ...settings,
      effective: [
        ...(settings.effective ?? []),
        row("log_max_file", "5", { source: "env", locked: true }),
        // A size on the node that is no whole MiB comes in bytes.
        row("log_max_size_mib", "1572864", { source: "env", locked: true }),
        row("pull_timeout_seconds", "90s", { source: "env", locked: true }),
      ],
    });
    renderApp(PAGE);
    const daemon = await section();
    expect(daemon.getByLabelText("Size of a console log file (MiB)")).toHaveValue("1572864 B");
    expect(daemon.getByLabelText("Time limit of a download from a URL (seconds)")).toHaveValue(
      "90",
    );
    const files = daemon.getByLabelText("Console log files per server");
    expect(files).toHaveValue("5");
    expect(files).toHaveAttribute("readonly");
    expect(files).toHaveAccessibleDescription(/Set on the node with HALVOD_LOG_MAX_FILE/);
  });

  it("lists every value in force, a secret without its value", async () => {
    signIn();
    serve(makeSettings());
    renderApp(PAGE);
    await section();
    const value = (name: string) => document.querySelector(`[data-daemon-value=${name}]`);
    expect(value("tls_acme_challenge")).toHaveTextContent("http-01");
    expect(value("tls_acme_challenge")).toHaveTextContent("HALVOD_TLS_ACME_CHALLENGE");
    // The label says MiB, the node reports bytes.
    expect(value("pull_max_bytes")).toHaveTextContent(/MiB\)10240/);
    expect(value("installer_memory_mib")).toHaveTextContent(/MiB\)1024Default/);
    expect(value("node_key")).toHaveTextContent("secret, not shown");
  });
});

describe("rights and missing support", () => {
  // Task: TASK-0596 AC-01
  it("asks for the identity before a root setting and sends it then", async () => {
    signIn();
    const state = serve(makeSettings());
    let confirmed = false;
    state.refuse = () =>
      confirmed ? (undefined as unknown as ReturnType<typeof problem>) : problem("sudo_required");
    network.use(
      onPost("/api/client/auth/sudo", () => {
        confirmed = true;
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
    );
    const { user } = renderApp(PAGE);
    const daemon = await section();
    await user.type(daemon.getByLabelText("Trusted proxies"), "203.0.113.0/24");
    await user.click(daemon.getByRole("button", { name: "Save proxies and browser access" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
      "example-password",
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(stateOf()).toHaveAttribute("data-daemon-state", "pending"));
    expect(state.bodies).toEqual([
      { trusted_proxies: ["203.0.113.0/24"] },
      { trusted_proxies: ["203.0.113.0/24"] },
    ]);
  });

  it("lets a node admin change all but the root settings", async () => {
    signIn(makeUser({ root_admin: false }), MANAGER);
    serve(makeSettings({ configured: { ...NONE, trusted_proxies: ["203.0.113.0/24"] } }));
    renderApp(PAGE);
    const daemon = await section();
    expect(daemon.getByRole("button", { name: "Save addresses" })).toBeInTheDocument();
    expect(daemon.queryByRole("button", { name: "Save proxies and browser access" })).toBeNull();
    expect(daemon.getByText("Only a root admin can change these settings.")).toBeInTheDocument();
    expect(daemon.getByLabelText("Trusted proxies")).toHaveValue("203.0.113.0/24");
    expect(daemon.getByLabelText("Trusted proxies")).toHaveAttribute("readonly");
  });

  it("shows a reader the values without a way to save", async () => {
    signIn(makeUser({ root_admin: false }), MANAGER.slice(0, 1));
    serve(makeSettings({ configured: { ...NONE, installer_memory_mib: 2048 } }));
    renderApp(PAGE);
    const daemon = await section();
    expect(daemon.getByLabelText("Memory for installations (MiB)")).toHaveValue(2048);
    expect(daemon.queryAllByRole("button")).toEqual([]);
  });

  it.each([
    ["not_implemented", undefined, "This is not available on this panel yet."],
    [
      "feature_unavailable",
      "The node needs a newer daemon.",
      /^The node's daemon does not support/,
    ],
  ] as const)("answers %s (%s) with one sentence", async (code, detail, text) => {
    signIn();
    serve(makeSettings());
    network.use(
      onGet("/api/application/nodes/{node_id}/daemon-settings", () =>
        problem(code, detail === undefined ? {} : { detail }),
      ),
    );
    renderApp(PAGE);
    const daemon = within(await screen.findByRole("region", { name: "Daemon" }));
    expect(await daemon.findByText(text)).toBeInTheDocument();
    expect(daemon.queryByRole("alert")).toBeNull();
    expect(daemon.queryAllByRole("button")).toEqual([]);
  });

  it("offers no form for a node that never reported its settings", async () => {
    signIn();
    serve(makeSettings({ effective: null }));
    renderApp(PAGE);
    const daemon = within(await screen.findByRole("region", { name: "Daemon" }));
    expect(
      await daemon.findByText(/The node has not reported its settings yet/),
    ).toBeInTheDocument();
    expect(daemon.queryAllByRole("button")).toEqual([]);
  });
});
