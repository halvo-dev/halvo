// TASK-0455 (SPEC-0015 D37): the since-last-visit line under the title of the
// viewer's landing page: /admin for admins, /servers for everyone else.
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { sinceItems, visitTime } from "@/features/account/since-last-visit";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

type SummaryEvent = Schemas["ActivitySummaryEvent"];

const LOBBY = "srv_01jd0000000000000000000001";
const CREATIVE = "srv_01jd0000000000000000000003";
const HOUR = 3_600_000;

function event(name: string, servers: [string, string, number][]): SummaryEvent {
  return {
    event: name,
    count: servers.reduce((sum, [, , count]) => sum + count, 0),
    servers: servers.map(([server_id, serverName, count]) => ({
      server_id,
      name: serverName,
      count,
    })),
  };
}

const VISIT_EVENTS = [
  event("server:file.write", [[LOBBY, "Lobby", 7]]),
  event("server:backup.complete", [
    [LOBBY, "Lobby", 1],
    [CREATIVE, "Creative", 1],
  ]),
  event("server:crashed", [[LOBBY, "Lobby", 1]]),
  event("server:subuser.create", [[CREATIVE, "Creative", 1]]),
];

/**
 * Serves the marker (counting the marks) and the summary; `last` null is a
 * first visit. `effective` is the summary's clamped start, `truncated` its cut.
 */
function serveVisit(
  last: string | null,
  events: SummaryEvent[] | "error" = VISIT_EVENTS,
  { effective, truncated = false }: { effective?: string; truncated?: boolean } = {},
) {
  const marks = { count: 0, since: [] as string[] };
  network.use(
    onPost("/api/client/account/dashboard-seen", () => {
      marks.count += 1;
      return json({ last_visit_at: last, dashboard_seen_at: new Date().toISOString() });
    }),
    onGet("/api/client/activity/summary", ({ request }) => {
      const since = new URL(request.url).searchParams.get("since") ?? "";
      marks.since.push(since);
      if (events === "error") return problem("internal");
      return json({
        since: effective ?? since,
        until: new Date().toISOString(),
        events,
        truncated,
      });
    }),
    onGet("/api/application/dashboard", () => json({ panel_version: "1.0.0", help_links: [] })),
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/client/dashboard", () =>
      json({
        servers: {
          total: 0,
          running: 0,
          starting: 0,
          stopping: 0,
          offline: 0,
          unknown: 0,
          installing: 0,
          suspended: 0,
        },
      }),
    ),
  );
  return marks;
}

describe("since-last-visit items", () => {
  // Task: TASK-0455 AC-02
  it("keeps only notable events, heaviest first, merging access changes per server", () => {
    const since = new Date(Date.now() - 10 * HOUR).toISOString();
    const items = sinceItems(
      {
        events: [
          ...VISIT_EVENTS,
          event("server:subuser.update", [[LOBBY, "Lobby", 1]]),
          event("server:subuser.delete", [[LOBBY, "Lobby", 2]]),
        ],
      },
      [
        {
          nodeId: "node_2",
          name: "node-2",
          startedAt: new Date(Date.now() - 5 * HOUR).toISOString(),
          endedAt: new Date(Date.now() - 5 * HOUR + 14 * 60_000).toISOString(),
        },
        // Ended before the last visit: not news.
        {
          nodeId: "node_3",
          name: "node-3",
          startedAt: new Date(Date.now() - 30 * HOUR).toISOString(),
          endedAt: new Date(Date.now() - 29 * HOUR).toISOString(),
        },
      ],
      since,
    );
    expect(items.map((item) => item.kind)).toEqual([
      "crash",
      "outage",
      "subuser-new",
      "access",
      "backup",
    ]);
    const access = items.find((item) => item.kind === "access");
    expect(access?.count).toBe(3);
    expect(access?.event).toBeUndefined();
    expect(access?.servers).toEqual([{ server_id: LOBBY, name: "Lobby", count: 3 }]);
    expect(items.find((item) => item.kind === "crash")?.event).toBe("server:crashed");
  });

  // Task: TASK-0455 AC-02
  it("says the reference time as people do", () => {
    const now = Date.parse("2026-12-05T12:00:00Z");
    expect(visitTime("2026-12-05T08:12:00Z", "en-GB", now)).toMatch(/^\d\d:\d\d$/);
    expect(visitTime("2026-12-04T12:10:00Z", "de-DE", now)).toMatch(/^gestern, \d\d:\d\d$/);
    expect(visitTime("2026-12-01T12:30:00Z", "de-DE", now)).toMatch(/^Dienstag, \d\d:\d\d$/);
    expect(visitTime("2026-11-23T10:59:00Z", "de-DE", now)).toMatch(/^23\. Nov\., \d\d:\d\d$/);
  });
});

