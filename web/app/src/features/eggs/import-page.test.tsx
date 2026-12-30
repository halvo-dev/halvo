import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { EggImportPreview, Schemas } from "@/lib/api";
import {
  makeEggRecord,
  makeImportPreview,
  makePaperDefinition,
  makeVariable,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const PREVIEW_ID = "eim_01jd0000000000000000000001";

function servePreview(preview: EggImportPreview) {
  server.use(
    onPost("/api/application/egg-imports", () => json(preview, 201)),
    onGet("/api/application/egg-imports/{import_id}", ({ params }) =>
      params.import_id === preview.id ? json(preview) : problem("not_found"),
    ),
  );
}

function captureConfirm(status: 200 | 201 = 201) {
  const bodies: Schemas["EggImportConfirmRequest"][] = [];
  server.use(
    onPost("/api/application/egg-imports/{import_id}/confirm", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      return json(makeEggRecord({ definition: body.definition ?? makePaperDefinition() }), status);
    }),
  );
  return bodies;
}

const withErrors = makeImportPreview({
  error_count: 2,
  issues: [
    {
      severity: "error",
      code: "startup_shell_construct",
      source_pointer: "/startup",
      target_pointer: "/startup/0/argv/0",
      detail: "Shell construct `;` at byte offset 31; use separate arguments.",
    },
    {
      severity: "error",
      code: "image_invalid",
      source_pointer: "/docker_images/Java 21",
      target_pointer: "/images/0/ref",
      detail: "<script>alert('x')</script> is not a valid image reference.",
    },
    {
      severity: "warning",
      code: "parser_unsupported",
      source_pointer: "/config/files/config.yml",
      target_pointer: null,
      detail: "The parser ini is not supported; the entry was dropped.",
    },
    {
      severity: "info",
      code: "placeholder_rewritten",
      source_pointer: "/startup",
      target_pointer: "/startup/0/argv/2",
      detail: "{{SERVER_MEMORY}} was rewritten to {{server.memory_mib}}.",
    },
  ],
});

