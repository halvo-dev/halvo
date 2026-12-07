import { setupServer } from "msw/node";
import { i18n } from "@/lib/i18n";
import { makeBackupTarget, makeRecoveryStatus } from "@/mocks/backup-fixtures";
import { makeAccount, makeEggRecord, makeResourceNode } from "@/mocks/fixtures";
import { json, onGet, problem } from "@/mocks/http";
import { makeMailDeliveryStatus, makeUpdateOverview } from "@/mocks/update-fixtures";

/**
 * The Vitest network: every test adds its own typed handlers with `server.use`.
 * The defaults are the SFTP card that every server page shows (SPEC-0003
 * § 7.8), answered as "disabled on this node", and the backup target list and
 * recovery status that admin pages read for their notices (SPEC-0006),
 * answered as "one default target, recovery set up"; tests override them.
 * The admin server page also reads the server's databases and the database
 * hosts (SPEC-0007), answered as "none". The server page's usage history
 * (TASK-0342) is answered as "no samples yet".
 */
export const server = setupServer(
  // Shared page sections and form option lists added after the original page
  // suites. Tests override these defaults for non-empty, loading and error states.
  onGet("/api/client/servers/{server_id}/resources/history", () =>
    json({
      interval_seconds: 60 as const,
      from: new Date(0).toISOString(),
      to: new Date(60_000).toISOString(),
      points: [],
      limits: { cpu_percent: null, memory_bytes: null, disk_bytes: null },
    }),
  ),
  onGet("/api/application/settings/mail/status", () => json(makeMailDeliveryStatus())),
  onGet("/api/client/account/mfa", () =>
    json({
      factors: [],
      passkeys: 0,
      recovery_codes_remaining: 0,
      required: false,
      email_verified: true,
    }),
  ),
  onGet("/api/application/nodes/{node_id}/stats", ({ params }) =>
    json({ node_id: params.node_id, samples: [] }),
  ),
  onGet("/api/application/nodes/{node_id}/allocations", () =>
    json({ data: [], next_cursor: null }),
  ),
  onGet("/api/application/nodes/{node_id}", ({ params }) =>
    json(makeResourceNode({ id: params.node_id })),
  ),
  onGet("/api/application/nodes", () => json({ data: [], next_cursor: null })),
  onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
  onGet("/api/application/roles", () => json({ data: [], next_cursor: null })),
  onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
  onGet("/api/application/eggs/{egg_id}", ({ params }) =>
    json(makeEggRecord({ id: params.egg_id })),
  ),
  onGet("/api/client/servers/{server_id}/sftp", ({ params }) =>
    json({
      enabled: false,
      host: null,
      port: null,
      username: `admin.${params.server_id}`,
      host_key_fingerprint: null,
    }),
  ),
  onGet("/api/application/backup-targets", () => json({ data: [makeBackupTarget()] })),
  onGet("/api/application/recovery", () => json(makeRecoveryStatus())),
  onGet("/api/application/servers/{server_id}/databases", () => json({ data: [] })),
  onGet("/api/application/database-hosts", () => json({ data: [], next_cursor: null })),
  // SPEC-0011 (TASK-0109): the admin server page reads the server's transfer
  // (never transferred: 404) and its mounts (none fit); the client tabs a server's mounts.
  onGet("/api/application/servers/{server_id}/transfer", () => problem("not_found")),
  onGet("/api/application/servers/{server_id}/mounts", () => json({ data: [] })),
  onGet("/api/client/servers/{server_id}/mounts", () => json({ data: [] })),
  // The server backups page shows the caller's backup mails (SPEC-0008 D14), off by default.
  onGet("/api/client/servers/{server_id}/notification-settings", () =>
    json({ backup_finished_manual: false, backup_finished_scheduled: false }),
  ),
  // SPEC-0010 D53: the caller's admin grants; none by default (a root admin's
  // session flag already grants everything). signIn answers per user.
  onGet("/api/client/account/admin-grants", () =>
    json({ root: false, grants: [], auth_version: 1 }),
  ),
  // SPEC-0009: the account page reads whether the account has a password (D88).
  // SPEC-0013 D16: signed in, the account's language applies, so the default
  // account speaks the language the test rendered in.
  onGet("/api/client/account", () =>
    json(makeAccount({ language: i18n.locale === "de" ? "de" : "en" })),
  ),
  // SPEC-0013 D13, D14 (TASK-0125): the shell's notifications and banners; none by default.
  onGet("/api/client/notifications", () => json({ data: [], next_cursor: null, unread_count: 0 })),
  onGet("/api/client/banners", () => json({ data: [] })),
  // The login page lists the enabled identity providers (SPEC-0009 D13); none by default.
  onGet("/api/client/auth/oauth/providers", () => json({ data: [] })),
  // SPEC-0010 D10: the navigation's health badge of a root admin; every check passed.
  onGet("/api/application/health", () =>
    json({
      status: "ok" as const,
      stale: false,
      refreshed_at: "2026-11-25T08:00:00Z",
      failed_count: 0,
      warning_count: 0,
      checks: [],
    }),
  ),
  // SPEC-0012 (TASK-0118): the update banner of an admin who may read updates; nothing new.
  onGet("/api/application/updates", () => json(makeUpdateOverview())),
  // Login, reset and setup ask which captcha is on (SPEC-0009 D15, D59); off by default.
  onGet("/api/client/auth/captcha", () =>
    json({
      kind: "off" as const,
      challenge: null,
      difficulty: null,
      expires_at: null,
      site_key: null,
    }),
  ),
);
