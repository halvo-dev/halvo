import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ActivityEvent } from "@/features/activity/activity-model";
import { makeActivityEvent, mockAccountActivity } from "@/mocks/auth-flows";
import { json, onGet, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

describe("account activity (D4, P-UI-14, P-AUTH-12, TASK-0286)", () => {
  it("lists the events as sentences with the actor and the own IP; raw data in the details", async () => {
    signIn();
    server.use(
      onGet("/api/client/account/activity", () =>
        json({
          data: [
            makeActivityEvent({ id: 3, event: "auth:login", ip: "2001:db8::1" }),
            makeActivityEvent({
              id: 2,
              event: "server:power.start",
              actor: { kind: "api_key", id: "key_01jd0000000000000000000001", name: "Deploy" },
              subjects: [{ type: "server", id: "srv_01jd0000000000000000000001", name: "Lobby" }],
              ip: null,
              reported_by_node: true,
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    const items = within(list).getAllByRole("article");
    expect(items).toHaveLength(2);
    const [login, power] = items as [HTMLElement, HTMLElement];
    // TASK-0286: one plain sentence per event; the own IP shows on sign-in rows.
    expect(login).toHaveTextContent("admin signed in");
    expect(within(login).getByText("2001:db8::1")).toBeInTheDocument();
    expect(power).toHaveTextContent("API key Deploy started Lobby");
    // The event key and the IDs are raw data: only in the details.
    expect(list).not.toHaveTextContent("auth:login");
    expect(list).not.toHaveTextContent("srv_01jd");
    await user.click(within(login).getByRole("button", { name: /^Details: admin signed in/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(within(details).getByText("auth:login")).toBeInTheDocument();
    expect(within(details).getByText("2001:db8::1")).toBeInTheDocument();
    await user.click(within(power).getByRole("button", { name: /^Details:/ }));
    expect(within(details).getAllByText("API key Deploy").length).toBeGreaterThan(0);
    expect(within(details).getByText("(reported by the node)")).toBeInTheDocument();
    expect(within(details).getByText("srv_01jd0000000000000000000001")).toBeInTheDocument();
    expect(within(details).queryByText("IP address")).not.toBeInTheDocument();
  });

  it("collapses a run of identical sign-ins, expands to every event, and keeps other IPs apart", async () => {
    signIn();
    const login = (id: number, ip: string) =>
      makeActivityEvent({
        id,
        event: "auth:login.failed",
        occurred_at: new Date(Date.UTC(2026, 10, 24, 9, id)).toISOString(),
        actor: { kind: "user", id: null, name: null },
        properties: { reason: "invalid_credentials" },
        ip,
      });
    server.use(
      onGet("/api/client/account/activity", () =>
        json({
          data: [
            login(9, "198.51.100.1"),
            login(8, "198.51.100.1"),
            login(7, "198.51.100.1"),
            login(6, "198.51.100.1"),
            login(5, "198.51.100.2"),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    const run = within(list).getAllByRole("article")[0] as HTMLElement;
    expect(run).toHaveAttribute("data-run", "4");
    expect(run).toHaveTextContent("4×");
    expect(run).toHaveTextContent(/between 10:06 AM and 10:09 AM/);
    expect(run).toHaveTextContent("198.51.100.1");
    // The address that differs is its own row, never merged into the run.
    const single = within(list).getAllByRole("article")[1] as HTMLElement;
    expect(single).toHaveTextContent("198.51.100.2");
    const toggle = within(run).getByRole("button", { name: /^Show the 4 entries/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const nested = within(run).getAllByRole("article");
    expect(nested.map((item) => item.getAttribute("data-event-id"))).toEqual(["9", "8", "7", "6"]);
  });

  it("renders recorded values as text, never as markup (T-B07)", async () => {
    signIn();
    const markup = '<img src=x onerror="window.__xss=1"><b>bold</b>';
    server.use(
      onGet("/api/client/account/activity", () =>
        json({
          data: [
            makeActivityEvent({
              event: "server:file.rename",
              subjects: [{ type: "server", id: "srv_01jd0000000000000000000001", name: markup }],
              properties: { file_count: 1, paths: [markup] },
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { container, user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    // One file: its path is the object of the sentence.
    expect(within(list).getAllByText(markup, { exact: false }).length).toBeGreaterThan(0);
    await user.click(within(list).getByRole("button", { name: /^Details:/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(within(details).getAllByText(markup, { exact: false }).length).toBeGreaterThan(0);
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("b")).toBeNull();
    expect((window as { __xss?: number }).__xss).toBeUndefined();
  });

  it("loads older events with the cursor", async () => {
    signIn();
    const all = mockAccountActivity();
    const cursors: (string | null)[] = [];
    server.use(
      onGet("/api/client/account/activity", ({ request }) => {
        const params = new URL(request.url).searchParams;
        cursors.push(params.get("cursor"));
        const start = Number(params.get("cursor") ?? "0");
        const limit = Number(params.get("limit"));
        return json({
          data: all.slice(start, start + limit),
          next_cursor: start + limit < all.length ? String(start + limit) : null,
        });
      }),
    );
    const { user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    await user.click(screen.getByRole("button", { name: "Load older activity" }));
    await waitFor(() =>
      expect(list.querySelector(`[data-event-id="${all[50]?.id}"], [data-run]`)).not.toBeNull(),
    );
    expect(cursors).toEqual([null, "50"]);
    expect(screen.queryByRole("button", { name: "Load older activity" })).not.toBeInTheDocument();
    // The button is gone with the last page: focus moves to the first new event (its
    // details button, or the toggle of the run it sits in), not to <body>.
    await waitFor(() => expect(document.activeElement?.closest("article")).not.toBeNull());
    const focused = document.activeElement?.closest("article");
    const first = all[50];
    expect(
      focused?.getAttribute("data-event-id") === String(first?.id) ||
        focused?.hasAttribute("data-run"),
    ).toBe(true);
  });

  it("keeps the loaded events when loading older ones fails", async () => {
    signIn();
    const all = mockAccountActivity();
    server.use(
      onGet("/api/client/account/activity", ({ request }) =>
        new URL(request.url).searchParams.get("cursor") === null
          ? json({ data: all.slice(0, 50), next_cursor: "50" })
          : problem("internal"),
      ),
    );
    const { user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    const before = within(list).getAllByRole("article").length;
    const more = screen.getByRole("button", { name: "Load older activity" });
    await user.click(more);
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(within(list).getAllByRole("article")).toHaveLength(before);
    expect(screen.getByRole("button", { name: "Load older activity" })).toBeInTheDocument();
  });

  it("shows events, actors and subjects this build does not know yet", async () => {
    signIn();
    const subject = {
      type: "server" as const,
      id: "srv_01jd0000000000000000000001",
      name: "Lobby",
    };
    server.use(
      onGet("/api/client/account/activity", () =>
        json({
          data: [
            makeActivityEvent({
              event: "server:not-yet-in-catalog",
              // A newer panel may send an actor kind outside this build's enum.
              actor: { kind: "robot", id: null, name: null } as unknown as ActivityEvent["actor"],
              subjects: [subject, subject],
            }),
          ],
          next_cursor: null,
        }),
      ),
    );
    const { user } = renderApp("/account/activity");
    const list = await screen.findByRole("list", { name: "Account activity" });
    const item = within(list).getByRole("article");
    // No sentence for an unknown event: the actor and the event name, never a crash.
    // Task: TASK-0438 AC-01 (an unknown actor kind is named, never shown raw)
    expect(item).toHaveTextContent("Unknown actor: server:not-yet-in-catalog");
    await user.click(within(item).getByRole("button", { name: /^Details:/ }));
    const details = screen.getByRole("region", { name: "Entry details" });
    expect(
      within(details).getByText("server:not-yet-in-catalog", { selector: "code" }),
    ).toBeInTheDocument();
    expect(within(details).getAllByText("Lobby")).toHaveLength(2);
  });

  it("shows the empty state", async () => {
    signIn();
    server.use(onGet("/api/client/account/activity", () => json({ data: [], next_cursor: null })));
    renderApp("/account/activity");
    expect(await screen.findByText(/No activity recorded yet/)).toBeInTheDocument();
  });

  it("shows a load error with a retry", async () => {
    signIn();
    let calls = 0;
    server.use(
      onGet("/api/client/account/activity", () => {
        calls += 1;
        return calls === 1 ? problem("forbidden") : json({ data: [], next_cursor: null });
      }),
    );
    const { user } = renderApp("/account/activity");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The account activity could not be loaded",
    );
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText(/No activity recorded yet/)).toBeInTheDocument();
  });

  it("switches between the profile and the activity section", async () => {
    signIn();
    server.use(onGet("/api/client/account/activity", () => json({ data: [], next_cursor: null })));
    const { user, router } = renderApp("/account");
    const nav = await screen.findByRole("navigation", { name: "Account sections" });
    expect(within(nav).getByRole("link", { name: "Profile" })).toHaveAttribute(
      "data-status",
      "active",
    );
    await user.click(within(nav).getByRole("link", { name: "Activity" }));
    expect(
      await screen.findByRole("heading", { level: 1, name: "Account activity" }),
    ).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/account/activity");
  });

  it("renders in German", async () => {
    signIn();
    server.use(
      onGet("/api/client/account/activity", () =>
        json({
          data: [makeActivityEvent({ event: "account:password.reset-request" })],
          next_cursor: null,
        }),
      ),
    );
    renderApp("/account/activity", { locale: "de" });
    const list = await screen.findByRole("list", { name: "Kontoaktivität" });
    expect(list).toHaveTextContent("admin hat das Zurücksetzen des Passworts angefordert");
    expect(screen.getByRole("heading", { level: 1, name: "Kontoaktivität" })).toBeInTheDocument();
  });
});
