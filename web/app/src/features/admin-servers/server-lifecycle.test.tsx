// TASK-0597: the startup command, the runtime settings and the network mode of
// a server on its startup tab, and that a panel without them shows none.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminServer, Node, NodeSettings } from "@/lib/api";
import * as permissions from "@/lib/permissions";
import {
  makeAdminServer,
  makeEggRecord,
  makePaperDefinition,
  makeResourceNode,
  makeResourceServer,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, problem, type RequestBody } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";

const STARTUP = "/servers/srv_01jd0000000000000000000001/startup";
const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
  crash_defaults: { enabled: true, clean_exit_is_crash: false, lock_seconds: 90, excerpt_lines: 2 },
};
const LINE =
  "./run --jar {{var.SERVER_JARFILE}} --rcon {{var.RCON_PASSWORD}} {{server.memory_mib}}";
const POLICY = {
  crash_policy: { enabled: true, clean_exit_is_crash: false, lock_seconds: 120, excerpt_lines: 2 },
  crash_policy_sources: {
    enabled: "node",
    clean_exit_is_crash: "node",
    lock_seconds: "server",
    excerpt_lines: "node",
  },
} as const;

function admin(overrides: Partial<AdminServer> = {}): AdminServer {
  return makeAdminServer({
    server: makeResourceServer({ runtime_state: "offline" }),
    ...POLICY,
    ...overrides,
  });
}

function serve(first: AdminServer, { shell = false, node }: { shell?: boolean; node?: Node } = {}) {
  const definition = makePaperDefinition();
  serveEggs([
    makeEggRecord({
      definition: shell
        ? { ...definition, startup_mode: "shell", startup: [{ label: "Default", argv: [LINE] }] }
        : definition,
    }),
  ]);
  const startup: RequestBody<"/api/application/servers/{server_id}/startup", "patch">[] = [];
  const details: RequestBody<"/api/application/servers/{server_id}/details", "patch">[] = [];
  network.use(
    onGet("/api/application/servers/{server_id}", () => json(first)),
    clientServerFor(() => first),
    onGet("/api/application/nodes/{node_id}", () =>
      json(
        node ??
          makeResourceNode({
            settings: SETTINGS,
            host_network_allowed: true,
            custom_networks: [
              {
                name: "lan",
                driver: "ipvlan",
                subnet: "10.0.0.0/24",
                gateway: null,
                ip_range: null,
              },
            ],
          }),
      ),
    ),
    onPatch("/api/application/servers/{server_id}/startup", async ({ request }) => {
      startup.push(await request.json());
      return json({
        generation: 5,
        egg_id: "egg_01jd0000000000000000000002",
        image_label: "Java 21",
        custom_image: null,
        startup_label: "Default",
        reinstall_command_id: null,
        network_mode: "bridge" as const,
      });
    }),
    onPatch("/api/application/servers/{server_id}/details", async ({ request }) => {
      details.push(await request.json());
      return json({
        id: first.server.id,
        name: first.server.name,
        description: "",
        external_id: null,
        owner_id: first.server.owner_id,
        ...POLICY,
      });
    }),
  );
  return { startup, details };
}

const settingsForm = async () => {
  const button = await screen.findByRole("button", { name: "Save runtime settings" });
  return within(button.closest("form") as HTMLFormElement);
};

beforeEach(() => {
  signIn();
});
afterEach(() => {
  vi.restoreAllMocks();
});

/** A node before NodeLink v1.13: it reported nothing about what its operator allows. */
const OLD_NODE = makeResourceNode({ settings: SETTINGS });
const TOO_OLD = /daemon of this node is too old for this setting\. Update the node to use it\./;

