// TASK-0673: an egg that inherits from another one is imported and updated with
// its parent, which the admin chooses in the preview.
import { screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { EggImportPreview, Schemas } from "@/lib/api";
import {
  makeEggRecord,
  makeImportPreview,
  makePaperDefinition,
  PAPER_EGG_ID,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const PARENT_ID = "egg_01jd0000000000000000000077";
const PARENT_NAME = "Forge (Grundlage für alle Modpack-Server der Abteilung Netzwerkbetrieb)";
const FIRST = "eim_01jd0000000000000000000011";
const SECOND = "eim_01jd0000000000000000000012";
const SOURCE_URL = "https://eggs.example.com/child.json?token=EXAMPLE";

type Issue = EggImportPreview["issues"][number];

const unresolved = (source_pointer: string, detail = "Import it with its parent egg."): Issue => ({
  severity: "error",
  code: "inheritance_unresolved",
  source_pointer,
  target_pointer: null,
  detail,
});
const CONFIG = unresolved("/config_from");
const SCRIPT = unresolved("/copy_script_from");

const incomplete = (issues: Issue[], overrides: Partial<EggImportPreview> = {}) =>
  makeImportPreview({ id: FIRST, issues, error_count: issues.length, ...overrides });
const complete = makeImportPreview({ id: SECOND, issues: [], warning_count: 0 });

const child = makeEggRecord({
  source: {
    format: "PTDL_v2",
    source_uuid: null,
    update_url: SOURCE_URL,
    sha256: "a".repeat(64),
    imported_at: "2026-11-22T12:00:00Z",
  },
});
const parent = makeEggRecord({
  id: PARENT_ID,
  definition: { ...makePaperDefinition(), name: PARENT_NAME },
});

/** The panel's answers to the imports, in order, and what it was asked. */
function serve(answers: (EggImportPreview | (() => Response))[], eggs = [child, parent]) {
  const imports: Schemas["EggImportRequest"][] = [];
  const confirms: Schemas["EggImportConfirmRequest"][] = [];
  const previews = answers.filter((answer) => typeof answer !== "function");
  signIn();
  serveEggs(eggs);
  server.use(
    onPost("/api/application/egg-imports", async ({ request }) => {
      const answer = answers[imports.length];
      imports.push(await request.json());
      if (answer === undefined) return problem("internal");
      return typeof answer === "function" ? (answer() as never) : json(answer, 201);
    }),
    onGet("/api/application/egg-imports/{import_id}", ({ params }) => {
      const preview = previews.find((candidate) => candidate.id === params.import_id);
      return preview === undefined ? problem("not_found") : json(preview);
    }),
    onPost("/api/application/egg-imports/{import_id}/confirm", async ({ request }) => {
      confirms.push(await request.json());
      return json(makeEggRecord(), 200);
    }),
  );
  return { imports, confirms };
}

const section = () => screen.findByRole("region", { name: "Parent egg" });
const select = async () => within(await section()).findByRole("combobox", { name: "Parent egg" });
const importWithParent = () => screen.getByRole("button", { name: "Import with this parent" });

async function chooseParent(user: UserEvent) {
  await user.selectOptions(await select(), PARENT_NAME);
  await user.click(importWithParent());
  await screen.findByText("The import found no issues.");
}

async function importFile(user: UserEvent, content: string) {
  await user.upload(
    await screen.findByLabelText("Egg file"),
    new File([content], "egg-child.json", { type: "application/json" }),
  );
  await user.click(screen.getByRole("button", { name: "Show preview" }));
}

describe("import with a parent", () => {
  // Task: TASK-0673 AC-01
  it("imports a file again with the chosen parent", async () => {
    const { imports, confirms } = serve([incomplete([CONFIG, SCRIPT]), complete]);
    const { user, router } = renderApp("/admin/eggs/import");
    await importFile(user, '{"name":"child"}');

    expect(await section()).toHaveTextContent(
      "This egg takes its configuration and its install script from another egg, its parent.",
    );
    expect(await section()).toHaveTextContent(
      "If they come from two different eggs, choose the one with the configuration",
    );
    expect(screen.getByRole("button", { name: "Save egg" })).toBeDisabled();
    expect(screen.getByText(/The egg needs its parent\. Choose it above/)).toBeInTheDocument();

    const field = await select();
    await user.click(importWithParent());
    expect(field).toHaveFocus();
    expect(field).toHaveAccessibleDescription(/^Choose the parent egg\./);
    expect(imports).toHaveLength(1);

    await chooseParent(user);
    expect(imports).toEqual([
      { source_kind: "content", content: '{"name":"child"}', url: null },
      { source_kind: "content", content: '{"name":"child"}', url: null, parent_egg_id: PARENT_ID },
    ]);
    expect(router.state.location.search).toEqual({ preview: SECOND });
    // The parent is named now, and there is nothing left to choose.
    expect(await screen.findByText(PARENT_NAME)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Parent egg" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Save egg" }));
    await waitFor(() =>
      expect(confirms).toEqual([{ target_egg_id: null, expected_version: null, definition: null }]),
    );
  });

  // Task: TASK-0673 AC-01
  it("shows how the source names the parent, next to the choice", async () => {
    const config = 'The egg inherits its configuration from the parent egg "<b>7</b>" but …';
    const script = 'The egg inherits its install script from the parent egg "9" but …';
    serve([
      incomplete([
        unresolved("/config_from", config),
        unresolved("/config/extends", config),
        unresolved("/copy_script_from", script),
      ]),
    ]);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    const lines = within(await section()).getAllByRole("listitem");
    expect(lines.map((line) => line.textContent)).toEqual([config, script]);
    expect(lines[0]?.closest("[lang]")).toHaveAttribute("lang", "en");
  });

  // Task: TASK-0673 AC-01
  it("imports a URL again with the chosen parent", async () => {
    const { imports } = serve([incomplete([SCRIPT]), complete]);
    const { user } = renderApp("/admin/eggs/import");
    await user.click(await screen.findByLabelText("Fetch from a URL"));
    await user.type(screen.getByLabelText("Egg URL"), SOURCE_URL);
    await user.click(screen.getByRole("button", { name: "Show preview" }));
    expect(await section()).toHaveTextContent("This egg takes its install script from another egg");
    await chooseParent(user);
    expect(imports[1]).toEqual({
      source_kind: "url",
      content: null,
      url: SOURCE_URL,
      parent_egg_id: PARENT_ID,
    });
  });

  // Task: TASK-0673 AC-01
  it("says that the chosen parent lacks a part as well", async () => {
    const again = incomplete([SCRIPT], { id: SECOND });
    const { imports } = serve([incomplete([CONFIG, SCRIPT]), again]);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    await user.selectOptions(await select(), PARENT_NAME);
    await user.click(importWithParent());
    // The script may come from another egg, which cannot be a second parent.
    await screen.findByText(/^The install script is still missing\..*keep this one and add/);
    const field = await select();
    expect(field).toHaveValue(PARENT_ID);
    expect(field).toBeInvalid();
    expect(imports).toHaveLength(2);
  });

  // Task: TASK-0673 AC-01
  it("explains a parent that the panel refuses", async () => {
    serve([
      incomplete([CONFIG]),
      () =>
        problem("validation_failed", {
          errors: [{ pointer: "/parent_egg_id", code: "validation_failed" }],
        }),
      () => problem("forbidden"),
    ]);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    await user.selectOptions(await select(), PARENT_NAME);
    await user.click(importWithParent());
    const field = await select();
    await waitFor(() => expect(field).toHaveFocus());
    expect(field).toHaveAccessibleDescription(/^This egg cannot be the parent\./);
    // S-01: the server decides, whatever the list offered.
    await user.click(importWithParent());
    expect(await screen.findByRole("alert")).toHaveTextContent("The egg could not be imported");
  });

  // Task: TASK-0673 AC-01
  it("offers the parent when only the config files are missing", async () => {
    const preview = incomplete(
      [
        {
          severity: "warning",
          code: "inheritance_dropped",
          source_pointer: "/config_from",
          target_pointer: null,
          detail: "It has no config files of its own.",
        },
      ],
      { error_count: 0, definition: { ...makePaperDefinition(), config_files: [] } },
    );
    serve([preview, complete]);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    expect(await section()).toHaveTextContent(
      "but then it has no config files, and the files that the parent denies are not protected",
    );
    expect(screen.getByRole("button", { name: "Save egg" })).toBeEnabled();
    await chooseParent(user);
  });

  // Task: TASK-0673 AC-01
  it("offers the parent when only its denied files are missing", async () => {
    const preview = incomplete(
      [
        {
          severity: "warning",
          code: "inheritance_dropped",
          source_pointer: "/config/extends",
          target_pointer: null,
          detail: "The files that its parent denies are only taken over with its parent egg.",
        },
      ],
      { error_count: 0 },
    );
    const { imports } = serve([preview, { ...preview, id: SECOND }]);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    expect(await section()).toHaveTextContent(
      "but then the files that the parent denies are not protected",
    );
    expect(await section()).not.toHaveTextContent("no config files");
    expect(await section()).toHaveTextContent("The files that its parent denies are only taken");
    expect(screen.getByRole("button", { name: "Save egg" })).toBeEnabled();
    await user.selectOptions(await select(), PARENT_NAME);
    await user.click(importWithParent());
    // With a parent the same warning means that nothing is left to choose.
    await waitFor(() => expect(screen.queryByRole("region", { name: "Parent egg" })).toBeNull());
    expect(imports[1]).toMatchObject({ parent_egg_id: PARENT_ID });
  });

  // Task: TASK-0673 AC-01
  it("asks for the file again after a reload of the page", async () => {
    serve([incomplete([CONFIG])]);
    renderApp(`/admin/eggs/import?preview=${FIRST}`);
    expect(await section()).toHaveTextContent("start the import again with the same file or URL");
    expect(within(await section()).getByRole("link", { name: "Start a new import" })).toBeVisible();
    expect(screen.queryByRole("combobox", { name: "Parent egg" })).toBeNull();
  });

  // Task: TASK-0673 AC-01
  it("leads to the import of the parent when there is no other egg", async () => {
    serve([incomplete([CONFIG])], []);
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    expect(await within(await section()).findByText(/There is no other egg yet/)).toBeVisible();
    expect(screen.getByRole("link", { name: "Import the parent" })).toHaveAttribute(
      "href",
      "/admin/eggs/import",
    );
  });

  // Task: TASK-0673 AC-01
  it("can load the eggs again after a failure", async () => {
    serve([incomplete([CONFIG])]);
    server.use(onGet("/api/application/eggs", () => problem("internal")));
    const { user } = renderApp("/admin/eggs/import");
    await importFile(user, "{}");
    const retry = await within(await section()).findByRole("button", { name: "Try again" });
    serveEggs([child, parent]);
    await user.click(retry);
    expect(await select()).toBeInTheDocument();
  });
});

