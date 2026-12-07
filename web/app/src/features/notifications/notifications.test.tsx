// SPEC-0013 D13, D14, D16, D30(4), D31 (TASK-0125 AC 1, AC 2): the
// notification center, the banners, the admin banner editor and the account's
// language and time zone in the app shell.
import { screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { makeAccount, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, onPut, problem, type RequestBody } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

type Notification = Schemas["Notification"];
type Banner = Schemas["Banner"];

function notification(index: number, overrides: Partial<Notification> = {}): Notification {
  return {
    id: `ntf_01jd${String(index).padStart(22, "0")}`,
    kind: "backup_failed",
    params: { server_name: `Server ${index}` },
    link: "/servers/srv_01jd0000000000000000000001/backups",
    created_at: "2026-11-25T12:00:00Z",
    read_at: null,
    ...overrides,
  };
}

function serveNotifications(items: Notification[], pageSize = 2) {
  const reads: RequestBody<"/api/client/notifications/read", "post">[] = [];
  let readAll = 0;
  server.use(
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    onGet("/api/client/notifications", ({ request }) => {
      const offset = Number(new URL(request.url).searchParams.get("cursor") ?? "0");
      return json({
        data: items.slice(offset, offset + pageSize),
        next_cursor: offset + pageSize < items.length ? String(offset + pageSize) : null,
        unread_count: items.filter((item) => item.read_at === null).length,
      });
    }),
    onPost("/api/client/notifications/read", async ({ request }) => {
      const body = await request.json();
      reads.push(body);
      for (const item of items)
        if (body.ids.includes(item.id)) item.read_at = "2026-11-25T13:00:00Z";
      return new HttpResponse(null, { status: 204 });
    }),
    onPost("/api/client/notifications/read-all", () => {
      readAll += 1;
      for (const item of items) item.read_at ??= "2026-11-25T13:00:00Z";
      return new HttpResponse(null, { status: 204 });
    }),
  );
  return { reads, readAll: () => readAll };
}

describe("notification center (D13)", () => {
  // AC: SPEC-0013 AC-06
  it("shows the unread count, pages with the cursor, marks read on open and all at once", async () => {
    signIn();
    const items = [
      notification(1),
      notification(2, {
        kind: "update_available",
        params: { version: "1.4.0" },
        link: "/admin/updates",
      }),
      notification(3, {
        kind: "recovery_words_missing",
        params: {},
        link: null,
        read_at: "2026-11-24T12:00:00Z",
      }),
    ];
    const { reads, readAll } = serveNotifications(items);
    const { user, router } = renderApp("/servers");
    const bell = await screen.findByRole("button", { name: "Notifications 2 unread" });
    await user.click(bell);
    const panel = await screen.findByRole("dialog", { name: "Notifications" });
    expect(within(panel).getAllByRole("listitem")).toHaveLength(2);
    await user.click(within(panel).getByRole("button", { name: "Load older notifications" }));
    await waitFor(() => expect(within(panel).getAllByRole("listitem")).toHaveLength(3));
    expect(within(panel).getByText(/No recovery words are set up/)).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: /A backup of Server 1 failed\./ }));
    await waitFor(() => expect(reads).toEqual([{ ids: [items[0]?.id] }]));
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        "/servers/srv_01jd0000000000000000000001/backups",
      ),
    );
    // The new page's heading takes focus after the navigation (lib/focus.ts);
    // reopening before that would lose the popover to the focus move.
    await waitFor(() => expect(document.activeElement?.tagName).toBe("H1"));
    await user.click(await screen.findByRole("button", { name: "Notifications 1 unread" }));
    const reopened = await screen.findByRole("dialog", { name: "Notifications" });
    await user.click(await within(reopened).findByRole("button", { name: "Mark all as read" }));
    await waitFor(() => expect(readAll()).toBe(1));
    expect(await screen.findByRole("button", { name: "Notifications" })).toBeInTheDocument();
  });

  // AC: SPEC-0013 AC-06 (TASK-0239: the e2e flake after the last page)
  it("moves the focus to the first older notification once its page is loaded", async () => {
    signIn();
    const items = [
      notification(1),
      notification(2),
      notification(3),
      notification(4),
      notification(5, { link: null, read_at: "2026-11-24T12:00:00Z" }),
    ];
    serveNotifications(items);
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Notifications 4 unread" }));
    const panel = await screen.findByRole("dialog", { name: "Notifications" });
    expect(within(panel).getAllByRole("listitem")).toHaveLength(2);
    // More pages remain: the button stays, the focus moves to the third item.
    await user.click(within(panel).getByRole("button", { name: "Load older notifications" }));
    await waitFor(() =>
      expect(
        within(panel).getByRole("button", { name: /A backup of Server 3 failed/ }),
      ).toHaveFocus(),
    );
    // The last page removes the focused button; the item without a link
    // (no button) takes the focus itself, not the popup.
    await user.click(within(panel).getByRole("button", { name: "Load older notifications" }));
    const last = (await within(panel).findAllByRole("listitem"))[4];
    await waitFor(() => expect(last).toHaveFocus());
    expect(within(panel).queryByRole("button", { name: "Load older notifications" })).toBeNull();
  });

  // AC: SPEC-0013 AC-06
  it("ignores a link that is not a relative SPA path", async () => {
    signIn();
    const items = [notification(1, { link: "https://evil.example/" })];
    const { reads } = serveNotifications(items);
    const { user, router } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Notifications 1 unread" }));
    await user.click(await screen.findByRole("button", { name: /A backup of Server 1 failed/ }));
    await waitFor(() => expect(reads).toHaveLength(1));
    expect(router.state.location.pathname).toBe("/servers");
  });

  // AC: SPEC-0013 AC-06
  it("shows dates in the account's time zone and the account's language (D16)", async () => {
    signIn();
    window.localStorage.setItem("halvo.locale", "en");
    server.use(
      onGet("/api/client/account", () =>
        json(makeAccount({ language: "de", timezone: "Pacific/Kiritimati" })),
      ),
    );
    serveNotifications([notification(1)]);
    const { user } = renderApp("/servers");
    // The account says German: it wins over the stored English choice.
    await user.click(await screen.findByRole("button", { name: "Benachrichtigungen 1 ungelesen" }));
    const panel = await screen.findByRole("dialog", { name: "Benachrichtigungen" });
    // 12:00 UTC is 02:00 the next day at UTC+14 (Kiritimati), a zone no test
    // host runs in, so the browser's zone cannot produce this text.
    expect(within(panel).getByText("26.11.2026, 02:00:00")).toBeInTheDocument();
    expect(i18n.locale).toBe("de");
    expect(window.localStorage.getItem("halvo.locale")).toBe("de");
    activateLocale("en");
  });

  // AC: SPEC-0013 AC-06
  it("shows the empty state", async () => {
    signIn();
    serveNotifications([]);
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: "Notifications" }));
    expect(await screen.findByText("No notifications yet.")).toBeInTheDocument();
  });
});

