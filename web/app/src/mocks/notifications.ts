// MOCK BUILDS ONLY: SPEC-0013 D13, D14, D31 (TASK-0125) notifications and
// banners for the MSW-backed preview. One signed-in user; the cursor is the
// offset into the newest-first list. Typed from the generated client.
import { type HttpHandler, HttpResponse } from "msw";
import type { Schemas } from "@/lib/api";
import { json, onGet, onPost, onPut, problem } from "@/mocks/http";

type Notification = Schemas["Notification"];
type AdminBanner = Schemas["AdminBanner"];
type Banner = Schemas["Banner"];

export interface NotificationMockState {
  notifications: Notification[];
  adminBanners: AdminBanner[];
  systemBanners: Banner[];
  dismissed: string[];
}

const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";
const NODE_2 = "node_01jd0000000000000000000002";

/** 25 notifications (two pages of 20), the newest first, the first four unread. */
function seededNotifications(): Notification[] {
  const kinds: Pick<Notification, "kind" | "params" | "link">[] = [
    {
      kind: "backup_failed",
      params: { server_name: "Lobby", backup_name: "Nightly", error_type: "backup_failed" },
      link: `/servers/${LOBBY}/backups`,
    },
    {
      kind: "restore_finished",
      params: { server_name: "Lobby", backup_name: "Nightly", outcome: "succeeded" },
      link: `/servers/${LOBBY}/backups`,
    },
    {
      kind: "transfer_finished",
      params: { server_name: "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen" },
      link: `/servers/${SURVIVAL}`,
    },
    {
      kind: "node_offline",
      params: { node_name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02" },
      link: `/admin/nodes/${NODE_2}`,
    },
    { kind: "update_available", params: { version: "1.4.0" }, link: "/admin/updates" },
    {
      kind: "transfer_failed",
      params: { server_name: "Lobby", error_code: "transfer_target_unavailable" },
      link: `/servers/${LOBBY}`,
    },
    {
      kind: "server_install_failed",
      params: { server_name: "Lobby", exit_code: "1" },
      link: `/servers/${LOBBY}`,
    },
    {
      kind: "node_outdated",
      params: { node_name: "node-1", version: "1.2.0" },
      link: "/admin/updates",
    },
    { kind: "recovery_words_missing", params: {}, link: null },
    {
      kind: "restore_finished",
      params: { server_name: "Lobby", outcome: "failed" },
      link: `/servers/${LOBBY}/backups`,
    },
  ];
  const start = Date.parse("2026-11-25T12:00:00Z");
  return Array.from({ length: 25 }, (_, index) => {
    const template = kinds[index % kinds.length] ?? kinds[0];
    const created = new Date(start - index * 3_600_000).toISOString();
    return {
      id: `ntf_01jd${String(index + 1).padStart(22, "0")}`,
      kind: template?.kind ?? "backup_failed",
      params: template?.params ?? {},
      link: template?.link ?? null,
      created_at: created,
      read_at: index < 4 ? null : created,
    };
  });
}

function seededAdminBanners(): AdminBanner[] {
  return [
    {
      id: "bnr_01jd0000000000000000000001",
      text: {
        en: "Scheduled maintenance of the Frankfurt data centre on Saturday from 22:00; servers there restart once.",
        de: "Geplante Wartung des Rechenzentrums Frankfurt am Samstag ab 22:00 Uhr; die Server dort starten einmal neu.",
      },
      severity: "info",
      audience: "all",
      starts_at: null,
      ends_at: null,
      updated_at: "2026-11-24T08:00:00Z",
    },
    {
      id: "bnr_01jd0000000000000000000002",
      text: {
        en: "Payment for this hosting plan is overdue. Settle it to keep your servers running.",
        de: "Die Zahlung für diesen Hosting-Tarif ist überfällig. Begleichen Sie sie, damit Ihre Server weiterlaufen.",
      },
      severity: "critical",
      audience: "all",
      starts_at: null,
      ends_at: null,
      updated_at: "2026-11-24T08:00:00Z",
    },
  ];
}

function seededSystemBanners(): Banner[] {
  return [
    {
      id: "system-mail_delivery_paused",
      source: "system",
      kind: "mail_delivery_paused",
      severity: "warning",
      text: null,
      params: {},
      link: "/admin/settings/mail",
      dismissible: true,
      starts_at: null,
      ends_at: null,
    },
    {
      id: `system-node_guard_failed-${NODE_2}`,
      source: "system",
      kind: "node_guard_failed",
      severity: "critical",
      text: null,
      params: { node_name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02" },
      link: `/admin/nodes/${NODE_2}`,
      dismissible: false,
      starts_at: null,
      ends_at: null,
    },
  ];
}

export function initialNotifications(seeded: boolean): NotificationMockState {
  return seeded
    ? {
        notifications: seededNotifications(),
        adminBanners: seededAdminBanners(),
        systemBanners: seededSystemBanners(),
        dismissed: [],
      }
    : { notifications: [], adminBanners: [], systemBanners: [], dismissed: [] };
}

export interface NotificationMockContext {
  state: () => NotificationMockState;
  signedIn: () => boolean;
  /** Any admin grant or root (audience admins). */
  isAdmin: () => boolean;
  can: (permission: "admin.settings.read" | "admin.settings.manage") => boolean;
  nextId: (prefix: string) => string;
  save: () => void;
}

const unauthorized = () => problem("unauthorized");

function adminAsBanner(banner: AdminBanner): Banner {
  return {
    id: banner.id,
    source: "admin",
    kind: null,
    severity: banner.severity,
    text: banner.text,
    params: {},
    link: null,
    dismissible: banner.severity !== "critical",
    starts_at: banner.starts_at,
    ends_at: banner.ends_at,
  };
}

const severityRank: Record<Banner["severity"], number> = { critical: 0, warning: 1, info: 2 };

export function createNotificationHandlers(ctx: NotificationMockContext): HttpHandler[] {
  const active = (): Banner[] => {
    const state = ctx.state();
    const now = Date.now();
    const admin = state.adminBanners
      .filter((banner) => banner.audience === "all" || ctx.isAdmin())
      .filter(
        (banner) =>
          (banner.starts_at === null || Date.parse(banner.starts_at) <= now) &&
          (banner.ends_at === null || Date.parse(banner.ends_at) > now),
      )
      .map(adminAsBanner);
    const system = ctx.isAdmin() ? state.systemBanners : [];
    return [...system, ...admin]
      .filter((banner) => !banner.dismissible || !state.dismissed.includes(banner.id))
      .sort((a, b) => severityRank[a.severity] - severityRank[b.severity]);
  };

  return [
    onGet("/api/client/notifications", ({ request }) => {
      if (!ctx.signedIn()) return unauthorized();
      const url = new URL(request.url);
      const offset = Number(url.searchParams.get("cursor") ?? "0") || 0;
      const limit = Math.min(100, Math.max(1, Number(url.searchParams.get("limit") ?? "20") || 20));
      const unreadOnly = url.searchParams.get("unread") === "true";
      const all = ctx.state().notifications.filter((item) => !unreadOnly || item.read_at === null);
      const page = all.slice(offset, offset + limit);
      return json({
        data: page,
        next_cursor: offset + limit < all.length ? String(offset + limit) : null,
        unread_count: ctx.state().notifications.filter((item) => item.read_at === null).length,
      });
    }),
    onPost("/api/client/notifications/read", async ({ request }) => {
      if (!ctx.signedIn()) return unauthorized();
      const body = await request.json();
      const now = new Date().toISOString();
      for (const item of ctx.state().notifications) {
        if (body.ids.includes(item.id) && item.read_at === null) item.read_at = now;
      }
      ctx.save();
      return new HttpResponse(null, { status: 204 });
    }),
    onPost("/api/client/notifications/read-all", () => {
      if (!ctx.signedIn()) return unauthorized();
      const now = new Date().toISOString();
      for (const item of ctx.state().notifications) item.read_at ??= now;
      ctx.save();
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/client/banners", () => {
      if (!ctx.signedIn()) return unauthorized();
      return json({ data: active() });
    }),
    onPost("/api/client/banners/{banner_id}/dismiss", ({ params }) => {
      if (!ctx.signedIn()) return unauthorized();
      const banner = active().find((candidate) => candidate.id === params.banner_id);
      const state = ctx.state();
      if (banner === undefined) {
        // Already dismissed: idempotent; unknown: not found.
        return state.dismissed.includes(params.banner_id)
          ? new HttpResponse(null, { status: 204 })
          : problem("not_found");
      }
      if (!banner.dismissible) return problem("conflict");
      state.dismissed.push(banner.id);
      ctx.save();
      return new HttpResponse(null, { status: 204 });
    }),
    onGet("/api/application/settings/banners", () => {
      if (!ctx.signedIn()) return unauthorized();
      if (!ctx.can("admin.settings.read")) return problem("forbidden");
      return json({ data: ctx.state().adminBanners });
    }),
    onPut("/api/application/settings/banners", async ({ request }) => {
      if (!ctx.signedIn()) return unauthorized();
      if (!ctx.can("admin.settings.manage")) return problem("forbidden");
      const body = await request.json();
      if (body.banners.length > 10) {
        return problem("validation_failed", {
          errors: [{ pointer: "/banners", code: "validation_failed" }],
        });
      }
      for (const [index, banner] of body.banners.entries()) {
        for (const locale of ["en", "de"] as const) {
          const text = banner.text[locale];
          if (text.trim() === "" || [...text].length > 500) {
            return problem("validation_failed", {
              errors: [{ pointer: `/banners/${index}/text/${locale}`, code: "validation_failed" }],
            });
          }
        }
      }
      const state = ctx.state();
      const now = new Date().toISOString();
      state.adminBanners = body.banners.map((banner) => ({
        id: banner.id ?? ctx.nextId("bnr"),
        text: banner.text,
        severity: banner.severity,
        audience: banner.audience,
        starts_at: banner.starts_at,
        ends_at: banner.ends_at,
        updated_at: now,
      }));
      ctx.save();
      return json({ data: state.adminBanners });
    }),
  ];
}