describe("a node that is too old for some settings", () => {
  // Task: TASK-0708 AC-01, AC-02
  it("says at every such field why it cannot be used, and saves the others", async () => {
    const { details } = serve(admin(), { node: OLD_NODE });
    const { user } = renderApp(STARTUP);
    const form = await settingsForm();
    const zone = form.getByLabelText("Time zone");
    await waitFor(() => expect(zone).toHaveAccessibleDescription(TOO_OLD));
    expect(zone).toHaveAttribute("readonly");
    expect(zone).toHaveValue("From the node");
    for (const label of ["Seconds between two crashes", "Console lines after a crash"]) {
      expect(form.getByLabelText(label)).toHaveAttribute("readonly");
      expect(form.getByLabelText(label)).toHaveAccessibleDescription(TOO_OLD);
    }
    const again = form.getByLabelText("Start again after the node restarts");
    expect(again).toHaveAccessibleDescription(TOO_OLD);
    await user.click(again);
    expect(again).toBeChecked();
    expect(screen.getByText(/^Host: the node has not reported/)).toBeInTheDocument();

    // These two work with every node; nothing else is sent.
    const restart = form.getByLabelText("Restart after a crash");
    expect(restart).not.toHaveAccessibleDescription(TOO_OLD);
    await user.selectOptions(restart, "off");
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    await waitFor(() => expect(details).toEqual([{ crash_overrides: { enabled: false } }]));
  });

  // Task: TASK-0708 AC-02
  it("keeps values from before and lets them go", async () => {
    const { details } = serve(admin({ timezone: "Europe/Berlin", autostart: false }), {
      node: OLD_NODE,
    });
    const { user } = renderApp(STARTUP);
    const form = await settingsForm();
    // Another field takes the place of the list once the node is known.
    await waitFor(() => expect(form.getByLabelText("Time zone")).toHaveAttribute("readonly"));
    expect(form.getByLabelText("Time zone")).toHaveValue("Europe/Berlin");
    expect(form.getByLabelText("Seconds between two crashes")).toHaveValue("120");
    await user.click(form.getByRole("button", { name: "Use the node's time zone" }));
    await user.click(form.getByRole("button", { name: "Use the node's crash settings" }));
    await user.click(form.getByLabelText("Start again after the node restarts"));
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    await waitFor(() =>
      expect(details).toEqual([
        { crash_overrides: { lock_seconds: null }, autostart: true, timezone: null },
      ]),
    );
  });

  // Task: TASK-0708 AC-02
  it("asks for the first connection of a node that never had one", async () => {
    serve(admin(), { node: makeResourceNode({ settings: SETTINGS, last_seen_at: null }) });
    renderApp(STARTUP);
    const form = await settingsForm();
    await waitFor(() =>
      expect(form.getByLabelText("Time zone")).toHaveAccessibleDescription(
        /once the node has connected to the panel/,
      ),
    );
  });
});

describe("startup command (AC-01)", () => {
  // Task: TASK-0597 AC-01
  it("offers no free text for an egg with an argument list", async () => {
    serve(admin());
    renderApp(STARTUP);
    expect(await screen.findByLabelText("Startup command")).toBeInTheDocument();
    await settingsForm();
    expect(screen.queryByText("A command for this server only")).toBeNull();
  });

  // Task: TASK-0597 AC-01
  it("shows the substituted preview, hides hidden values and saves the own line", async () => {
    const { startup } = serve(admin(), { shell: true });
    const { user } = renderApp(STARTUP);
    await user.click(await screen.findByLabelText("A command for this server only"));
    const field = screen.getByLabelText("Command line");
    expect(field).toHaveValue(LINE);
    const preview = () => document.querySelector("[data-command-preview]")?.textContent;
    const memory = String(makeResourceServer().limits.memory_mib);
    expect(preview()).toBe(`./run --jar server.jar --rcon [redacted] ${memory}`);
    expect(document.querySelector("[data-own-command]")).not.toHaveTextContent(
      "EXAMPLE-hidden-value",
    );

    // The preview follows the variable fields and the line.
    const jar = screen.getByLabelText("Server jar file");
    await user.clear(jar);
    await user.type(jar, "own.jar");
    expect(preview()).toContain("--jar own.jar");

    await user.clear(field);
    await user.type(field, "./run {{{{var.MISSING}}");
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    expect(field).toHaveFocus();
    expect(field).toHaveAccessibleDescription(/The egg has no variable “MISSING”\./);
    expect(startup).toEqual([]);

    await user.clear(field);
    await user.type(field, "./run <b> && true");
    expect(preview()).toBe("./run <b> && true");
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(startup).toHaveLength(1));
    expect(startup[0]).toMatchObject({ startup_command: "./run <b> && true" });
  });

  // Task: TASK-0597 AC-01
  it("gives a server its egg's command back", async () => {
    const { startup } = serve(admin({ startup_command: "./own" }), { shell: true });
    const { user } = renderApp(STARTUP);
    expect(await screen.findByLabelText("Command line")).toHaveValue("./own");
    await user.click(screen.getByLabelText("A command of the egg"));
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(startup).toHaveLength(1));
    expect(startup[0]).toMatchObject({ startup_command: null });
  });
});

