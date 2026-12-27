import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { EggSummary, Schemas } from "@/lib/api";
import { makeEggRecord, makeEggSummary, makeImportPreview, makeUser } from "@/mocks/fixtures";
import { json, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { serveEggs } from "@/test/eggs";
import { server } from "@/test/msw";

const id = (n: number) => `egg_01jd00000000000000000002${String(n).padStart(2, "0")}`;

function egg(n: number, name: string, overrides: Partial<EggSummary> = {}): EggSummary {
  return makeEggSummary({
    id: id(n),
    name,
    tags: ["minecraft"],
    update_available: true,
    ...overrides,
  });
}

function serve(eggs: EggSummary[]) {
  serveEggs(
    eggs.map((summary) => makeEggRecord({ id: summary.id })),
    eggs,
  );
}

/** Answers applyEggUpdates with `answer` and records the requested IDs. */
function captureUpdates(
  answer: (id: string, call: number) => Omit<Schemas["EggBulkUpdateItem"], "egg_id">,
  failFrom = Number.POSITIVE_INFINITY,
) {
  const calls: string[][] = [];
  server.use(
    onPost("/api/application/egg-updates", async ({ request }) => {
      const { egg_ids } = await request.json();
      calls.push(egg_ids);
      if (calls.length >= failFrom) return problem("not_implemented");
      return json({
        results: egg_ids.map((egg_id) => ({ egg_id, ...answer(egg_id, calls.length) })),
      });
    }),
  );
  return calls;
}

describe("update markers (TASK-0595)", () => {
  // Task: TASK-0595 AC-02
  it("marks an egg with an update in the list and on its page", async () => {
    signIn();
    const summaries = [egg(1, "Paper"), egg(2, "Purpur", { update_available: false })];
    const record = makeEggRecord({
      id: id(1),
      update_available: true,
      update_checked_at: "2026-11-24T03:15:00Z",
    });
    serveEggs([record, makeEggRecord({ id: id(2) })], summaries);
    const { user } = renderApp("/admin/eggs");
    const row = (await screen.findByRole("link", { name: "Paper" })).closest("li");
    const other = screen.getByRole("link", { name: "Purpur" }).closest("li");
    if (row === null || other === null) throw new Error("rows");
    expect(within(row).getByText("Update available")).toBeInTheDocument();
    expect(within(other).queryByText("Update available")).toBeNull();
    expect(within(other).queryByRole("checkbox")).toBeNull();

    await user.click(screen.getByRole("link", { name: "Paper" }));
    await screen.findByRole("button", { name: "Update from source" });
    expect(screen.getByText("Update available")).toBeInTheDocument();
    expect(screen.getByText(/Last checked for updates/)).toBeInTheDocument();
  });

  // Task: TASK-0595 AC-02: a panel without the check reports nothing, so nothing is offered.
  it("offers nothing while the panel reports no updates", async () => {
    signIn();
    const { update_available: _, ...silent } = egg(1, "Paper");
    serve([silent, egg(2, "Purpur", { update_available: false })]);
    renderApp("/admin/eggs");
    await screen.findByRole("link", { name: "Paper" });
    expect(screen.queryByText("Update available")).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("button", { name: "Select all with an update" })).toBeNull();
  });

  // Task: TASK-0595 AC-02
  it("shows the marker, but no selection, without admin.eggs.manage", async () => {
    signIn(makeUser({ root_admin: false }), [
      { permission: "admin.eggs.read", scope: { all: true, node_ids: [] } },
    ]);
    serve([egg(1, "Paper")]);
    renderApp("/admin/eggs");
    expect(await screen.findByText("Update available")).toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).toBeNull();
  });
});

