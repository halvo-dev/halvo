import { act, screen, waitFor, within } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import { describe, expect, it } from "vitest";
import type { EggSummary, Schemas } from "@/lib/api";
import { makeEggRecord, makeEggSummary, makeImportPreview, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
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
    await waitFor(() => expect(calls).toEqual([[id(1)], [id(2)], [id(3)], [id(4)]]));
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
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ preview: preview.id, egg: id(3) }),
    );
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

  // Task: TASK-0595 AC-02: one egg can take 20 s, the panel ends a request after 30 s.
  it("sends one egg per request and shows the progress and each result", async () => {
    signIn();
    serve([egg(1, "Paper"), egg(2, "Purpur"), egg(3, "Fabric")]);
    const steps: (() => void)[] = [];
    const calls: string[][] = [];
    server.use(
      onPost("/api/application/egg-updates", async ({ request }) => {
        const { egg_ids } = await request.json();
        calls.push(egg_ids);
        await new Promise<void>((resolve) => steps.push(resolve));
        return json({
          results: egg_ids.map((egg_id) => ({
            egg_id,
            outcome: "updated" as const,
            version: 4,
            error_code: null,
          })),
        });
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Select all with an update" }));
    await user.click(screen.getByRole("button", { name: "Update 3 eggs" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Update" }));
    expect(await within(dialog).findByText("0 of 3 eggs done")).toBeInTheDocument();
    await waitFor(() => expect(steps).toHaveLength(1));
    steps[0]?.();
    expect(await within(dialog).findByText("1 of 3 eggs done")).toBeInTheDocument();
    // The finished egg already has its line behind the dialog.
    expect(document.querySelectorAll("[data-egg-result=updated]")).toHaveLength(1);

    // The dialog cannot be closed now, and Cancel says so. The rest can be left alone, also
    // with the keyboard; the egg that is running still finishes.
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    expect(cancel).toHaveAttribute("aria-disabled", "true");
    expect(cancel).toBeEnabled();
    expect(within(dialog).getByRole("button", { name: "Updating…" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(cancel).toHaveFocus();
    await user.tab({ shift: true });
    expect(within(dialog).getByRole("button", { name: "Stop after this egg" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(steps).toHaveLength(2));
    steps[1]?.();
    const results = await screen.findByRole("region", { name: "Results of the update" });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(calls).toEqual([[id(1)], [id(2)]]);
    expect(within(results).getAllByText("Updated to version 4")).toHaveLength(2);
    expect(within(results).getByText("Not started")).toBeInTheDocument();
    // What was not started stays selected.
    expect(screen.getByRole("button", { name: "Update 1 egg" })).toBeInTheDocument();
  });

  // Task: TASK-0595 AC-02
  it("loads the eggs again and names the open ones when a request dies", async () => {
    signIn();
    const list = [egg(1, "Paper"), egg(2, "Purpur"), egg(3, "Fabric")];
    serve(list);
    let calls = 0;
    server.use(
      http.post("/api/application/egg-updates", () => {
        calls += 1;
        // The panel saved the egg, but its answer never arrives.
        list[0] = egg(1, "Paper", { version: 9, update_available: false });
        return HttpResponse.error();
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Select all with an update" }));
    await user.click(screen.getByRole("button", { name: "Update 3 eggs" }));
    await user.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Update" }),
    );
    const results = await screen.findByRole("region", { name: "Results of the update" });
    expect(calls).toBe(1);
    expect(within(results).getByRole("alert")).toHaveTextContent(
      "The connection failed. The update stopped. Eggs without a result may already be updated.",
    );
    expect(within(results).getAllByText("No result")).toHaveLength(1);
    expect(within(results).getAllByText("Not started")).toHaveLength(2);
    // The list is the panel's current one: Paper has no update any more.
    expect(await screen.findByText("Updates are available for 2 eggs")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Update 2 eggs" })).toBeInTheDocument();
    await waitFor(() =>
      expect(within(results).getByRole("heading", { name: "Results of the update" })).toHaveFocus(),
    );
  });

  // Task: TASK-0595 AC-02
  it("keeps the number in the title while the list loads again", async () => {
    signIn();
    let list = [egg(1, "Paper"), egg(2, "Purpur")];
    serve(list);
    server.use(
      onGet("/api/application/eggs", () => json({ data: list, next_cursor: null })),
      onPost("/api/application/egg-updates", async ({ request }) => {
        const { egg_ids } = await request.json();
        list = list.map((entry) => ({ ...entry, update_available: false }));
        return json({
          results: egg_ids.map((egg_id) => ({
            egg_id,
            outcome: "updated" as const,
            version: 4,
            error_code: null,
          })),
        });
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Select all with an update" }));
    await user.click(screen.getByRole("button", { name: "Update 2 eggs" }));
    const dialog = await screen.findByRole("alertdialog");
    const titles = new Set<string>();
    const seen = new MutationObserver(() => {
      const title = dialog.querySelector("h2")?.textContent;
      if (title != null) titles.add(title);
    });
    seen.observe(dialog, { subtree: true, childList: true, characterData: true });
    await user.click(within(dialog).getByRole("button", { name: "Update" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    seen.disconnect();
    expect([...titles]).toEqual(["Update 2 eggs?"]);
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

  const updated = (egg_ids: string[]) =>
    json({
      results: egg_ids.map((egg_id) => ({
        egg_id,
        outcome: "updated" as const,
        version: 4,
        error_code: null,
      })),
    });

  /** Selects every egg and confirms; the dialog of the run. */
  async function startAll(user: ReturnType<typeof renderApp>["user"], name: string) {
    await user.click(await screen.findByRole("button", { name: "Select all with an update" }));
    await user.click(screen.getByRole("button", { name }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Update" }));
    return dialog;
  }

  // Task: TASK-0595 AC-02
  it("ends the run when the page is left and never runs two at once", async () => {
    signIn();
    const list = [egg(1, "Paper"), egg(2, "Purpur"), egg(3, "Fabric")];
    serve(list);
    const steps: (() => void)[] = [];
    const calls: string[][] = [];
    server.use(
      onPost("/api/application/egg-updates", async ({ request }) => {
        const { egg_ids } = await request.json();
        calls.push(egg_ids);
        if (calls.length === 1) await new Promise<void>((resolve) => steps.push(resolve));
        const index = list.findIndex((entry) => egg_ids.includes(entry.id));
        const entry = list[index];
        if (entry !== undefined) list[index] = { ...entry, update_available: false };
        return updated(egg_ids);
      }),
    );
    const { user, router } = renderApp("/admin/eggs");
    const first = await startAll(user, "Update 3 eggs");
    expect(
      await within(first).findByText(
        "The update stops after the current egg if you leave the page.",
      ),
    ).toBeInTheDocument();
    await waitFor(() => expect(steps).toHaveLength(1));
    await act(() => router.navigate({ to: "/admin/eggs/new" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

    // Back on the page the open request still counts.
    await act(() => router.navigate({ to: "/admin/eggs" }));
    const second = await startAll(user, "Update 3 eggs");
    expect(await within(second).findByRole("alert")).toHaveTextContent(
      "Another update is still running. Try again in a moment.",
    );
    expect(calls).toEqual([[id(1)]]);

    // Its answer ends the first run and brings the current list.
    steps[0]?.();
    expect(await screen.findByText("Updates are available for 2 eggs")).toBeInTheDocument();
    expect(calls).toEqual([[id(1)]]);
    await user.click(within(second).getByRole("button", { name: "Cancel" }));
    await startAll(user, "Update 2 eggs");
    await screen.findByRole("region", { name: "Results of the update" });
    await waitFor(() => expect(calls).toEqual([[id(1)], [id(2)], [id(3)]]));
  });

  // Task: TASK-0595 AC-02
  it("starts again after a run that was stopped and then refused", async () => {
    signIn();
    serve([egg(1, "Paper"), egg(2, "Purpur")]);
    const steps: (() => void)[] = [];
    const calls: string[][] = [];
    server.use(
      onPost("/api/application/egg-updates", async ({ request }) => {
        const { egg_ids } = await request.json();
        calls.push(egg_ids);
        if (calls.length > 1) return updated(egg_ids);
        await new Promise<void>((resolve) => steps.push(resolve));
        return problem("rate_limited");
      }),
    );
    const { user } = renderApp("/admin/eggs");
    const dialog = await startAll(user, "Update 2 eggs");
    await waitFor(() => expect(steps).toHaveLength(1));
    await user.click(within(dialog).getByRole("button", { name: "Stop after this egg" }));
    steps[0]?.();
    await within(dialog).findByRole("alert");
    await user.click(within(dialog).getByRole("button", { name: "Update" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(calls).toEqual([[id(1)], [id(1)], [id(2)]]);
    expect(document.querySelectorAll("[data-egg-result=updated]")).toHaveLength(2);
  });

  // Task: TASK-0595 AC-02: the results say what to check, so they must stay.
  it("keeps the results when the list cannot be loaded again", async () => {
    signIn();
    serve([egg(1, "Paper"), egg(2, "Purpur")]);
    let listWorks = true;
    server.use(
      http.get("/api/application/eggs", () => (listWorks ? undefined : HttpResponse.error())),
      http.post("/api/application/egg-updates", () => {
        listWorks = false;
        return HttpResponse.error();
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await startAll(user, "Update 2 eggs");
    const note = await screen.findByText("The egg list could not be loaded again");
    expect(note.closest("[role=alert]")).toHaveTextContent(
      "Below are the eggs as they were loaded before.",
    );
    const results = screen.getByRole("region", { name: "Results of the update" });
    expect(within(results).getByRole("alert")).toHaveTextContent("may already be updated");
    expect(screen.getByRole("checkbox", { name: "Select Paper for the update" })).toBeVisible();
    await waitFor(() =>
      expect(within(results).getByRole("heading", { name: "Results of the update" })).toHaveFocus(),
    );
    expect(screen.queryByText("Eggs could not be loaded")).toBeNull();

    listWorks = true;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() =>
      expect(screen.queryByText("The egg list could not be loaded again")).toBeNull(),
    );
    expect(results).toBeInTheDocument();
  });

  // Task: TASK-0595 AC-02
  it.each([
    ["en", "Update 1 egg", "The update has finished. 1 of 1 egg was updated."],
    ["de", "1 Egg aktualisieren", "Das Update ist abgeschlossen. 1 von 1 Egg wurde aktualisiert."],
  ] as const)("announces a single egg in the singular (%s)", async (locale, open, text) => {
    signIn();
    serve([egg(1, "Paper")]);
    captureUpdates(() => ({ outcome: "updated", version: 4, error_code: null }));
    const { user } = renderApp("/admin/eggs", { locale });
    await user.click(await screen.findByRole("checkbox", { name: /Paper/ }));
    await user.click(screen.getByRole("button", { name: open }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: /^(Update|Aktualisieren)$/ }));
    expect(await screen.findByText(text)).toBeInTheDocument();
  });
});