describe("since-last-visit line", () => {
  // Task: TASK-0455 AC-02
  it("puts one muted, linked line under the dashboard title and marks the visit once", async () => {
    const last = new Date(Date.now() - 10 * HOUR).toISOString();
    signIn();
    const marks = serveVisit(last);
    renderApp("/admin");
    const line = await screen.findByText(/^Since /, { selector: "[data-since-last-visit]" });
    expect(line.closest("p")).toHaveClass("text-muted-foreground");
    const links = within(line).getAllByRole("link");
    expect(links.map((link) => link.textContent)).toEqual([
      "1 crash (Lobby)",
      "1 new subuser (Creative)",
      "2 backups",
    ]);
    // A root admin reads the audit log: filtered by event, server and the visit.
    const crash = new URL(links[0]?.getAttribute("href") ?? "", "http://x");
    expect(crash.pathname).toBe("/admin/activity");
    expect(crash.searchParams.get("event")).toBe("server:crashed");
    expect(crash.searchParams.get("server_id")).toBe(LOBBY);
    expect(crash.searchParams.get("since")).toBe(last);
    // The crash carries the error mark, decorative.
    expect(links[0]?.querySelector("svg[data-state=error]")).toHaveAttribute("aria-hidden", "true");
    const time = within(line).getByText((_, element) => element?.tagName === "TIME");
    expect(time).toHaveAttribute("datetime", last);
    expect(marks.since).toEqual([last]);
    await waitFor(() => expect(marks.count).toBe(1));
  });

  // Task: TASK-0455 AC-02
  it("shows no line on the first visit and says calmly when nothing happened", async () => {
    signIn();
    serveVisit(null);
    const first = renderApp("/admin");
    await screen.findByRole("heading", { level: 1, name: "Network overview" });
    await waitFor(() => expect(document.querySelector("[data-since-last-visit]")).toBeNull());
    first.unmount();
    serveVisit(new Date(Date.now() - 10 * HOUR).toISOString(), [
      event("server:file.write", [[LOBBY, "Lobby", 3]]),
    ]);
    renderApp("/admin");
    const quiet = await screen.findByText(/^Nothing notable has happened since /);
    expect(within(quiet).queryByRole("link")).toBeNull();
  });

  // Task: TASK-0455 AC-02
  it("shows three items and links the rest as 'and N more'", async () => {
    signIn();
    serveVisit(new Date(Date.now() - 74 * HOUR).toISOString(), [
      event("server:crashed", [
        [LOBBY, "Lobby", 2],
        [CREATIVE, "Creative", 1],
      ]),
      event("server:backup.fail", [[CREATIVE, "Creative", 1]]),
      event("server:subuser.create", [[CREATIVE, "Creative", 1]]),
      event("server:backup.complete", [[LOBBY, "Lobby", 6]]),
      event("server:power.restart", [[LOBBY, "Lobby", 2]]),
    ]);
    renderApp("/admin");
    const more = await screen.findByRole("link", { name: "and 8 more" });
    expect(screen.getByRole("link", { name: "3 crashes (Lobby, Creative)" })).toBeVisible();
    const url = new URL(more.getAttribute("href") ?? "", "http://x");
    expect(url.pathname).toBe("/admin/activity");
    expect(url.searchParams.get("event")).toBeNull();
    const line = more.closest("[data-since-last-visit]") as HTMLElement;
    expect(within(line).getAllByRole("link")).toHaveLength(4);
  });

  // Task: TASK-0455 AC-02
  it("says in one sentence when the summary fails and retries on request", async () => {
    signIn();
    const marks = serveVisit(new Date(Date.now() - 10 * HOUR).toISOString(), "error");
    const { user } = renderApp("/admin");
    const failed = (
      await screen.findByText("What happened since your last visit could not be loaded.")
    ).closest("[data-since-last-visit=error]") as HTMLElement;
    expect(failed).toHaveAttribute("role", "alert");
    await user.click(within(failed).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(marks.since).toHaveLength(2));
    expect(marks.count).toBe(1);
  });

  // Task: TASK-0455 AC-02
  it("shows a subuser the line on the server list, linked to the server's activity", async () => {
    signIn(makeUser({ root_admin: false }));
    const marks = serveVisit(new Date(Date.now() - 40 * HOUR).toISOString(), [
      event("server:power.restart", [[LOBBY, "Lobby", 2]]),
      event("server:backup.complete", [[LOBBY, "Lobby", 1]]),
    ]);
    renderApp("/servers");
    const restart = await screen.findByRole("link", { name: "Lobby was restarted 2 times" });
    expect(restart).toHaveAttribute(
      "href",
      `/servers/${LOBBY}/activity?event=server%3Apower.restart`,
    );
    expect(screen.queryByText("All game servers you have access to.")).toBeNull();
    await waitFor(() => expect(marks.count).toBe(1));
  });

  // Task: TASK-0455 AC-02
  it("marks only on the viewer's landing page", async () => {
    signIn(makeUser({ root_admin: false }));
    const subuser = serveVisit(new Date(Date.now() - 10 * HOUR).toISOString());
    const first = renderApp("/admin");
    await screen.findByRole("heading", { level: 1, name: "Network overview" });
    first.unmount();
    expect(subuser.count).toBe(0);
    signIn();
    const admin = serveVisit(new Date(Date.now() - 10 * HOUR).toISOString());
    renderApp("/servers");
    expect(await screen.findByText("All game servers you have access to.")).toBeVisible();
    expect(admin.count).toBe(0);
  });

  // Task: TASK-0455 AC-03
  it("speaks formal German", async () => {
    signIn();
    serveVisit(new Date(Date.now() - 10 * HOUR).toISOString(), "error");
    renderApp("/admin", { locale: "de" });
    expect(
      await screen.findByText(
        "Was seit Ihrem letzten Besuch geschah, konnte nicht geladen werden.",
      ),
    ).toBeVisible();
  });
});