describe("bulk update (TASK-0595)", () => {
  // Task: TASK-0595 AC-02
  it("updates the selected eggs and shows one result per egg", async () => {
    signIn();
    serve([
      egg(1, "Paper"),
      egg(2, "Purpur"),
      egg(3, "Fabric"),
      egg(4, "Forge"),
      egg(5, "Velocity"),
    ]);
    const outcomes: Record<string, Omit<Schemas["EggBulkUpdateItem"], "egg_id">> = {
      [id(1)]: { outcome: "updated", version: 4, error_code: null },
      [id(2)]: { outcome: "unchanged", version: 3, error_code: null },
      [id(3)]: { outcome: "needs_review", version: 3, error_code: null },
      [id(4)]: { outcome: "failed", version: 3, error_code: "egg_fetch_failed" },
    };
    const calls = captureUpdates(
      (egg_id) => outcomes[egg_id] ?? { outcome: "failed", version: null, error_code: null },
    );
    const preview = makeImportPreview();
    server.use(
      onPost("/api/application/eggs/{egg_id}/refresh", ({ params }) =>
        params.egg_id === id(3) ? json(preview, 201) : problem("not_found"),
      ),
    );
    const { user, router } = renderApp("/admin/eggs");
    expect(await screen.findByText("Updates are available for 5 eggs")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Select all with an update" }));
    // Nothing is left to select, but the keyboard focus stays where it was.
    const selectAll = screen.getByRole("button", { name: "Select all with an update" });
    expect(selectAll).toHaveFocus();
    expect(selectAll).toBeEnabled();
    expect(selectAll).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("checkbox", { name: "Select Velocity for the update" }));
    expect(screen.getByText("4 eggs selected")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update 4 eggs" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Update 4 eggs?" });
    expect(calls).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Update" }));

    const results = await screen.findByRole("region", { name: "Results of the update" });
    expect(calls).toEqual([[id(1), id(2), id(3), id(4)]]);
    await waitFor(() =>
      expect(within(results).getByRole("heading", { name: "Results of the update" })).toHaveFocus(),
    );
    const line = (name: string) => {
      const item = within(results).getByRole("link", { name }).closest("li");
      if (item === null) throw new Error(name);
      return item;
    };
    expect(line("Paper")).toHaveTextContent("Updated to version 4");
    expect(line("Purpur")).toHaveTextContent("Already up to date");
    expect(line("Fabric")).toHaveTextContent("Needs a review");
    expect(line("Forge")).toHaveTextContent("The source could not be downloaded.");
    expect(
      within(results).getByText("1 updated, 1 already up to date, 1 to review, 1 not updated."),
    ).toBeInTheDocument();
    expect(document.querySelector("[data-bulk-bar]")).toBeNull();

    await user.click(within(results).getByRole("button", { name: "Review update: Fabric" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ preview: preview.id }));
  });

  // Task: TASK-0595 AC-02
  it("keeps the dialog open with the reason when the panel cannot update yet", async () => {
    signIn();
    serve([egg(1, "Paper")]);
    captureUpdates(() => ({ outcome: "updated", version: 4, error_code: null }), 1);
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("checkbox", { name: "Select Paper for the update" }));
    await user.click(screen.getByRole("button", { name: "Update 1 egg" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Update" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "This is not available on this panel yet.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("region", { name: "Results of the update" })).toBeNull();
    expect(screen.getByText("1 egg selected")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Update 1 egg" })).toHaveFocus());
  });

  // Task: TASK-0595 AC-02
  it("sends at most 50 eggs per request and names the ones without a result", async () => {
    signIn();
    serve(Array.from({ length: 52 }, (_, n) => egg(n, `Egg ${n}`)));
    const calls = captureUpdates(() => ({ outcome: "updated", version: 4, error_code: null }), 2);
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Select all with an update" }));
    await user.click(screen.getByRole("button", { name: "Update 52 eggs" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Update" }),
    );
    const results = await screen.findByRole("region", { name: "Results of the update" });
    expect(calls.map((ids) => ids.length)).toEqual([50, 2]);
    expect(within(results).getAllByText("No result")).toHaveLength(2);
    expect(
      within(results).getByText("50 updated, 0 already up to date, 0 to review, 2 not updated."),
    ).toBeInTheDocument();
  });

  // Task: TASK-0595 AC-02
  it("returns the focus to the notice when the selection is cleared", async () => {
    signIn();
    serve([egg(1, "Paper"), egg(2, "Purpur")]);
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("checkbox", { name: "Select Paper for the update" }));
    await user.click(screen.getByRole("button", { name: "Clear selection" }));
    expect(document.querySelector("[data-bulk-bar]")).toBeNull();
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Select all with an update" })).toHaveFocus(),
    );
  });
});