describe("runtime settings (AC-02)", () => {
  // Task: TASK-0597 AC-02
  it("shows the node's defaults, validates and sends only what changed", async () => {
    const { details } = serve(admin());
    const { user } = renderApp(STARTUP);
    const form = await settingsForm();
    await waitFor(() =>
      expect(form.getByLabelText("Restart after a crash")).toHaveDisplayValue(
        "Follow the node (currently on)",
      ),
    );
    expect(form.getByLabelText("Exit code 0 counts as a crash")).toHaveDisplayValue(
      "Follow the node (currently off)",
    );
    const lock = form.getByLabelText("Seconds between two crashes");
    expect(lock).toHaveValue("120");
    expect(lock).toHaveAccessibleDescription(/the server follows its node, currently 90\./);
    expect(form.getByLabelText("OOM killer")).toBeDisabled();
    expect(form.getByLabelText("OOM killer")).toHaveAccessibleDescription(
      /cannot turn the OOM killer off/,
    );

    await user.clear(lock);
    await user.type(lock, "3601");
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    expect(lock).toHaveFocus();
    expect(lock).toHaveAccessibleDescription(/Enter a whole number from 0 to 3,600/);
    expect(details).toEqual([]);

    await user.click(form.getByRole("button", { name: "Use the node's crash settings" }));
    expect(lock).toHaveValue("");
    await user.click(form.getByLabelText("Start again after the node restarts"));
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    await waitFor(() =>
      expect(details).toEqual([{ crash_overrides: { lock_seconds: null }, autostart: false }]),
    );
  });

  // Task: TASK-0597 AC-02
  it("resets the time zone to the node's with one click", async () => {
    const { details } = serve(admin({ timezone: "Europe/Berlin" }));
    const { user } = renderApp(STARTUP);
    const form = await settingsForm();
    expect(form.getByLabelText("Time zone")).toHaveValue("Europe/Berlin");
    await user.click(form.getByRole("button", { name: "Use the node's time zone" }));
    expect(form.getByLabelText("Time zone")).toHaveValue("");
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    await waitFor(() => expect(details).toEqual([{ timezone: null }]));
  });

  // Task: TASK-0597 AC-02
  it("names an outdated node, and shows the values without the permission to change them", async () => {
    serve(admin());
    network.use(
      onPatch("/api/application/servers/{server_id}/details", () =>
        problem("feature_unavailable", { detail: "node_outdated" }),
      ),
    );
    const { user, unmount } = renderApp(STARTUP);
    const form = await settingsForm();
    await user.click(form.getByLabelText("Start again after the node restarts"));
    await user.click(form.getByRole("button", { name: "Save runtime settings" }));
    expect(await form.findByRole("alert")).toHaveTextContent(/daemon is too old/);
    unmount();

    const real = permissions.canPerform;
    vi.spyOn(permissions, "canPerform").mockImplementation((viewer, permission, on) =>
      permission === "admin.servers.details" ? false : real(viewer, permission, on),
    );
    renderApp(STARTUP);
    const runtime = await screen.findByRole("region", { name: "Runtime" });
    expect(runtime).toHaveTextContent("Seconds between two crashes120Set for this server");
    expect(runtime).toHaveTextContent("Restart after a crashOnFrom the node");
    expect(screen.queryByRole("button", { name: "Save runtime settings" })).toBeNull();
  });
});

describe("network mode and installation (AC-02)", () => {
  // Task: TASK-0597 AC-02
  it("lists only what the node allows, with the reason for the rest", async () => {
    const { startup } = serve(admin());
    const { user } = renderApp(STARTUP);
    const custom = await screen.findByRole("radio", {
      name: "Custom: a Docker network of the node",
    });
    expect(custom).toHaveAccessibleDescription(/reach each other/);
    expect(
      screen.getByRole("radio", { name: "Host: the network of the node itself" }),
    ).toHaveAccessibleDescription(/Less separation/);
    expect(screen.queryByRole("radio", { name: /^Macvlan/ })).toBeNull();
    expect(screen.getByText(/^Macvlan: the node has no macvlan pool/)).toBeInTheDocument();
    await user.click(custom);
    expect(screen.getByLabelText("Network")).toHaveDisplayValue("lan (ipvlan)");
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(startup).toHaveLength(1));
    expect(startup[0]).toMatchObject({ network_mode: "custom", network_name: "lan" });
  });

  // Task: TASK-0597 AC-02
  it("places a refusal of the panel on the network mode", async () => {
    serve(admin());
    network.use(
      onPatch("/api/application/servers/{server_id}/startup", () =>
        problem("network_mode_unavailable", {
          errors: [{ pointer: "/network_mode", code: "network_mode_unavailable" }],
        }),
      ),
    );
    const { user } = renderApp(STARTUP);
    const host = await screen.findByRole("radio", { name: "Host: the network of the node itself" });
    await user.click(host);
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(host).toHaveFocus());
    expect(screen.getByText("The node does not allow this network mode.")).toBeInTheDocument();
  });

  // Task: TASK-0597 AC-02
  it("sends the choice to skip install scripts without starting anything", async () => {
    const { startup } = serve(admin());
    const { user } = renderApp(STARTUP);
    const skip = await screen.findByLabelText("Skip install scripts on this server");
    expect(skip).toHaveAccessibleDescription(/runs no script and leaves the files/);
    await user.click(skip);
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(startup).toHaveLength(1));
    expect(startup[0]).toMatchObject({ skip_install: true });
    expect(startup[0]).not.toHaveProperty("reinstall");
  });
});
