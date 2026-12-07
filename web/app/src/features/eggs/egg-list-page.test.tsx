import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import {
  makeEggRecord,
  makeEggSummary,
  makePaperDefinition,
  makeUser,
  makeVariable,
} from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { makeEggIndexSource, makeIndexEgg } from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

/** The card of the egg with `id`. */
function card(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(`[data-egg="${id}"]`);
  if (element === null) throw new Error(`card ${id}`);
  return element;
}

beforeEach(() => {
  server.use(
    onGet("/api/application/egg-index/sources", () => json({ data: [makeEggIndexSource()] })),
    onGet("/api/application/egg-index/eggs", () =>
      json({
        data: [
          makeIndexEgg(),
          makeIndexEgg({ id: "forge", name: "Forge", tags: ["forge"], signed: false }),
          makeIndexEgg({ id: "velocity", name: "Velocity", tags: ["minecraft", "proxy"] }),
        ],
        next_cursor: null,
      }),
    ),
  );
});

describe("/admin/eggs (AC-35 list states and paging)", () => {
  // AC: SPEC-0002 AC-35
  it("shows a loading state until the list arrives", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => new Promise<never>(() => {})));
    renderApp("/admin/eggs");
    expect(await screen.findByRole("status")).toHaveTextContent("Loading eggs…");
  });

  // AC: SPEC-0002 AC-35
  it("shows the empty state with the import and new actions", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/eggs");
    expect(await screen.findByRole("heading", { name: "No eggs yet" })).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Import egg" })[0]).toHaveAttribute(
      "href",
      "/admin/eggs/import",
    );
    expect(screen.getAllByRole("link", { name: "New egg" })[0]).toHaveAttribute(
      "href",
      "/admin/eggs/new",
    );
  });

  // AC: SPEC-0002 AC-35
  it("shows an error with a retry that loads the list again", async () => {
    signIn();
    let calls = 0;
    server.use(
      onGet("/api/application/eggs", () => {
        calls += 1;
        return calls === 1
          ? problem("internal")
          : json({ data: [makeEggSummary()], next_cursor: null });
      }),
    );
    const { user } = renderApp("/admin/eggs");
    expect(await screen.findByText("Eggs could not be loaded")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect((await screen.findAllByRole("link", { name: "Paper" }))[0]).toBeInTheDocument();
  });

  it.each([
    ["forbidden", "You do not have permission to see eggs."],
    ["feature_unavailable", "This is not available yet."],
  ] as const)("explains %s from the panel", async (code, text) => {
    signIn();
    server.use(onGet("/api/application/eggs", () => problem(code)));
    renderApp("/admin/eggs");
    expect(await screen.findByText(text)).toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-35
  it("lists eggs with their facts and pages with the cursor", async () => {
    signIn();
    const cursors: (string | null)[] = [];
    server.use(
      onGet("/api/application/eggs", ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        return cursor === null
          ? json({
              data: [
                makeEggSummary(),
                makeEggSummary({
                  id: "egg_01jd0000000000000000000003",
                  name: "Velocity",
                  server_count: 1,
                  image_count: 1,
                  source_format: null,
                  tags: [],
                }),
              ],
              next_cursor: "c2",
            })
          : json({
              data: [makeEggSummary({ id: "egg_01jd0000000000000000000004", name: "Vanilla" })],
              next_cursor: null,
            });
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await waitFor(() => expect(card("egg_01jd0000000000000000000002")).toBeInTheDocument());
    const paper = card("egg_01jd0000000000000000000002");
    expect(within(paper).getByRole("link", { name: "Paper" })).toHaveAttribute(
      "href",
      "/admin/eggs/egg_01jd0000000000000000000002",
    );
    expect(paper).toHaveTextContent("Version 3");
    expect(paper).toHaveTextContent("Imported from PTDL_v2");
    expect(within(paper).getByRole("list", { name: "Tags" })).toHaveTextContent("minecraftpaper");
    const velocity = card("egg_01jd0000000000000000000003");
    expect(velocity).toHaveTextContent("Created in Halvo");
    // With more pages the summary counts the loaded eggs and says so.
    expect(document.querySelector("[data-fact=eggs] dd")).toHaveTextContent("2+");

    await user.click(screen.getByRole("button", { name: "Load more eggs" }));
    expect((await screen.findAllByRole("link", { name: "Vanilla" }))[0]).toBeInTheDocument();
    expect(cursors).toEqual([null, "c2"]);
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Load more eggs" })).not.toBeInTheDocument(),
    );
  });

  // AC: SPEC-0002 AC-35
  it("renders egg names as text (T-B07)", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () =>
        json({
          data: [makeEggSummary({ name: "<img src=x onerror=alert(1)>" })],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/admin/eggs");
    expect(
      (await screen.findAllByRole("link", { name: "<img src=x onerror=alert(1)>" }))[0],
    ).toBeInTheDocument();
    expect(document.querySelector("main img")).toBeNull();
  });

  // AC: SPEC-0002 AC-35
  it("hides eggs without permission and never asks the panel", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }));
    renderApp("/admin/eggs");
    expect(await screen.findByText("You do not have permission to see eggs.")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Import egg" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Eggs" })).not.toBeInTheDocument();
  });

  // AC: SPEC-0002 AC-35
  it("is in the main navigation for admins", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })));
    renderApp("/admin/eggs");
    const nav = await screen.findByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Eggs" })).toHaveAttribute("href", "/admin/eggs");
  });
});

