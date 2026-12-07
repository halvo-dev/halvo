// Audit J-07 (TASK-0221): the eggs step preselects the eggs shipped with
// Halvo (Paper, Velocity, Vanilla, docs/architecture/09 step 8) and imports
// them through one preview and one confirmation, without the index, so an
// install without internet access to the index still gets its eggs.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { BUNDLED_EGGS } from "@/features/setup/bundled-eggs/eggs";
import { makeEggRecord, makeEggSummary, makeImportPreview } from "@/mocks/fixtures";
import { json, onGet, onPost, problem, type RequestBody } from "@/mocks/http";
import { makeEggIndexSource, makeSetupState } from "@/mocks/update-fixtures";
import { renderApp } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { server as network } from "@/test/msw";

type ImportBody = RequestBody<"/api/application/egg-imports", "post">;
type ConfirmBody = RequestBody<"/api/application/egg-imports/{import_id}/confirm", "post">;

const DEFAULTS_DIR = join(import.meta.dirname, "../../../../../internal/panel/eggs/defaults");

/** The index is down (placeholder URL, offline host): no egg is listed. */
function serveUnreachableIndex() {
  network.use(
    onGet("/api/application/egg-index/sources", () =>
      json({
        data: [
          makeEggIndexSource({
            state: {
              state: "unreachable",
              fetched_at: null,
              issued_at: null,
              expires_at: null,
              egg_count: 0,
              error_code: "egg_fetch_failed",
            },
          }),
        ],
      }),
    ),
    onGet("/api/application/egg-index/eggs", () => json({ data: [], next_cursor: null })),
  );
}

/** Answers every import with a preview named after the egg in the content. */
function serveImports(options: { errorsFor?: string; failConfirmFor?: string } = {}) {
  const imports: ImportBody[] = [];
  const confirms: { id: string; body: ConfirmBody }[] = [];
  const names = new Map<string, string>();
  network.use(
    onPost("/api/application/egg-imports", async ({ request }) => {
      const body = await request.json();
      imports.push(body);
      const name = (JSON.parse(body.content ?? "{}") as { name: string }).name;
      const id = `eim_01jd00000000000000000000${String(imports.length).padStart(2, "0")}`;
      names.set(id, name);
      return json(
        makeImportPreview({
          id,
          format: "halvo.egg/v1",
          issues: [],
          warning_count: 0,
          error_count: name === options.errorsFor ? 2 : 0,
        }),
        201,
      );
    }),
    onPost("/api/application/egg-imports/{import_id}/confirm", async ({ params, request }) => {
      const body = await request.json();
      confirms.push({ id: params.import_id, body });
      if (names.get(params.import_id) === options.failConfirmFor) {
        return problem("egg_import_invalid");
      }
      return json(makeEggRecord({ id: "egg_01jd0000000000000000000009" }), 201);
    }),
  );
  return { imports, confirms, names };
}

function renderEggsStep(existing: string[] = []) {
  serveAuthState(makeAuthState());
  network.use(
    onGet("/api/setup/state", () => json(makeSetupState("eggs"))),
    onGet("/api/application/eggs", () =>
      json({
        data: existing.map((name, index) =>
          makeEggSummary({ id: `egg_01jd000000000000000000000${index}`, name }),
        ),
        next_cursor: null,
      }),
    ),
  );
  serveUnreachableIndex();
  return renderApp("/setup");
}

