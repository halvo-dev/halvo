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

/** The row of the egg with `id`. */
function row(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(`[data-egg="${id}"]`);
  if (element === null) throw new Error(`row ${id}`);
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

  // Task: TASK-0595: a page that failed says so below the eggs that are there.
  it("keeps the loaded eggs when the next page cannot be loaded", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", ({ request }) =>
        new URL(request.url).searchParams.has("cursor")
          ? problem("internal")
          : json({ data: [makeEggSummary()], next_cursor: "next" }),
      ),
    );
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Load more eggs" }));
    expect(
      await screen.findByText("More eggs could not be loaded. Try again."),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Paper" })[0]).toBeInTheDocument();
    expect(screen.queryByText("The egg list could not be loaded again")).toBeNull();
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
    await waitFor(() => expect(row("egg_01jd0000000000000000000002")).toBeInTheDocument());
    const paper = row("egg_01jd0000000000000000000002");
    expect(within(paper).getByRole("link", { name: "Paper" })).toHaveAttribute(
      "href",
      "/admin/eggs/egg_01jd0000000000000000000002",
    );
    expect(paper).toHaveTextContent("Version 3");
    expect(paper).toHaveTextContent("Imported from PTDL_v2");
    expect(within(paper).getByRole("list", { name: "Tags" })).toHaveTextContent("minecraftpaper");
    const velocity = row("egg_01jd0000000000000000000003");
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

describe("/admin/eggs rows, summary and suggestions (TASK-0279)", () => {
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
  it("groups eggs by category with the facts of each row", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () =>
        json({
          data: [
            ...eggs,
            makeEggSummary({
              id: "egg_01jd0000000000000000000005",
              name: "Waterfall",
              tags: ["proxy"],
            }),
          ],
          next_cursor: null,
        }),
      ),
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
    expect(within(proxies).getByRole("link", { name: "Waterfall" })).toBeInTheDocument();
    // A category with one egg gets no list of its own: those eggs share the last one.
    const groups = [...document.querySelectorAll("[data-category]")].map((group) =>
      group.getAttribute("data-category"),
    );
    expect(groups).toEqual(["proxy", "single"]);
    const others = screen.getByRole("region", { name: "More eggs" });
    expect(within(others).getByRole("link", { name: "Paper" })).toBeInTheDocument();
    expect(within(others).getByRole("link", { name: "Bot" })).toBeInTheDocument();
    const paper = row("egg_01jd0000000000000000000002");
    await waitFor(() =>
      expect(paper.querySelector("[data-variables]")).toHaveTextContent("3 variables"),
    );
    expect(paper.querySelector("[data-fact=servers]")).toHaveTextContent("2 servers");
    expect(paper.querySelector("[data-fact=images]")).toHaveTextContent("2 images");
    expect(paper.querySelector("time")).toHaveAttribute("datetime", "2026-11-23T09:00:00Z");
    // The time is on the page, not only in a tooltip.
    expect(paper.querySelector("time")).not.toBeEmptyDOMElement();
    expect(row("egg_01jd0000000000000000000003")).toHaveTextContent("No servers");
  });

  it("shows one list without headings when no category has two eggs", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })));
    renderApp("/admin/eggs");
    const list = await screen.findByRole("list", { name: "Eggs" });
    expect(list.querySelectorAll("[data-egg]")).toHaveLength(3);
    expect(document.querySelector("[data-category]")).toBeNull();
    // Three eggs are read at a glance: no sums.
    expect(document.querySelector("[data-summary=eggs]")).toBeNull();
  });

  // Task: TASK-0279 AC-01
  it("says so when an egg's variables cannot be read", async () => {
    signIn();
    server.use(
      onGet("/api/application/eggs", () => json({ data: [makeEggSummary()], next_cursor: null })),
      onGet("/api/application/eggs/{egg_id}", () => problem("internal")),
    );
    renderApp("/admin/eggs");
    await waitFor(() =>
      expect(row("egg_01jd0000000000000000000002")).toHaveTextContent("Variables unknown"),
    );
  });

  // Task: TASK-0279 AC-03
  it("sums the eggs in the summary strip from ten eggs on", async () => {
    signIn();
    const many = [
      ...eggs,
      makeEggSummary({
        id: "egg_01jd0000000000000000000009",
        name: "Newest",
        updated_at: "2026-11-25T09:00:00Z",
      }),
      ...Array.from({ length: 6 }, (_, i) =>
        makeEggSummary({ id: `egg_01jd000000000000000000001${i}`, name: `Egg ${i}` }),
      ),
    ];
    server.use(onGet("/api/application/eggs", () => json({ data: many, next_cursor: null })));
    renderApp("/admin/eggs");
    await waitFor(() => expect(document.querySelector("[data-summary=eggs]")).not.toBeNull());
    const fact = (key: string) =>
      document.querySelector(`[data-summary=eggs] [data-fact=${key}] dd`)?.textContent;
    expect(fact("eggs")).toBe("10");
    expect(fact("servers")).toBe("18");
    expect(fact("unused")).toBe("1");
    expect(fact("imported")).toBe("9 / 1");
    expect(
      document.querySelector("[data-summary=eggs] [data-fact=latest] a")?.getAttribute("href"),
    ).toBe("/admin/eggs/egg_01jd0000000000000000000009");
  });

  // Task: TASK-0279 AC-02
  it("suggests index eggs that are not installed, signed first, while eggs are few", async () => {
    signIn();
    server.use(onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })));
    renderApp("/admin/eggs");
    const popular = await screen.findByRole("region", { name: "Popular in the egg index" });
    const names = (await within(popular).findAllByRole("heading", { level: 3 })).map(
      (heading) => heading.textContent,
    );
    expect(names).toEqual(["Forge"]);
    expect(within(popular).getByRole("button", { name: "Import Forge" })).toBeEnabled();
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
    await waitFor(() => expect(row("egg_01jd0000000000000000000002")).toBeInTheDocument());
    expect(screen.queryByRole("region", { name: "Popular in the egg index" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Import egg" })).toBeNull();
  });
});