describe("since-last-visit review fixes (TASK-0455)", () => {
  // Task: TASK-0455 AC-02
  it("marks again when an admin comes back to the dashboard in the same session (B2)", async () => {
    signIn();
    const marks = serveVisit(new Date(Date.now() - 10 * HOUR).toISOString());
    const { router } = renderApp("/admin");
    await waitFor(() => expect(marks.count).toBe(1));
    await router.navigate({ to: "/servers" });
    expect(await screen.findByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
    expect(marks.count).toBe(1);
    await router.navigate({ to: "/admin" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Network overview" }),
    ).toBeVisible();
    await waitFor(() => expect(marks.count).toBe(2));
  });

  // Task: TASK-0455 AC-02
  it("marks again when a subuser comes back to the server list (B2)", async () => {
    signIn(makeUser({ root_admin: false }));
    const marks = serveVisit(new Date(Date.now() - 10 * HOUR).toISOString());
    const { router } = renderApp("/servers");
    await waitFor(() => expect(marks.count).toBe(1));
    await router.navigate({ to: "/admin" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Network overview" }),
    ).toBeVisible();
    expect(marks.count).toBe(1);
    await router.navigate({ to: "/servers" });
    await waitFor(() => expect(marks.count).toBe(2));
  });

  // Task: TASK-0455 AC-02
  it("speaks of the clamped range the panel counted (S1)", async () => {
    const last = new Date(Date.now() - 60 * 24 * HOUR).toISOString();
    const effective = new Date(Date.now() - 31 * 24 * HOUR).toISOString();
    signIn();
    serveVisit(last, [event("server:crashed", [[LOBBY, "Lobby", 1]])], { effective });
    renderApp("/admin");
    const line = await screen.findByText(/^In the last 31 days, since /, {
      selector: "[data-since-last-visit]",
    });
    const time = within(line).getByText((_, element) => element?.tagName === "TIME");
    expect(time).toHaveAttribute("datetime", effective);
    const crash = within(line).getByRole("link", { name: "1 crash (Lobby)" });
    const url = new URL(crash.getAttribute("href") ?? "", "http://x");
    expect(url.searchParams.get("since")).toBe(effective);
  });

  // Task: TASK-0455 AC-02
  it("never says 'nothing notable' for a cut summary (S2, no notable kind)", async () => {
    signIn();
    serveVisit(
      new Date(Date.now() - 10 * HOUR).toISOString(),
      [event("server:file.write", [[LOBBY, "Lobby", 10_000]])],
      { truncated: true },
    );
    renderApp("/admin");
    const line = await screen.findByText(/more activity than this overview counts/, {
      selector: "[data-since-last-visit]",
    });
    expect(line).toHaveAttribute("data-since-last-visit", "partial");
    expect(screen.queryByText(/^Nothing notable has happened/)).toBeNull();
  });

  // Task: TASK-0455 AC-02
  it("qualifies the counts of a cut summary with one notable kind (S2)", async () => {
    signIn();
    serveVisit(
      new Date(Date.now() - 10 * HOUR).toISOString(),
      [event("server:crashed", [[LOBBY, "Lobby", 2]])],
      { truncated: true },
    );
    renderApp("/admin");
    const line = await screen.findByText(/^Since .*, at least:/, {
      selector: "[data-since-last-visit]",
    });
    expect(within(line).getByRole("link", { name: "2 crashes (Lobby)" })).toBeVisible();
    expect(within(line).getByRole("link", { name: "and more" })).toBeVisible();
  });

  // Task: TASK-0455 AC-02
  it("qualifies the counts of a cut summary with three notable kinds (S2)", async () => {
    signIn();
    serveVisit(
      new Date(Date.now() - 10 * HOUR).toISOString(),
      [
        event("server:crashed", [[LOBBY, "Lobby", 2]]),
        event("server:subuser.create", [[CREATIVE, "Creative", 1]]),
        event("server:backup.complete", [[LOBBY, "Lobby", 4]]),
      ],
      { truncated: true },
    );
    renderApp("/admin");
    const line = await screen.findByText(/^Since .*, at least:/, {
      selector: "[data-since-last-visit]",
    });
    const links = within(line).getAllByRole("link");
    expect(links.map((link) => link.textContent)).toEqual([
      "2 crashes (Lobby)",
      "1 new subuser (Creative)",
      "4 backups",
      "and more",
    ]);
  });

  // Task: TASK-0455 AC-02
  it("reads the summary again for each landing view after a grant was revoked (re-check B4)", async () => {
    signIn(makeUser({ root_admin: false }));
    const last = new Date(Date.now() - 10 * HOUR).toISOString();
    const marks = serveVisit(last);
    let events = [event("server:power.restart", [[LOBBY, "Lobby", 2]])];
    let reads = 0;
    network.use(
      onGet("/api/client/activity/summary", ({ request }) => {
        reads += 1;
        const since = new URL(request.url).searchParams.get("since") ?? "";
        return json({ since, until: new Date().toISOString(), events, truncated: false });
      }),
    );
    const { router } = renderApp("/servers");
    expect(await screen.findByRole("link", { name: "Lobby was restarted 2 times" })).toBeVisible();
    await router.navigate({ to: "/admin" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Network overview" }),
    ).toBeVisible();
    // server.activity.read revoked: the panel's answer no longer has Lobby.
    events = [];
    await router.navigate({ to: "/servers" });
    expect(await screen.findByText(/^Nothing notable has happened since /)).toBeVisible();
    expect(screen.queryByRole("link", { name: "Lobby was restarted 2 times" })).toBeNull();
    expect(reads).toBe(2);
    expect(marks.count).toBe(2);
  });
});