describe("update of an egg with a parent", () => {
  const refreshed = incomplete([CONFIG, SCRIPT], { match: { egg_id: child.id, version: 3 } });

  // Task: TASK-0673 AC-02
  it("updates the same egg with the chosen parent", async () => {
    // The source has no UUID, so the panel finds no egg for the second import.
    const { imports, confirms } = serve([complete]);
    server.use(
      onPost("/api/application/eggs/{egg_id}/refresh", () => json(refreshed, 201)),
      onGet("/api/application/egg-imports/{import_id}", ({ params }) =>
        json(params.import_id === FIRST ? refreshed : complete),
      ),
    );
    const { user, router } = renderApp(`/admin/eggs/${PAPER_EGG_ID}`);
    await user.click(await screen.findByRole("button", { name: "Update from source" }));
    const field = await select();
    expect(within(field).getAllByRole("option")).toHaveLength(2); // not the egg itself
    await chooseParent(user);
    expect(imports).toEqual([
      { source_kind: "url", content: null, url: SOURCE_URL, parent_egg_id: PARENT_ID },
    ]);
    expect(router.state.location.search).toEqual({ preview: SECOND, egg: PAPER_EGG_ID });

    expect(await screen.findByText("Updates an existing egg (version 3)")).toBeInTheDocument();
    const update = screen.getByRole("button", { name: "Update egg" });
    expect(update).toBeDisabled();
    await user.click(await screen.findByRole("checkbox", { name: /I reviewed these changes/ }));
    await user.click(update);
    await waitFor(() =>
      expect(confirms).toEqual([
        { target_egg_id: PAPER_EGG_ID, expected_version: 3, definition: null },
      ]),
    );
  });

  // Task: TASK-0673 AC-02
  it("still knows the egg and its URL after a reload of the page", async () => {
    const { imports } = serve([complete]);
    server.use(
      onGet("/api/application/egg-imports/{import_id}", ({ params }) =>
        json(params.import_id === FIRST ? refreshed : complete),
      ),
    );
    const { user } = renderApp(`/admin/eggs/import?preview=${FIRST}&egg=${PAPER_EGG_ID}`);
    await chooseParent(user);
    expect(imports[0]).toMatchObject({ url: SOURCE_URL, parent_egg_id: PARENT_ID });
  });

  // Task: TASK-0673 AC-02
  it("creates an egg when the one it came from was deleted", async () => {
    serve([], [parent]);
    server.use(onGet("/api/application/egg-imports/{import_id}", () => json(complete)));
    renderApp(`/admin/eggs/import?preview=${SECOND}&egg=${PAPER_EGG_ID}`);
    expect(await screen.findByText("Creates a new egg")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save egg" })).toBeEnabled();
  });
});
