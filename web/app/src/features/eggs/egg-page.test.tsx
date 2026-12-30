import { onlineManager } from "@tanstack/react-query";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { describe, expect, it } from "vitest";
import type { EggDefinition, Schemas } from "@/lib/api";
import { makeEggRecord, makeImportPreview, makeUser, PAPER_EGG_ID } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, onPut, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const PATH = `/admin/eggs/${PAPER_EGG_ID}`;

// TASK-0313: the editor's sections live in tabs; open the section's tab first.
const TAB_OF_SECTION: Record<string, string> = {
  General: "General",
  Images: "Startup and images",
  Startup: "Startup and images",
  "Stop and start detection": "Startup and images",
  Variables: "Variables",
  Install: "Install",
  "Config files": "Config files",
  "Protected files": "Config files",
};

async function region(name: string) {
  const tabName = TAB_OF_SECTION[name] ?? name;
  // The label may carry an error count, e.g. "Variables (1 error)".
  const tab = screen.getByRole("tab", { name: new RegExp(`^${tabName}`) });
  if (tab.getAttribute("aria-selected") !== "true") fireEvent.click(tab);
  return screen.findByRole("region", { name });
}

function captureUpdates() {
  const bodies: Schemas["EggUpdateRequest"][] = [];
  server.use(
    onPut("/api/application/eggs/{egg_id}", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      return json(
        makeEggRecord({ version: body.expected_version + 1, definition: body.definition }),
      );
    }),
  );
  return bodies;
}

async function openEditor(overrides: Parameters<typeof makeEggRecord>[0] = {}) {
  signIn();
  const record = makeEggRecord(overrides);
  serveEggs([record]);
  const app = renderApp(PATH);
  await screen.findByRole("heading", { level: 1, name: "Paper" });
  await screen.findByRole("region", { name: "General" });
  return { ...app, record };
}

