// SPEC-0005 AC-34 (startup and settings pages), D27 field-level image permission,
// TASK-0045 AC-6 (422/403 pointers).
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { longValueList } from "@/mocks/egg-catalog";
import {
  makeServer,
  makeServerStartup,
  makeStartupVariable,
  OWNER_PERMISSIONS,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";

function serve(grants: readonly string[] = OWNER_PERMISSIONS, startup = makeServerStartup()) {
  network.use(
    onGet("/api/client/servers/{server_id}", () =>
      json(
        makeServer({
          effective_permissions: [...grants],
          runtime_state: "running",
          effective_startup: {
            argv: ["java", "-jar", "server.jar", "nogui"],
            argv_truncated: false,
            jvm: null,
            cpuset: [],
            observed_at: "2026-11-23T09:31:05Z",
          },
        }),
      ),
    ),
    onGet("/api/client/servers/{server_id}/startup", () => json(startup)),
  );
}

describe("/servers/$serverId/startup (D27, P-UI-11)", () => {
  // AC: SPEC-0005 AC-34
  it("shows templates read-only, the effective line, and rule-based inputs", async () => {
    signIn();
    serve();
    renderApp(`/servers/${SERVER_ID}/startup`);
    const command = await screen.findByRole("region", { name: "Image and command" });
    // Task: TASK-0435 AC-02: one wrapped mono block per command line, the
    // placeholders highlighted inline instead of one chip per argument.
    const lines = command.querySelectorAll("[data-command-line]");
    expect(lines).toHaveLength(2);
    expect(lines[0]).toHaveTextContent("{{env.SERVER_JARFILE}}");
    expect(lines[0]?.querySelector("mark[data-placeholder]")).toHaveTextContent(
      "{{env.SERVER_JARFILE}}",
    );
    expect(lines[1]).toHaveTextContent("java -jar server.jar nogui");
    expect(lines[1]?.querySelector("mark")).toBeNull();
    expect(within(command).queryByRole("list", { name: "Arguments" })).toBeNull();
    // Task: TASK-0435 AC-02: what the owner may not change is read-only with the reason.
    expect(command).toHaveTextContent("Read only: only an admin can change the startup command.");
    expect(within(command).getByLabelText("Docker image")).toHaveValue("Java 21");
    expect(screen.getByRole("switch", { name: "Accept EULA" })).not.toBeChecked();
    // Task: TASK-0282 AC-01
    expect(screen.getByRole("switch", { name: "Accept EULA" })).toHaveAttribute("switch", "");
    expect(screen.getByLabelText("Server jar file")).toHaveAttribute("readonly");
    expect(screen.getByLabelText("Server jar file")).toHaveAccessibleDescription(
      /Read only: set by an admin\./,
    );
  });

  // Task: TASK-0703 AC-03: the list has every value, its hint stays short.
  it("offers every value of a long list and names only some in its hint", async () => {
    signIn();
    const startup = makeServerStartup();
    const buildType = makeStartupVariable({
      env_name: "BUILD_TYPE",
      name: "Build type",
      description: "",
      value: "stable",
    });
    buildType.rules = {
      ...buildType.rules,
      type: "enum",
      required: true,
      minimum: null,
      maximum: null,
      values: longValueList(),
    };
    serve(OWNER_PERMISSIONS, { ...startup, variables: [...startup.variables, buildType] });
    renderApp(`/servers/${SERVER_ID}/startup`);
    const select = await screen.findByLabelText("Build type");
    expect(within(select).getAllByRole("option")).toHaveLength(256);
    expect(select).toHaveAccessibleDescription(
      "BUILD_TYPE · One of 256 values: stable, experimental, map_001, map_002, map_003, …, required",
    );
  });

  // AC: SPEC-0005 AC-34
  it("sends only changed write variables and booleans as the egg's values", async () => {
    signIn();
    serve();
    const bodies: Schemas["ServerStartupUpdate"][] = [];
    network.use(
      onPatch("/api/client/servers/{server_id}/startup", async ({ request }) => {
        bodies.push(await request.json());
        return json({ generation: 4, image_label: "Java 21" });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    await user.click(await screen.findByRole("switch", { name: "Accept EULA" }));
    // Task: TASK-0435 AC-02: the save goes through the settings save bar.
    const bar = screen.getByRole("region", { name: "Unsaved changes" });
    expect(bar).toHaveTextContent("1 unsaved change");
    await user.click(within(bar).getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(bodies).toEqual([{ variables: { EULA: "1" } }]));
    expect(
      await screen.findByText("Saved. The changes apply at the next restart."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("maps 422 and 403 at /variables/<NAME> to the variable", async () => {
    signIn();
    serve();
    network.use(
      onPatch("/api/client/servers/{server_id}/startup", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/variables/MINECRAFT_VERSION", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    const version = await screen.findByLabelText("Minecraft version");
    await user.clear(version);
    await user.type(version, "-Xmx99G");
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() => expect(version).toHaveAttribute("aria-invalid", "true"));
    expect(version).toHaveAccessibleDescription(/does not match the rules/);
    expect(version).toHaveFocus();

    network.use(
      onPatch("/api/client/servers/{server_id}/startup", () =>
        problem("forbidden", {
          errors: [{ pointer: "/variables/MINECRAFT_VERSION", code: "forbidden" }],
        }),
      ),
    );
    await user.click(screen.getByRole("button", { name: "Save startup settings" }));
    await waitFor(() =>
      expect(version).toHaveAccessibleDescription(/You cannot change this variable\./),
    );
  });

  // AC: SPEC-0005 AC-34
  it("offers the image select only with server.startup.image", async () => {
    signIn();
    serve(["server.details.read", "server.startup.read", "server.startup.update"]);
    renderApp(`/servers/${SERVER_ID}/startup`);
    const command = await screen.findByRole("region", { name: "Image and command" });
    expect(within(command).queryByRole("combobox")).toBeNull();
    expect(command).toHaveTextContent("Java 21");
  });

  // AC: SPEC-0005 AC-34
  it("is read-only without server.startup.update", async () => {
    signIn();
    serve(["server.details.read", "server.startup.read"]);
    const { user } = renderApp(`/servers/${SERVER_ID}/startup`);
    expect(await screen.findByRole("switch", { name: "Accept EULA" })).toBeDisabled();
    await user.click(screen.getByRole("switch", { name: "Accept EULA" }));
    expect(screen.queryByRole("button", { name: "Save startup settings" })).toBeNull();
  });
});

describe("/servers/$serverId/settings (D25, P-UI-13)", () => {
  function serveSettings(grants: readonly string[] = OWNER_PERMISSIONS) {
    network.use(
      onGet("/api/client/servers/{server_id}", () =>
        json(makeServer({ effective_permissions: [...grants], description: "<i>alt</i>" })),
      ),
    );
  }

  // AC: SPEC-0005 AC-34
  it("renames, maps /name to the field and checks the description bounds", async () => {
    signIn();
    serveSettings();
    const bodies: Schemas["ServerSettingsUpdate"][] = [];
    network.use(
      onPatch("/api/client/servers/{server_id}/settings", async ({ request }) => {
        bodies.push(await request.json());
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
    const name = await screen.findByLabelText("Name");
    expect(screen.getByLabelText("Description")).toHaveValue("<i>alt</i>");
    await user.clear(name);
    await user.type(name, "Neuer Name");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(name).toHaveAttribute("aria-invalid", "true"));
    expect(bodies).toEqual([{ name: "Neuer Name" }]);

    const description = screen.getByLabelText("Description");
    await user.clear(description);
    await user.click(description);
    await user.paste("x".repeat(501));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(description).toHaveAttribute("aria-invalid", "true"));
    expect(bodies).toHaveLength(1);
  });

  // AC: SPEC-0005 AC-34
  it("reinstalls after a confirmation", async () => {
    signIn();
    serveSettings();
    let calls = 0;
    network.use(
      onPost("/api/client/servers/{server_id}/reinstall", () => {
        calls += 1;
        return json({ command_id: "cmd_01jd0000000000000000000010" }, 202);
      }),
    );
    const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
    await user.click(await screen.findByRole("button", { name: "Reinstall" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Reinstall Lobby?" });
    await user.click(within(dialog).getByRole("button", { name: "Reinstall" }));
    await waitFor(() => expect(calls).toBe(1));
    expect(await screen.findByText("The reinstall was queued.")).toBeInTheDocument();
  });

  // AC: SPEC-0005 AC-34
  it("hides what the session lacks", async () => {
    signIn();
    serveSettings(["server.details.read", "server.settings.reinstall"]);
    renderApp(`/servers/${SERVER_ID}/settings`);
    expect(await screen.findByRole("button", { name: "Reinstall" })).toBeInTheDocument();
    expect(screen.queryByLabelText("Name")).toBeNull();
  });
});