describe("/admin/eggs/import source step (AC-36)", () => {
  // AC: SPEC-0002 AC-36
  it("imports pasted content and shows the full preview before anything is saved", async () => {
    signIn();
    let request: Schemas["EggImportRequest"] | undefined;
    const preview = makeImportPreview();
    server.use(
      onPost("/api/application/egg-imports", async ({ request: r }) => {
        request = await r.json();
        return json(preview, 201);
      }),
      onGet("/api/application/egg-imports/{import_id}", () => json(preview)),
    );
    const confirms = captureConfirm();
    const { user, router } = renderApp("/admin/eggs/import");
    await user.click(await screen.findByLabelText("Paste the content"));
    await user.click(screen.getByLabelText("Egg content"));
    await user.paste('{"meta":{"version":"PTDL_v2"}}');
    await user.click(screen.getByRole("button", { name: "Show preview" }));

    await screen.findByRole("heading", { level: 1, name: "Review import" });
    expect(request).toEqual({
      source_kind: "content",
      content: '{"meta":{"version":"PTDL_v2"}}',
      url: null,
    });
    expect(router.state.location.search).toEqual({ preview: PREVIEW_ID });

    // Images, startup argv, stop, install image and script, variables, config files.
    const images = screen.getByRole("region", { name: "Images" });
    expect(images).toHaveTextContent("ghcr.io/pterodactyl/yolks:java_21");
    const startup = screen.getByRole("region", { name: "Startup" });
    const argv = within(startup).getAllByRole("list", { name: "Arguments" })[0];
    if (argv === undefined) throw new Error("argv");
    expect(
      within(argv)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["java", "-Xms128M", "-Xmx{{server.memory_mib}}M", "-jar", "{{var.SERVER_JARFILE}}"]);
    expect(screen.getByRole("region", { name: "Stop and start detection" })).toHaveTextContent(
      "Console command stop",
    );
    const install = screen.getByRole("region", { name: "Install" });
    expect(install).toHaveTextContent("ghcr.io/pterodactyl/installers:alpine");
    const script = within(install).getByLabelText("Install script");
    expect(script).toHaveAttribute("readonly");
    expect(script).toHaveValue(makePaperDefinition().install?.script);
    const variables = screen.getByRole("region", { name: "Variables" });
    expect(variables).toHaveTextContent("RCON password");
    expect(variables).toHaveTextContent("Hidden");
    expect(variables).toHaveTextContent("Whole number, 1 to 500, optional");
    expect(variables).toHaveTextContent("Switch: true or false, required");
    expect(screen.getByRole("region", { name: "Config files" })).toHaveTextContent(
      "server.properties (properties, created if missing)",
    );
    // The install script and log text are text, never markup (T-B07).
    expect(document.querySelector("main b")).toBeNull();
    expect(confirms).toHaveLength(0);
  });

  // AC: SPEC-0002 AC-36
  it("uploads a .json file as content", async () => {
    signIn();
    let request: Schemas["EggImportRequest"] | undefined;
    server.use(
      onPost("/api/application/egg-imports", async ({ request: r }) => {
        request = await r.json();
        return json(makeImportPreview(), 201);
      }),
      onGet("/api/application/egg-imports/{import_id}", () => json(makeImportPreview())),
    );
    const { user } = renderApp("/admin/eggs/import");
    const file = new File(['{"name":"Paper"}'], "egg-paper.json", { type: "application/json" });
    await user.upload(await screen.findByLabelText("Egg file"), file);
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    await screen.findByRole("heading", { level: 1, name: "Review import" });
    expect(request).toEqual({ source_kind: "content", content: '{"name":"Paper"}', url: null });
  });

  // AC: SPEC-0002 AC-36
  it("refuses a file over 2 MiB and a missing file on the client", async () => {
    signIn();
    const { user } = renderApp("/admin/eggs/import");
    const input = await screen.findByLabelText("Egg file");
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    expect(input).toHaveAccessibleDescription(/Choose an egg file\./);
    expect(input).toHaveFocus();
    const big = new File(["x".repeat(2_097_153)], "big.yaml", { type: "application/yaml" });
    await user.upload(input, big);
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    expect(input).toHaveAccessibleDescription(/The file must be between 1 byte and 2 MiB\./);
  });

  // AC: SPEC-0002 AC-36
  it("imports from an https URL and refuses other URLs on the client", async () => {
    signIn();
    let request: Schemas["EggImportRequest"] | undefined;
    server.use(
      onPost("/api/application/egg-imports", async ({ request: r }) => {
        request = await r.json();
        return json(makeImportPreview(), 201);
      }),
      onGet("/api/application/egg-imports/{import_id}", () => json(makeImportPreview())),
    );
    const { user } = renderApp("/admin/eggs/import");
    await user.click(await screen.findByLabelText("Fetch from a URL"));
    const url = screen.getByLabelText("Egg URL");
    await user.type(url, "http://eggs.example.com/paper.json");
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    expect(url).toHaveAccessibleDescription(/Enter an https URL/);
    expect(request).toBeUndefined();

    await user.clear(url);
    await user.type(url, "https://eggs.example.com/paper.json");
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    await screen.findByRole("heading", { level: 1, name: "Review import" });
    expect(request).toEqual({
      source_kind: "url",
      content: null,
      url: "https://eggs.example.com/paper.json",
    });
  });

  it.each([
    [
      "egg_source_invalid",
      { detail: "YAML aliases are not allowed." },
      /The file is not an egg that can be imported\. YAML aliases are not allowed\. Halvo imports PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2 and PLCN_v3/,
    ],
    [
      "egg_fetch_failed",
      {},
      /The egg could not be downloaded from the URL\. The panel only fetches public https addresses/,
    ],
    [
      "rate_limited",
      { retryAfterSeconds: 90 },
      /Too many imports\. Try again in 90 seconds\. At most 20 open previews and 30 imports per minute/,
    ],
    ["feature_unavailable", {}, /This is not available yet\./],
  ] as const)("explains %s and moves focus to it", async (code, options, text) => {
    signIn();
    server.use(onPost("/api/application/egg-imports", () => problem(code, options)));
    const { user } = renderApp("/admin/eggs/import");
    await user.click(await screen.findByLabelText("Paste the content"));
    await user.click(screen.getByLabelText("Egg content"));
    await user.paste("name: x");
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(text);
    await waitFor(() => expect(alert).toHaveFocus());
  });
});

