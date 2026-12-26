// TASK-0587: the ownership tabs, the address/ID search, the servers-per-page
// preference and the card/table toggle of `/servers`, against the frozen
// `listServers` and `AccountPreferences` contracts (MSW).
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { serverListLayoutOf, serversPerPageOf } from "@/features/servers/server-list-preferences";
import { parseServerListSearch } from "@/features/servers/server-list-search";
import type { Account, Server } from "@/lib/api";
import { makeAccount, makeResourceServer, makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { filterServerList } from "@/mocks/server-list";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const OWN_ID = "srv_01jd0000000000000000000001";
const SHARED_ID = "srv_01jd0000000000000000000002";

const own = makeResourceServer({
  id: OWN_ID,
  name: "Lobby",
  access: "owner",
  primary_allocation: {
    id: "alloc_01jd0000000000000000000001",
    ip: "203.0.113.5",
    port: 25565,
    alias: null,
  },
});
const shared = makeServer({
  id: SHARED_ID,
  name: "Survival",
  access: "subuser",
  primary_allocation: {
    id: "alloc_01jd0000000000000000000002",
    ip: "203.0.113.6",
    port: 25566,
    alias: null,
  },
});

/** A listServers mock that applies the contract's filters and records every request. */
function listServers(servers: Server[], requests: URLSearchParams[]) {
  return onGet("/api/client/servers", ({ request }) => {
    const params = new URL(request.url).searchParams;
    requests.push(params);
    const ownership = (params.get("ownership") ?? "all") as "owner" | "others" | "all";
    const all = filterServerList(servers, ownership, params.get("search") ?? undefined);
    const limit = Number(params.get("limit"));
    const offset = Number(params.get("cursor") ?? "0");
    return json({
      data: all.slice(offset, offset + limit),
      next_cursor: offset + limit < all.length ? String(offset + limit) : null,
    });
  });
}

/** The toolbar's `<search>` (jsdom has no implicit role for the element). */
function toolbar(): HTMLElement {
  const element = document.querySelector("search");
  if (!(element instanceof HTMLElement)) throw new Error("no <search> toolbar");
  expect(element).toHaveAttribute("aria-label", "Filter servers");
  return element;
}

beforeEach(() => {
  // The rail reads recent activity of the listed servers; none here.
  server.use(
    onGet("/api/client/servers/{server_id}/activity", () => json({ data: [], next_cursor: null })),
  );
});

function account(preferences: Partial<Account["preferences"]>): Account {
  const base = makeAccount();
  return { ...base, preferences: { ...base.preferences, ...preferences } };
}

describe("server list search params (TASK-0587 AC-01)", () => {
  it("keeps valid values and drops malformed ones", () => {
    expect(parseServerListSearch({ q: "  Lobby ", ownership: "owner" })).toEqual({
      q: "Lobby",
      ownership: "owner",
    });
    expect(parseServerListSearch({ ownership: "others" }).ownership).toBe("others");
    // `all` is the default and never in the URL; anything unknown is dropped.
    expect(parseServerListSearch({ ownership: "all" }).ownership).toBeUndefined();
    expect(parseServerListSearch({ ownership: "everyone" }).ownership).toBeUndefined();
    expect(parseServerListSearch({ q: "   " }).q).toBeUndefined();
    expect(parseServerListSearch({ q: 42 }).q).toBeUndefined();
    expect(parseServerListSearch({ q: "x".repeat(129) }).q).toBeUndefined();
    expect(parseServerListSearch({ q: "x".repeat(128) }).q).toHaveLength(128);
  });
});

describe("server list preferences (TASK-0587 AC-01)", () => {
  it("reads the layout and the page size defensively", () => {
    expect(serverListLayoutOf(undefined)).toBe("table");
    expect(serverListLayoutOf({})).toBe("table");
    expect(serverListLayoutOf({ dashboard_layout: "table" })).toBe("table");
    expect(serverListLayoutOf({ dashboard_layout: "grid" })).toBe("grid");
    expect(serverListLayoutOf({ dashboard_layout: "masonry" })).toBe("table");
    expect(serversPerPageOf({})).toBe(25);
    expect(serversPerPageOf({ servers_per_page: 10 })).toBe(10);
    expect(serversPerPageOf({ servers_per_page: 0 })).toBe(1);
    expect(serversPerPageOf({ servers_per_page: 500 })).toBe(100);
    expect(serversPerPageOf({ servers_per_page: "10" })).toBe(25);
  });
});

describe("mock listServers filters (TASK-0587 AC-01)", () => {
  it("splits by ownership and matches the ID and address only on own servers", () => {
    const servers = [own, shared];
    expect(filterServerList(servers, "all", undefined).map((s) => s.name)).toEqual([
      "Lobby",
      "Survival",
    ]);
    expect(filterServerList(servers, "owner", undefined).map((s) => s.name)).toEqual(["Lobby"]);
    expect(filterServerList(servers, "others", undefined).map((s) => s.name)).toEqual(["Survival"]);
    expect(filterServerList(servers, "all", "surv").map((s) => s.name)).toEqual(["Survival"]);
    expect(filterServerList(servers, "all", "203.0.113.5:25565").map((s) => s.name)).toEqual([
      "Lobby",
    ]);
    // A shared server's address and ID never match (contract: owned rows only).
    expect(filterServerList(servers, "all", "203.0.113.6:25566")).toEqual([]);
    expect(filterServerList(servers, "all", SHARED_ID)).toEqual([]);
    expect(filterServerList(servers, "all", OWN_ID).map((s) => s.name)).toEqual(["Lobby"]);
  });
});

describe("/servers tabs, search and paging (TASK-0587 AC-01)", () => {
  it("sends the tab and the search from the URL and shows them as applied", async () => {
    signIn();
    const requests: URLSearchParams[] = [];
    server.use(listServers([own, shared], requests));
    renderApp("/servers?ownership=owner&q=203.0.113.5");
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Survival" })).not.toBeInTheDocument();
    const last = requests.at(-1);
    expect(last?.get("ownership")).toBe("owner");
    expect(last?.get("search")).toBe("203.0.113.5");
    expect(last?.get("limit")).toBe("25");
    expect(within(toolbar()).getByRole("button", { name: "Mine" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(within(toolbar()).getByLabelText("Search servers")).toHaveValue("203.0.113.5");
    expect(screen.getByText("1 server matches the filters.")).toHaveAttribute("role", "status");
  });

  it("puts a tab and a search into the URL and resets both", async () => {
    signIn();
    const requests: URLSearchParams[] = [];
    server.use(listServers([own, shared], requests));
    const { user, router } = renderApp("/servers");
    await screen.findByRole("link", { name: "Survival" });
    // Unfiltered: no filter parameters, the default page size.
    expect(requests[0]?.has("ownership")).toBe(false);
    expect(requests[0]?.has("search")).toBe(false);

    await user.click(screen.getByRole("button", { name: "Shared with me" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ ownership: "others" }));
    await waitFor(() =>
      expect(screen.queryByRole("link", { name: "Lobby" })).not.toBeInTheDocument(),
    );
    expect(screen.getByRole("link", { name: "Survival" })).toBeInTheDocument();
    expect(requests.at(-1)?.get("ownership")).toBe("others");

    await user.type(screen.getByLabelText("Search servers"), "Lobby{Enter}");
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ ownership: "others", q: "Lobby" }),
    );
    // Nothing shared is named Lobby: the filtered empty state offers the reset.
    expect(
      await screen.findByRole("heading", { name: "No server matches these filters." }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Reset filters" }));
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(await screen.findByRole("link", { name: "Lobby" })).toBeInTheDocument();
    expect(screen.getByLabelText("Search servers")).toHaveFocus();
  });

  it("says when nothing is shared with the viewer", async () => {
    signIn();
    server.use(listServers([own], []));
    renderApp("/servers?ownership=others");
    expect(
      await screen.findByRole("heading", { name: "No server is shared with you." }),
    ).toBeInTheDocument();
    // The filtered empty state keeps the toolbar, unlike the first-run empty state.
    expect(toolbar()).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "No servers yet" })).not.toBeInTheDocument();
  });

  it("pages with the account's servers per page", async () => {
    signIn();
    server.use(onGet("/api/client/account", () => json(account({ servers_per_page: 2 }))));
    const many = ["Alpha", "Beta", "Gamma"].map((name, index) =>
      makeServer({ id: `srv_01jd00000000000000000000${10 + index}`, name, access: "owner" }),
    );
    const requests: URLSearchParams[] = [];
    server.use(listServers(many, requests));
    const { user } = renderApp("/servers");
    expect(await screen.findByRole("link", { name: "Beta" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Gamma" })).not.toBeInTheDocument();
    // The list waited for the account: one first request, with its page size.
    expect(requests.map((params) => params.get("limit"))).toEqual(["2"]);
    await user.click(screen.getByRole("button", { name: "Load more servers" }));
    expect(await screen.findByRole("link", { name: "Gamma" })).toBeInTheDocument();
    expect(requests.map((params) => [params.get("limit"), params.get("cursor")])).toEqual([
      ["2", null],
      ["2", "2"],
    ]);
  });

  it("shows the German toolbar in formal address", async () => {
    signIn();
    server.use(listServers([own], []));
    renderApp("/servers?ownership=others", { locale: "de" });
    expect(
      await screen.findByRole("heading", { name: "Mit Ihnen ist kein Server geteilt." }),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Mit mir geteilt" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByText(/bei Ihren eigenen Servern auch die Server-ID/)).toBeInTheDocument();
  });
});

describe("/servers card and table views (TASK-0587 AC-01, AC-02)", () => {
  it("stores the toggle as the account's dashboard layout", async () => {
    signIn();
    let stored = account({});
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () => json(stored)),
      onPatch("/api/client/account", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        stored = account({ dashboard_layout: body.preferences?.dashboard_layout ?? "table" });
        return json(stored);
      }),
      listServers([own, shared], []),
    );
    const { user } = renderApp("/servers");
    // Absent: today's table.
    expect(await screen.findByRole("table", { name: "Servers" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Table" })).toHaveAttribute("aria-pressed", "true");

    await user.click(screen.getByRole("button", { name: "Cards" }));
    const cards = await screen.findByRole("list", { name: "Servers" });
    expect(within(cards).getAllByRole("listitem")).toHaveLength(2);
    expect(screen.queryByRole("table", { name: "Servers" })).not.toBeInTheDocument();
    await waitFor(() => expect(bodies).toEqual([{ preferences: { dashboard_layout: "grid" } }]));
    expect(screen.getByRole("button", { name: "Cards" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Table" }));
    expect(await screen.findByRole("table", { name: "Servers" })).toBeInTheDocument();
    await waitFor(() => expect(bodies).toHaveLength(2));
  });

  it("puts the previous view back when the layout cannot be saved", async () => {
    signIn();
    server.use(
      onPatch("/api/client/account", () => problem("internal")),
      listServers([own], []),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("table", { name: "Servers" });
    await user.click(screen.getByRole("button", { name: "Cards" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The layout could not be saved.");
    expect(screen.getByRole("table", { name: "Servers" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Table" })).toHaveAttribute("aria-pressed", "true");
  });

  it("opens in the stored card layout with the same facts as a table row", async () => {
    const owner = makeUser();
    signIn(owner);
    const flagged = makeResourceServer({
      ...own,
      name: "Valheim-Wikinger-Gemeinschaftsserver-Nordlicht",
      restart_required: true,
      restart_required_fields: ["memory"],
    });
    const servers = [flagged, shared];
    server.use(listServers(servers, []));

    // The table first, to take its facts.
    const first = renderApp("/servers");
    const table = await screen.findByRole("table", { name: "Servers" });
    const facts = (root: HTMLElement, name: string) => {
      const link = within(root).getByRole("link", { name });
      const item = link.closest("[data-server-row], [data-server-card]");
      if (!(item instanceof HTMLElement)) throw new Error(`no item for ${name}`);
      return {
        // A card names the uptime as a value of its own; a row repeats it in
        // its facts for tables that hide the column.
        meta: [...(item.querySelector("[data-row-meta]")?.childNodes ?? [])]
          .filter((node) => !(node instanceof Element && node.matches("[data-row-uptime]")))
          .map((node) => node.textContent)
          .join(""),
        advisories: item.querySelector("[data-advisories]")?.textContent ?? "",
        state: item.querySelector("[data-state]")?.textContent ?? "",
        address: within(item).queryAllByText(/^203\.0\.113\.\d+:\d+$/)[0]?.textContent ?? "",
        cpu: item.querySelector('[data-usage="cpu"]')?.textContent ?? "",
        memory: item.querySelector('[data-usage="memory"]')?.textContent ?? "",
        noValues: item.querySelector("[data-card-no-values]")?.textContent ?? "",
        copy: within(item).queryAllByRole("button", {
          name: new RegExp(`^Copy the address of ${name}: 203\\.`),
        }).length,
        menu: within(item).getAllByRole("button", { name: `More actions for ${name}` }).length,
      };
    };
    const tableFacts = servers.map((entry) => facts(table, entry.name));
    first.unmount();

    server.use(onGet("/api/client/account", () => json(account({ dashboard_layout: "grid" }))));
    renderApp("/servers");
    const cards = await screen.findByRole("list", { name: "Servers" });
    const cardFacts = servers.map((entry) => facts(cards, entry.name));
    for (const [index, card] of cardFacts.entries()) {
      const row = tableFacts[index];
      expect(card.meta).toBe(row?.meta);
      expect(card.advisories).toBe(row?.advisories);
      expect(card.state).toBe(row?.state);
      expect(card.address).toBe(row?.address);
      // A card names each value; the numbers are the row's.
      if (card.noValues === "") {
        expect(card.cpu).toContain(row?.cpu.trim());
        expect(card.memory).toContain(row?.memory.trim());
      }
      expect(card.copy).toBeGreaterThan(0);
      expect(card.menu).toBe(1);
    }
    expect(cardFacts[0]?.advisories).toContain("Restart required");
    expect(cardFacts[1]?.meta).toContain("Subuser");
    // Without live values the limits stand in for empty meters; the reason is only spoken.
    expect(cardFacts[0]?.noValues).toBe("");
    expect(cardFacts[1]?.noValues).toBe(
      "No live values while the server is not running.CPUmax. 100%Memorymax. 1 GiBDisk max. 2 GiB",
    );
    expect(cards.querySelectorAll("[data-meter]")).toHaveLength(2);
    // The disk shows on every card, as on the roomy rows.
    expect(cards.querySelectorAll('[data-usage="disk"]')).toHaveLength(2);
  });

  it.each([
    ["offline", "No live values while the server is not running.", false],
    ["starting", "No live values from this server yet.", false],
    ["stopping", "No live values while the server is stopping.", false],
    ["unknown", "No live values from this server yet.", false],
    // A running server should have values: here the gap is shown.
    ["running", "No live values from this server yet.", true],
  ] as const)(
    "says why a card of a server in state %s has no values",
    async (state, reason, shown) => {
      signIn();
      server.use(
        onGet("/api/client/account", () => json(account({ dashboard_layout: "grid" }))),
        onGet("/api/client/servers", () =>
          json({ data: [makeServer({ name: "Lobby", runtime_state: state })], next_cursor: null }),
        ),
      );
      renderApp("/servers");
      const cards = await screen.findByRole("list", { name: "Servers" });
      const text = within(cards).getByText(reason);
      expect(text.classList.contains("sr-only")).toBe(!shown);
      const block = cards.querySelector("[data-card-no-values]");
      // No dash and no empty meter for a value nobody knows.
      expect(block?.textContent).not.toContain("—");
      expect(cards.querySelector("[data-meter]")).toBeNull();
    },
  );

  it("says the age of old values at both meters and not again in the disk line", async () => {
    signIn();
    // The fixture's report is from 2026-11-23: old by the real clock.
    server.use(
      onGet("/api/client/account", () => json(account({ dashboard_layout: "grid" }))),
      onGet("/api/client/servers", () => json({ data: [own], next_cursor: null })),
    );
    renderApp("/servers");
    const cards = await screen.findByRole("list", { name: "Servers" });
    const text = (metric: string) =>
      cards.querySelector(`[data-usage="${metric}"]`)?.textContent ?? "";
    expect(text("cpu")).toMatch(/ old/);
    expect(text("memory")).toMatch(/ old/);
    expect(text("disk")).toMatch(/GiB \/ 20 GiB$/);
  });

  it("moves the focus to the card's menu when the viewer may not take the next action", async () => {
    signIn();
    let state: Server["runtime_state"] = "running";
    const stoppable = () =>
      makeResourceServer({
        ...shared,
        runtime_state: state,
        resources: state === "running" ? (own.resources ?? null) : null,
        effective_permissions: ["server.details.read", "server.console.read", "server.power.stop"],
      });
    server.use(
      onGet("/api/client/account", () => json(account({ dashboard_layout: "grid" }))),
      onGet("/api/client/servers", () => json({ data: [stoppable()], next_cursor: null })),
      onGet("/api/client/servers/{server_id}", () => json(stoppable())),
      onPost("/api/client/servers/{server_id}/power", () => {
        state = "offline";
        return json({ command_id: "cmd_01jd0000000000000000000009" }, 202);
      }),
    );
    const { user } = renderApp("/servers");
    await screen.findByRole("list", { name: "Servers" });
    const stop = within(screen.getByRole("group", { name: "Actions for Survival" })).getByRole(
      "button",
      { name: "Stop" },
    );
    await user.click(stop);
    await waitFor(() => expect(stop).not.toBeInTheDocument(), { timeout: 8_000 });
    expect(screen.getByRole("button", { name: "More actions for Survival" })).toHaveFocus();
  }, 15_000);
});