function banner(overrides: Partial<Banner>): Banner {
  return {
    id: "bnr_01jd0000000000000000000001",
    source: "admin",
    kind: null,
    severity: "info",
    text: { en: "Maintenance on Saturday.", de: "Wartung am Samstag." },
    params: {},
    link: null,
    dismissible: true,
    starts_at: null,
    ends_at: null,
    ...overrides,
  };
}

describe("banners (D14, D30(4), D31(2))", () => {
  // AC: SPEC-0013 AC-06
  it("renders admin and system banners as text; critical ones cannot be dismissed", async () => {
    signIn();
    const dismissed: string[] = [];
    let banners: Banner[] = [
      banner({
        id: "system-node_guard_failed-node_1",
        source: "system",
        kind: "node_guard_failed",
        severity: "critical",
        text: null,
        params: { node_name: "node-1" },
        link: "/admin/nodes/node_1",
        dismissible: false,
      }),
      banner({
        id: "system-mail_delivery_paused",
        source: "system",
        kind: "mail_delivery_paused",
        severity: "warning",
        text: null,
        link: "/admin/settings/mail",
      }),
      banner({ text: { en: "<b>Maintenance</b> on Saturday.", de: "<b>Wartung</b> am Samstag." } }),
    ];
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/client/banners", () => json({ data: banners })),
      onPost("/api/client/banners/{banner_id}/dismiss", ({ params }) => {
        dismissed.push(params.banner_id);
        banners = banners.filter((candidate) => candidate.id !== params.banner_id);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/servers");
    const region = await screen.findByRole("region", { name: "Announcements" });
    const items = within(region).getAllByRole("listitem");
    expect(items).toHaveLength(3);
    expect(items[0]).toHaveTextContent(
      "Critical: The network guard failed on node-1. Its macvlan servers were stopped.",
    );
    expect(within(items[0] as HTMLElement).queryByRole("button")).toBeNull();
    expect(within(items[1] as HTMLElement).getByRole("link", { name: "Details" })).toHaveAttribute(
      "href",
      "/admin/settings/mail",
    );
    // Plain text, never HTML (T-B07).
    expect(items[2]).toHaveTextContent("<b>Maintenance</b> on Saturday.");
    expect(region.querySelector("b")).toBeNull();
    await user.click(
      within(items[2] as HTMLElement).getByRole("button", {
        name: "Dismiss: <b>Maintenance</b> on Saturday.",
      }),
    );
    await waitFor(() => expect(within(region).getAllByRole("listitem")).toHaveLength(2));
    expect(dismissed).toEqual(["bnr_01jd0000000000000000000001"]);
  });

  // AC: SPEC-0013 AC-06
  it("shows the German text of an admin banner in German", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/client/banners", () => json({ data: [banner({})] })),
    );
    renderApp("/servers", { locale: "de" });
    expect(await screen.findByText("Wartung am Samstag.")).toBeInTheDocument();
    activateLocale("en");
  });

  // AC: SPEC-0013 AC-06
  it("reloads the banners when a dismissal is refused (409)", async () => {
    signIn();
    let reads = 0;
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onGet("/api/client/banners", () => {
        reads += 1;
        return json({ data: [banner({})] });
      }),
      onPost("/api/client/banners/{banner_id}/dismiss", () => problem("conflict")),
    );
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^Dismiss:/ }));
    await waitFor(() => expect(reads).toBeGreaterThanOrEqual(2));
  });
});