describe("eggs step: the eggs shipped with Halvo (J-07)", () => {
  it("ships the same definitions as the embedded default eggs of the panel", () => {
    expect(BUNDLED_EGGS.map((egg) => egg.file)).toEqual([
      "paper.json",
      "velocity.json",
      "vanilla.json",
    ]);
    for (const egg of BUNDLED_EGGS) {
      expect(JSON.parse(egg.content)).toEqual(
        JSON.parse(readFileSync(join(DEFAULTS_DIR, egg.file), "utf8")),
      );
    }
  });

  it("preselects Paper, Velocity and Vanilla and imports them through one preview and one confirmation while the index is down", async () => {
    const calls = serveImports();
    const { user, router } = renderEggsStep();
    const group = await screen.findByRole("group", { name: "Eggs included with Halvo" });
    for (const name of ["Paper", "Velocity", "Vanilla"]) {
      expect(within(group).getByRole("checkbox", { name: new RegExp(`^${name}`) })).toBeChecked();
    }
    await user.click(screen.getByRole("button", { name: "Preview the selected eggs" }));
    await screen.findByRole("button", { name: "Import 3 eggs" });
    expect(calls.imports.map((body) => body.source_kind)).toEqual([
      "content",
      "content",
      "content",
    ]);
    expect(calls.imports.map((body) => body.content)).toEqual(
      BUNDLED_EGGS.map((egg) => egg.content),
    );
    // Nothing is saved before the confirmation.
    expect(calls.confirms).toHaveLength(0);
    const previews = screen.getByRole("list", { name: "Preview of the selected eggs" });
    expect(within(previews).getAllByRole("listitem")).toHaveLength(3);
    expect(within(previews).getAllByRole("link", { name: /Full preview of/ })[0]).toHaveAttribute(
      "target",
      "_blank",
    );

    await user.click(screen.getByRole("button", { name: "Import 3 eggs" }));
    expect(await screen.findByText("3 eggs were imported.")).toBeInTheDocument();
    expect(calls.confirms.map((entry) => entry.body)).toEqual([
      { target_egg_id: null, expected_version: null, definition: null },
      { target_egg_id: null, expected_version: null, definition: null },
      { target_egg_id: null, expected_version: null, definition: null },
    ]);
    expect(router.state.location.pathname).toBe("/setup");
  });

  it("imports only the eggs still selected and never one that is already installed", async () => {
    const calls = serveImports();
    const { user } = renderEggsStep(["Paper"]);
    const group = await screen.findByRole("group", { name: "Eggs included with Halvo" });
    const paper = await within(group).findByRole("checkbox", { name: /^Paper.*Already imported/ });
    expect(paper).toBeDisabled();
    expect(paper).not.toBeChecked();
    await user.click(within(group).getByRole("checkbox", { name: /^Velocity/ }));
    await user.click(screen.getByRole("button", { name: "Preview the selected eggs" }));
    await user.click(await screen.findByRole("button", { name: "Import 1 egg" }));
    expect(await screen.findByText("1 egg was imported.")).toBeInTheDocument();
    expect(calls.imports.map((body) => JSON.parse(body.content ?? "{}").name)).toEqual(["Vanilla"]);
    expect(calls.confirms).toHaveLength(1);
  });

  it("refuses to preview with nothing selected", async () => {
    const calls = serveImports();
    const { user } = renderEggsStep();
    const group = await screen.findByRole("group", { name: "Eggs included with Halvo" });
    for (const box of within(group).getAllByRole("checkbox")) await user.click(box);
    await user.click(screen.getByRole("button", { name: "Preview the selected eggs" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Select at least one egg.");
    expect(calls.imports).toHaveLength(0);
  });

  it("does not confirm an egg whose preview has errors and reports a refused confirmation per egg", async () => {
    const calls = serveImports({ errorsFor: "Velocity", failConfirmFor: "Vanilla" });
    const { user } = renderEggsStep();
    await user.click(await screen.findByRole("button", { name: "Preview the selected eggs" }));
    const importButton = await screen.findByRole("button", { name: "Import 2 eggs" });
    const previews = screen.getByRole("list", { name: "Preview of the selected eggs" });
    expect(previews.querySelector('[data-bundled-egg="velocity.json"]')).toHaveTextContent(
      "2 errors: this egg cannot be imported here.",
    );
    await user.click(importButton);
    await waitFor(() => expect(calls.confirms).toHaveLength(2));
    expect(await screen.findByText("1 egg was imported.")).toBeInTheDocument();
    const results = screen.getByRole("list", { name: "Preview of the selected eggs" });
    expect(results.querySelector('[data-bundled-egg="vanilla.json"]')).toHaveTextContent(
      "Not imported:",
    );
    expect(calls.confirms.map((entry) => calls.names.get(entry.id))).toEqual(["Paper", "Vanilla"]);
  });

  it("shows why an egg could not be previewed", async () => {
    serveImports();
    network.use(onPost("/api/application/egg-imports", () => problem("forbidden")));
    const { user } = renderEggsStep();
    await user.click(await screen.findByRole("button", { name: "Preview the selected eggs" }));
    const previews = await screen.findByRole("list", { name: "Preview of the selected eggs" });
    await waitFor(() => expect(within(previews).getAllByText(/No preview:/)).toHaveLength(3));
    expect(screen.queryByRole("button", { name: /^Import \d/ })).not.toBeInTheDocument();
  });
});