describe("/admin/eggs/import?preview= review step (AC-36, T-L04)", () => {
  // AC: SPEC-0002 AC-36
  it("groups every issue by severity with source and target pointers, escaped", async () => {
    signIn();
    servePreview(withErrors);
    renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    const report = await screen.findByRole("region", { name: "Issues" });
    const errors = within(report).getByRole("heading", { name: "Errors (2)" }).closest("section");
    if (errors === null) throw new Error("errors group");
    expect(errors).toHaveTextContent("The startup command uses shell syntax");
    expect(errors).toHaveTextContent("startup_shell_construct");
    expect(errors).toHaveTextContent("Shell construct `;` at byte offset 31");
    expect(errors).toHaveTextContent("Source/startup");
    expect(errors).toHaveTextContent("Target/startup/0/argv/0");
    expect(errors).toHaveTextContent("<script>alert('x')</script> is not a valid image reference.");
    expect(document.querySelector("main script")).toBeNull();
    expect(within(report).getByRole("heading", { name: "Warnings (1)" })).toBeInTheDocument();
    expect(within(report).getByRole("heading", { name: "Notes (1)" })).toBeInTheDocument();
  });

  // Task: TASK-0566 AC-02
  it("says that a condition takes effect, not that a change is unsupported", async () => {
    signIn();
    const issue = {
      code: "edit_unsupported",
      source_pointer: "/config/files/server.properties/find",
      target_pointer: "/config_files/0/edits",
    } as const;
    servePreview(
      makeImportPreview({
        id: PREVIEW_ID,
        issues: [
          { ...issue, severity: "warning", detail: "The edit was dropped." },
          { ...issue, severity: "info", detail: "Halvo applies the condition." },
        ],
      }),
    );
    renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    const report = await screen.findByRole("region", { name: "Issues" });
    const group = (name: string) =>
      within(report).getByRole("heading", { name }).closest("section") as HTMLElement;
    expect(group("Notes (1)")).toHaveTextContent("A condition in a config file now takes effect");
    expect(group("Warnings (1)")).toHaveTextContent("A change to a config file is not supported");
  });

  // AC: SPEC-0002 AC-36
  it("disables confirm while errors exist and saves an edited definition from the editor", async () => {
    signIn();
    servePreview(withErrors);
    const confirms = captureConfirm();
    serveEggs([makeEggRecord()]);
    const { user, router } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    const save = await screen.findByRole("button", { name: "Save egg" });
    expect(save).toBeDisabled();
    expect(save).toHaveAccessibleDescription(
      "The import has errors. Choose “Edit before saving” to fix them in the editor.",
    );

    await user.click(screen.getByRole("button", { name: "Edit before saving" }));
    expect(await screen.findByRole("heading", { name: "Edit before saving" })).toBeInTheDocument();
    // Prefilled, with the import's errors on their target fields.
    const startup = screen.getByRole("region", { name: "Startup" });
    const program = within(startup).getAllByLabelText("Program")[0];
    if (program === undefined) throw new Error("program");
    expect(program).toHaveValue("java");
    expect(program).toHaveAttribute("aria-invalid", "true");
    expect(program).toHaveAccessibleDescription(/Shell construct `;` at byte offset 31/);
    await user.clear(program);
    await user.type(program, "/usr/bin/java");

    await user.click(screen.getByRole("button", { name: "Confirm and save egg" }));
    await waitFor(() => expect(confirms).toHaveLength(1));
    expect(confirms[0]?.target_egg_id).toBeNull();
    expect(confirms[0]?.expected_version).toBeNull();
    expect(confirms[0]?.definition?.startup[0]?.argv[0]).toBe("/usr/bin/java");
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${PAPER_EGG_ID}`));
  });

  // AC: SPEC-0002 AC-36
  it("maps validation errors of an edited definition back into the editor", async () => {
    signIn();
    servePreview(withErrors);
    server.use(
      onPost("/api/application/egg-imports/{import_id}/confirm", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/definition/images/0/ref", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit before saving" }));
    await user.click(screen.getByRole("button", { name: "Confirm and save egg" }));
    const ref = within(screen.getByRole("region", { name: "Images" })).getAllByLabelText(
      "Image reference",
    )[0];
    await waitFor(() =>
      expect(ref).toHaveAccessibleDescription(/This value is not accepted\. Check the hint/),
    );
  });

  // AC: SPEC-0002 AC-36
  it("confirms a clean preview with definition null and opens the new egg", async () => {
    signIn();
    servePreview(makeImportPreview());
    const confirms = captureConfirm();
    serveEggs([makeEggRecord()]);
    const { user, router } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Save egg" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${PAPER_EGG_ID}`));
    expect(confirms).toEqual([{ target_egg_id: null, expected_version: null, definition: null }]);
  });

  // AC: SPEC-0002 AC-36
  it("shows added, removed and changed variables of an update and requires an explicit confirm", async () => {
    signIn();
    const before = makeEggRecord({
      version: 3,
      definition: makePaperDefinition({
        variables: [
          makeVariable({ env_name: "SERVER_JARFILE", name: "Server jar file", default: "old.jar" }),
          makeVariable({ env_name: "LEGACY_FLAG", name: "Legacy flag" }),
        ],
      }),
    });
    const preview = makeImportPreview({
      match: { egg_id: PAPER_EGG_ID, version: 3 },
      definition: makePaperDefinition({
        variables: [
          makeVariable({ env_name: "SERVER_JARFILE", name: "Server jar file", default: "new.jar" }),
          makeVariable({ env_name: "MOTD", name: "Message of the day" }),
        ],
      }),
    });
    servePreview(preview);
    serveEggs([before]);
    const confirms = captureConfirm(200);
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);

    // The section is replaced once the existing egg has loaded.
    await screen.findByText(/This import updates Paper \(version 3\), which 2 servers use\./);
    const diff = screen.getByRole("region", { name: "Changes to the existing egg" });
    within(diff).getByText(/This import updates Paper \(version 3\), which 2 servers use\./);
    expect(
      within(diff).getByRole("heading", { name: "Added variables (1)" }).parentElement,
    ).toHaveTextContent("Message of the day");
    const removed = within(diff).getByRole("heading", { name: "Removed variables (1)" });
    expect(removed.parentElement).toHaveTextContent("Legacy flag (LEGACY_FLAG)");
    expect(removed.parentElement).toHaveTextContent("The values servers have stored");
    expect(
      within(diff).getByRole("heading", { name: "Changed variables (1)" }).parentElement,
    ).toHaveTextContent("Changed: default");

    const update = screen.getByRole("button", { name: "Update egg" });
    expect(update).toBeDisabled();
    expect(update).toHaveAccessibleDescription(
      "Confirm that you reviewed the changes to the existing egg.",
    );
    await user.click(
      within(diff).getByLabelText("I reviewed these changes and want to update Paper."),
    );
    expect(update).toBeEnabled();
    await user.click(update);
    await waitFor(() => expect(confirms).toHaveLength(1));
    expect(confirms[0]).toEqual({ target_egg_id: null, expected_version: 3, definition: null });
  });

  // AC: SPEC-0002 AC-36
  it("shows a restart action for an expired or unknown preview (404)", async () => {
    signIn();
    server.use(onGet("/api/application/egg-imports/{import_id}", () => problem("not_found")));
    const { user, router } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    expect(
      await screen.findByText("This preview has expired or no longer exists"),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Start a new import" }));
    await screen.findByRole("heading", { level: 1, name: "Import egg" });
    expect(router.state.location.search).toEqual({});
  });

  // AC: SPEC-0002 AC-36
  it("treats a preview past expires_at, and a 404 on confirm, as expired", async () => {
    signIn();
    servePreview(makeImportPreview({ expires_at: "2020-01-01T00:00:00Z" }));
    renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    expect(
      await screen.findByText("This preview has expired or no longer exists"),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-36
  it("turns a confirm that finds the preview gone into the expired state", async () => {
    signIn();
    servePreview(makeImportPreview());
    server.use(
      onPost("/api/application/egg-imports/{import_id}/confirm", () => problem("not_found")),
    );
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Save egg" }));
    expect(
      await screen.findByText("This preview has expired or no longer exists"),
    ).toBeInTheDocument();
  });

  it.each([
    ["conflict", /The egg was changed after this preview was made\./],
    ["egg_update_incompatible", /Updating the egg would make existing servers invalid/],
    ["egg_import_invalid", /The import still has errors\./],
  ] as const)("explains %s on confirm", async (code, text) => {
    signIn();
    servePreview(makeImportPreview());
    server.use(onPost("/api/application/egg-imports/{import_id}/confirm", () => problem(code)));
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Save egg" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
  });

  // AC: SPEC-0002 AC-36
  it("cannot save a preview without a definition", async () => {
    signIn();
    servePreview(makeImportPreview({ definition: null, error_count: 1 }));
    renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    const save = await screen.findByRole("button", { name: "Save egg" });
    expect(save).toBeDisabled();
    expect(save).toHaveAccessibleDescription(/produced no complete definition/);
    expect(screen.queryByRole("button", { name: "Edit before saving" })).toBeNull();
  });
});

describe("shell mode in the import preview (TASK-0595)", () => {
  const LINE = "bash start.sh && echo {{var.SERVER_JARFILE}}";
  const paper = makePaperDefinition();
  if (paper.install === null) throw new Error("fixture has an install script");
  const shell = makePaperDefinition({
    startup_mode: "shell",
    startup: [{ label: "Default", argv: [LINE] }],
    install: { ...paper.install, rootfs: "writable" },
  });
  const issue = {
    severity: "warning",
    code: "startup_shell_construct",
    source_pointer: "/startup",
    target_pointer: "/startup/0/argv",
    detail: "The startup command uses a shell construct: &&; the egg is imported in shell mode.",
  } as const;
  const shellPreview = makeImportPreview({ definition: shell, issues: [issue], warning_count: 1 });

  // Task: TASK-0595
  it("explains shell mode and turns it on only with the confirmation", async () => {
    signIn();
    servePreview(shellPreview);
    const confirms = captureConfirm();
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    expect(await screen.findByText("This egg runs in shell mode")).toBeInTheDocument();
    await user.click(screen.getByText("What shell mode changes"));
    expect(screen.getByText(/never become part of the line/)).toBeVisible();
    expect(
      screen.getByText("The startup command uses shell syntax, so the egg runs in shell mode"),
    ).toBeInTheDocument();
    const startup = screen.getByRole("region", { name: "Startup" });
    expect(within(startup).getByText(LINE)).toBeInTheDocument();
    expect(within(startup).queryByRole("list", { name: "Arguments" })).toBeNull();
    expect(
      within(screen.getByRole("region", { name: "Install" })).getByText("Writable"),
    ).toBeInTheDocument();

    const save = screen.getByRole("button", { name: "Save egg" });
    expect(save).toHaveAccessibleDescription(/Confirming saves the egg in shell mode/);
    expect(confirms).toHaveLength(0);
    await user.click(save);
    await waitFor(() => expect(confirms).toHaveLength(1));
    expect(confirms[0]?.definition).toBeNull();
  });

  // Task: TASK-0595
  it("lets the admin use an argument list instead, before anything is saved", async () => {
    signIn();
    servePreview(shellPreview);
    const confirms = captureConfirm();
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit before saving" }));
    await user.click(screen.getByRole("tab", { name: /^Startup and images/ }));
    expect(screen.getByLabelText("Shell mode")).toBeChecked();
    await user.click(screen.getByLabelText("Argument list, without a shell"));
    // Nothing splits the line for the admin; it starts as the program.
    const program = screen.getByLabelText("Program");
    expect(program).toHaveValue(LINE);
    await user.clear(program);
    await user.type(program, "./start");
    // Going back takes along what was typed; a new egg has no servers to ask about.
    await user.click(screen.getByLabelText("Shell mode"));
    expect(screen.getByLabelText("Startup line")).toHaveValue("./start");
    await user.click(screen.getByLabelText("Argument list, without a shell"));
    await user.click(screen.getByRole("button", { name: "Confirm and save egg" }));
    await waitFor(() => expect(confirms).toHaveLength(1));
    const { startup_mode: _, ...argv } = shell;
    expect(confirms[0]?.definition).toEqual({
      ...argv,
      startup: [{ label: "Default", argv: ["./start"] }],
    });
  });

  // Task: TASK-0595: the panel names the command, the editor has one field for it.
  it("leads the error of an empty second command to its line", async () => {
    signIn();
    servePreview(
      makeImportPreview({
        definition: makePaperDefinition({
          startup_mode: "shell",
          startup: [
            { label: "A", argv: ["a && b"] },
            { label: "B", argv: [] },
          ],
        }),
        error_count: 1,
        issues: [
          {
            severity: "error",
            code: "field_missing",
            source_pointer: "/startup",
            target_pointer: "/startup/1/argv",
            detail: "The startup command is empty.",
          },
        ],
      }),
    );
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit before saving" }));
    await user.click(await screen.findByRole("link", { name: "/startup/1/argv/0" }));
    const line = screen.getAllByLabelText("Startup line")[1];
    await waitFor(() => expect(line).toHaveFocus());
    expect(line).toHaveAccessibleDescription(/The startup command is empty\./);
  });

  // Task: TASK-0595
  it("shows a change of the startup mode and of the installer file system in an update", async () => {
    signIn();
    serveEggs([makeEggRecord()]);
    servePreview(
      makeImportPreview({ definition: shell, match: { egg_id: PAPER_EGG_ID, version: 3 } }),
    );
    renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    // The card is replaced once the existing egg has loaded.
    expect(
      await screen.findByText("Shell mode (before: Argument list, without a shell)"),
    ).toBeInTheDocument();
    expect(screen.getByText("Writable (before: Read-only)")).toBeInTheDocument();
  });

  // Task: TASK-0595
  it("says nothing about shell mode for an argument list", async () => {
    signIn();
    servePreview(makeImportPreview());
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit before saving" }));
    expect(screen.queryByText("This egg runs in shell mode")).toBeNull();
    await user.click(screen.getByRole("tab", { name: /^Startup and images/ }));
    expect(screen.getByLabelText("Argument list, without a shell")).toBeChecked();
    expect(screen.queryByText("This egg runs in shell mode")).toBeNull();
  });

  // Task: TASK-0595: the review compared the mode of the preview, not this one.
  it("asks before an update of an existing egg gets another mode in the editor", async () => {
    signIn();
    serveEggs([makeEggRecord()]);
    servePreview(
      makeImportPreview({ definition: shell, match: { egg_id: PAPER_EGG_ID, version: 3 } }),
    );
    const confirms = captureConfirm();
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit before saving" }));
    await user.click(await screen.findByRole("checkbox", { name: /reviewed/i }));
    await user.click(screen.getByRole("tab", { name: /^Install/ }));
    await user.selectOptions(screen.getByLabelText("File system of the installer"), "Read-only");
    await user.click(screen.getByRole("button", { name: "Confirm and update egg" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(confirms).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Confirm and update egg" }));
    await waitFor(() => expect(confirms).toHaveLength(1));
    expect(confirms[0]?.definition?.install).not.toHaveProperty("rootfs");
  });
});

describe("import flow with the keyboard only (AC-39)", () => {
  // AC: SPEC-0002 AC-39
  it("moves focus to the editor heading on “Edit before saving” and back to the preview", async () => {
    signIn();
    servePreview(withErrors);
    const { user } = renderApp(`/admin/eggs/import?preview=${PREVIEW_ID}`);
    const edit = await screen.findByRole("button", { name: "Edit before saving" });
    edit.focus();
    await user.keyboard("{Enter}");
    const heading = await screen.findByRole("heading", { level: 2, name: "Edit before saving" });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(document.activeElement).not.toBe(document.body);

    const back = screen.getByRole("button", { name: "Back to the preview" });
    back.focus();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 2, name: "Import preview" })).toHaveFocus(),
    );
  });

  // AC: SPEC-0002 AC-39
  it("source → preview → confirm without a pointer", async () => {
    signIn();
    servePreview(makeImportPreview());
    const confirms = captureConfirm();
    serveEggs([makeEggRecord()]);
    const { user, router } = renderApp("/admin/eggs/import");
    const heading = await screen.findByRole("heading", { level: 1, name: "Import egg" });
    heading.focus();

    await user.tab();
    expect(screen.getByLabelText("Upload a file")).toHaveFocus();
    await user.keyboard("{ArrowRight}");
    expect(screen.getByLabelText("Paste the content")).toBeChecked();
    await user.tab();
    expect(screen.getByLabelText("Egg content")).toHaveFocus();
    await user.keyboard("name: paper");
    await user.tab();
    expect(screen.getByRole("button", { name: "Show preview" })).toHaveFocus();
    await user.keyboard("{Enter}");

    // The review takes focus, then Tab reaches "Save egg" through the preview.
    await screen.findByRole("heading", { level: 1, name: "Review import" });
    await waitFor(() =>
      expect(screen.getByRole("heading", { level: 2, name: "Import preview" })).toHaveFocus(),
    );
    const save = screen.getByRole("button", { name: "Save egg" });
    for (let step = 0; step < 40 && document.activeElement !== save; step += 1) await user.tab();
    expect(save).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(router.state.location.pathname).toBe(`/admin/eggs/${PAPER_EGG_ID}`));
    expect(confirms).toHaveLength(1);
  });
});