describe("/admin/eggs/$eggId editor (AC-35)", () => {
  // AC: SPEC-0002 AC-35
  it("shows every definition field and saves it unchanged with expected_version", async () => {
    const bodies = captureUpdates();
    const { user, record } = await openEditor();

    const general = await region("General");
    expect(within(general).getByLabelText("Name")).toHaveValue("Paper");
    expect(within(general).getByLabelText("Author")).toHaveValue("parker@example.com");
    expect(within(general).getByLabelText("Description")).toHaveValue(
      "High performance Minecraft server.",
    );
    expect(within(general).getByLabelText("Tag 2")).toHaveValue("paper");
    expect(within(general).getByLabelText("EULA")).toBeChecked();
    expect(within(general).getByLabelText("GSL token")).not.toBeChecked();

    const images = await region("Images");
    expect(within(images).getAllByLabelText("Image reference")[0]).toHaveValue(
      "ghcr.io/pterodactyl/yolks:java_21",
    );
    const startup = await region("Startup");
    expect(within(startup).getByLabelText("Default port")).toHaveValue("25565");
    // Each argument is its own field; no free-text shell line (D34).
    expect(within(startup).getAllByLabelText("Program")[0]).toHaveValue("java");
    expect(within(startup).getAllByLabelText("Argument 3")[0]).toHaveValue(
      "-Xmx{{server.memory_mib}}M",
    );
    expect(within(startup).getAllByLabelText("Program")[0]).toHaveAccessibleDescription(
      /Placeholders and shell interpreters are refused here\./,
    );
    expect(within(startup).queryByRole("textbox", { name: /startup line/i })).toBeNull();

    const stop = await region("Stop and start detection");
    expect(within(stop).getByLabelText("Send a console command")).toBeChecked();
    expect(within(stop).getByLabelText("Stop command")).toHaveValue("stop");
    expect(within(stop).getByLabelText("Text 1")).toHaveValue(")! For help, type ");
    expect(within(stop).getByLabelText("Remove colour codes before matching")).toBeChecked();
    expect(within(stop).getByLabelText("Startup timeout (seconds)")).toHaveValue("300");

    const config = await region("Config files");
    expect(within(config).getByLabelText("Path")).toHaveValue("server.properties");
    expect(within(config).getByLabelText("Parser")).toHaveValue("properties");
    expect(within(config).getByLabelText("Key")).toHaveValue("server-port");
    expect(within(config).getByLabelText("Value")).toHaveValue("{{server.container_port}}");

    const install = await region("Install");
    expect(within(install).getByLabelText("Installer image")).toHaveValue(
      "ghcr.io/pterodactyl/installers:alpine",
    );
    expect(within(install).getByLabelText("Shell")).toHaveValue("ash");
    const script = within(install).getByLabelText("Install script");
    expect(script.tagName).toBe("TEXTAREA");
    expect(script).toHaveClass("font-mono");
    expect(script).toHaveValue(record.definition.install?.script);

    const variables = await region("Variables");
    expect(within(variables).getAllByLabelText("Environment name")).toHaveLength(5);
    expect(
      within(variables)
        .getAllByLabelText("Value type")
        .map((el) => (el as HTMLSelectElement).value),
    ).toEqual(["string", "integer", "boolean", "enum", "string"]);
    expect(within(variables).getByLabelText("Value when on")).toHaveValue("true");
    expect(within(variables).getByLabelText("Value 2")).toHaveValue("experimental");
    expect(within(variables).getAllByLabelText("Server owner access")[4]).toHaveValue("hidden");

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toEqual({ expected_version: 3, definition: record.definition });
    expect(await screen.findByText("Saved as version 4.")).toBeInTheDocument();
  });

  // Task: TASK-0595
  it("shows and keeps shell mode, the installer file system and the other newer fields", async () => {
    const bodies = captureUpdates();
    const paper = makeEggRecord().definition;
    if (paper.install === null) throw new Error("fixture has an install script");
    const line = "bash start.sh && echo {{var.SERVER_JARFILE}}";
    const definition: EggDefinition = {
      ...paper,
      features: ["eula", "hytale_oauth"],
      startup_mode: "shell",
      startup: [{ label: "Default", argv: [line] }],
      stop: { kind: "native", signal: null, command: null },
      config_files: [
        {
          path: "{{var.SERVER_JARFILE}}.toml",
          parser: "toml",
          create: true,
          path_template: true,
          edits: [
            {
              key: "bind",
              value: "$1:{{server.container_port}}",
              type: "string",
              when_current_equals: null,
              when_current_matches: "^(.*):[0-9]+$",
            },
          ],
        },
      ],
      install: { ...paper.install, rootfs: "writable" },
    };
    const { user } = await openEditor({ definition });
    const general = await region("General");
    expect(within(general).getByLabelText("Hytale sign-in")).toBeChecked();
    await user.type(within(general).getByLabelText("Description"), " Edited.");

    const startup = await region("Startup");
    expect(screen.getByText("This egg runs in shell mode")).toBeInTheDocument();
    expect(within(startup).getByRole("radio", { name: "Shell mode" })).toBeChecked();
    expect(within(startup).getByLabelText("Startup line")).toHaveValue(line);
    expect(within(startup).queryByLabelText("Program")).toBeNull();
    const stop = await region("Stop and start detection");
    expect(within(stop).getByLabelText("Use the stop signal of the image")).toBeChecked();
    expect(within(stop).queryByLabelText("Stop command")).toBeNull();
    const install = await region("Install");
    expect(within(install).getByLabelText("File system of the installer")).toHaveValue("writable");
    const config = await region("Config files");
    expect(within(config).getByLabelText("Parser")).toHaveValue("toml");
    expect(within(config).getByLabelText("Replace placeholders in the path")).toBeChecked();
    expect(within(config).getByLabelText("Pattern of the current value")).toHaveValue(
      "^(.*):[0-9]+$",
    );

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition).toEqual({
      ...definition,
      description: `${paper.description} Edited.`,
    });
  });

  // Task: TASK-0670 AC-01
  it("stores the Hytale sign-in for an egg that did not have it", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor();
    const hytale = within(await region("General")).getByLabelText("Hytale sign-in");
    expect(hytale).not.toBeChecked();
    await user.click(hytale);
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    const { definition } = makeEggRecord();
    expect(bodies[0]?.definition).toEqual({
      ...definition,
      features: [...definition.features, "hytale_oauth"],
    });
  });

  // Task: TASK-0595
  it("offers the newer options only for an egg that has them", async () => {
    await openEditor();
    const stop = await region("Stop and start detection");
    expect(within(stop).queryByLabelText("Use the stop signal of the image")).toBeNull();
    fireEvent.click(within(stop).getByLabelText("Send a signal"));
    expect(
      within(within(stop).getByLabelText("Signal"))
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual(["SIGTERM", "SIGINT"]);
    expect(
      within(await region("Config files")).queryByLabelText("Replace placeholders in the path"),
    ).toBeNull();
  });

  // Task: TASK-0595
  it("keeps the Java runtime and asks for the Java version of a new image", async () => {
    const bodies = captureUpdates();
    const paper = makeEggRecord().definition;
    const definition: EggDefinition = {
      ...paper,
      runtime: "jvm",
      images: [{ label: "Java 21", ref: "ghcr.io/example/java:21", java_major: 21 }],
      startup: [{ label: "Default", argv: ["java", "{{JVM_OPTS}}", "-jar", "server.jar"] }],
    };
    const { user } = await openEditor({ definition });
    const images = await region("Images");
    expect(within(images).getByLabelText("Java version")).toHaveValue("21");
    await user.click(within(images).getByRole("button", { name: "Add image" }));
    await user.type(within(images).getAllByLabelText("Label")[1] as HTMLElement, "Java 25");
    await user.type(
      within(images).getAllByLabelText("Image reference")[1] as HTMLElement,
      "ghcr.io/example/java:25",
    );
    await user.type(within(images).getAllByLabelText("Java version")[1] as HTMLElement, "25");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition).toEqual({
      ...definition,
      images: [
        ...definition.images,
        { label: "Java 25", ref: "ghcr.io/example/java:25", java_major: 25 },
      ],
    });
  });

  // Task: TASK-0595: an <input> removes line breaks, also from what is typed around them.
  it("keeps the line breaks of a value that is edited", async () => {
    const bodies = captureUpdates();
    const paper = makeEggRecord().definition;
    const definition: EggDefinition = {
      ...paper,
      author: "First\nSecond",
      started: { ...paper.started, substrings: ["one\ntwo"] },
      config_files: [
        {
          path: "motd.txt",
          parser: "file",
          create: true,
          edits: [
            { key: "motd", value: "a\r\nb", type: "string", when_current_equals: "old\nvalue" },
          ],
        },
      ],
    };
    const { user } = await openEditor({ definition });
    await user.type(within(await region("General")).getByLabelText("Author"), "!");
    const stop = await region("Stop and start detection");
    await user.type(within(stop).getByLabelText("Text 1"), "!");
    const config = await region("Config files");
    await user.type(within(config).getByLabelText("Value"), "!");
    await user.type(within(config).getByLabelText("Current value"), "!");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    const sent = bodies[0]?.definition;
    expect(sent?.author).toBe("First\nSecond!");
    expect(sent?.started.substrings).toEqual(["one\ntwo!"]);
    expect(sent?.config_files[0]?.edits[0]).toMatchObject({
      value: "a\r\nb!",
      when_current_equals: "old\nvalue!",
    });
    // A value on one line keeps its one-line field.
    expect(within(config).getByLabelText("Key").tagName).toBe("INPUT");
  });

  // Task: TASK-0595
  it("puts a refused startup line and a line break at the line", async () => {
    server.use(
      onPut("/api/application/eggs/{egg_id}", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/definition/startup/0/argv", code: "invalid" }],
        }),
      ),
    );
    const { user } = await openEditor({
      definition: {
        ...makeEggRecord().definition,
        startup_mode: "shell",
        startup: [{ label: "Default", argv: ["./start.sh"] }],
      },
    });
    const startup = await region("Startup");
    const line = within(startup).getByLabelText("Startup line");
    await user.type(line, "{Enter}./other.sh");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(line).toHaveAccessibleDescription(/on one line, without a line break/);
    await user.clear(line);
    await user.type(line, "./start.sh");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() =>
      expect(line).toHaveAccessibleDescription(/This startup line is not accepted/),
    );
  });

  // AC: SPEC-0002 AC-35
  it("edits argv as an ordered list: add, reorder and remove with focus following", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor();
    const startup = await region("Startup");
    const arguments_ = within(startup).getAllByRole("group", { name: "Arguments" })[0];
    if (arguments_ === undefined) throw new Error("argv list");

    await user.click(within(arguments_).getByRole("button", { name: "Add argument" }));
    const added = within(arguments_).getByLabelText("Argument 6");
    expect(added).toHaveFocus();
    await user.type(added, "nogui");

    // Move "-jar" (argument 4) down, then argument 2 up to the program position is refused.
    const down = within(arguments_).getByRole("button", { name: "Move argument 4 down" });
    await user.click(down);
    expect(within(arguments_).getByRole("button", { name: "Move argument 5 down" })).toHaveFocus();
    expect(within(arguments_).getByRole("button", { name: "Move argument 1 up" })).toBeDisabled();

    await user.click(within(arguments_).getByRole("button", { name: "Remove argument 2" }));
    // Focus goes to the entry that took its place.
    expect(within(arguments_).getByLabelText("Argument 2")).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition.startup[0]?.argv).toEqual([
      "java",
      "-Xmx{{server.memory_mib}}M",
      "{{var.SERVER_JARFILE}}",
      "-jar",
      "nogui",
    ]);
  });

  // AC: SPEC-0002 AC-35
  it("switches the stop kind and a variable's rule type, resetting the type's fields", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor();
    const stop = await region("Stop and start detection");
    await user.click(within(stop).getByLabelText("Send a signal"));
    expect(within(stop).queryByLabelText("Stop command")).toBeNull();
    await user.selectOptions(within(stop).getByLabelText("Signal"), "SIGINT");

    const variables = await region("Variables");
    const type = within(variables).getAllByLabelText("Value type")[1];
    const second = type?.closest("li");
    if (type === undefined || second == null) throw new Error("second variable");
    expect(within(second).getByLabelText("Maximum")).toHaveValue("500");
    await user.selectOptions(type, "enum");
    expect(within(second).queryByLabelText("Maximum")).toBeNull();
    await user.click(within(second).getByRole("button", { name: "Add allowed value" }));
    await user.type(within(second).getByLabelText("Value 1"), "10");

    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    const definition = bodies[0]?.definition as EggDefinition;
    expect(definition.stop).toEqual({ kind: "signal", signal: "SIGINT", command: null });
    expect(definition.variables[1]?.rules).toEqual({
      type: "enum",
      required: false,
      min_length: null,
      max_length: null,
      patterns: [],
      minimum: null,
      maximum: null,
      true_value: null,
      false_value: null,
      values: ["10"],
    });
  });

  // AC: SPEC-0002 AC-35
  it("maps 422 pointers to fields, with the program rule message on argv[0] (D50)", async () => {
    server.use(
      onPut("/api/application/eggs/{egg_id}", () =>
        problem("validation_failed", {
          errors: [
            { pointer: "/definition/startup/1/argv/0", code: "validation_failed" },
            { pointer: "/definition/variables/0/env_name", code: "validation_failed" },
            { pointer: "/definition/unknown_thing", code: "validation_failed" },
          ],
        }),
      ),
    );
    const { user } = await openEditor();
    await user.click(screen.getByRole("button", { name: "Save changes" }));

    const summary = await screen.findByText("3 fields need attention");
    const program = within(await region("Startup")).getAllByLabelText("Program")[1];
    if (program === undefined) throw new Error("second command");
    expect(program).toHaveAttribute("aria-invalid", "true");
    expect(program).toHaveAccessibleDescription(
      /Enter a literal program path such as java or \/usr\/bin\/java\. Placeholders and shell interpreters \(sh, bash, busybox sh, env sh\) are refused here\./,
    );
    expect(
      within(await region("Variables")).getAllByLabelText("Environment name")[0],
    ).toHaveAttribute("aria-invalid", "true");
    // The summary takes focus and lists every pointer, also one without a field.
    const alert = summary.closest("[role=alert]");
    if (alert === null) throw new Error("summary alert");
    expect(alert).toHaveTextContent("/unknown_thing");
    expect(alert.parentElement).toHaveFocus();
    await user.click(within(alert as HTMLElement).getByRole("link", { name: "/startup/1/argv/0" }));
    expect(program).toHaveFocus();
  });

  // AC: SPEC-0002 AC-35
  it("rejects numbers that are not whole numbers before sending", async () => {
    let calls = 0;
    server.use(
      onPut("/api/application/eggs/{egg_id}", () => {
        calls += 1;
        return problem("internal");
      }),
    );
    const { user } = await openEditor();
    const port = within(await region("Startup")).getByLabelText("Default port");
    await user.clear(port);
    await user.type(port, "25565.5");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(port).toHaveAccessibleDescription(/Enter a whole number without decimals\./);
    expect(calls).toBe(0);
  });

  // AC: SPEC-0002 AC-35
  it("keeps the draft's version when a reconnect refetches a newer egg (no lost update)", async () => {
    signIn();
    let version = 3;
    const puts: Schemas["EggUpdateRequest"][] = [];
    server.use(
      onGet("/api/application/eggs/{egg_id}", () => json(makeEggRecord({ version }))),
      onPut("/api/application/eggs/{egg_id}", async ({ request }) => {
        const body = await request.json();
        puts.push(body);
        // The panel's optimistic concurrency: only the current version may be replaced.
        return body.expected_version === version
          ? json(makeEggRecord({ version: version + 1, definition: body.definition }))
          : problem("conflict");
      }),
    );
    const { user } = renderApp(PATH);
    await screen.findByLabelText("Author");

    // Someone else saves version 4; the browser goes offline and back online.
    version = 4;
    act(() => onlineManager.setOnline(false));
    act(() => onlineManager.setOnline(true));
    await screen.findByText("Version 4");

    // The unchanged draft was loaded from version 3 and must not overwrite version 4.
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]?.expected_version).toBe(3);
    expect(
      await screen.findByText(/Someone else changed this egg after you opened it\./),
    ).toBeInTheDocument();
    expect(screen.queryByText("Saved as version 5.")).toBeNull();
  });

  // AC: SPEC-0002 AC-35
  it("saves twice in a row with the version of its own last save", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor();
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByText("Saved as version 4.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies.map((body) => body.expected_version)).toEqual([3, 4]);
  });

  // AC: SPEC-0002 AC-35
  it("offers a reload on a version conflict (409) and starts again from the current egg", async () => {
    signIn();
    let version = 3;
    server.use(
      onGet("/api/application/eggs/{egg_id}", () =>
        json(
          makeEggRecord({
            version,
            definition: { ...makeEggRecord().definition, author: `author v${version}` },
          }),
        ),
      ),
      onPut("/api/application/eggs/{egg_id}", () => problem("conflict")),
    );
    const { user } = renderApp(PATH);
    const author = await screen.findByLabelText("Author");
    await user.clear(author);
    await user.type(author, "mine");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(
      await screen.findByText(/Someone else changed this egg after you opened it\./),
    ).toBeInTheDocument();

    version = 4;
    await user.click(screen.getByRole("button", { name: "Reload egg" }));
    await waitFor(() => expect(screen.getByLabelText("Author")).toHaveValue("author v4"));
    expect(screen.getByText("Version 4")).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-35
  it("explains egg_update_incompatible without changing anything", async () => {
    server.use(onPut("/api/application/eggs/{egg_id}", () => problem("egg_update_incompatible")));
    const { user } = await openEditor();
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(
      await screen.findByText(/would make existing servers of this egg invalid/),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-35
  it("deletes after a confirmation dialog and explains egg_in_use", async () => {
    let inUse = true;
    server.use(
      onDelete("/api/application/eggs/{egg_id}", () =>
        inUse ? problem("egg_in_use") : new Response(null, { status: 204 }),
      ),
    );
    // No server when the page loaded: the refusal is one that came in between.
    const { user, router } = await openEditor({ server_count: 0 });
    const trigger = screen.getByRole("button", { name: "Delete egg" });
    await user.click(trigger);
    const dialog = await screen.findByRole("alertdialog", { name: "Delete Paper?" });
    // Focus is inside the dialog; Escape closes it and returns focus to the trigger.
    await waitFor(() => expect(dialog).toContainElement(document.activeElement as HTMLElement));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    await waitFor(() => expect(trigger).toHaveFocus());

    await user.click(trigger);
    const again = await screen.findByRole("alertdialog");
    await user.click(within(again).getByRole("button", { name: "Delete egg" }));
    expect(await within(again).findByRole("alert")).toHaveTextContent(
      "Servers still use this egg.",
    );

    inUse = false;
    server.use(onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })));
    await user.click(within(again).getByRole("button", { name: "Delete egg" }));
    await screen.findByRole("heading", { level: 1, name: "Eggs" });
    expect(router.state.location.pathname).toBe("/admin/eggs");
  });

  it("does not offer to delete an egg that servers use, and says why", async () => {
    const { user } = await openEditor({ server_count: 2 });
    await user.click(screen.getByRole("button", { name: "Delete egg" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete Paper?" });
    expect(dialog).toHaveAccessibleDescription(/2 servers still use this egg/);
    expect(within(dialog).getByRole("button", { name: "Delete egg" })).toBeDisabled();
  });

  // AC: SPEC-0002 AC-35
  it("refreshes from the source URL into a new preview", async () => {
    const preview = makeImportPreview({ match: { egg_id: PAPER_EGG_ID, version: 3 } });
    server.use(
      onPost("/api/application/eggs/{egg_id}/refresh", () => json(preview, 201)),
      onGet("/api/application/egg-imports/{import_id}", () => json(preview)),
    );
    const { user, router } = await openEditor();
    await user.click(screen.getByRole("button", { name: "Update from source" }));
    await screen.findByRole("heading", { level: 1, name: "Review import" });
    expect(router.state.location.search).toEqual({ preview: preview.id, egg: PAPER_EGG_ID });
  });

  it.each([
    ["egg_fetch_failed", /The egg could not be downloaded from the URL\./],
    ["conflict", /This egg has no source URL to refresh from\./],
  ] as const)("explains a failed refresh (%s)", async (code, text) => {
    server.use(onPost("/api/application/eggs/{egg_id}/refresh", () => problem(code)));
    const { user } = await openEditor();
    await user.click(screen.getByRole("button", { name: "Update from source" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
  });

  // AC: SPEC-0002 AC-35
  it("does not fetch or show an egg without admin.eggs.read (a server owner)", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    let fetched = 0;
    server.use(
      onGet("/api/application/eggs/{egg_id}", () => {
        fetched += 1;
        return json(makeEggRecord());
      }),
    );
    renderApp(PATH);
    expect(await screen.findByText("You do not have permission to see eggs.")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "General" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete egg" })).toBeNull();
    expect(fetched).toBe(0);
  });

  // AC: SPEC-0002 AC-35
  it("shows not_found as a missing egg", async () => {
    signIn();
    serveEggs([]);
    renderApp("/admin/eggs/egg_01jd0000000000000000000099");
    expect(await screen.findByText("This egg does not exist.")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 1, name: "Egg not found" })).toBeInTheDocument();
  });
});

describe("/admin/eggs/new", () => {
  it("creates an egg from the editor and opens it", async () => {
    signIn();
    let body: Schemas["EggCreateRequest"] | undefined;
    const created = makeEggRecord({ id: "egg_01jd0000000000000000000077", source: null });
    server.use(
      onPost("/api/application/eggs", async ({ request }) => {
        body = await request.json();
        return json(created, 201);
      }),
    );
    serveEggs([created]);
    const { user, router } = renderApp("/admin/eggs/new");
    await user.type(await screen.findByLabelText("Name"), "Custom");
    const images = await region("Images");
    await user.type(within(images).getByLabelText("Label"), "default");
    await user.type(within(images).getByLabelText("Image reference"), "docker.io/library/alpine:3");
    await user.type(within(await region("Startup")).getByLabelText("Program"), "/usr/bin/game");
    await user.type(
      within(await region("Stop and start detection")).getByLabelText("Text 1"),
      "ready",
    );
    await user.click(screen.getByRole("button", { name: "Create egg" }));

    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${created.id}`));
    expect(body?.definition).toMatchObject({
      format: "halvo.egg/v1",
      name: "Custom",
      images: [{ label: "default", ref: "docker.io/library/alpine:3" }],
      startup: [{ label: "Default", argv: ["/usr/bin/game"] }],
      stop: { kind: "signal", signal: "SIGTERM", command: null },
      started: { substrings: ["ready"], regexes: [], strip_ansi: false },
      install: null,
    });
  });
});

describe("names the panel would refuse", () => {
  it("are asked for before anything is sent, by the label of the field", async () => {
    signIn();
    let calls = 0;
    server.use(
      onPost("/api/application/eggs", () => {
        calls += 1;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/admin/eggs/new");
    const name = await screen.findByLabelText("Name");
    await user.click(screen.getByRole("tab", { name: "Variables" }));
    await user.click(screen.getByRole("button", { name: "Add variable" }));
    await user.type(screen.getByLabelText("Environment name"), "1_BAD");
    await user.click(screen.getByRole("button", { name: "Create egg" }));

    const summary = (await screen.findByText("3 fields need attention")).closest("[role=alert]");
    if (summary === null) throw new Error("summary alert");
    expect(summary).toHaveTextContent("Name Enter a name.");
    expect(summary).toHaveTextContent("Variable 1: display name Enter a display name.");
    expect(screen.getByLabelText("Environment name")).toHaveAccessibleDescription(
      /Enter a name of uppercase letters, digits and underscores/,
    );
    expect(calls).toBe(0);
    await user.click(within(summary as HTMLElement).getByRole("link", { name: "Name" }));
    await waitFor(() => expect(name).toHaveFocus());
  });
});

describe("/admin/eggs/$eggId tabs (TASK-0313)", () => {
  // Task: TASK-0313 AC-01
  it("opens the tab from ?tab=, links every tab and keeps edits across tabs", async () => {
    signIn();
    serveEggs([makeEggRecord()]);
    const { user, router } = renderApp(`${PATH}?tab=variables`);
    const variablesTab = await screen.findByRole("tab", { name: "Variables" });
    expect(variablesTab).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("region", { name: "Variables" })).toBeVisible();

    // Selecting a tab replaces the search; the first tab has none.
    await user.click(screen.getByRole("tab", { name: "Install" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ tab: "install" }));
    await user.click(screen.getByRole("tab", { name: "General" }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));

    // An edit marks its tab and shows the one save bar's unsaved state.
    const author = within(await region("General")).getByLabelText("Author");
    await user.type(author, "!");
    expect(screen.getByRole("tab", { name: "General (unsaved)" })).toBeInTheDocument();
    expect(screen.getByText("Unsaved changes")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Install" }));
    await user.click(screen.getByRole("tab", { name: "General (unsaved)" }));
    expect(within(await region("General")).getByLabelText("Author")).toHaveValue(
      "parker@example.com!",
    );
    expect(screen.getAllByRole("button", { name: "Save changes" })).toHaveLength(1);
  });
});

describe("startup mode and installer of a saved egg (TASK-0595)", () => {
  const paper = makeEggRecord().definition;
  if (paper.install === null) throw new Error("fixture has an install script");
  const install = paper.install;
  const argv: EggDefinition = {
    ...paper,
    startup: [
      { label: "Default", argv: ["java", "-Xmx{{server.memory_mib}}M", "-jar", "my server.jar"] },
      { label: "Test", argv: ["./test", "$x"] },
    ],
  };
  const LINES = [`java "-Xmx{{server.memory_mib}}M" -jar 'my server.jar'`, "./test '$x'"];
  const java: EggDefinition = {
    ...paper,
    runtime: "jvm",
    images: [{ label: "Java 21", ref: "ghcr.io/example/java:21", java_major: 21 }],
    startup: [{ label: "Default", argv: ["java", "{{JVM_OPTS}}", "-jar", "server.jar"] }],
  };
  const save = () => screen.getByRole("button", { name: "Save changes" });

  // Task: TASK-0595, SPEC-0002 D63
  it("switches to shell mode only after the lines and the confirmation were shown", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor({ definition: argv });
    const startup = await region("Startup");
    expect(
      within(startup).getByRole("radio", { name: "Argument list, without a shell" }),
    ).toBeChecked();
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    expect(within(startup).getByText("Shell mode starts when you save")).toBeInTheDocument();
    expect(
      within(startup)
        .getAllByLabelText("Startup line")
        .map((field) => (field as HTMLTextAreaElement).value),
    ).toEqual(LINES);

    await user.click(save());
    const dialog = await screen.findByRole("alertdialog", { name: "Change how this egg starts?" });
    expect(dialog).toHaveTextContent(/All servers of this egg run .* from their next start on\./);
    expect(dialog).toHaveTextContent("A node with an older daemon cannot start these servers.");
    expect(bodies).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(save()).toHaveFocus());
    expect(bodies).toEqual([]);

    await user.click(save());
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Save changes" }),
    );
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition).toEqual({
      ...argv,
      startup_mode: "shell",
      startup: argv.startup.map(({ label }, index) => ({ label, argv: [LINES[index]] })),
    });
    // It is the egg's mode now; saving again asks nothing.
    expect(await screen.findByText("This egg runs in shell mode")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    await user.click(save());
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  // Task: TASK-0595, SPEC-0002 D34: the panel says what is missing.
  it("keeps the line in one piece on the way to an argument list", async () => {
    let sent: EggDefinition | undefined;
    server.use(
      onPut("/api/application/eggs/{egg_id}", async ({ request }) => {
        sent = (await request.json()).definition;
        return problem("validation_failed", {
          errors: [{ pointer: "/definition/startup/0/argv/0", code: "validation_failed" }],
        });
      }),
    );
    const { user } = await openEditor({
      definition: {
        ...paper,
        startup_mode: "shell",
        startup: [{ label: "Default", argv: ["./start.sh --world one"] }],
      },
    });
    const startup = await region("Startup");
    await user.click(
      within(startup).getByRole("radio", { name: "Argument list, without a shell" }),
    );
    expect(within(startup).getByLabelText("Program")).toHaveValue("./start.sh --world one");
    await user.click(save());
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(/without a shell, from their next start on/);
    expect(dialog).not.toHaveTextContent("older daemon");
    await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(sent).not.toHaveProperty("startup_mode");
    expect(sent?.startup).toEqual([{ label: "Default", argv: ["./start.sh --world one"] }]);
    expect(within(startup).getByLabelText("Program")).toHaveAccessibleDescription(
      /Enter a literal program path/,
    );
    // The first error takes the focus, not the button.
    await waitFor(() =>
      expect(screen.getByRole("link", { name: "/startup/0/argv/0" })).toHaveFocus(),
    );
  });

  // Task: TASK-0595: the panel answers with the ID of a server (TASK-0564).
  it("names the server whose node is too old", async () => {
    const SERVER = "srv_01jd0000000000000000000001";
    server.use(
      onPut("/api/application/eggs/{egg_id}", () =>
        problem("feature_unavailable", {
          detail: `${SERVER}: The egg uses shell mode, a writable installer, the native stop, SIGABRT or SIGKILL, the Hytale sign-in, or config files with a regular expression, array elements or placeholders in the file name, which require a NodeLink v1.13 or newer Hello.`,
        }),
      ),
      http.get("/api/application/servers/:server_id", ({ params }) =>
        params.server_id === SERVER
          ? HttpResponse.json({ server: { id: SERVER, name: "Lobby" } })
          : undefined,
      ),
    );
    const { user } = await openEditor({ definition: argv });
    const startup = await region("Startup");
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    await user.click(save());
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Save changes" }),
    );
    const link = await screen.findByRole("link", { name: "Lobby" });
    expect(link).toHaveAttribute("href", `/admin/servers/${SERVER}`);
    expect(link.closest("[role=alert]")).toHaveTextContent(
      "Nothing was saved. The egg uses something that the daemon on the node of the server Lobby does not support yet. Update that node, then save again.",
    );
    // The change is still in the editor.
    expect(within(startup).getByRole("radio", { name: "Shell mode" })).toBeChecked();
  });

  // Task: TASK-0595, SPEC-0002 D65
  it("shows a reserved name at the variable and a refused mode at the choice", async () => {
    let pointers = ["/definition/variables/1/env_name"];
    server.use(
      onPut("/api/application/eggs/{egg_id}", () =>
        problem("validation_failed", {
          errors: pointers.map((pointer) => ({ pointer, code: "validation_failed" })),
        }),
      ),
    );
    const { user } = await openEditor({ definition: { ...argv, startup_mode: "shell" } });
    await user.click(save());
    const variables = await region("Variables");
    await waitFor(() =>
      expect(
        within(variables).getAllByLabelText("Environment name")[1],
      ).toHaveAccessibleDescription(/names that the shell uses itself, for example ENV/),
    );
    pointers = ["/definition/startup_mode", "/definition/install/rootfs"];
    await user.click(save());
    await user.click(await screen.findByRole("link", { name: "How the startup command runs" }));
    const choice = await screen.findByRole("group", { name: "How the startup command runs" });
    await waitFor(() => expect(choice).toHaveFocus());
    expect(choice).toHaveAccessibleDescription("This panel does not accept this startup mode.");
    expect(
      within(await region("Install")).getByLabelText("File system of the installer"),
    ).toHaveAccessibleDescription(/This panel does not accept a writable installer\./);
  });

  // Task: TASK-0595, SPEC-0002 D68
  it("offers the writable installer on its own and confirms it", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor();
    const section = await region("Install");
    const choice = within(section).getByLabelText("File system of the installer");
    expect(choice).toHaveValue("read_only");
    await user.selectOptions(choice, "Writable");
    await user.click(save());
    const dialog = await screen.findByRole("alertdialog", {
      name: "Change the installer of this egg?",
    });
    expect(dialog).toHaveTextContent(/From the next installation on/);
    expect(dialog).toHaveTextContent("older daemon");
    await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition).toEqual({
      ...paper,
      install: { ...install, rootfs: "writable" },
    });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    // Read-only is the default and needs no field.
    await user.selectOptions(choice, "Read-only");
    await user.click(save());
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Save changes" }),
    );
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[1]?.definition).toEqual(paper);
  });

  // Task: TASK-0595, SPEC-0002 D63: shell mode excludes the Java runtime.
  it("says that Halvo no longer sets the Java options and refuses their placeholder", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor({ definition: java });
    const startup = await region("Startup");
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    expect(
      within(startup).getByText("Halvo no longer sets the Java options of this egg"),
    ).toBeInTheDocument();
    const line = within(startup).getByLabelText("Startup line");
    await user.click(save());
    expect(line).toHaveAccessibleDescription(/Shell mode does not know \{\{JVM_OPTS\}\}/);
    fireEvent.change(line, { target: { value: "java -Xmx{{server.heap_mib}}M -jar server.jar" } });
    await user.click(save());
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(
      "The runtime jvm and the Java versions of the images are removed from the saved egg. Halvo no longer sets the Java options of these servers.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.definition).toEqual({
      ...paper,
      images: [{ label: "Java 21", ref: "ghcr.io/example/java:21" }],
      startup_mode: "shell",
      startup: [{ label: "Default", argv: ["java -Xmx{{server.heap_mib}}M -jar server.jar"] }],
    });
    // It is saved, so nothing is announced for "when you save" any more.
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(within(startup).getByText("This egg runs in shell mode")).toBeInTheDocument();
    expect(document.querySelector("[data-loses-runtime]")).toBeNull();
  });

  // Task: TASK-0595: the arguments of the egg must not be lost on a look at the other mode.
  it("gives the arguments and the Java runtime back, also after a save", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor({ definition: java });
    const startup = await region("Startup");
    const list = () =>
      within(startup).getByRole("radio", { name: "Argument list, without a shell" });
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    fireEvent.change(within(startup).getByLabelText("Startup line"), {
      target: { value: "java -Xmx1G -jar server.jar" },
    });
    expect(list()).toHaveAccessibleDescription(
      /The arguments of this egg come back as they were\. Changes to the startup line do not go into them\./,
    );
    await user.click(list());
    expect(within(startup).getByLabelText("Argument 2")).toHaveValue("{{JVM_OPTS}}");
    expect(within(startup).getByLabelText("Argument 4")).toHaveValue("server.jar");
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    expect(within(startup).getByLabelText("Startup line")).toHaveValue(
      "java -Xmx1G -jar server.jar",
    );

    const confirm = async () => {
      await user.click(save());
      const dialog = await screen.findByRole("alertdialog");
      const text = dialog.textContent;
      await user.click(within(dialog).getByRole("button", { name: "Save changes" }));
      await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
      return text;
    };
    await confirm();
    await user.click(list());
    expect(await confirm()).toContain(
      "The runtime jvm and the Java versions of the images are saved again. Halvo sets the Java options of these servers.",
    );
    expect(bodies[1]?.definition).toEqual(java);
  });

  // Task: TASK-0595: an error must lead to a field that is there.
  it("does not stop at a Java version that shell mode leaves out", async () => {
    const bodies = captureUpdates();
    const { user } = await openEditor({ definition: java });
    const version = within(await region("Images")).getByLabelText("Java version");
    fireEvent.change(version, { target: { value: "21a" } });
    await user.click(save());
    expect(version).toHaveAccessibleDescription(/Enter a whole number without decimals\./);
    const startup = await region("Startup");
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    expect(screen.queryByRole("link", { name: "/images/0/java_major" })).toBeNull();
    fireEvent.change(within(startup).getByLabelText("Startup line"), {
      target: { value: "java -jar server.jar" },
    });
    await user.click(save());
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Save changes" }),
    );
    await waitFor(() => expect(bodies).toHaveLength(1));
  });

  // Task: TASK-0595: their start script splits quoted blanks and drops empty arguments.
  it("says what the start script of Java images does to the line", async () => {
    const { user } = await openEditor({ definition: argv });
    const startup = await region("Startup");
    await user.click(within(startup).getByRole("radio", { name: "Shell mode" }));
    const callout = startup.querySelector("[data-shell-mode=draft]");
    expect(callout).toHaveTextContent(
      "Every startup command is now one line below. Check it before you save: the start script of Java images splits arguments at blanks, even inside quotes, and leaves out empty ones.",
    );
  });

  // Task: TASK-0595
  it("shows the mode without a choice to an admin who may only read eggs", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.eggs.read", scope: { all: true, node_ids: [] } },
    ]);
    serveEggs([makeEggRecord({ definition: { ...argv, startup_mode: "shell" } })]);
    renderApp(PATH);
    expect(await screen.findByText("This egg runs in shell mode")).toBeInTheDocument();
    expect(screen.queryByRole("radio")).toBeNull();
    expect(screen.queryByText(/import the egg again/)).toBeNull();
  });
});