describe("admin banner editor (D14, D25(16), D31(2))", () => {
  function serveEditor(canManage: boolean) {
    const puts: RequestBody<"/api/application/settings/banners", "put">[] = [];
    let stored: Schemas["AdminBanner"][] = [
      {
        id: "bnr_01jd0000000000000000000001",
        text: { en: "Maintenance on Saturday.", de: "Wartung am Samstag." },
        severity: "info",
        audience: "all",
        starts_at: "2026-11-28T21:00:00Z",
        ends_at: null,
        updated_at: "2026-11-24T08:00:00Z",
      },
    ];
    server.use(
      onGet("/api/application/settings", () => json({ data: [] })),
      onGet("/api/application/settings/banners", () => json({ data: stored })),
      onPut("/api/application/settings/banners", async ({ request }) => {
        if (!canManage) return problem("forbidden");
        const body = await request.json();
        puts.push(body);
        stored = body.banners.map((input, index) => ({
          id: input.id ?? `bnr_01jd000000000000000000000${index + 5}`,
          text: input.text,
          severity: input.severity,
          audience: input.audience,
          starts_at: input.starts_at,
          ends_at: input.ends_at,
          updated_at: "2026-11-25T08:00:00Z",
        }));
        return json({ data: stored });
      }),
    );
    return puts;
  }

  // AC: SPEC-0013 AC-06
  it("validates both texts and the window, then saves the whole list in the account's zone", async () => {
    signIn();
    server.use(onGet("/api/client/account", () => json(makeAccount({ timezone: "Asia/Tokyo" }))));
    const puts = serveEditor(true);
    const { user } = renderApp("/admin/settings/banners");
    // 21:00 UTC is 06:00 the next day in Tokyo.
    expect(await screen.findByLabelText("Shown from")).toHaveValue("2026-11-29T06:00");
    await user.click(screen.getByRole("button", { name: "Add a banner" }));
    await user.click(screen.getByRole("button", { name: "Save banners" }));
    const second = screen.getByRole("group", { name: "Banner 2" });
    const english = within(second).getByLabelText("Text in English");
    await waitFor(() => expect(english).toHaveFocus());
    expect(english).toHaveAccessibleDescription(/Enter a text\./);
    expect(puts).toEqual([]);
    await user.type(english, "Moving next week.");
    await user.type(within(second).getByLabelText("Text in German"), "Umzug nächste Woche.");
    await user.selectOptions(within(second).getByLabelText("Severity"), "critical");
    await user.type(within(second).getByLabelText("Shown from"), "2026-12-01T10:00");
    await user.type(within(second).getByLabelText("Shown until"), "2026-12-01T09:00");
    await user.click(screen.getByRole("button", { name: "Save banners" }));
    expect(within(second).getByLabelText("Shown until")).toHaveAccessibleDescription(
      /The end must be after the start\./,
    );
    await user.clear(within(second).getByLabelText("Shown until"));
    await user.click(screen.getByRole("button", { name: "Save banners" }));
    expect(await screen.findByText("The banners were saved.")).toBeInTheDocument();
    expect(puts).toEqual([
      {
        banners: [
          {
            id: "bnr_01jd0000000000000000000001",
            text: { en: "Maintenance on Saturday.", de: "Wartung am Samstag." },
            severity: "info",
            audience: "all",
            starts_at: "2026-11-28T21:00:00.000Z",
            ends_at: null,
          },
          {
            text: { en: "Moving next week.", de: "Umzug nächste Woche." },
            severity: "critical",
            audience: "all",
            starts_at: "2026-12-01T01:00:00.000Z",
            ends_at: null,
          },
        ],
      },
    ]);
  });

  // AC: SPEC-0013 AC-06
  it("moves focus to a new banner and keeps it in the list on removal (review L4)", async () => {
    signIn();
    serveEditor(true);
    const { user } = renderApp("/admin/settings/banners");
    await screen.findByRole("group", { name: "Banner 1" });
    await user.click(screen.getByRole("button", { name: "Add a banner" }));
    const second = screen.getByRole("group", { name: "Banner 2" });
    await waitFor(() => expect(within(second).getByLabelText("Text in English")).toHaveFocus());
    // Removing the first banner focuses the one that moved into its place.
    await user.click(screen.getByRole("button", { name: "Remove banner 1" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Remove banner 1" })).toHaveFocus(),
    );
    // Removing the last one focuses "Add a banner".
    await user.click(screen.getByRole("button", { name: "Remove banner 1" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Add a banner" })).toHaveFocus());
  });

  // TASK-0288 (P-11): each banner shows how it will look, in its severity.
  it("previews each banner live in its severity, without announcing it", async () => {
    signIn();
    serveEditor(true);
    const { user } = renderApp("/admin/settings/banners");
    const first = await screen.findByRole("group", { name: "Banner 1" });
    const preview = () => first.querySelector("[data-banner-preview]");
    expect(preview()).toHaveTextContent("Maintenance on Saturday.");
    expect(preview()).toHaveAttribute("data-banner-preview", "info");
    expect(within(first).getByText("Preview: how users with English see it")).toBeVisible();
    await user.selectOptions(within(first).getByLabelText("Severity"), "warning");
    expect(preview()).toHaveAttribute("data-banner-preview", "warning");
    const english = within(first).getByLabelText("Text in English");
    await user.clear(english);
    await user.type(english, "Back at 22:00.");
    expect(preview()).toHaveTextContent("Back at 22:00.");
    // A preview is no live banner: no live region, no list item of the banner list.
    expect(preview()?.closest("[role=alert],[role=status],[aria-live]")).toBeNull();
    expect(screen.queryByRole("region", { name: "Announcements" })).toBeNull();
    expect(
      within(screen.getByRole("region", { name: "Unsaved changes" })).getByText("1 unsaved change"),
    ).toBeVisible();
  });

  // AC: SPEC-0013 AC-06
  it("is read-only without admin.settings.manage", async () => {
    signIn(makeUser({ id: "usr_01jd0000000000000000000009", root_admin: false }), [
      { permission: "admin.settings.read", scope: { all: true, node_ids: [] } },
    ]);
    serveEditor(false);
    renderApp("/admin/settings/banners");
    expect(
      await screen.findByText("You can see the banners but not change them."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save banners" })).toBeNull();
    expect(screen.getByLabelText("Text in English")).toBeDisabled();
  });
});