describe("/admin/eggs cards, summary and suggestions (TASK-0279)", () => {
  const eggs = [
    makeEggSummary(),
    makeEggSummary({
      id: "egg_01jd0000000000000000000003",
      name: "Velocity",
      tags: ["proxy"],
      server_count: 0,
      image_count: 1,
      source_format: null,
    }),
    makeEggSummary({ id: "egg_01jd0000000000000000000004", name: "Bot", tags: [] }),
  ];

  // Task: TASK-0279 AC-01
  it("groups eggs by category with the facts of each card", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", ({ params }) =>
        json(
          makeEggRecord({
            id: params.egg_id,
            definition: makePaperDefinition({
              variables: [
                makeVariable(),
                makeVariable({ env_name: "B" }),
                makeVariable({ env_name: "C" }),
              ],
            }),
          }),
        ),
      ),
    );
    renderApp("/admin/eggs");
    const proxies = await screen.findByRole("region", { name: /Proxies/ });
    expect(within(proxies).getByRole("link", { name: "Velocity" })).toBeInTheDocument();
    const groups = [...document.querySelectorAll("[data-category]")].map((group) =>
      group.getAttribute("data-category"),
    );
    expect(groups).toEqual(["proxy", "minecraft", "other:"]);
    expect(screen.getByRole("region", { name: /Without category/ })).toBeInTheDocument();
    const paper = card("egg_01jd0000000000000000000002");
    await waitFor(() => expect(paper.querySelector("[data-variables]")).toHaveTextContent("3"));
    expect([...paper.querySelectorAll("dd")].map((dd) => dd.textContent)).toEqual(["3", "2", "2"]);
    expect(paper.querySelector('[data-slot="category-glyph"]')).toHaveAttribute(
      "data-kind",
      "minecraft",
    );
    expect(paper.querySelector("time")).toHaveAttribute("datetime", "2026-11-23T09:00:00Z");
  });

  // Task: TASK-0279 AC-01
  it("shows a dash when an egg's variables cannot be read", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () => json({ data: [makeEggSummary()], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("internal")),
    );
    renderApp("/admin/eggs");
    await waitFor(() =>
      expect(card("egg_01jd0000000000000000000002")).toHaveTextContent("Not available"),
    );
  });

  // Task: TASK-0279 AC-03
  it("sums the eggs in the summary strip", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })));
    renderApp("/admin/eggs");
    await waitFor(() => expect(document.querySelector("[data-summary=eggs]")).not.toBeNull());
    const fact = (key: string) =>
      document.querySelector(`[data-summary=eggs] [data-fact=${key}] dd`)?.textContent;
    expect(fact("eggs")).toBe("3");
    expect(fact("servers")).toBe("4");
    expect(fact("unused")).toBe("1");
    expect(fact("imported")).toBe("2 / 1");
  });

  // Task: TASK-0279 AC-02
  it("suggests index eggs that are not installed, signed first, while eggs are few", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })));
    renderApp("/admin/eggs");
    const row = await screen.findByRole("region", { name: "Popular in the egg index" });
    const names = (await within(row).findAllByRole("heading", { level: 3 })).map(
      (heading) => heading.textContent,
    );
    expect(names).toEqual(["Forge"]);
    expect(within(row).getByRole("button", { name: "Import Forge" })).toBeEnabled();
  });

  // Task: TASK-0279 AC-02
  it("replaces the suggestions with a quiet note when the index is unreachable", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/egg-index/eggs", () => problem("internal")),
    );
    renderApp("/admin/eggs");
    expect(await screen.findByRole("heading", { name: "No eggs yet" })).toBeInTheDocument();
    expect(
      await screen.findByText(/Suggestions from the egg index are not available/),
    ).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Popular in the egg index" })).toBeNull();
  });

  // Task: TASK-0279 AC-02
  it("offers no suggestions to admins who cannot import", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000002", root_admin: false }), [
      { permission: "admin.eggs.read", scope: { all: true, node_ids: [] } },
    ]);
    server.use(onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })));
    renderApp("/admin/eggs");
    await waitFor(() => expect(card("egg_01jd0000000000000000000002")).toBeInTheDocument());
    expect(screen.queryByRole("region", { name: "Popular in the egg index" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Import egg" })).toBeNull();
  });
});
